package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

func TestMigration0035_PurgesOutputSchemas(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		s := mustCreateMCPServer(t, d, defaultMCPParams("m0035"))
		if err := d.SaveOutputSchema(ctx, s.ID, "tool", jsonx.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)); err != nil {
			t.Fatalf("SaveOutputSchema: %v", err)
		}
		execInTx(t, d, readMigration0020(t, "0035_purge_output_schemas.up.sql"))
		if _, err := d.GetOutputSchema(ctx, s.ID, "tool"); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetOutputSchema after up = %v, want ErrNotFound", err)
		}
		if err := d.SaveOutputSchema(ctx, s.ID, "tool", jsonx.RawMessage(`{"type":"object"}`)); err != nil {
			t.Fatalf("SaveOutputSchema: %v", err)
		}
		execInTx(t, d, readMigration0020(t, "0035_purge_output_schemas.down.sql"))
		execInTx(t, d, readMigration0020(t, "0035_purge_output_schemas.up.sql"))
		if _, err := d.GetOutputSchema(ctx, s.ID, "tool"); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetOutputSchema after down and up = %v, want ErrNotFound", err)
		}
	})
}

func TestOutputSchemas_UnversionedSchemaIsIgnored(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		s := mustCreateMCPServer(t, d, defaultMCPParams("versioned-schema"))
		// A row written before schemas carried a version marker.
		legacy := `{"type":"object","properties":{"a":{"type":"string"}}}`
		if _, err := d.sql.ExecContext(ctx,
			"INSERT INTO output_schemas (id, server_id, tool_name, schema_json) VALUES ("+d.dialect.Placeholder(1)+", "+d.dialect.Placeholder(2)+", 'old', "+d.dialect.Placeholder(3)+")",
			"legacy-row", s.ID, legacy); err != nil {
			t.Fatal(err)
		}
		// A row written by a newer inference version is not understood either.
		if _, err := d.sql.ExecContext(ctx,
			"INSERT INTO output_schemas (id, server_id, tool_name, schema_json) VALUES ("+d.dialect.Placeholder(1)+", "+d.dialect.Placeholder(2)+", 'newer', "+d.dialect.Placeholder(3)+")",
			"newer-row", s.ID, `{"type":"object","x-voidllm-schema-version":3}`); err != nil {
			t.Fatal(err)
		}
		// A legitimate payload that has a "jsonrpc" property, saved normally.
		payload := jsonx.RawMessage(`{"properties":{"id":{"type":"number"},"jsonrpc":{"type":"string"}},"type":"object"}`)
		if err := d.SaveOutputSchema(ctx, s.ID, "rpc", payload); err != nil {
			t.Fatal(err)
		}

		all, err := d.GetAllOutputSchemasBatch(ctx, []string{s.ID}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if _, present := all[s.ID]["newer"]; present {
			t.Error("schema of another version was returned")
		}
		if _, present := all[s.ID]["old"]; present {
			t.Error("unversioned schema was returned")
		}
		if got := string(all[s.ID]["rpc"]); got != string(payload) {
			t.Errorf("versioned schema = %s, want %s (marker stripped)", got, payload)
		}
		if _, err := d.GetOutputSchema(ctx, s.ID, "old"); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetOutputSchema(unversioned) = %v, want ErrNotFound", err)
		}
		if got, err := d.GetOutputSchema(ctx, s.ID, "rpc"); err != nil || string(got) != string(payload) {
			t.Errorf("GetOutputSchema(versioned) = %s, %v", got, err)
		}
		if stale, err := d.IsOutputSchemaStale(ctx, s.ID, "old", 0); err != nil || !stale {
			t.Errorf("IsOutputSchemaStale(unversioned) = %v, %v, want true", stale, err)
		}
		if stale, err := d.IsOutputSchemaStale(ctx, s.ID, "rpc", 0); err != nil || stale {
			t.Errorf("IsOutputSchemaStale(versioned) = %v, %v, want false", stale, err)
		}
	})
}
