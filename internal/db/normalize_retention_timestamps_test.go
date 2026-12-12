package db

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

// TestNormalizeRetentionTimestamps rewrites default-format values of every
// retention column to the canonical form, leaves canonical and unparseable
// values alone, and is idempotent.
func TestNormalizeRetentionTimestamps(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		p := d.dialect.Placeholder

		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := d.sql.ExecContext(ctx, query, args...); err != nil {
				t.Fatalf("exec %q: %v", query, err)
			}
		}
		exec("INSERT INTO usage_events (id, key_id, key_type, org_id, model_name, status_code, created_at) VALUES ("+
			p(1)+", 'k', 'user_key', 'o', 'm', 200, "+p(2)+")", "ev-default", "2026-01-02 03:04:05")
		exec("INSERT INTO usage_events (id, key_id, key_type, org_id, model_name, status_code, created_at) VALUES ("+
			p(1)+", 'k', 'user_key', 'o', 'm', 200, "+p(2)+")", "ev-canonical", "2026-01-02T03:04:05Z")
		exec("INSERT INTO usage_events (id, key_id, key_type, org_id, model_name, status_code, created_at) VALUES ("+
			p(1)+", 'k', 'user_key', 'o', 'm', 200, "+p(2)+")", "ev-garbage", "not a time")
		exec("INSERT INTO audit_logs (id, timestamp, action, resource_type) VALUES ("+p(1)+", "+p(2)+", 'a', 'r')",
			"au-default", "2026-01-02 03:04:05.5+00")
		exec("INSERT INTO budget_alert_events (id, org_id, channel_id, scope, scope_id, metric, budget_window, window_start, threshold) VALUES ("+
			p(1)+", 'o', 'c', 's', 'sid', 'm', 'w', "+p(2)+", 80)", "ba-default", "2026-01-02 00:00:00")

		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		for range 2 {
			if err := normalizeRetentionTimestamps(ctx, d.sql, d.dialect, log); err != nil {
				t.Fatalf("normalizeRetentionTimestamps: %v", err)
			}
		}

		get := func(table, column, id string) string {
			t.Helper()
			var v string
			if err := d.sql.QueryRowContext(ctx, "SELECT "+column+" FROM "+table+" WHERE id = "+p(1), id).Scan(&v); err != nil {
				t.Fatalf("read %s %s: %v", table, id, err)
			}
			return v
		}
		for _, tc := range []struct{ table, column, id, want string }{
			{"usage_events", "created_at", "ev-default", "2026-01-02T03:04:05Z"},
			{"usage_events", "created_at", "ev-canonical", "2026-01-02T03:04:05Z"},
			{"usage_events", "created_at", "ev-garbage", "not a time"},
			{"audit_logs", "timestamp", "au-default", "2026-01-02T03:04:05Z"},
			{"budget_alert_events", "window_start", "ba-default", "2026-01-02T00:00:00Z"},
		} {
			if got := get(tc.table, tc.column, tc.id); got != tc.want {
				t.Errorf("%s.%s of %s = %q, want %q", tc.table, tc.column, tc.id, got, tc.want)
			}
		}
	})
}
