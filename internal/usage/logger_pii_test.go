package usage

import (
	"context"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/pii"
)

// TestFlush_PIIUsageHourly verifies detection counts are added into hourly
// buckets per org, team, model and type, across events and across flushes, and
// that events without counts write nothing.
func TestFlush_PIIUsageHourly(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *db.DB) {
		l := newTestLogger(d, defaultCfg())
		now := time.Now().UTC()

		a := makeEvent()
		a.CreatedAt = now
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

		totals, err := d.PIIUsageTotals(context.Background(),
			db.PIIUsageFilter{OrgID: a.OrgID, From: now.Add(-time.Hour), To: now}, db.PIIGroupType)
		if err != nil {
			t.Fatalf("PIIUsageTotals: %v", err)
		}
		got := map[string]int64{}
		for _, tot := range totals {
			got[tot.Key] = tot.Count
		}
		if got["EMAIL"] != 7 || got["IBAN"] != 2 || len(got) != 2 {
			t.Errorf("totals = %v, want EMAIL 7 and IBAN 2", got)
		}

		other, err := d.PIIUsageTotals(context.Background(),
			db.PIIUsageFilter{OrgID: "another-org", From: now.Add(-time.Hour), To: now}, db.PIIGroupType)
		if err != nil || len(other) != 0 {
			t.Errorf("other org totals = %v, %v, want none", other, err)
		}

		daily, err := d.PIIUsageDaily(context.Background(),
			db.PIIUsageFilter{OrgID: a.OrgID, From: now.Add(-time.Hour), To: now})
		if err != nil {
			t.Fatalf("PIIUsageDaily: %v", err)
		}
		if len(daily) != 2 || daily[0].Day != now.Format("2006-01-02") {
			t.Errorf("daily = %+v", daily)
		}
	})
}
