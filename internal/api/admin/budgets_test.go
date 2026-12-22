package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// budgetEntryJSON mirrors one budgets[] or warnings[] element.
type budgetEntryJSON struct {
	Scope    string  `json:"scope"`
	ScopeID  string  `json:"scope_id"`
	Name     string  `json:"name"`
	Metric   string  `json:"metric"`
	Window   string  `json:"window"`
	Limit    string  `json:"limit"`
	Used     string  `json:"used"`
	Percent  float64 `json:"percent"`
	ResetsAt string  `json:"resets_at"`
}

// budgetStatusJSON mirrors the status response.
type budgetStatusJSON struct {
	Currency            string            `json:"currency"`
	CostEnforced        bool              `json:"cost_enforced"`
	UnpricedModels      []string          `json:"unpriced_models"`
	CatalogPricedModels []string          `json:"catalog_priced_models"`
	Budgets             []budgetEntryJSON `json:"budgets"`
	Warnings            []budgetEntryJSON `json:"warnings"`
}

// budgetFixture is an org with teams, users and keys that all carry limits,
// plus usage in a counter pinned to a fixed clock.
type budgetFixture struct {
	app      *fiber.App
	handler  *admin.Handler
	database *db.DB
	keyCache *cache.Cache[string, auth.KeyInfo]
	counter  *ratelimit.MemoryBudgetCounter
	org      *db.Org
	team1    *db.Team
	team2    *db.Team
	userA    *db.User // team admin of team1
	userB    *db.User // plain member, no team
	teamKey1 *db.APIKey
	teamKey2 *db.APIKey
	keyA     *db.APIKey
	keyB     *db.APIKey
}

func newBudgetFixture(t *testing.T, name string, licensed bool, now time.Time, models []config.ModelConfig) *budgetFixture {
	t.Helper()
	ctx := context.Background()

	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver: "sqlite", DSN: "file:" + name + "?mode=memory&cache=private",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	registry, err := proxy.NewRegistry(models)
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	clock := func() time.Time { return now }
	counter := ratelimit.NewMemoryBudgetCounterWithClock(clock)
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver: noLookupResolver{},
		DB:       database, HMACSecret: testHMACSecret, KeyCache: keyCache,
		Registry:      registry,
		License:       license.NewHolder(license.Verify("", licensed)),
		Currency:      "USD",
		BudgetCounter: counter,
		BudgetClock:   clock,
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	f := &budgetFixture{app: app, handler: handler, database: database, keyCache: keyCache, counter: counter}

	org, err := database.CreateOrg(ctx, db.CreateOrgParams{
		Name: "Acme", Slug: "acme-" + name, DailyTokenLimit: 1000, MonthlyCostLimit: money.Micros(100_000_000),
	})
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	f.org = org
	mkTeam := func(n string) *db.Team {
		tm, err := database.CreateTeam(ctx, db.CreateTeamParams{OrgID: org.ID, Name: n, Slug: n, DailyTokenLimit: 100})
		if err != nil {
			t.Fatalf("create team: %v", err)
		}
		return tm
	}
	f.team1, f.team2 = mkTeam("team1"), mkTeam("team2")

	f.userA = mustCreateUser(t, database, name+"-a@example.com", "Alice")
	f.userB = mustCreateUser(t, database, name+"-b@example.com", "")
	for _, u := range []*db.User{f.userA, f.userB} {
		mustCreateOrgMembership(t, database, org.ID, u.ID, auth.RoleMember)
	}
	ms, err := database.ListOrgMemberships(ctx, org.ID, "", 10)
	if err != nil {
		t.Fatalf("list memberships: %v", err)
	}
	for _, m := range ms {
		tok, cost := int64(200), money.Micros(0)
		if m.UserID == f.userB.ID {
			tok, cost = 0, money.Micros(20_000_000)
		}
		if _, err := database.UpdateOrgMembership(ctx, m.ID, db.UpdateOrgMembershipParams{DailyTokenLimit: &tok, MonthlyCostLimit: &cost}); err != nil {
			t.Fatalf("update membership: %v", err)
		}
	}

	f.teamKey1 = f.mkKey(t, "teamkey1", keygen.KeyTypeTeam, "", f.team1.ID, 0, money.Micros(10_000_000))
	f.teamKey2 = f.mkKey(t, "teamkey2", keygen.KeyTypeTeam, "", f.team2.ID, 50, 0)
	f.keyA = f.mkKey(t, "keyA", keygen.KeyTypeUser, f.userA.ID, f.team1.ID, 50, 0)
	f.keyB = f.mkKey(t, "keyB", keygen.KeyTypeUser, f.userB.ID, "", 50, 0)
	return f
}

func (f *budgetFixture) mkKey(t *testing.T, name, keyType, userID, teamID string, dailyTok int64, dailyCost money.Micros) *db.APIKey {
	t.Helper()
	plain, err := keygen.Generate(keyType)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	p := db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain), KeyType: keyType,
		Name: name, OrgID: f.org.ID, CreatedBy: f.userA.ID,
		DailyTokenLimit: dailyTok, DailyCostLimit: dailyCost,
	}
	if userID != "" {
		p.UserID = &userID
	}
	if teamID != "" {
		p.TeamID = &teamID
	}
	k, err := f.database.CreateAPIKey(context.Background(), p)
	if err != nil {
		t.Fatalf("create key %s: %v", name, err)
	}
	return k
}

func (f *budgetFixture) status(t *testing.T, token string) budgetStatusJSON {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/budgets/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	var out budgetStatusJSON
	decodeBody(t, resp.Body, &out)
	return out
}

func (f *budgetFixture) caller(t *testing.T, ki auth.KeyInfo) string {
	t.Helper()
	ki.OrgID = f.org.ID
	return addTestKeyInfo(t, f.keyCache, ki)
}

// scopeIDs returns the sorted "scope:name" labels of the distinct scopes.
func scopeLabels(entries []budgetEntryJSON) []string {
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Scope+":"+e.Name] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestBudgetStatus_RoleScoping(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetScoping", true, now, nil)

	mustCreateTeamMembership(t, f.database, f.team1.ID, f.userA.ID, auth.RoleTeamAdmin)
	orgAdmin := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"})
	teamAdmin := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "ta", UserID: f.userA.ID, TeamID: f.team1.ID})
	member := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "mb", UserID: f.userB.ID})
	sessionAdmin := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, ID: "sa", UserID: f.userA.ID})

	tests := []struct {
		name  string
		token string
		want  []string
		count int
	}{
		{
			name: "org admin sees every scope", token: orgAdmin, count: 10,
			want: []string{
				"key:keyA", "key:keyB", "key:teamkey1", "key:teamkey2",
				"org:Acme", "team:team1", "team:team2",
				"user:Alice", "user:" + f.userB.Email,
			},
		},
		{
			name: "team admin sees own team, team keys and own user and keys", token: teamAdmin, count: 4,
			want: []string{"key:keyA", "key:teamkey1", "team:team1", "user:Alice"},
		},
		{
			name: "member sees only own user and keys", token: member, count: 2,
			want: []string{"key:keyB", "user:" + f.userB.Email},
		},
		{
			name: "team admin session without team context sees the administered team", token: sessionAdmin, count: 4,
			want: []string{"key:keyA", "key:teamkey1", "team:team1", "user:Alice"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := f.status(t, tt.token)
			if labels := scopeLabels(got.Budgets); !equalStrings(labels, tt.want) {
				t.Errorf("scopes = %v, want %v", labels, tt.want)
			}
			if len(got.Budgets) != tt.count {
				t.Errorf("budgets = %d, want %d", len(got.Budgets), tt.count)
			}
		})
	}
}

func TestBudgetStatus_ValuesAndWindows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetValues", true, now, nil)

	// 850 tokens on the org (limit 1000 daily) and 2.50 on team key 1 (daily
	// cost limit 10.00), both through team1 and user A.
	f.counter.Add(ctx, ratelimit.Scopes{KeyID: f.teamKey1.ID, TeamID: f.team1.ID, OrgID: f.org.ID}, ratelimit.Usage{Tokens: 850, CostNanos: 2_500_000_000})
	// 1500 more nano-units on the org only: the display rounds half up to
	// whole micro-units (2.500002), the percent comes from the nano total.
	f.counter.Add(ctx, ratelimit.Scopes{KeyID: "unlimited-key", OrgID: f.org.ID}, ratelimit.Usage{CostNanos: 1_500})

	orgAdmin := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"})
	got := f.status(t, orgAdmin)

	if got.Currency != "USD" || !got.CostEnforced {
		t.Errorf("currency/cost_enforced = %q/%v", got.Currency, got.CostEnforced)
	}
	find := func(scope, metric, window string, id string) *budgetEntryJSON {
		for i := range got.Budgets {
			e := &got.Budgets[i]
			if e.Scope == scope && e.Metric == metric && e.Window == window && e.ScopeID == id {
				return e
			}
		}
		return nil
	}

	orgTok := find("org", "tokens", "daily", f.org.ID)
	if orgTok == nil || orgTok.Limit != "1000" || orgTok.Used != "850" || orgTok.Percent != 85 || orgTok.Name != "Acme" {
		t.Fatalf("org daily tokens = %+v", orgTok)
	}
	if orgTok.ResetsAt != "2027-01-01T00:00:00Z" {
		t.Errorf("daily resets_at = %q", orgTok.ResetsAt)
	}
	orgCost := find("org", "cost", "monthly", f.org.ID)
	if orgCost == nil || orgCost.Limit != "100.00" || orgCost.Used != "2.500002" || orgCost.Percent != 2.5 {
		t.Fatalf("org monthly cost = %+v", orgCost)
	}
	if orgCost.ResetsAt != "2027-01-01T00:00:00Z" {
		t.Errorf("monthly resets_at = %q", orgCost.ResetsAt)
	}
	keyCost := find("key", "cost", "daily", f.teamKey1.ID)
	if keyCost == nil || keyCost.Limit != "10.00" || keyCost.Used != "2.50" || keyCost.Percent != 25 {
		t.Fatalf("team key daily cost = %+v", keyCost)
	}
	if u := find("user", "cost", "monthly", f.userB.ID); u == nil || u.Name != f.userB.Email || u.Used != "0.00" || u.Limit != "20.00" {
		t.Errorf("user without display name = %+v", u)
	}

	// Warnings: org tokens 850/1000 (85%) and team1 tokens 850/100 (850%).
	for _, w := range got.Warnings {
		if w.Percent < 80 {
			t.Errorf("warning below threshold: %+v", w)
		}
	}
	if len(got.Warnings) != 2 {
		t.Errorf("warnings = %d (%+v), want 2 (org 85%%, team1 850%%)", len(got.Warnings), got.Warnings)
	}
	for i := 1; i < len(got.Budgets); i++ {
		if got.Budgets[i-1].Percent < got.Budgets[i].Percent {
			t.Fatalf("budgets not sorted by percent desc at %d", i)
		}
	}
}

func TestBudgetStatus_ResetsAtFebruary(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 2, 10, 8, 15, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetFeb", true, now, nil)
	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"}))
	for _, e := range got.Budgets {
		want := "2026-02-11T00:00:00Z"
		if e.Window == "monthly" {
			want = "2026-03-01T00:00:00Z"
		}
		if e.ResetsAt != want {
			t.Errorf("%s %s %s resets_at = %q, want %q", e.Scope, e.Metric, e.Window, e.ResetsAt, want)
		}
	}
}

func TestBudgetStatus_LicenseOffStillListsCost(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetNoLicense", false, now, nil)
	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"}))
	if got.CostEnforced {
		t.Error("cost_enforced = true without license")
	}
	costs := 0
	for _, e := range got.Budgets {
		if e.Metric == "cost" {
			costs++
		}
	}
	if costs != 3 {
		t.Errorf("cost entries = %d, want 3", costs)
	}
}

func TestBudgetStatus_UnpricedModels(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	models := []config.ModelConfig{
		{Name: "priced", Provider: "openai", BaseURL: "http://localhost:1", Pricing: config.PricingConfig{InputPer1M: 1, OutputPer1M: 2}},
		{Name: "zeta", Provider: "vllm", BaseURL: "http://localhost:1"},
		{Name: "alpha", Provider: "vllm", BaseURL: "http://localhost:1"},
	}
	f := newBudgetFixture(t, "BudgetUnpriced", true, now, models)
	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "mb", UserID: f.userB.ID}))
	if !equalStrings(got.UnpricedModels, []string{"alpha", "zeta"}) {
		t.Errorf("unpriced_models = %v, want [alpha zeta]", got.UnpricedModels)
	}
}

func TestBudgetStatus_NoBudgetsEmptyArrays(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetEmpty", true, now, nil)
	stranger := mustCreateUser(t, f.database, "stranger@example.com", "S")
	mustCreateOrgMembership(t, f.database, f.org.ID, stranger.ID, auth.RoleMember)
	token := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "st", UserID: stranger.ID})

	req := httptest.NewRequest("GET", "/api/v1/budgets/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, k := range []string{"budgets", "warnings", "unpriced_models", "catalog_priced_models"} {
		arr, ok := m[k].([]any)
		if !ok || len(arr) != 0 {
			t.Errorf("%s = %v, want empty array", k, m[k])
		}
	}
}

func TestBudgetStatus_CapsAndSorts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetCap", true, now, nil)

	for i := 0; i < 60; i++ {
		k := f.mkKey(t, fmt.Sprintf("bulk-%02d", i), keygen.KeyTypeTeam, "", f.team2.ID, 1000, 0)
		f.counter.Add(ctx, ratelimit.Scopes{KeyID: k.ID, TeamID: f.team2.ID, OrgID: f.org.ID}, ratelimit.Usage{Tokens: int64(i)})
	}
	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa"}))
	if len(got.Budgets) != 50 {
		t.Fatalf("budgets = %d, want 50", len(got.Budgets))
	}
	for i := 1; i < len(got.Budgets); i++ {
		if got.Budgets[i-1].Percent < got.Budgets[i].Percent {
			t.Fatalf("not sorted by percent desc at %d", i)
		}
	}
	// The team's own budget carries all usage (1770/100) and leads.
	if got.Budgets[0].Scope != "team" || got.Budgets[0].ScopeID != f.team2.ID {
		t.Errorf("first = %+v, want team2", got.Budgets[0])
	}
	for _, w := range got.Warnings {
		found := false
		for _, b := range got.Budgets {
			if b == w {
				found = true
			}
		}
		if !found {
			t.Errorf("warning not part of budgets: %+v", w)
		}
	}
}
