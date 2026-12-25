// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/proxy"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

var piiTestKey = []byte("0123456789abcdef0123456789abcdef")

// lockedBuffer is a bytes.Buffer safe for concurrent log writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type piiFixture struct {
	handler  *admin.Handler
	keyCache *cache.Cache[string, auth.KeyInfo]
	app      *fiber.App
	database *db.DB
	cache    *proxy.PIIPolicyCache
	logs     *lockedBuffer
	org      *db.Org
	other    *db.Org
	team     *db.Team
	team2    *db.Team

	sysAdmin      string
	orgAdmin      string
	foreignAdmin  string
	teamAdmin     string // team_admin, member of team
	teamAdminElse string // team_admin of the org, member of team2 only
	member        string // member of team
	memberOutside string // member of the org, in no team
	teamMemberID  string
}

// piiGlobalConfig is the global PII configuration of the fixture.
func piiGlobalConfig(enabled bool) piipolicy.Global {
	return piipolicy.Global{
		Enabled: enabled,
		Rules:   piipolicy.Rules{Checksums: true, GermanIDs: true, Names: true},
		NER:     piipolicy.NER{MinScore: 0.5, CommonWordMinScore: 0.9, ContextRule: true},
	}
}

func newPIIFixture(t *testing.T, name string, licensed, globalOn bool) *piiFixture {
	t.Helper()
	return newPIIFixtureWith(t, name, licensed, piiGlobalConfig(globalOn), nil)
}

// newPIIFixtureWith builds a fixture with an explicit global configuration and
// an optional Redis client.
func newPIIFixtureWith(t *testing.T, name string, licensed bool, global piipolicy.Global, redis *voidredis.Client) *piiFixture {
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
	logs := &lockedBuffer{}
	keyCache := cache.New[string, auth.KeyInfo]()
	piiCache := proxy.NewPIIPolicyCache(global)
	handler := &admin.Handler{
		Resolver: noLookupResolver{},
		DB:       database, HMACSecret: testHMACSecret, KeyCache: keyCache, EncryptionKey: piiTestKey,
		License:     license.NewHolder(license.Verify("", licensed)),
		PIIPolicies: piiCache,
		Redis:       redis,
		Log:         slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	f := &piiFixture{handler: handler, keyCache: keyCache, app: app, database: database, cache: piiCache, logs: logs}
	f.org = mustCreateOrg(t, database, "Acme", "acme-"+name)
	f.other = mustCreateOrg(t, database, "Other", "other-"+name)
	f.team = mustCreateTeam(t, database, f.org.ID, "Team", "team-"+name)
	f.team2 = mustCreateTeam(t, database, f.org.ID, "Team Two", "team2-"+name)

	user := func(email, role string, team *db.Team) *db.User {
		u := mustCreateUser(t, database, email+"-"+name, email)
		// Team admin is a per-team role: at org level the person is a member.
		orgRole := role
		if role == auth.RoleTeamAdmin {
			orgRole = auth.RoleMember
		}
		mustCreateOrgMembership(t, database, f.org.ID, u.ID, orgRole)
		if team != nil {
			mustCreateTeamMembership(t, database, team.ID, u.ID, role)
		}
		return u
	}
	ta := user("team-admin@example.com", auth.RoleTeamAdmin, f.team)
	tae := user("team-admin-else@example.com", auth.RoleTeamAdmin, f.team2)
	mem := user("member@example.com", auth.RoleMember, f.team)
	out := user("outside@example.com", auth.RoleMember, nil)
	f.teamMemberID = mem.ID

	f.sysAdmin = mustCreateSystemAdminCallerKey(t, database, keyCache, f.org.ID)
	k := func(role, org, userID, id string) string {
		return addTestKeyInfo(t, keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: role, ID: id, OrgID: org, UserID: userID})
	}
	f.orgAdmin = k(auth.RoleOrgAdmin, f.org.ID, "", "oa")
	f.foreignAdmin = k(auth.RoleOrgAdmin, f.other.ID, "", "fa")
	f.teamAdmin = k(auth.RoleMember, f.org.ID, ta.ID, "ta")
	f.teamAdminElse = k(auth.RoleMember, f.org.ID, tae.ID, "tae")
	f.member = k(auth.RoleMember, f.org.ID, mem.ID, "mem")
	f.memberOutside = k(auth.RoleMember, f.org.ID, out.ID, "out")
	return f
}

func (f *piiFixture) call(t *testing.T, method, path, token string, body any) (int, map[string]any, string) {
	t.Helper()
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rdr = strings.NewReader(b)
	default:
		rdr = bodyJSON(t, body)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(raw) > 0 {
		decodeBody(t, strings.NewReader(string(raw)), &out)
	}
	return resp.StatusCode, out, string(raw)
}

func (f *piiFixture) orgPath(suffix string) string {
	return "/api/v1/orgs/" + f.org.ID + "/pii-policy" + suffix
}

func (f *piiFixture) teamPath(team *db.Team, suffix string) string {
	return "/api/v1/teams/" + team.ID + "/pii-policy" + suffix
}

func piiErrorCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func TestPIIPolicy_OrgRBAC(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-org-rbac", true, false)
	body := map[string]any{"enabled": true}
	tests := []struct {
		name   string
		token  func() string
		method string
		suffix string
		want   int
	}{
		{"org admin reads", func() string { return f.orgAdmin }, "GET", "", 200},
		{"system admin reads", func() string { return f.sysAdmin }, "GET", "", 200},
		{"team admin cannot read", func() string { return f.teamAdmin }, "GET", "", 403},
		{"member cannot read", func() string { return f.member }, "GET", "", 403},
		{"other org admin cannot read", func() string { return f.foreignAdmin }, "GET", "", 403},
		{"team admin cannot write", func() string { return f.teamAdmin }, "PUT", "", 403},
		{"member cannot write", func() string { return f.member }, "PUT", "", 403},
		{"other org admin cannot write", func() string { return f.foreignAdmin }, "PUT", "", 403},
		{"other org admin cannot delete", func() string { return f.foreignAdmin }, "DELETE", "", 403},
		{"member reads effective", func() string { return f.member }, "GET", "/effective", 200},
		{"outside member reads effective", func() string { return f.memberOutside }, "GET", "/effective", 200},
		{"other org admin cannot read effective", func() string { return f.foreignAdmin }, "GET", "/effective", 403},
		{"org admin writes", func() string { return f.orgAdmin }, "PUT", "", 200},
		{"system admin writes", func() string { return f.sysAdmin }, "PUT", "", 200},
		{"org admin deletes", func() string { return f.orgAdmin }, "DELETE", "", 204},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b any
			if tt.method == "PUT" {
				b = body
			}
			status, _, raw := f.call(t, tt.method, f.orgPath(tt.suffix), tt.token(), b)
			if status != tt.want {
				t.Errorf("status = %d, want %d; body %s", status, tt.want, raw)
			}
		})
	}
	if status, _, _ := f.call(t, "GET", "/api/v1/orgs/does-not-exist/pii-policy", f.sysAdmin, nil); status != 404 {
		t.Errorf("unknown org: status = %d, want 404", status)
	}
}

func TestPIIPolicy_TeamRBAC(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-team-rbac", true, false)
	body := map[string]any{"enabled": true}
	tests := []struct {
		name   string
		token  func() string
		method string
		suffix string
		want   int
	}{
		{"team admin reads", func() string { return f.teamAdmin }, "GET", "", 200},
		{"org admin reads", func() string { return f.orgAdmin }, "GET", "", 200},
		{"system admin reads", func() string { return f.sysAdmin }, "GET", "", 200},
		{"team admin of another team gets 404", func() string { return f.teamAdminElse }, "GET", "", 404},
		{"team admin of another team cannot write", func() string { return f.teamAdminElse }, "PUT", "", 404},
		{"team admin of another team cannot delete", func() string { return f.teamAdminElse }, "DELETE", "", 404},
		{"member cannot read", func() string { return f.member }, "GET", "", 403},
		{"member cannot write", func() string { return f.member }, "PUT", "", 403},
		{"other org admin gets 404", func() string { return f.foreignAdmin }, "GET", "", 404},
		{"other org admin cannot write", func() string { return f.foreignAdmin }, "PUT", "", 404},
		{"member reads effective", func() string { return f.member }, "GET", "/effective", 200},
		{"member outside the team gets 404 on effective", func() string { return f.memberOutside }, "GET", "/effective", 404},
		{"other org admin gets 404 on effective", func() string { return f.foreignAdmin }, "GET", "/effective", 404},
		{"team admin writes", func() string { return f.teamAdmin }, "PUT", "", 200},
		{"org admin writes", func() string { return f.orgAdmin }, "PUT", "", 200},
		{"system admin writes", func() string { return f.sysAdmin }, "PUT", "", 200},
		{"team admin cannot delete", func() string { return f.teamAdmin }, "DELETE", "", 403},
		{"org admin deletes", func() string { return f.orgAdmin }, "DELETE", "", 204},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b any
			if tt.method == "PUT" {
				b = body
			}
			status, _, raw := f.call(t, tt.method, f.teamPath(f.team, tt.suffix), tt.token(), b)
			if status != tt.want {
				t.Errorf("status = %d, want %d; body %s", status, tt.want, raw)
			}
		})
	}
	if status, _, _ := f.call(t, "GET", "/api/v1/teams/does-not-exist/pii-policy", f.sysAdmin, nil); status != 404 {
		t.Errorf("unknown team: status = %d, want 404", status)
	}
}

func TestPIIPolicy_OrgFloorAndValidation(t *testing.T) {
	t.Parallel()
	on := newPIIFixture(t, "pii-floor-on", true, true)
	tests := []struct {
		name     string
		body     any
		wantCode string
	}{
		{"cannot turn PII off", map[string]any{"enabled": false}, "pii_policy_floor"},
		{"cannot turn a rule off", map[string]any{"rules": map[string]any{"names": false}}, "pii_policy_floor"},
		{"may turn a family on", map[string]any{"rules": map[string]any{"ip_addresses": true}}, ""},
		{"may loosen thresholds", map[string]any{"ner": map[string]any{"min_score": 0.9, "context_rule": false}}, ""},
		{"may set never_mask", map[string]any{"never_mask": []string{"Schneider"}}, ""},
		{"score out of range", map[string]any{"ner": map[string]any{"min_score": 1.5}}, "pii_policy_invalid"},
		{"score zero", map[string]any{"ner": map[string]any{"min_score": 0}}, "pii_policy_invalid"},
		{"bad term type", map[string]any{"always_mask": []map[string]any{{"term": "x", "type": "EMAIL"}}}, "pii_policy_invalid"},
		{"empty term", map[string]any{"always_mask": []map[string]any{{"term": " ", "type": "NAME"}}}, "pii_policy_invalid"},
		{"unknown field", map[string]any{"alwys_mask": []string{"x"}}, "pii_policy_invalid"},
		{"not an object", `[1]`, "pii_policy_invalid"},
		{"trailing data", `{"enabled": true} {}`, "pii_policy_invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, out, raw := on.call(t, "PUT", on.orgPath(""), on.orgAdmin, tt.body)
			if tt.wantCode == "" {
				if status != 200 {
					t.Fatalf("status = %d, body %s", status, raw)
				}
				return
			}
			if status != 400 || piiErrorCode(out) != tt.wantCode {
				t.Errorf("status = %d code = %q, want 400 %q; body %s", status, piiErrorCode(out), tt.wantCode, raw)
			}
		})
	}

	off := newPIIFixture(t, "pii-floor-off", true, false)
	status, _, raw := off.call(t, "PUT", off.orgPath(""), off.orgAdmin, map[string]any{"enabled": false})
	if status != 200 {
		t.Errorf("org false while global is off: status = %d, body %s", status, raw)
	}
}

func TestPIIPolicy_TeamTightenOnly(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-tighten", true, true)
	// Org policy loosens the threshold to 0.7.
	if status, _, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"ner": map[string]any{"min_score": 0.7}}); status != 200 {
		t.Fatalf("org put: %d %s", status, raw)
	}
	tests := []struct {
		name     string
		body     any
		wantCode string
	}{
		{"tighten threshold", map[string]any{"ner": map[string]any{"min_score": 0.4}}, ""},
		{"equal threshold", map[string]any{"ner": map[string]any{"min_score": 0.7}}, ""},
		{"loosen threshold", map[string]any{"ner": map[string]any{"min_score": 0.8}}, "pii_policy_tighten_only"},
		{"set never_mask", map[string]any{"never_mask": []string{"x"}}, "pii_policy_tighten_only"},
		{"set context rule", map[string]any{"ner": map[string]any{"context_rule": true}}, "pii_policy_tighten_only"},
		{"turn PII off", map[string]any{"enabled": false}, "pii_policy_tighten_only"},
		{"turn a rule off", map[string]any{"rules": map[string]any{"checksums": false}}, "pii_policy_tighten_only"},
		{"add always_mask", map[string]any{"always_mask": []map[string]any{{"term": "Projekt Falke", "type": "CUSTOM"}}}, ""},
		{"turn a rule on", map[string]any{"rules": map[string]any{"ip_addresses": true}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Start from no stored policy: a team admin may only tighten the
			// one in place (see TestPIIPolicy_TeamAdminCannotLoosen).
			f.call(t, "DELETE", f.teamPath(f.team, ""), f.orgAdmin, nil)
			status, out, raw := f.call(t, "PUT", f.teamPath(f.team, ""), f.teamAdmin, tt.body)
			if tt.wantCode == "" {
				if status != 200 {
					t.Fatalf("status = %d, body %s", status, raw)
				}
				return
			}
			if status != 400 || piiErrorCode(out) != tt.wantCode {
				t.Errorf("status = %d code = %q, want 400 %q; body %s", status, piiErrorCode(out), tt.wantCode, raw)
			}
			if strings.Contains(raw, `"x"`) {
				t.Errorf("rejection echoes a term: %s", raw)
			}
		})
	}
}

// TestPIIPolicy_Unlicensed checks what works without pii_governance: stored
// policies are enforced, read and removed, but not created or changed.
func TestPIIPolicy_Unlicensed(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-unlicensed", false, false)
	ctx := context.Background()

	for _, c := range []struct{ method, path, token string }{
		{"PUT", f.orgPath(""), f.orgAdmin},
		{"PUT", f.teamPath(f.team, ""), f.teamAdmin},
		{"PUT", f.teamPath(f.team, ""), f.orgAdmin},
	} {
		status, out, raw := f.call(t, c.method, c.path, c.token, map[string]any{"enabled": true})
		if status != 403 || piiErrorCode(out) != "feature_unavailable" || !strings.Contains(raw, "requires a Pro license") {
			t.Errorf("%s %s: status = %d body %s, want 403 feature_unavailable", c.method, c.path, status, raw)
		}
	}
	if n, err := f.database.LoadPIIPolicySnapshot(ctx, piiTestKey); err != nil || len(n.Entries) != 0 {
		t.Errorf("an unlicensed write stored %d policies (err %v)", len(n.Entries), err)
	}

	// Policies stored while the license was there.
	for _, params := range []db.PutPIIPolicyParams{
		{Scope: db.PIIScopeOrg, OrgID: f.org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true), AlwaysMask: []piipolicy.Term{{Term: "Projekt Falke", Type: piipolicy.TypeCustom}}}},
		{Scope: db.PIIScopeTeam, OrgID: f.org.ID, TeamID: f.team.ID, Policy: piipolicy.Policy{Rules: &piipolicy.RulesPolicy{IPAddresses: boolPtr(true)}}},
	} {
		if _, err := f.database.PutPIIPolicy(ctx, piiTestKey, params); err != nil {
			t.Fatalf("seed policy: %v", err)
		}
	}
	if err := f.cache.Reload(ctx, func(ctx context.Context) (piipolicy.Snapshot, error) {
		return f.database.LoadPIIPolicySnapshot(ctx, piiTestKey)
	}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if eff := f.cache.Resolve(f.org.ID, f.team.ID); !eff.Enabled || !eff.Rules.IPAddresses {
		t.Errorf("stored policies must stay in force: %+v", eff)
	}

	status, out, raw := f.call(t, "GET", f.orgPath(""), f.orgAdmin, nil)
	if status != 200 || out["active"] != true || out["configured"] != true {
		t.Fatalf("GET = %d %s, want 200 with active=true configured=true", status, raw)
	}
	eff, _ := out["effective"].(map[string]any)
	if eff["enabled"] != true {
		t.Errorf("effective must include the stored policy: %v", eff)
	}
	status, out, raw = f.call(t, "GET", f.orgPath("/effective"), f.member, nil)
	if eff, _ := out["effective"].(map[string]any); status != 200 || out["active"] != true || eff["enabled"] != true {
		t.Errorf("effective GET = %d %s", status, raw)
	}

	// Removing stays possible, for organization admins as before.
	if status, _, raw := f.call(t, "DELETE", f.teamPath(f.team, ""), f.teamAdmin, nil); status != 403 {
		t.Errorf("team admin delete = %d %s, want 403", status, raw)
	}
	for _, path := range []string{f.teamPath(f.team, ""), f.orgPath("")} {
		if status, _, raw := f.call(t, "DELETE", path, f.orgAdmin, nil); status != 204 {
			t.Errorf("delete %s = %d %s, want 204", path, status, raw)
		}
	}
	if f.cache.Resolve(f.org.ID, f.team.ID).Enabled {
		t.Error("the removal must reach the cache")
	}
}

func boolPtr(b bool) *bool { return &b }

// breakPolicyReload makes every reload of the policy cache that follows a
// write fail: the snapshot query needs the teams table.
func (f *piiFixture) breakPolicyReload(t *testing.T) {
	t.Helper()
	f.handler.OnPIIPolicyRefresh = func() {
		if _, err := f.database.SQL().Exec("ALTER TABLE teams RENAME TO teams_gone"); err != nil {
			t.Errorf("rename teams: %v", err)
		}
	}
}

func TestPIIPolicy_WriteRefreshesCache(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-cache", true, false)
	if f.cache.Resolve(f.org.ID, f.team.ID).Enabled {
		t.Fatal("nothing stored yet")
	}
	if status, _, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true}); status != 200 {
		t.Fatalf("put: %d %s", status, raw)
	}
	if !f.cache.Resolve(f.org.ID, f.team.ID).Enabled {
		t.Error("the org policy must reach the cache with the write")
	}
	if f.cache.Resolve(f.other.ID, "").Enabled {
		t.Error("another org must stay unaffected")
	}
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team2, ""), f.teamAdminElse, map[string]any{"rules": map[string]any{"ip_addresses": true}}); status != 200 {
		t.Fatalf("team put: %d %s", status, raw)
	}
	if !f.cache.Resolve(f.org.ID, f.team2.ID).Rules.IPAddresses {
		t.Error("the team policy must reach the cache")
	}
	if status, _, _ := f.call(t, "DELETE", f.orgPath(""), f.orgAdmin, nil); status != 204 {
		t.Fatalf("delete: %d", status)
	}
	if f.cache.Resolve(f.org.ID, f.team.ID).Enabled {
		t.Error("deleting the policy must reach the cache")
	}
	if status, _, _ := f.call(t, "DELETE", f.orgPath(""), f.orgAdmin, nil); status != 404 {
		t.Errorf("second delete: status = %d, want 404", status)
	}
}

func TestPIIPolicy_ResponseShape(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-shape", true, true)
	status, out, raw := f.call(t, "GET", f.orgPath(""), f.orgAdmin, nil)
	if status != 200 || out["configured"] != false || out["active"] != true || out["scope"] != "org" {
		t.Fatalf("empty GET = %d %s", status, raw)
	}
	locked, _ := out["locked_by"].(map[string]any)
	if locked["enabled"] != "global" || locked["rules.checksums"] != "global" || locked["rules.ip_addresses"] != nil {
		t.Errorf("org locked_by = %v", locked)
	}

	put := map[string]any{
		"rules":       map[string]any{"ip_addresses": true},
		"always_mask": []map[string]any{{"term": "Projekt Falke", "type": "custom"}},
		"never_mask":  []string{"Schneider"},
	}
	status, out, raw = f.call(t, "PUT", f.orgPath(""), f.orgAdmin, put)
	if status != 200 || out["version"] != float64(1) {
		t.Fatalf("PUT = %d %s", status, raw)
	}
	status, out, raw = f.call(t, "PUT", f.orgPath(""), f.orgAdmin, put)
	if status != 200 || out["version"] != float64(2) {
		t.Fatalf("second PUT = %d %s", status, raw)
	}
	pol, _ := out["policy"].(map[string]any)
	am, _ := pol["always_mask"].([]any)
	if len(am) != 1 || am[0].(map[string]any)["type"] != "CUSTOM" {
		t.Errorf("policy = %v", pol)
	}
	eff, _ := out["effective"].(map[string]any)
	rules, _ := eff["rules"].(map[string]any)
	if rules["ip_addresses"] != true || eff["always_mask_count"] != float64(1) {
		t.Errorf("effective = %v", eff)
	}
	inh, _ := out["inherited"].(map[string]any)
	if inh["scope"] != "global" || inh["always_mask_count"] != float64(0) {
		t.Errorf("inherited = %v", inh)
	}

	// Team view: org values are locked and shown, never_mask and the context
	// rule are reserved for the org.
	status, out, raw = f.call(t, "GET", f.teamPath(f.team, ""), f.teamAdmin, nil)
	if status != 200 {
		t.Fatalf("team GET = %d %s", status, raw)
	}
	locked, _ = out["locked_by"].(map[string]any)
	if locked["rules.ip_addresses"] != "org" || locked["rules.names"] != "global" || locked["never_mask"] != "org" || locked["ner.context_rule"] != "org" {
		t.Errorf("team locked_by = %v", locked)
	}
	inh, _ = out["inherited"].(map[string]any)
	if inh["always_mask"] != nil || inh["always_mask_count"] != float64(1) || inh["never_mask_count"] != float64(1) {
		t.Errorf("a team admin sees the org terms as counts only: %v", inh)
	}
	// An org admin reading the team policy sees them.
	_, out, _ = f.call(t, "GET", f.teamPath(f.team, ""), f.orgAdmin, nil)
	inh, _ = out["inherited"].(map[string]any)
	if am, _ := inh["always_mask"].([]any); len(am) != 1 {
		t.Errorf("org admin inherited = %v", inh)
	}
}

func TestPIIPolicy_EffectiveHidesTermsFromMembers(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-effective", true, false)
	f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{
		"enabled":     true,
		"always_mask": []map[string]any{{"term": "Projekt Falke", "type": "CUSTOM"}},
		"never_mask":  []string{"Schneider"},
	})

	_, out, raw := f.call(t, "GET", f.orgPath("/effective"), f.member, nil)
	if strings.Contains(raw, "Falke") || strings.Contains(raw, "Schneider") {
		t.Errorf("member sees terms: %s", raw)
	}
	eff, _ := out["effective"].(map[string]any)
	if eff["always_mask_count"] != float64(1) || eff["never_mask_count"] != float64(1) || eff["enabled"] != true {
		t.Errorf("member effective = %v", eff)
	}
	_, _, raw = f.call(t, "GET", f.orgPath("/effective"), f.orgAdmin, nil)
	if !strings.Contains(raw, "Projekt Falke") {
		t.Errorf("org admin must see the terms: %s", raw)
	}
	_, _, raw = f.call(t, "GET", f.teamPath(f.team, "/effective"), f.member, nil)
	if strings.Contains(raw, "Falke") || !strings.Contains(raw, `"always_mask_count":1`) {
		t.Errorf("team member effective = %s", raw)
	}
	_, _, raw = f.call(t, "GET", f.teamPath(f.team, "/effective"), f.teamAdmin, nil)
	if strings.Contains(raw, "Falke") {
		t.Errorf("a team admin must not see terms the org owns: %s", raw)
	}
}

func TestPIIPolicy_NoTermsInLogs(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-logs", true, false)
	f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{
		"enabled":     true,
		"always_mask": []map[string]any{{"term": "Geheimprojekt Zeta", "type": "CUSTOM"}},
	})
	f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"always_mask": []map[string]any{{"term": "Geheimprojekt Zeta", "type": "BOGUS"}}})
	f.call(t, "GET", f.orgPath(""), f.orgAdmin, nil)
	f.call(t, "GET", f.orgPath("/effective"), f.member, nil)
	f.call(t, "DELETE", f.orgPath(""), f.orgAdmin, nil)
	if strings.Contains(f.logs.String(), "Zeta") {
		t.Errorf("a term reached the logs: %s", f.logs.String())
	}
}

func TestPIIPolicy_DeletedTeamPolicyDoesNotLeak(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-deleted", true, false)
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team, ""), f.teamAdmin, map[string]any{"enabled": true}); status != 200 {
		t.Fatalf("put: %d %s", status, raw)
	}
	if _, err := f.database.DeleteTeam(context.Background(), f.team.ID); err != nil {
		t.Fatalf("DeleteTeam: %v", err)
	}
	entries, err := f.database.LoadPIIPolicySnapshot(context.Background(), piiTestKey)
	if err != nil || len(entries.Entries) != 0 {
		t.Errorf("entries = %d, err %v; the policy of a deleted team must not load", len(entries.Entries), err)
	}
	if status, _, _ := f.call(t, "GET", f.teamPath(f.team, ""), f.orgAdmin, nil); status != http.StatusNotFound {
		t.Errorf("deleted team: status = %d, want 404", status)
	}
}

func TestPIIPolicy_NullBodyRejected(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-null", true, false)
	for _, path := range []string{f.orgPath(""), f.teamPath(f.team, "")} {
		token := f.orgAdmin
		status, out, raw := f.call(t, "PUT", path, token, "null")
		if status != 400 || piiErrorCode(out) != "pii_policy_invalid" {
			t.Errorf("PUT null on %s = %d %s, want 400 pii_policy_invalid", path, status, raw)
		}
	}
	if _, err := f.database.GetOrgPIIPolicy(context.Background(), piiTestKey, f.org.ID); err == nil {
		t.Error("a null body must not store a policy")
	}
}

func TestPIIPolicy_MergedNeverMaskCap(t *testing.T) {
	t.Parallel()
	g := piiGlobalConfig(false)
	for i := 0; i < 600; i++ {
		g.NeverMask = append(g.NeverMask, fmt.Sprintf("global%d", i))
	}
	f := newPIIFixtureWith(t, "pii-cap", true, g, nil)
	own := make([]string, 0, 401)
	for i := 0; i < 400; i++ {
		own = append(own, fmt.Sprintf("org%d", i))
	}
	if status, _, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"never_mask": own}); status != 200 {
		t.Fatalf("1000 merged entries: %d %s", status, raw)
	}
	own = append(own, "one-too-many")
	status, out, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"never_mask": own})
	if status != 400 || piiErrorCode(out) != "pii_policy_invalid" {
		t.Errorf("1001 merged entries: %d %s, want 400 pii_policy_invalid", status, raw)
	}
}

// TestPIIPolicy_TeamAdminCannotLoosen covers the rule that only org admins
// loosen: a team admin may replace a stored team policy only with one that is
// at least as strict, and cannot delete it.
func TestPIIPolicy_TeamAdminCannotLoosen(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-loosen", true, false)
	strict := map[string]any{
		"enabled":     true,
		"rules":       map[string]any{"ip_addresses": true},
		"always_mask": []map[string]any{{"term": "Projekt Falke", "type": "CUSTOM"}},
		"ner":         map[string]any{"min_score": 0.4},
	}
	// A team admin may create a policy when none is stored.
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team, ""), f.teamAdmin, strict); status != 200 {
		t.Fatalf("first PUT: %d %s", status, raw)
	}
	tests := []struct {
		name string
		body map[string]any
		want int
	}{
		{"empty replacement", map[string]any{}, 400},
		{"enabled removed", map[string]any{"rules": strict["rules"], "always_mask": strict["always_mask"], "ner": strict["ner"]}, 400},
		{"term removed", map[string]any{"enabled": true, "rules": strict["rules"], "ner": strict["ner"]}, 400},
		{"rule removed", map[string]any{"enabled": true, "always_mask": strict["always_mask"], "ner": strict["ner"]}, 400},
		{"threshold raised", map[string]any{"enabled": true, "rules": strict["rules"], "always_mask": strict["always_mask"], "ner": map[string]any{"min_score": 0.45}}, 400},
		{"superset", map[string]any{"enabled": true, "rules": map[string]any{"ip_addresses": true, "names": true},
			"always_mask": []map[string]any{{"term": "Projekt Falke", "type": "CUSTOM"}, {"term": "Adler", "type": "NAME"}},
			"ner":         map[string]any{"min_score": 0.3}}, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, out, raw := f.call(t, "PUT", f.teamPath(f.team, ""), f.teamAdmin, tt.body)
			if status != tt.want {
				t.Fatalf("status = %d, want %d: %s", status, tt.want, raw)
			}
			if tt.want == 400 && piiErrorCode(out) != "pii_policy_tighten_only" {
				t.Errorf("code = %q, want pii_policy_tighten_only", piiErrorCode(out))
			}
		})
	}
	if status, _, raw := f.call(t, "DELETE", f.teamPath(f.team, ""), f.teamAdmin, nil); status != 403 {
		t.Errorf("team admin DELETE = %d %s, want 403", status, raw)
	}
	if _, err := f.database.GetTeamPIIPolicy(context.Background(), piiTestKey, f.team.ID); err != nil {
		t.Errorf("the policy must survive: %v", err)
	}
	// Org admins loosen freely.
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team, ""), f.orgAdmin, map[string]any{}); status != 200 {
		t.Errorf("org admin loosening PUT = %d %s, want 200", status, raw)
	}
	if status, _, raw := f.call(t, "DELETE", f.teamPath(f.team, ""), f.orgAdmin, nil); status != 204 {
		t.Errorf("org admin DELETE = %d %s, want 204", status, raw)
	}
}

func TestPIIPolicy_DeleteOrgAndTeamRefreshCache(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-delete-refresh", true, false)
	if status, _, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true}); status != 200 {
		t.Fatalf("org put: %d %s", status, raw)
	}
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team2, ""), f.orgAdmin, map[string]any{"rules": map[string]any{"ip_addresses": true}}); status != 200 {
		t.Fatalf("team put: %d %s", status, raw)
	}
	if !f.cache.Resolve(f.org.ID, f.team2.ID).Rules.IPAddresses {
		t.Fatal("team policy must be cached")
	}
	load := func(ctx context.Context) (piipolicy.Snapshot, error) {
		return f.database.LoadPIIPolicySnapshot(ctx, piiTestKey)
	}
	// The team's versions are well ahead of what one later write adds.
	for range 4 {
		if status, _, raw := f.call(t, "PUT", f.teamPath(f.team2, ""), f.orgAdmin, map[string]any{"rules": map[string]any{"ip_addresses": true}}); status != 200 {
			t.Fatalf("team put: %d %s", status, raw)
		}
	}
	// Each peer stands for another instance that loaded before a deletion.
	teamPeer := proxy.NewPIIPolicyCache(piiGlobalConfig(false))
	if err := teamPeer.Reload(context.Background(), load); err != nil {
		t.Fatalf("reload: %v", err)
	}
	status, _, raw := f.call(t, "DELETE", "/api/v1/orgs/"+f.org.ID+"/teams/"+f.team2.ID, f.orgAdmin, nil)
	if status != 204 {
		t.Fatalf("delete team: %d %s", status, raw)
	}
	if f.cache.Resolve(f.org.ID, f.team2.ID).Rules.IPAddresses {
		t.Errorf("deleting a team must drop its policy from the cache: %s", f.logs.String())
	}
	// A later write for another team must reach the peer.
	on := true
	if _, err := f.database.PutPIIPolicy(context.Background(), piiTestKey, db.PutPIIPolicyParams{
		Scope: db.PIIScopeTeam, OrgID: f.org.ID, TeamID: f.team.ID,
		Policy: piipolicy.Policy{Rules: &piipolicy.RulesPolicy{IPAddresses: &on}},
	}); err != nil {
		t.Fatalf("put other team: %v", err)
	}
	if err := teamPeer.Reload(context.Background(), load); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !teamPeer.Resolve(f.org.ID, f.team.ID).Rules.IPAddresses || teamPeer.Resolve(f.org.ID, f.team2.ID).Rules.IPAddresses {
		t.Error("an instance that loaded before the team deletion must accept the newer state")
	}
	// The org's versions are well ahead of what one later write adds.
	for range 4 {
		if status, _, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true}); status != 200 {
			t.Fatalf("org put: %d %s", status, raw)
		}
	}
	// peer stands for another instance that loaded before the deletion.
	peer := proxy.NewPIIPolicyCache(piiGlobalConfig(false))
	if err := peer.Reload(context.Background(), load); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if status, _, raw := f.call(t, "DELETE", "/api/v1/orgs/"+f.org.ID, f.sysAdmin, nil); status != 204 {
		t.Fatalf("delete org: %d %s", status, raw)
	}
	if f.cache.Resolve(f.org.ID, "").Enabled {
		t.Error("deleting an org must drop its policy from the cache")
	}
	var withContent int
	if err := f.database.SQL().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM pii_policies WHERE org_id = ? "+
		"AND (deleted_at IS NULL OR policy <> '{}' OR terms_encrypted IS NOT NULL OR updated_by IS NOT NULL)",
		f.org.ID).Scan(&withContent); err != nil || withContent != 0 {
		t.Errorf("%d policy rows of the deleted org keep content, err = %v", withContent, err)
	}

	// The caches must still accept what is written for another org afterwards.
	other := mustCreateOrg(t, f.database, "After", "pii-after-delete")
	path := "/api/v1/orgs/" + other.ID + "/pii-policy"
	// The deletion reloaded the key cache, which drops test keys.
	admin := addTestKeyInfo(t, f.keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleSystemAdmin, ID: "after", OrgID: other.ID})
	if status, _, raw := f.call(t, "PUT", path, admin, map[string]any{"enabled": true}); status != 200 {
		t.Fatalf("put for another org: %d %s", status, raw)
	}
	if !f.cache.Resolve(other.ID, "").Enabled {
		t.Errorf("a policy written after an org deletion must reach the cache: %s", f.logs.String())
	}
	if err := peer.Reload(context.Background(), load); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !peer.Resolve(other.ID, "").Enabled || peer.Resolve(f.org.ID, "").Enabled {
		t.Error("an instance that loaded before the deletion must accept the newer state")
	}
}

func TestPIIPolicy_DeletePolicyOfDeletedOrg(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-deleted-org", true, false)
	if status, _, raw := f.call(t, "PUT", f.orgPath(""), f.sysAdmin, map[string]any{"enabled": true}); status != 200 {
		t.Fatalf("put: %d %s", status, raw)
	}
	if _, err := f.database.DeleteOrg(context.Background(), f.org.ID); err != nil {
		t.Fatalf("DeleteOrg: %v", err)
	}
	if status, _, raw := f.call(t, "DELETE", f.orgPath(""), f.sysAdmin, nil); status != 404 {
		t.Errorf("DELETE on a deleted org = %d %s, want 404", status, raw)
	}
}

// TestPIIPolicy_MixedRoleTeamAdmin documents the per-team semantics: only the
// role in team_memberships counts. A leftover org-level team_admin role grants
// nothing on a team where the caller is a plain member, and a per-team
// team_admin gets rights for that team only.
func TestPIIPolicy_MixedRoleTeamAdmin(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-mixed", true, false)
	u := mustCreateUser(t, f.database, "mixed-"+f.team.ID+"@example.com", "Mixed")
	mustCreateOrgMembership(t, f.database, f.org.ID, u.ID, auth.RoleTeamAdmin)
	mustCreateTeamMembership(t, f.database, f.team.ID, u.ID, auth.RoleMember)
	token := addTestKeyInfo(t, f.keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleTeamAdmin, ID: "mixed", OrgID: f.org.ID, UserID: u.ID})
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team, ""), token, map[string]any{"enabled": true}); status != 403 {
		t.Errorf("PUT as plain team member with an org-level team_admin role = %d %s, want 403", status, raw)
	}
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team2, ""), token, map[string]any{"enabled": true}); status != 404 {
		t.Errorf("PUT on a team the caller is not in = %d %s, want 404", status, raw)
	}

	admin := mustCreateUser(t, f.database, "perteam-"+f.team.ID+"@example.com", "PerTeam")
	mustCreateOrgMembership(t, f.database, f.org.ID, admin.ID, auth.RoleMember)
	mustCreateTeamMembership(t, f.database, f.team.ID, admin.ID, auth.RoleTeamAdmin)
	adminToken := addTestKeyInfo(t, f.keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "perteam", OrgID: f.org.ID, UserID: admin.ID})
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team, ""), adminToken, map[string]any{"enabled": true}); status != 200 {
		t.Errorf("PUT as per-team team_admin = %d %s, want 200", status, raw)
	}
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team2, ""), adminToken, map[string]any{"enabled": true}); status != 404 {
		t.Errorf("PUT on another team of the org = %d %s, want 404", status, raw)
	}
}

// TestPIIPolicy_FailedLocalReloadStillPublishes checks that peers hear about a
// committed write even when the local cache cannot be reloaded.
func TestPIIPolicy_FailedLocalReloadStillPublishes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mr := miniredis.RunT(t)
	pub, err := voidredis.New("redis://"+mr.Addr(), "t:")
	if err != nil {
		t.Fatalf("redis: %v", err)
	}
	t.Cleanup(func() { _ = pub.Close() })
	rec, err := voidredis.New("redis://"+mr.Addr(), "t:")
	if err != nil {
		t.Fatalf("redis: %v", err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	var (
		mu   sync.Mutex
		seen int
	)
	go rec.SubscribeInvalidations(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), func(channel, _ string) {
		if channel == voidredis.ChannelPII {
			mu.Lock()
			seen++
			mu.Unlock()
		}
	})

	f := newPIIFixtureWith(t, "pii-publish", true, piiGlobalConfig(false), pub)
	f.breakPolicyReload(t)
	deadline := time.Now().Add(5 * time.Second)
	ch := "t:" + voidredis.ChannelPII
	for mr.PubSubNumSub(ch)[ch] == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	status, out, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true})
	if status != 202 || out["active"] != false || out["configured"] != true {
		t.Fatalf("put: %d %s, want 202 with active=false", status, raw)
	}
	if !strings.Contains(f.logs.String(), "refresh pii policy cache") {
		t.Error("the local reload failure must be logged")
	}
	deadline = time.Now().Add(5 * time.Second) // the request above may have used it up
	for time.Now().Before(deadline) {
		mu.Lock()
		n := seen
		mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("no invalidate:pii message was published")
}

// TestPIIPolicy_ConflictOnLostUpdate checks that a write that loses the
// optimistic check is a 409 with its own code, not a 500 or a 404.
func TestPIIPolicy_ConflictOnLostUpdate(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-conflict", true, false)
	for _, path := range []string{f.orgPath(""), f.teamPath(f.team, "")} {
		if status, _, raw := f.call(t, "PUT", path, f.orgAdmin, map[string]any{"enabled": true}); status != 200 {
			t.Fatalf("seed %s: %d %s", path, status, raw)
		}
	}
	// The update silently skips the row, as it does when another writer
	// changed it after this one read the version.
	if _, err := f.database.SQL().ExecContext(context.Background(),
		"CREATE TRIGGER skip_pii_update BEFORE UPDATE ON pii_policies BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	for _, path := range []string{f.orgPath(""), f.teamPath(f.team, "")} {
		status, out, raw := f.call(t, "PUT", path, f.orgAdmin, map[string]any{"enabled": true})
		if status != 409 || piiErrorCode(out) != "pii_policy_conflict" {
			t.Errorf("PUT %s = %d %s, want 409 pii_policy_conflict", path, status, raw)
		}
	}
}

// TestPIIPolicy_DeletedTeamKeysGoBeforePolicyRefresh checks the order in
// DeleteTeam: the keys of the team are evicted before the policy cache is
// refreshed, and they no longer authenticate afterwards.
func TestPIIPolicy_DeletedTeamKeysGoBeforePolicyRefresh(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-team-order", true, false)
	if status, _, raw := f.call(t, "PUT", f.teamPath(f.team2, ""), f.orgAdmin, map[string]any{"enabled": true}); status != 200 {
		t.Fatalf("put: %d %s", status, raw)
	}

	plaintext, err := keygen.Generate(keygen.KeyTypeTeam)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	hash := keygen.Hash(plaintext, testHMACSecret)
	teamID := f.team2.ID
	if _, err := f.database.CreateAPIKey(context.Background(), db.CreateAPIKeyParams{
		KeyHash: hash, KeyHint: keygen.Hint(plaintext), KeyType: keygen.KeyTypeTeam, Name: "team-key",
		OrgID: f.org.ID, TeamID: &teamID, CreatedBy: f.teamMemberID,
	}); err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	f.keyCache.Set(hash, auth.KeyInfo{ID: "tk", KeyType: keygen.KeyTypeTeam, Role: auth.RoleMember, OrgID: f.org.ID, TeamID: teamID})
	if status, _, raw := f.call(t, "GET", f.orgPath("/effective"), plaintext, nil); status != 200 {
		t.Fatalf("the team key must work before the delete: %d %s", status, raw)
	}

	var keyStillCached, refreshed bool
	f.handler.OnPIIPolicyRefresh = func() {
		refreshed = true
		_, keyStillCached = f.keyCache.Get(hash)
	}
	if status, _, raw := f.call(t, "DELETE", "/api/v1/orgs/"+f.org.ID+"/teams/"+teamID, f.orgAdmin, nil); status != 204 {
		t.Fatalf("delete team: %d %s", status, raw)
	}
	if !refreshed {
		t.Fatal("the policy cache was not refreshed")
	}
	if keyStillCached {
		t.Error("the policy cache was refreshed while a key of the deleted team was still cached")
	}
	if status, _, raw := f.call(t, "GET", f.orgPath("/effective"), plaintext, nil); status != 401 {
		t.Errorf("a key of a deleted team = %d %s, want 401", status, raw)
	}
}
