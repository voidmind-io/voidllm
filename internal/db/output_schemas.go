package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// sqliteTimestampLayout is the format produced by SQLite's CURRENT_TIMESTAMP
// function when the column type is TEXT. PostgreSQL uses RFC3339.
const sqliteTimestampLayout = "2006-01-02 15:04:05"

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

	if _, err := d.sql.ExecContext(ctx, query, id.String(), serverID, toolName, string(schema)); err != nil {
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
	return jsonx.RawMessage(schemaJSON), nil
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
			if maxAge > 0 {
				inferredAt, parseErr := parseTimestamp(inferredAtRaw)
				if parseErr != nil {
					rows.Close() //nolint:errcheck // already returning an earlier error
					return nil, fmt.Errorf("get all output schemas batch: parse inferred_at %q: %w", inferredAtRaw, parseErr)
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
			byTool[toolName] = jsonx.RawMessage(schemaJSON)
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
	query := "SELECT inferred_at FROM output_schemas WHERE server_id = " + p(1) + " AND tool_name = " + p(2)

	var inferredAtRaw string
	err := d.sql.QueryRowContext(ctx, query, serverID, toolName).Scan(&inferredAtRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, fmt.Errorf("is output schema stale (%s, %s): %w", serverID, toolName, err)
	}

	if maxAge <= 0 {
		return false, nil
	}

	inferredAt, parseErr := parseTimestamp(inferredAtRaw)
	if parseErr != nil {
		return false, fmt.Errorf("is output schema stale: parse inferred_at %q: %w", inferredAtRaw, parseErr)
	}

	return time.Since(inferredAt) > maxAge, nil
}

// postgresTimestampLayouts are the shapes PostgreSQL renders a timestamptz as
// when CURRENT_TIMESTAMP is stored into a TEXT column ("2026-12-12 02:01:02.662488+00",
// with a whole-hour or hour:minute zone offset). A fractional second is
// accepted when present and optional otherwise.
var postgresTimestampLayouts = []string{
	"2006-01-02 15:04:05.999999999-07",
	"2006-01-02 15:04:05.999999999-07:00",
}

// parseTimestamp parses a TEXT timestamp as written by CURRENT_TIMESTAMP from
// either SQLite ("2006-01-02 15:04:05") or PostgreSQL (its timestamptz text
// form, or RFC3339 / RFC3339Nano). All values are returned in UTC.
func parseTimestamp(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(sqliteTimestampLayout, s); err == nil {
		return t.UTC(), nil
	}
	for _, layout := range postgresTimestampLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognised timestamp format %q", s)
}
