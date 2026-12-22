package admin_test

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// recordingCounter wraps a BudgetCounter and records every Snapshot call.
type recordingCounter struct {
	ratelimit.BudgetCounter
	mu       sync.Mutex
	requests [][]string
	onSnap   func(call int)
}

func (r *recordingCounter) Snapshot(ctx context.Context, scopeKeys []string) (map[string]ratelimit.WindowUsage, error) {
	r.mu.Lock()
	r.requests = append(r.requests, append([]string(nil), scopeKeys...))
	call := len(r.requests)
	r.mu.Unlock()
	out, err := r.BudgetCounter.Snapshot(ctx, scopeKeys)
	if r.onSnap != nil {
		r.onSnap(call)
	}
	return out, err
}

func (r *recordingCounter) calls() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]string(nil), r.requests...)
}

func (f *budgetFixture) record() *recordingCounter {
	rc := &recordingCounter{BudgetCounter: f.counter}
	f.handler.BudgetCounter = rc
	return rc
}

// TestBudgetStatus_SessionTeamAdminSeesAdministeredTeams checks that a session
// key, which carries no team context, still sees the teams its user
// administers by team membership.
func TestBudgetStatus_SessionTeamAdminSeesAdministeredTeams(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetSessionTeam", true, now, nil)
	mustCreateTeamMembership(t, f.database, f.team1.ID, f.userA.ID, auth.RoleTeamAdmin)

	token := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, ID: "sess", UserID: f.userA.ID})
	got := f.status(t, token)
	want := []string{"key:keyA", "key:teamkey1", "team:team1", "user:Alice"}
	if labels := scopeLabels(got.Budgets); !equalStrings(labels, want) {
		t.Errorf("scopes = %v, want %v", labels, want)
	}
}

func TestBudgetStatus_ServiceAccountCallers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetSA", true, now, nil)

	// A team-bound service account key resolves to team_admin with the team
	// set and no user.
	teamSA := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeSA, Role: auth.RoleTeamAdmin, ID: "sa-team", TeamID: f.team1.ID, ServiceAccountID: "sa1"})
	got := f.status(t, teamSA)
	want := []string{"key:teamkey1", "team:team1"}
	if labels := scopeLabels(got.Budgets); !equalStrings(labels, want) {
		t.Errorf("team-bound SA scopes = %v, want %v", labels, want)
	}

	// An org-scoped service account key resolves to org_admin.
	orgSA := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeSA, Role: auth.RoleOrgAdmin, ID: "sa-org", ServiceAccountID: "sa2"})
	got = f.status(t, orgSA)
	if labels := scopeLabels(got.Budgets); len(labels) != 9 {
		t.Errorf("org-scoped SA scopes = %v, want 9", labels)
	}
}

func TestBudgetStatus_OrgsAreIsolated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetTwoOrgs", true, now, nil)

	other, err := f.database.CreateOrg(ctx, db.CreateOrgParams{Name: "Foreign", Slug: "foreign-org", DailyTokenLimit: 5})
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	otherTeam, err := f.database.CreateTeam(ctx, db.CreateTeamParams{OrgID: other.ID, Name: "foreign-team", Slug: "foreign-team", DailyTokenLimit: 5})
	if err != nil {
		t.Fatalf("create team: %v", err)
	}
	foreignUser := mustCreateUser(t, f.database, "foreign@example.com", "Foreign User")
	mustCreateOrgMembership(t, f.database, other.ID, foreignUser.ID, auth.RoleMember)
	ms, err := f.database.ListOrgMemberships(ctx, other.ID, "", 10)
	if err != nil || len(ms) != 1 {
		t.Fatalf("list memberships: %v (%d)", err, len(ms))
	}
	tok := int64(9)
	if _, err := f.database.UpdateOrgMembership(ctx, ms[0].ID, db.UpdateOrgMembershipParams{DailyTokenLimit: &tok}); err != nil {
		t.Fatalf("update membership: %v", err)
	}
	plain, err := keygen.Generate(keygen.KeyTypeTeam)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if _, err := f.database.CreateAPIKey(ctx, db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain), KeyType: keygen.KeyTypeTeam,
		Name: "foreign-key", OrgID: other.ID, TeamID: &otherTeam.ID, CreatedBy: foreignUser.ID, DailyTokenLimit: 5,
	}); err != nil {
		t.Fatalf("create key: %v", err)
	}

	callers := map[string]string{
		"org admin":  f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"}),
		"team admin": f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleTeamAdmin, ID: "ta", UserID: f.userA.ID, TeamID: f.team1.ID}),
	}
	for name, token := range callers {
		got := f.status(t, token)
		for _, e := range got.Budgets {
			if strings.Contains(e.Name, "oreign") || e.ScopeID == other.ID || e.ScopeID == otherTeam.ID || e.ScopeID == foreignUser.ID {
				t.Errorf("%s sees foreign entry %+v", name, e)
			}
		}
	}

	// The foreign org's own admin sees only its scopes.
	foreignAdmin := addTestKeyInfo(t, f.keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "foa", OrgID: other.ID})
	got := f.status(t, foreignAdmin)
	want := []string{"key:foreign-key", "org:Foreign", "team:foreign-team", "user:Foreign User"}
	if labels := scopeLabels(got.Budgets); !equalStrings(labels, want) {
		t.Errorf("foreign org scopes = %v, want %v", labels, want)
	}
}

func TestBudgetStatus_NilBudgetCounter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetNilCounter", true, now, nil)
	f.handler.BudgetCounter = nil

	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"}))
	if len(got.Budgets) != 10 {
		t.Fatalf("budgets = %d, want 10", len(got.Budgets))
	}
	for _, e := range got.Budgets {
		if e.Percent != 0 || (e.Used != "0" && e.Used != "0.00") {
			t.Errorf("entry has usage without a counter: %+v", e)
		}
	}
	if len(got.Warnings) != 0 {
		t.Errorf("warnings = %d, want 0", len(got.Warnings))
	}
}

func TestBudgetStatus_MemberSnapshotCoversOnlyOwnScopes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetMemberBound", true, now, nil)
	for i := 0; i < 30; i++ {
		f.mkKey(t, fmt.Sprintf("bulk-%02d", i), keygen.KeyTypeTeam, "", f.team2.ID, 10, 0)
	}
	rc := f.record()

	f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "mb", UserID: f.userB.ID}))
	calls := rc.calls()
	if len(calls) != 1 {
		t.Fatalf("snapshot calls = %d, want 1", len(calls))
	}
	want := []string{ratelimit.KeyScope(f.keyB.ID), ratelimit.UserScope(f.org.ID, f.userB.ID)}
	sort.Strings(want)
	got := append([]string(nil), calls[0]...)
	sort.Strings(got)
	if !equalStrings(got, want) {
		t.Errorf("snapshot scopes = %v, want %v", got, want)
	}
}

func TestBudgetStatus_OrgAdminSnapshotIsCapped(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetSubjectCap", true, now, nil)
	for i := 0; i < 520; i++ {
		f.mkKey(t, fmt.Sprintf("bulk-%03d", i), keygen.KeyTypeTeam, "", f.team2.ID, 10, 0)
	}
	rc := f.record()

	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"}))
	calls := rc.calls()
	if len(calls) != 1 {
		t.Fatalf("snapshot calls = %d, want 1", len(calls))
	}
	if n := len(calls[0]); n != 500 {
		t.Errorf("snapshot scopes = %d, want 500", n)
	}
	if len(got.Budgets) != 50 {
		t.Errorf("budgets = %d, want 50", len(got.Budgets))
	}
}

func TestBudgetStatus_UnpricedModelsRespectAccess(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	models := []config.ModelConfig{
		{Name: "alpha", Provider: "vllm", BaseURL: "http://localhost:1"},
		{Name: "secret", Provider: "vllm", BaseURL: "http://localhost:1"},
		{Name: "zeta", Provider: "vllm", BaseURL: "http://localhost:1"},
	}
	f := newBudgetFixture(t, "BudgetUnpricedAccess", true, now, models)
	ac := proxy.NewModelAccessCache()
	ac.Load(map[string][]string{f.org.ID: {"alpha", "zeta"}}, nil, nil)
	f.handler.AccessCache = ac

	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "mb", UserID: f.userB.ID}))
	if !equalStrings(got.UnpricedModels, []string{"alpha", "zeta"}) {
		t.Errorf("unpriced_models = %v, want [alpha zeta]", got.UnpricedModels)
	}
}

func TestBudgetStatus_MidnightRaceRetriesSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC)
	after := before.Add(2 * time.Second)

	f := newBudgetFixture(t, "BudgetMidnight", true, before, nil)
	f.counter.Add(ctx, ratelimit.Scopes{KeyID: f.teamKey1.ID, TeamID: f.team1.ID, OrgID: f.org.ID}, ratelimit.Usage{Tokens: 10})

	var mu sync.Mutex
	cur := before
	f.handler.BudgetClock = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	rc := f.record()
	rc.onSnap = func(call int) {
		if call == 1 {
			mu.Lock()
			cur = after
			mu.Unlock()
		}
	}

	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"}))
	if n := len(rc.calls()); n != 2 {
		t.Fatalf("snapshot calls = %d, want 2 (one retry after midnight)", n)
	}
	for _, e := range got.Budgets {
		want := "2026-06-02T00:00:00Z"
		if e.Window == "monthly" {
			want = "2026-07-01T00:00:00Z"
		}
		if e.ResetsAt != want {
			t.Errorf("%s %s %s resets_at = %q, want %q", e.Scope, e.Metric, e.Window, e.ResetsAt, want)
		}
	}

	// Without a rollover there is exactly one snapshot.
	rc.onSnap = nil
	mu.Lock()
	cur = before
	mu.Unlock()
	before2 := len(rc.calls())
	f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa2"}))
	if n := len(rc.calls()) - before2; n != 1 {
		t.Errorf("snapshot calls without rollover = %d, want 1", n)
	}
}
