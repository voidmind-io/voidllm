package budgetstatus

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

// chunkCounter records Snapshot calls and reports 50 daily tokens per key.
type chunkCounter struct {
	ratelimit.BudgetCounter
	calls []int
}

func (c *chunkCounter) Snapshot(_ context.Context, keys []string) (map[string]ratelimit.WindowUsage, error) {
	c.calls = append(c.calls, len(keys))
	out := make(map[string]ratelimit.WindowUsage, len(keys))
	for _, k := range keys {
		out[k] = ratelimit.WindowUsage{Daily: ratelimit.Usage{Tokens: 50}}
	}
	return out, nil
}

func TestComputeWindowsAndChunking(t *testing.T) {
	t.Parallel()
	var subjects []Subject
	for i := 0; i < snapshotChunk+10; i++ {
		id := strconv.Itoa(i)
		subjects = append(subjects, Subject{Scope: "key", ID: id, Name: "k" + id, CounterKey: "key:" + id, DailyTokens: 100})
	}
	counter := &chunkCounter{}
	now := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)

	entries, err := Compute(context.Background(), counter, subjects, func() time.Time { return now })
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if len(entries) != len(subjects) {
		t.Fatalf("entries = %d, want %d", len(entries), len(subjects))
	}
	if len(counter.calls) != 2 || counter.calls[0] != snapshotChunk || counter.calls[1] != 10 {
		t.Errorf("snapshot calls = %v, want chunks of %d and 10", counter.calls, snapshotChunk)
	}
	e := entries[0]
	if e.Percent != 50 || e.Used != "50" || e.Limit != "100" || e.Window != "daily" {
		t.Errorf("entry = %+v", e)
	}
	if e.ResetsAt != "2027-01-01T00:00:00Z" || !e.WindowStart.Equal(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("window = %v .. %s", e.WindowStart, e.ResetsAt)
	}
}

func TestComputeNilCounterReportsZero(t *testing.T) {
	t.Parallel()
	subjects := []Subject{{Scope: "org", ID: "o", Name: "Org", CounterKey: "org:o", MonthlyTokens: 10}}
	entries, err := Compute(context.Background(), nil, subjects, time.Now)
	if err != nil || len(entries) != 1 || entries[0].Percent != 0 || entries[0].Used != "0" {
		t.Errorf("entries = %+v, err = %v", entries, err)
	}
	if got := entries[0].WindowStart; got.Day() != 1 {
		t.Errorf("monthly window start = %v, want first of month", got)
	}
}
