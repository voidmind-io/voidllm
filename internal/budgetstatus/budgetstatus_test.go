package budgetstatus

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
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

func TestEntryReachedUsesExactRatio(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		used, limit int64
		threshold   int
		want        bool
	}{
		{"below by one token", 79_995, 100_000, 80, false}, // rounds to 80.00 but is not 80 percent
		{"exactly at threshold", 80_000, 100_000, 80, true},
		{"above", 80_001, 100_000, 80, true},
		{"full", 100, 100, 100, true},
		{"just short of full", 99, 100, 100, false},
		{"over budget", 150, 100, 100, true},
		{"zero limit never reaches", 5, 0, 1, false},
		{"huge values do not overflow", 9_000_000_000_000_000_000, 9_000_000_000_000_000_000, 100, true},
		{"huge values below", 8_999_999_999_999_999_999, 9_000_000_000_000_000_000, 100, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := Entry{UsedRaw: tc.used, LimitRaw: tc.limit}
			if got := e.Reached(tc.threshold); got != tc.want {
				t.Errorf("Reached(%d) for %d/%d = %v, want %v", tc.threshold, tc.used, tc.limit, got, tc.want)
			}
		})
	}
	// The rounded percent would have claimed it.
	if p := Percent(79_995, 100_000); p != 80 {
		t.Errorf("Percent = %v, test premise (rounds up to 80) broken", p)
	}
}

func TestComputeCarriesRawValues(t *testing.T) {
	t.Parallel()
	subjects := []Subject{{Scope: "org", ID: "o", Name: "Org", AlertName: "Org", DedupeID: "o", CounterKey: "org:o", DailyCost: 10_000_000}}
	counter := &chunkCounter{}
	entries, err := Compute(context.Background(), counter, subjects, time.Now)
	if err != nil || len(entries) != 1 {
		t.Fatalf("Compute: %v %v", entries, err)
	}
	if entries[0].LimitRaw != 10_000_000_000 || entries[0].DedupeID != "o" || entries[0].AlertName != "Org" {
		t.Errorf("entry = %+v", entries[0])
	}
}

func TestUserAlertName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   db.UserBudget
		want string
	}{
		{"display name wins", db.UserBudget{UserID: "u1", DisplayName: "Alice", Email: "alice@example.com"}, "Alice"},
		{"display name equal to email is masked", db.UserBudget{UserID: "u1", DisplayName: "Alice@Example.com", Email: "alice@example.com"}, "A***@Example.com"},
		{"email-shaped display name is masked", db.UserBudget{UserID: "u1", DisplayName: "bob@corp.example", Email: "other@example.com"}, "b***@corp.example"},
		{"display name with an at sign but no email shape is kept", db.UserBudget{UserID: "u1", DisplayName: "Team @ Platform", Email: "x@example.com"}, "Team @ Platform"},
		{"masked email", db.UserBudget{UserID: "u1", Email: "alice@example.com"}, "a***@example.com"},
		{"multibyte first char", db.UserBudget{UserID: "u1", Email: "ünal@example.com"}, "ü***@example.com"},
		{"no usable email falls back to id", db.UserBudget{UserID: "u1", Email: "garbage"}, "u1"},
		{"empty local part falls back to id", db.UserBudget{UserID: "u1", Email: "@example.com"}, "u1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := userAlertName(tc.in); got != tc.want {
				t.Errorf("userAlertName = %q, want %q", got, tc.want)
			}
			if strings.Contains(userAlertName(tc.in), "alice@") {
				t.Errorf("full email leaked")
			}
		})
	}
}

// subjectStore is a Store with fixed rows.
type subjectStore struct {
	users []db.UserBudget
	keys  []db.APIKey
}

func (s subjectStore) GetOrg(context.Context, string) (*db.Org, error) {
	return nil, db.ErrNotFound
}
func (s subjectStore) ListTeamsWithBudgets(context.Context, string, []string, int) ([]db.Team, error) {
	return nil, nil
}
func (s subjectStore) ListUserBudgets(context.Context, string, string, int) ([]db.UserBudget, error) {
	return s.users, nil
}
func (s subjectStore) ListKeysWithBudgets(context.Context, string, db.KeyBudgetFilter) ([]db.APIKey, error) {
	return s.keys, nil
}

func TestLoadSubjectsAlertIdentity(t *testing.T) {
	t.Parallel()
	root := "root-key"
	store := subjectStore{
		users: []db.UserBudget{{UserID: "u1", Email: "bob@example.com", DailyTokenLimit: 10}},
		keys: []db.APIKey{
			{ID: "k-rotated", Name: "ci", BudgetKeyID: &root, DailyTokenLimit: 10},
			{ID: "k-plain", Name: "dev", DailyTokenLimit: 10},
		},
	}
	subjects, err := LoadSubjects(context.Background(), store, "org", Visibility{All: true})
	if err != nil {
		t.Fatalf("LoadSubjects: %v", err)
	}
	byID := map[string]Subject{}
	for _, s := range subjects {
		byID[s.ID] = s
	}
	if u := byID["u1"]; u.Name != "bob@example.com" || u.AlertName != "b***@example.com" {
		t.Errorf("user subject = %+v (endpoint keeps the email, alerts mask it)", u)
	}
	if k := byID["k-rotated"]; k.DedupeID != root || k.CounterKey != "key:"+root || k.AlertName != "ci" {
		t.Errorf("rotated key = %+v, want lineage root as dedupe id", k)
	}
	if k := byID["k-plain"]; k.DedupeID != "k-plain" {
		t.Errorf("plain key = %+v", k)
	}
}

// callStore counts the lookups LoadSubjects makes and records their filters.
type callStore struct {
	subjectStore
	teamCalls [][]string
	keyCalls  []db.KeyBudgetFilter
}

func (s *callStore) ListTeamsWithBudgets(_ context.Context, _ string, teamIDs []string, _ int) ([]db.Team, error) {
	s.teamCalls = append(s.teamCalls, teamIDs)
	return nil, nil
}

func (s *callStore) ListKeysWithBudgets(_ context.Context, _ string, f db.KeyBudgetFilter) ([]db.APIKey, error) {
	s.keyCalls = append(s.keyCalls, f)
	return nil, nil
}

// TestLoadSubjectsOneQueryForAllTeams checks that several administered teams
// are read with one team query and one key query, so the overall cap applies
// to the whole result and not per team.
func TestLoadSubjectsOneQueryForAllTeams(t *testing.T) {
	t.Parallel()
	store := &callStore{}
	v := Visibility{TeamIDs: []string{"t1", "t2", "t3"}, UserID: "u1", Limit: 500}
	if _, err := LoadSubjects(context.Background(), store, "org", v); err != nil {
		t.Fatalf("LoadSubjects: %v", err)
	}
	if len(store.teamCalls) != 1 || len(store.teamCalls[0]) != 3 {
		t.Errorf("team lookups = %v, want one call with 3 teams", store.teamCalls)
	}
	if len(store.keyCalls) != 1 {
		t.Fatalf("key lookups = %d, want 1", len(store.keyCalls))
	}
	if f := store.keyCalls[0]; len(f.TeamIDs) != 3 || f.UserID != "u1" || f.Limit != 500 {
		t.Errorf("key filter = %+v, want 3 teams, user u1 and the overall cap", f)
	}

	store = &callStore{}
	if _, err := LoadSubjects(context.Background(), store, "org", Visibility{UserID: "u1", Limit: 500}); err != nil {
		t.Fatalf("LoadSubjects: %v", err)
	}
	if len(store.teamCalls) != 0 {
		t.Errorf("a caller without teams must not read teams, got %v", store.teamCalls)
	}
}
