package db

import (
	"context"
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
		if _, err := d.GetOutputSchema(ctx, s.ID, "tool"); err != ErrNotFound {
			t.Errorf("GetOutputSchema after up = %v, want ErrNotFound", err)
		}
		if err := d.SaveOutputSchema(ctx, s.ID, "tool", jsonx.RawMessage(`{"type":"object"}`)); err != nil {
			t.Fatalf("SaveOutputSchema: %v", err)
		}
		execInTx(t, d, readMigration0020(t, "0035_purge_output_schemas.down.sql"))
		execInTx(t, d, readMigration0020(t, "0035_purge_output_schemas.up.sql"))
		if _, err := d.GetOutputSchema(ctx, s.ID, "tool"); err != ErrNotFound {
			t.Errorf("GetOutputSchema after down and up = %v, want ErrNotFound", err)
		}
	})
}

func TestOutputSchemas_EnvelopeSchemaIsIgnored(t *testing.T) {
	t.Parallel()
	d := openMigratedDB(t)
	ctx := context.Background()
	s := mustCreateMCPServer(t, d, defaultMCPParams("envelope-schema"))
	envelope := jsonx.RawMessage(`{"type":"object","properties":{"jsonrpc":{"type":"string"},"id":{"type":"number"},"result":{"type":"object"}}}`)
	if err := d.SaveOutputSchema(ctx, s.ID, "env", envelope); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveOutputSchema(ctx, s.ID, "ok", jsonx.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)); err != nil {
		t.Fatal(err)
	}

	all, err := d.GetAllOutputSchemasBatch(ctx, []string{s.ID}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := all[s.ID]["env"]; present {
		t.Error("envelope schema was returned")
	}
	if _, present := all[s.ID]["ok"]; !present {
		t.Error("regular schema was dropped")
	}
	if stale, err := d.IsOutputSchemaStale(ctx, s.ID, "env", 0); err != nil || !stale {
		t.Errorf("IsOutputSchemaStale(envelope) = %v, %v, want true", stale, err)
	}
	if stale, err := d.IsOutputSchemaStale(ctx, s.ID, "ok", 0); err != nil || stale {
		t.Errorf("IsOutputSchemaStale(regular) = %v, %v, want false", stale, err)
	}
}
