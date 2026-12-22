package retention

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
)

// TestDeleteStatement_UsesTimestampIndex verifies, via EXPLAIN QUERY PLAN,
// that the batched retention delete for every purged table resolves its
// timestamp predicate through an index instead of scanning the table.
func TestDeleteStatement_UsesTimestampIndex(t *testing.T) {
	t.Parallel()

	database := newTestDB(t)
	c := newTestCleaner(database, config.RetentionConfig{})

	tests := []struct {
		table, column, wantIndex string
	}{
		{"usage_events", "created_at", "idx_usage_events_created_at"},
		{"audit_logs", "timestamp", "idx_audit_logs_timestamp"},
		{"budget_alert_events", "window_start", "idx_budget_alert_events_window_start"},
		{"pii_usage_hourly", "bucket_hour", "idx_pii_usage_hourly_hour"},
	}
	for _, tc := range tests {
		t.Run(tc.table, func(t *testing.T) {
			t.Parallel()

			stmt := c.deleteStatement(tc.table, tc.column)
			rows, err := database.SQL().QueryContext(context.Background(),
				"EXPLAIN QUERY PLAN "+stmt, db.FormatTimestamp(time.Now()))
			if err != nil {
				t.Fatalf("explain: %v", err)
			}
			t.Cleanup(func() { _ = rows.Close() })

			var plan []string
			for rows.Next() {
				var id, parent, notUsed int
				var detail string
				if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
					t.Fatalf("scan plan: %v", err)
				}
				plan = append(plan, detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("plan rows: %v", err)
			}

			joined := strings.Join(plan, "\n")
			if !strings.Contains(joined, tc.wantIndex) {
				t.Errorf("plan does not use %s:\n%s", tc.wantIndex, joined)
			}
		})
	}
}
