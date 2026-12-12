package usage

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/metrics"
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

// renameTable renames a table, used to make writes to it fail and later heal.
func renameTable(t *testing.T, d *db.DB, from, to string) {
	t.Helper()
	if _, err := d.SQL().ExecContext(context.Background(), "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
		t.Fatalf("rename %s to %s: %v", from, to, err)
	}
}

// TestFlush_RollupFailureKeepsEvents verifies a failing rollup never costs
// usage events: they are committed on their own, the failure is counted, and
// later flushes work again once the rollup table is back.
func TestFlush_RollupFailureKeepsEvents(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()

		renameTable(t, d, "usage_hourly", "usage_hourly_off")
		before := testutil.ToFloat64(metrics.UsageRollupFailuresTotal)
		if err := l.flush([]Event{ev, ev}); err != nil {
			t.Fatalf("flush() error = %v, want nil (events stored)", err)
		}
		if got := countRows(t, d); got != 2 {
			t.Fatalf("usage_events rows = %d after a failed rollup, want 2 (kept)", got)
		}
		if got := testutil.ToFloat64(metrics.UsageRollupFailuresTotal) - before; got < 1 {
			t.Errorf("rollup failure counter rose by %v, want at least 1", got)
		}

		renameTable(t, d, "usage_hourly_off", "usage_hourly")
		if err := l.flush([]Event{ev}); err != nil {
			t.Fatalf("second flush() error = %v", err)
		}
		if got := countRows(t, d); got != 3 {
			t.Errorf("usage_events rows = %d, want 3", got)
		}
		if got := hourlyRequestCount(t, d); got != 1 {
			t.Errorf("usage_hourly request_count = %d, want 1 (only the healthy batch)", got)
		}
	})
}

// TestInsertEvents_RetryIsIdempotent verifies re-inserting the same batch
// under the same IDs, as after an ambiguous commit, adds no duplicate rows.
func TestInsertEvents_RetryIsIdempotent(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()
		events := []Event{ev, ev}
		ids := []string{"id-retry-1", "id-retry-2"}

		for range 2 {
			if err := l.database.WithTx(context.Background(), func(q db.Querier) error {
				return l.insertEvents(context.Background(), q, events, ids)
			}); err != nil {
				t.Fatalf("insertEvents: %v", err)
			}
		}
		if got := countRows(t, d); got != 2 {
			t.Errorf("usage_events rows = %d after a repeated insert, want 2", got)
		}
	})
}

// TestFlush_WritesCanonicalCreatedAt fails if an insert path stops writing
// created_at explicitly and falls back to a column default, whose format
// differs from the canonical one the retention purge compares against.
func TestFlush_WritesCanonicalCreatedAt(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()
		if err := l.flush([]Event{ev}); err != nil {
			t.Fatalf("flush() error = %v", err)
		}
		var got string
		if err := d.SQL().QueryRowContext(context.Background(), "SELECT created_at FROM usage_events").Scan(&got); err != nil {
			t.Fatalf("read created_at: %v", err)
		}
		if want := db.FormatTimestamp(ev.CreatedAt); got != want {
			t.Errorf("created_at = %q, want canonical %q", got, want)
		}
	})
}

// TestFlush_EventsFailureDropsBatch verifies that when the events themselves
// cannot be stored the batch is dropped, reported as an error and counted.
func TestFlush_EventsFailureDropsBatch(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()

		renameTable(t, d, "usage_events", "usage_events_off")
		before := testutil.ToFloat64(metrics.UsageEventsDroppedTotal)
		if err := l.flush([]Event{ev, ev}); err == nil {
			t.Fatal("flush() error = nil, want the events failure")
		}
		if got := testutil.ToFloat64(metrics.UsageEventsDroppedTotal) - before; got < 2 {
			t.Errorf("dropped counter rose by %v, want at least 2", got)
		}
		renameTable(t, d, "usage_events_off", "usage_events")
		if got := countRows(t, d); got != 0 {
			t.Errorf("usage_events rows = %d, want 0", got)
		}
	})
}

// TestFlush_ConcurrentFlushersShareRollupKeys runs two loggers flushing events
// for the same (key, model, hour) buckets at once: no flush may fail or
// deadlock and the rollup must equal the stored events.
func TestFlush_ConcurrentFlushersShareRollupKeys(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		const flushers, rounds = 2, 15
		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()

		var wg sync.WaitGroup
		errs := make(chan error, flushers*rounds)
		for range flushers {
			l := newTestLogger(d, defaultCfg())
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range rounds {
					if err := l.flush([]Event{ev, ev, ev}); err != nil {
						errs <- err
					}
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("flush() error = %v", err)
		}

		want := flushers * rounds * 3
		if got := countRows(t, d); got != want {
			t.Errorf("usage_events rows = %d, want %d", got, want)
		}
		if got := hourlyRequestCount(t, d); got != want {
			t.Errorf("usage_hourly request_count = %d, want %d", got, want)
		}
	})
}
