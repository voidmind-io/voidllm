package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// SaveOutputSchema upserts the inferred JSON Schema for a single tool on the
// given MCP server. If a row already exists for the (server_id, tool_name) pair
// its schema_json and inferred_at are updated to the new values.
func (d *DB) SaveOutputSchema(ctx context.Context, serverID, toolName string, schema jsonx.RawMessage) error {
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("save output schema: generate id: %w", err)
	}

	p := d.dialect.Placeholder
	query := "INSERT INTO output_schemas (id, server_id, tool_name, schema_json, inferred_at) " +
		"VALUES (" + p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", CURRENT_TIMESTAMP) " +
		"ON CONFLICT(server_id, tool_name) DO UPDATE SET " +
		"schema_json = excluded.schema_json, inferred_at = CURRENT_TIMESTAMP"

	if _, err := d.sql.ExecContext(ctx, query, id.String(), serverID, toolName, stampOutputSchema(schema)); err != nil {
		return fmt.Errorf("save output schema (%s, %s): %w", serverID, toolName, translateError(err))
	}
	return nil
}

// GetOutputSchema returns the stored output schema for the given
// (serverID, toolName) pair, or ErrNotFound if no row exists yet. Used by
// codeModeService's own OnToolResult hook (internal/app/code_mode.go) to
// detect whether a freshly inferred schema actually differs from what was
// stored before overwriting it, so a subscriptions/listen notification fires
// only on a genuine change, never on every tool call.
func (d *DB) GetOutputSchema(ctx context.Context, serverID, toolName string) (jsonx.RawMessage, error) {
	p := d.dialect.Placeholder
	query := "SELECT schema_json FROM output_schemas WHERE server_id = " + p(1) + " AND tool_name = " + p(2)

	var schemaJSON string
	err := d.sql.QueryRowContext(ctx, query, serverID, toolName).Scan(&schemaJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get output schema (%s, %s): %w", serverID, toolName, err)
	}
	current, ok := readOutputSchema(schemaJSON)
	if !ok {
		return nil, ErrNotFound
	}
	return current, nil
}

const (
	// outputSchemaVersionKey is the top-level member that marks a stored
	// output schema with the version of the inference that produced it.
	outputSchemaVersionKey = "x-voidllm-schema-version"
	// outputSchemaVersion is the current inference version. Version 2 infers
	// from the tool's own result; earlier schemas (no marker) were inferred
	// from the JSON-RPC envelope around it and are ignored.
	outputSchemaVersion = 2
)

// stampOutputSchema adds the current version marker to a schema object. A
// value that is not a JSON object is stored as is and never reads back as
// current.
func stampOutputSchema(schema jsonx.RawMessage) string {
	var m map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(schema, &m); err != nil || m == nil {
		return string(schema)
	}
	m[outputSchemaVersionKey] = jsonx.RawMessage(fmt.Sprintf("%d", outputSchemaVersion))
	out, err := jsonx.Marshal(m)
	if err != nil {
		return string(schema)
	}
	return string(out)
}

// readOutputSchema returns the stored schema without its version marker and
// whether it was inferred by the current version.
func readOutputSchema(stored string) (jsonx.RawMessage, bool) {
	var m map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal([]byte(stored), &m); err != nil || m == nil {
		return nil, false
	}
	var v int
	if err := jsonx.Unmarshal(m[outputSchemaVersionKey], &v); err != nil || v != outputSchemaVersion {
		return nil, false
	}
	delete(m, outputSchemaVersionKey)
	out, err := jsonx.Marshal(m)
	if err != nil {
		return nil, false
	}
	return out, true
}

// GetAllOutputSchemasBatch returns the stored output schemas for every server in
// serverIDs as serverID -> tool name -> raw JSON schema. When maxAge is greater
// than zero, rows whose inferred_at timestamp is older than maxAge are excluded.
// When maxAge is zero or negative all rows are returned regardless of age.
// Servers without any (fresh) schema are absent from the map. The lookup issues
// one query per chunk of serverIDs (a single query for any realistic server
// count), so the query count does not grow with the number of servers.
func (d *DB) GetAllOutputSchemasBatch(ctx context.Context, serverIDs []string, maxAge time.Duration) (map[string]map[string]jsonx.RawMessage, error) {
	result := make(map[string]map[string]jsonx.RawMessage)
	for _, chunk := range chunkStrings(serverIDs, inListChunkSize) {
		in, args := d.inList(chunk, 1)
		query := "SELECT server_id, tool_name, schema_json, inferred_at FROM output_schemas WHERE server_id IN (" + in + ")"

		rows, err := d.sql.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("get all output schemas batch query: %w", err)
		}
		for rows.Next() {
			var serverID, toolName, schemaJSON, inferredAtRaw string
			if scanErr := rows.Scan(&serverID, &toolName, &schemaJSON, &inferredAtRaw); scanErr != nil {
				rows.Close() //nolint:errcheck // already returning an earlier error
				return nil, fmt.Errorf("get all output schemas batch scan: %w", scanErr)
			}
			current, ok := readOutputSchema(schemaJSON)
			if !ok {
				continue
			}
			if maxAge > 0 {
				inferredAt, parseErr := ParseStoredTimestamp(inferredAtRaw)
				if parseErr != nil {
					// One unreadable timestamp must not hide every other
					// schema: treat the row as stale so it is re-inferred.
					slog.Default().LogAttrs(ctx, slog.LevelWarn, "output schema has an unparseable inferred_at, treating it as stale",
						slog.String("server_id", serverID),
						slog.String("tool", toolName),
					)
					continue
				}
				if time.Since(inferredAt) > maxAge {
					continue
				}
			}
			byTool, ok := result[serverID]
			if !ok {
				byTool = make(map[string]jsonx.RawMessage)
				result[serverID] = byTool
			}
			byTool[toolName] = current
		}
		if err := rows.Err(); err != nil {
			rows.Close() //nolint:errcheck // already returning an earlier error
			return nil, fmt.Errorf("get all output schemas batch rows: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("get all output schemas batch close: %w", err)
		}
	}
	return result, nil
}

// IsOutputSchemaStale reports whether the stored output schema for the given
// (serverID, toolName) pair is absent or older than maxAge. A missing row is
// treated as stale so the caller re-infers the schema. When maxAge is zero or
// negative the schema is never considered stale provided a row exists.
func (d *DB) IsOutputSchemaStale(ctx context.Context, serverID, toolName string, maxAge time.Duration) (bool, error) {
	p := d.dialect.Placeholder
	query := "SELECT inferred_at, schema_json FROM output_schemas WHERE server_id = " + p(1) + " AND tool_name = " + p(2)

	var inferredAtRaw, schemaJSON string
	err := d.sql.QueryRowContext(ctx, query, serverID, toolName).Scan(&inferredAtRaw, &schemaJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, fmt.Errorf("is output schema stale (%s, %s): %w", serverID, toolName, err)
	}

	if _, ok := readOutputSchema(schemaJSON); !ok {
		return true, nil
	}

	if maxAge <= 0 {
		return false, nil
	}

	inferredAt, parseErr := ParseStoredTimestamp(inferredAtRaw)
	if parseErr != nil {
		// An unreadable timestamp counts as stale so the schema is re-inferred
		// and the row overwritten.
		slog.Default().LogAttrs(ctx, slog.LevelWarn, "output schema has an unparseable inferred_at, treating it as stale",
			slog.String("server_id", serverID),
			slog.String("tool", toolName),
		)
		return true, nil
	}

	return time.Since(inferredAt) > maxAge, nil
}
