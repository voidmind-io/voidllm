package usage

import (
	"context"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
)

// hourlyRequestCount returns the sum of request_count over usage_hourly.
func hourlyRequestCount(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	err := d.SQL().QueryRowContext(context.Background(),
		"SELECT COALESCE(SUM(request_count), 0) FROM usage_hourly").Scan(&n)
	if err != nil {
		t.Fatalf("hourlyRequestCount: %v", err)
	}
	return n
}

// TestFlush_EventsAndRollupCommitTogether verifies a successful flush writes
// the events and their hourly rollup in one go.
func TestFlush_EventsAndRollupCommitTogether(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())

		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()
		if err := l.flush([]Event{ev, ev}); err != nil {
			t.Fatalf("flush() error = %v", err)
		}
		if got := countRows(t, d); got != 2 {
			t.Errorf("usage_events rows = %d, want 2", got)
		}
		if got := hourlyRequestCount(t, d); got != 2 {
			t.Errorf("usage_hourly request_count = %d, want 2", got)
		}
	})
}

// TestFlush_RollupFailureRollsBackEvents verifies the events are not committed
// when their rollup cannot be written, so usage_hourly and usage_events can
// never disagree after a failed flush.
func TestFlush_RollupFailureRollsBackEvents(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())

		if _, err := d.SQL().ExecContext(context.Background(), "DROP TABLE usage_hourly"); err != nil {
			t.Fatalf("drop usage_hourly: %v", err)
		}

		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()
		if err := l.flush([]Event{ev, ev, ev}); err == nil {
			t.Fatal("flush() error = nil, want the rollup failure")
		}
		if got := countRows(t, d); got != 0 {
			t.Errorf("usage_events rows = %d after a failed rollup, want 0 (rolled back)", got)
		}
	})
}
