package usage

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/pii"
)

func piiTotals(t *testing.T, d *db.DB, f db.PIIUsageFilter, g db.PIIUsageGroup) map[string]int64 {
	t.Helper()
	totals, _, err := d.PIIUsageStats(context.Background(), f, g)
	if err != nil {
		t.Fatalf("PIIUsageStats: %v", err)
	}
	got := map[string]int64{}
	for _, tot := range totals {
		got[tot.Key] = tot.Count
	}
	return got
}

// TestFlush_PIIUsageHourly verifies detection counts are added into hourly
// buckets per org, team, model entry and type, across events and flushes, that
// events without counts write nothing, and that the model is the configured
// entry name, not the requested id stored on the usage event.
func TestFlush_PIIUsageHourly(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		now := time.Now().UTC()
		window := db.PIIUsageFilter{OrgID: "org-123", From: now.Add(-time.Hour), To: now.Add(time.Hour)}

		a := makeEvent()
		a.CreatedAt = now
		a.ModelName = "claude-requested-id"
		a.PIIModelName = "claude-*"
		a.PIICounts[pii.TypeEmail] = 2
		a.PIICounts[pii.TypeIBAN] = 1
		b := a
		b.PIICounts = pii.TypeCounts{}
		b.PIICounts[pii.TypeEmail] = 3
		clean := makeEvent()
		clean.CreatedAt = now

		if err := l.flush([]Event{a, b, clean}); err != nil {
			t.Fatalf("flush() error = %v", err)
		}
		if err := l.flush([]Event{a}); err != nil {
			t.Fatalf("second flush() error = %v", err)
		}

		got := piiTotals(t, d, window, db.PIIGroupType)
		if got["EMAIL"] != 7 || got["IBAN"] != 2 || len(got) != 2 {
			t.Errorf("totals = %v, want EMAIL 7 and IBAN 2", got)
		}
		if models := piiTotals(t, d, window, db.PIIGroupModel); len(models) != 1 || models["claude-*"] != 9 {
			t.Errorf("models = %v, want only the entry name", models)
		}
		if other := piiTotals(t, d, db.PIIUsageFilter{OrgID: "another-org", From: window.From, To: window.To}, db.PIIGroupType); len(other) != 0 {
			t.Errorf("other org totals = %v, want none", other)
		}
	})
}

// TestFlush_PIIOnlyEvent verifies an event that carries only PII counts writes
// pii_usage_hourly and nothing in the usage tables.
func TestFlush_PIIOnlyEvent(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		now := time.Now().UTC()
		ev := Event{OrgID: "org-123", TeamID: "team-456", PIIModelName: "m", PIIOnly: true, CreatedAt: now}
		ev.PIICounts[pii.TypePhone] = 4
		if err := l.flush([]Event{ev}); err != nil {
			t.Fatalf("flush() error = %v", err)
		}
		if got := countRows(t, d); got != 0 {
			t.Errorf("usage_events rows = %d, want 0", got)
		}
		if got := hourlyRequestCount(t, d); got != 0 {
			t.Errorf("usage_hourly request_count = %d, want 0", got)
		}
		got := piiTotals(t, d, db.PIIUsageFilter{OrgID: "org-123", From: now.Add(-time.Hour), To: now.Add(time.Hour)}, db.PIIGroupType)
		if got["PHONE"] != 4 {
			t.Errorf("totals = %v, want PHONE 4", got)
		}
	})
}

// TestFlush_PIIRollupFailureKeepsUsage verifies a failing PII upsert neither
// rolls back the events nor usage_hourly, is logged and counted, and later
// flushes work again.
func TestFlush_PIIRollupFailureKeepsUsage(t *testing.T) {
	forEachDialectSerial(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		ev := makeEvent()
		ev.CreatedAt = time.Now().UTC()
		ev.PIIModelName = "m"
		ev.PIICounts[pii.TypeEmail] = 2

		renameTable(t, d, "pii_usage_hourly", "pii_usage_hourly_off")
		before := testutil.ToFloat64(metrics.PIIRollupFailuresTotal)
		usageBefore := testutil.ToFloat64(metrics.UsageRollupFailuresTotal)
		if err := l.flush([]Event{ev}); err != nil {
			t.Fatalf("flush() error = %v, want nil", err)
		}
		if got := countRows(t, d); got != 1 {
			t.Errorf("usage_events rows = %d, want 1", got)
		}
		if got := hourlyRequestCount(t, d); got != 1 {
			t.Errorf("usage_hourly request_count = %d, want 1 (kept)", got)
		}
		if got := testutil.ToFloat64(metrics.PIIRollupFailuresTotal) - before; got != 1 {
			t.Errorf("pii rollup failures rose by %v, want 1", got)
		}
		if got := testutil.ToFloat64(metrics.UsageRollupFailuresTotal) - usageBefore; got != 0 {
			t.Errorf("usage rollup failures rose by %v, want 0", got)
		}

		renameTable(t, d, "pii_usage_hourly_off", "pii_usage_hourly")
		if err := l.flush([]Event{ev}); err != nil {
			t.Fatalf("second flush() error = %v", err)
		}
		got := piiTotals(t, d, db.PIIUsageFilter{OrgID: ev.OrgID, From: ev.CreatedAt.Add(-time.Hour), To: ev.CreatedAt.Add(time.Hour)}, db.PIIGroupType)
		if got["EMAIL"] != 2 {
			t.Errorf("totals = %v, want EMAIL 2 from the second flush only", got)
		}
	})
}

// TestPIIUsageStats_HalfOpenRange pins the hour semantics of the range.
func TestPIIUsageStats_HalfOpenRange(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		base := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
		for h := 0; h < 3; h++ {
			err := d.UpsertPIIUsageHourlyQ(ctx, d.SQL(), db.PIIUsageRollup{
				OrgID: "o", ModelName: "m", PIIType: "EMAIL",
				BucketHour: db.FormatTimestamp(base.Add(time.Duration(h) * time.Hour)), DetectionCount: 1 << h,
			})
			if err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
		count := func(from, to time.Time) int64 {
			return piiTotals(t, d, db.PIIUsageFilter{OrgID: "o", From: from, To: to}, db.PIIGroupType)["EMAIL"]
		}
		at := func(h, m int) time.Time { return time.Date(2026, 3, 10, h, m, 0, 0, time.UTC) }

		if got := count(at(10, 45), at(11, 0)); got != 1 {
			t.Errorf("10:45-11:00 = %d, want only the 10:00 bucket (1)", got)
		}
		if got := count(at(10, 0), at(10, 0)); got != 0 {
			t.Errorf("empty range = %d, want 0", got)
		}
		if got := count(at(10, 0), at(10, 1)); got != 1 {
			t.Errorf("10:00-10:01 = %d, want the 10:00 bucket", got)
		}
		left, right := count(at(10, 0), at(11, 0)), count(at(11, 0), at(13, 0))
		if left != 1 || right != 6 || left+right != count(at(10, 0), at(13, 0)) {
			t.Errorf("adjacent ranges = %d and %d, want 1 and 6 summing to the whole", left, right)
		}
	})
}
