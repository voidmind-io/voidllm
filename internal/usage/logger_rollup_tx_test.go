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

// TestFlush_RollupFailureKeepsEventsAndRepairsLater verifies a failing rollup
// never costs usage events: they are committed on their own, the failure is
// remembered, and the next healthy flush recomputes the missing hour from the
// stored events without double counting.
func TestFlush_RollupFailureKeepsEventsAndRepairsLater(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()

		renameTable(t, d, "usage_hourly", "usage_hourly_off")
		if err := l.flush([]Event{ev, ev}); err != nil {
			t.Fatalf("flush() error = %v, want nil (events stored)", err)
		}
		if got := countRows(t, d); got != 2 {
			t.Fatalf("usage_events rows = %d after a failed rollup, want 2 (kept)", got)
		}
		if len(l.pendingHours) != 1 {
			t.Fatalf("pendingHours = %v, want exactly the failed hour", l.pendingHours)
		}

		renameTable(t, d, "usage_hourly_off", "usage_hourly")
		if err := l.flush([]Event{ev}); err != nil {
			t.Fatalf("second flush() error = %v", err)
		}
		if got := countRows(t, d); got != 3 {
			t.Errorf("usage_events rows = %d, want 3", got)
		}
		if got := hourlyRequestCount(t, d); got != 3 {
			t.Errorf("usage_hourly request_count = %d, want 3 (failed hour recomputed, no double count)", got)
		}
		if len(l.pendingHours) != 0 {
			t.Errorf("pendingHours = %v after repair, want empty", l.pendingHours)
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
		if len(l.pendingHours) != 0 {
			t.Errorf("pendingHours = %v, want none when nothing was stored", l.pendingHours)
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

// TestFlush_RecomputedBucketEqualsIncrementalBucket verifies that a bucket
// rebuilt from stored events carries exactly the values the incremental
// upsert would have written, for events with and without optional fields.
func TestFlush_RecomputedBucketEqualsIncrementalBucket(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		now := time.Now().UTC()

		build := func(key string) []Event {
			a := makeEvent()
			a.KeyID, a.CreatedAt = key, now
			b := makeEvent()
			b.KeyID, b.CreatedAt = key, now
			b.TeamID, b.UserID, b.TTFT_MS, b.CostEstimate = "", "", nil, nil
			b.CachedReadTokens, b.CacheWriteTokens, b.DurationMS = 3, 4, 77
			return []Event{a, b}
		}

		if err := l.flush(build("key-incremental")); err != nil {
			t.Fatalf("flush incremental: %v", err)
		}
		renameTable(t, d, "usage_hourly", "usage_hourly_off")
		if err := l.flush(build("key-recomputed")); err != nil {
			t.Fatalf("flush failing rollup: %v", err)
		}
		renameTable(t, d, "usage_hourly_off", "usage_hourly")
		if err := l.flush(nil); err != nil {
			t.Fatalf("flush repair: %v", err)
		}

		type row struct {
			team, user                                        string
			req, prompt, compl, total, cachedR, cacheW, ttftN int
			cost, dur, ttft                                   float64
		}
		read := func(key string) row {
			var r row
			err := d.SQL().QueryRowContext(context.Background(),
				"SELECT team_id, user_id, request_count, prompt_tokens, completion_tokens, total_tokens, "+
					"cached_read_tokens, cache_write_tokens, ttft_count, cost_sum, duration_sum_ms, ttft_sum_ms "+
					"FROM usage_hourly WHERE key_id = "+d.Dialect().Placeholder(1), key).
				Scan(&r.team, &r.user, &r.req, &r.prompt, &r.compl, &r.total, &r.cachedR, &r.cacheW, &r.ttftN, &r.cost, &r.dur, &r.ttft)
			if err != nil {
				t.Fatalf("read bucket %s: %v", key, err)
			}
			return r
		}
		if inc, rec := read("key-incremental"), read("key-recomputed"); inc != rec {
			t.Errorf("recomputed bucket = %+v, incremental bucket = %+v", rec, inc)
		}
	})
}
