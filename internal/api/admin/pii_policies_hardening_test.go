// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// nestedTerms builds parts of a term list within the API limits that the filter
// cannot be built from: short is fifty terms that are the end of one another,
// long is terms that end in all of them. Each part alone can be built.
func nestedTerms(short, long bool) []map[string]string {
	var out []map[string]string
	if short {
		for k := 1; k <= 50; k++ {
			out = append(out, map[string]string{"term": strings.Repeat("x", k)})
		}
	}
	for i := 0; long && i < piipolicy.MaxTerms-50; i++ {
		p := string(rune('a'+i/23%23)) + string(rune('a'+i%23))
		out = append(out, map[string]string{"term": p + strings.Repeat("x", 98)})
	}
	return out
}

func TestPIIPolicy_UnbuildableIsRefused(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-unbuildable", true, true)
	refused := func(path, token string, terms []map[string]string) {
		t.Helper()
		status, out, raw := f.call(t, "PUT", path, token, map[string]any{"always_mask": terms})
		if status != http.StatusBadRequest || piiErrorCode(out) != piipolicy.CodeInvalid || strings.Contains(raw, "xxx") {
			t.Errorf("PUT %s = %d %.300s, want 400 without terms", path, status, raw)
		}
	}
	accepted := func(path, token string, terms []map[string]string) {
		t.Helper()
		if status, _, raw := f.call(t, "PUT", path, token, map[string]any{"always_mask": terms}); status != http.StatusOK {
			t.Errorf("PUT %s = %d %.300s, want 200", path, status, raw)
		}
	}
	refused(f.orgPath(""), f.orgAdmin, nestedTerms(true, true))
	refused(f.teamPath(f.team, ""), f.teamAdmin, nestedTerms(true, true))

	// Each half can be built, both together cannot.
	accepted(f.teamPath(f.team, ""), f.teamAdmin, nestedTerms(false, true))
	refused(f.orgPath(""), f.orgAdmin, nestedTerms(true, false))
	if status, _, raw := f.call(t, "DELETE", f.teamPath(f.team, ""), f.orgAdmin, nil); status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", status, raw)
	}
	accepted(f.orgPath(""), f.orgAdmin, nestedTerms(true, false))
	refused(f.teamPath(f.team, ""), f.teamAdmin, nestedTerms(false, true))
}

// A policy an earlier version accepted does not block its organization and can
// be removed.
func TestPIIPolicy_StoredUnbuildableTeamPolicy(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-old-unbuildable", true, true)
	var terms []piipolicy.Term
	for _, m := range nestedTerms(true, true) {
		terms = append(terms, piipolicy.Term{Term: m["term"], Type: piipolicy.TypeCustom})
	}
	if _, err := f.database.PutPIIPolicy(context.Background(), piiTestKey, db.PutPIIPolicyParams{
		Scope: db.PIIScopeTeam, OrgID: f.org.ID, TeamID: f.team.ID, Policy: piipolicy.Policy{AlwaysMask: terms},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if status, _, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin,
		map[string]any{"always_mask": []map[string]string{{"term": "Falke"}}}); status != http.StatusOK {
		t.Errorf("org put = %d %s", status, raw)
	}
	if status, _, raw := f.call(t, "DELETE", f.teamPath(f.team, ""), f.orgAdmin, nil); status != http.StatusNoContent {
		t.Errorf("delete = %d %s", status, raw)
	}
}

// breakPolicy makes the stored policy of the scope unreadable and returns its
// revision.
func (f *piiFixture) breakPolicy(t *testing.T, where, id string) string {
	t.Helper()
	var rowID string
	var version int
	if err := f.database.SQL().QueryRow("SELECT id, version FROM pii_policies WHERE "+where+" = ? AND deleted_at IS NULL", id).
		Scan(&rowID, &version); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if _, err := f.database.SQL().Exec("UPDATE pii_policies SET terms_encrypted = 'broken' WHERE id = ?", rowID); err != nil {
		t.Fatalf("break row: %v", err)
	}
	return rowID + "." + strconv.Itoa(version)
}

func TestPIIPolicy_UnreadableRow(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-unreadable", piiGlobalConfig(false))
	put := func(path, token string, body any) map[string]any {
		t.Helper()
		status, out, raw := f.call(t, "PUT", path, token, body)
		if status != http.StatusOK {
			t.Fatalf("PUT %s = %d %s", path, status, raw)
		}
		return out
	}
	enabled := map[string]any{"enabled": true}
	otherPath := "/api/v1/orgs/" + f.other.ID + "/pii-policy"
	put(otherPath, f.foreignAdmin, enabled)
	put(f.teamPath(f.team, ""), f.teamAdmin, enabled)
	revision := f.breakPolicy(t, "team_id", f.team.ID)

	// Writes of other scopes reach the cache.
	put(f.orgPath(""), f.orgAdmin, enabled)
	if !f.cache.Resolve(f.org.ID, "").Enabled || f.cache.Resolve(f.org.ID, "").Unreadable {
		t.Error("the org write must be in force")
	}
	if !f.cache.Resolve(f.org.ID, f.team.ID).Unreadable || f.cache.Resolve(f.other.ID, "").Unreadable {
		t.Error("only the broken team is refused")
	}

	status, out, raw := f.call(t, "GET", f.teamPath(f.team, ""), f.teamAdmin, nil)
	if status != http.StatusOK || out["unreadable"] != true || out["configured"] != true || out["revision"] != revision {
		t.Errorf("GET = %d %s", status, raw)
	}
	status, out, raw = f.call(t, "GET", f.teamPath(f.team, "/effective"), f.member, nil)
	if status != http.StatusOK || out["unreadable"] != true {
		t.Errorf("effective = %d %s", status, raw)
	}
	status, out, raw = f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	teams, _ := out["teams"].(map[string]any)
	if status != http.StatusOK || out["stored_policies_match"] != false || teams["unreadable_team_ids"] == nil {
		t.Errorf("report = %d %.600s", status, raw)
	}

	// Replacing it could loosen it, so a team admin may not.
	if status, out, raw := f.call(t, "PUT", f.teamPath(f.team, ""), f.teamAdmin, enabled); status != http.StatusBadRequest || piiErrorCode(out) != piipolicy.CodeTightenOnly {
		t.Errorf("team admin replace = %d %s", status, raw)
	}
	status, _, raw = f.callIfMatch(t, "PUT", f.teamPath(f.team, ""), f.orgAdmin, enabled, `"`+revision+`"`)
	if status != http.StatusOK {
		t.Fatalf("org admin replace = %d %s", status, raw)
	}
	if f.cache.Resolve(f.org.ID, f.team.ID).Unreadable {
		t.Error("the replaced policy must be in force")
	}

	// An unreadable organization row covers its teams and is removed by
	// revision.
	orgRevision := f.breakPolicy(t, "scope = 'org' AND org_id", f.org.ID)
	status, out, raw = f.call(t, "GET", f.teamPath(f.team, ""), f.orgAdmin, nil)
	if status != http.StatusOK || out["unreadable"] != true {
		t.Errorf("team GET under broken org = %d %s", status, raw)
	}
	if status, _, raw := f.callIfMatch(t, "DELETE", f.orgPath(""), f.orgAdmin, nil, `"`+orgRevision+`"`); status != http.StatusNoContent {
		t.Fatalf("delete = %d %s", status, raw)
	}
	if f.cache.Resolve(f.org.ID, f.team.ID).Unreadable || f.cache.Resolve(f.org.ID, "").Enabled {
		t.Error("the removal must be in force")
	}
}

// A committed write that cannot be loaded is not answered as if it were in
// force.
func TestPIIPolicy_WriteNotLoaded(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-not-loaded", true, false)
	if status, _, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true}); status != http.StatusOK {
		t.Fatalf("put = %d %s", status, raw)
	}
	f.breakPolicyReload(t)
	if status, _, raw := f.call(t, "DELETE", f.orgPath(""), f.orgAdmin, nil); status != http.StatusAccepted {
		t.Errorf("delete = %d %s, want 202", status, raw)
	}
	if !f.cache.Resolve(f.org.ID, "").Enabled {
		t.Error("the cache keeps what it had")
	}
}

// reloadPII loads the stored policies into the cache of the fixture.
func reloadPII(t *testing.T, f *piiFixture) {
	t.Helper()
	if err := f.cache.Reload(context.Background(), func(ctx context.Context) (piipolicy.Snapshot, error) {
		return f.database.LoadPIIPolicySnapshot(ctx, piiTestKey)
	}); err != nil {
		t.Fatalf("reload: %v", err)
	}
}

// TestPIIPolicyActive checks that active says whether this instance enforces
// the stored state, and that effective is left out while no policy applies.
func TestPIIPolicyActive(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-active", true, true)
	check := func(path string, active, effective bool) {
		t.Helper()
		status, out, raw := f.call(t, "GET", path, f.orgAdmin, nil)
		if status != http.StatusOK || out["active"] != active || (out["effective"] != nil) != effective {
			t.Errorf("GET %s: %d %s, want active %v, effective %v", path, status, raw, active, effective)
		}
	}
	paths := []string{f.orgPath(""), f.orgPath("/effective"), f.teamPath(f.team, ""), f.teamPath(f.team, "/effective")}
	for _, path := range paths {
		check(path, true, true)
	}
	f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true})
	for _, path := range paths {
		check(path, true, true)
	}

	// Stored by another instance and not loaded here.
	if _, err := f.database.SQL().Exec("UPDATE pii_policies SET version = version + 1"); err != nil {
		t.Fatalf("update: %v", err)
	}
	for _, path := range paths {
		check(path, false, true)
	}

	// A write of another instance follows before the answer is built.
	f.handler.OnPIIPolicyRefresh = func() {
		f.handler.OnPIIPolicyRefresh = nil
		if _, err := f.database.SQL().Exec("UPDATE pii_policies SET version = version + 1"); err != nil {
			t.Errorf("update: %v", err)
		}
	}
	status, out, raw := f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true})
	if status != http.StatusAccepted || out["active"] != false {
		t.Errorf("overtaken write: %d %s, want 202 and active false", status, raw)
	}

	// An unreadable row: not in force until this instance has loaded it and
	// refuses the requests.
	f.breakPolicy(t, "scope = 'org' AND org_id", f.org.ID)
	for _, path := range paths {
		check(path, false, false)
	}
	reloadPII(t, f)
	for _, path := range paths {
		check(path, true, false)
	}
}

// TestPIITeamWriteUnderUnreadableOrg checks that no team policy is written
// while the organization policy cannot be read, and that it can be removed.
func TestPIITeamWriteUnderUnreadableOrg(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-org-unreadable", piiGlobalConfig(true))
	f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true})
	f.call(t, "PUT", f.teamPath(f.team, ""), f.teamAdmin, map[string]any{"ner": map[string]any{"min_score": 0.45}})
	f.breakPolicy(t, "scope = 'org' AND org_id", f.org.ID)
	for _, token := range []string{f.teamAdmin, f.orgAdmin} {
		status, out, raw := f.call(t, "PUT", f.teamPath(f.team, ""), token, map[string]any{"ner": map[string]any{"min_score": 0.4}})
		if status != http.StatusConflict || piiErrorCode(out) != "pii_policy_org_unreadable" {
			t.Errorf("team write: %d %s, want 409 pii_policy_org_unreadable", status, raw)
		}
	}
	if status, _, raw := f.call(t, "DELETE", f.teamPath(f.team, ""), f.orgAdmin, nil); status != http.StatusNoContent {
		t.Errorf("delete team policy: %d %s", status, raw)
	}

	// Unreadable teams count as teams.
	f.call(t, "PUT", f.orgPath(""), f.orgAdmin, map[string]any{"enabled": true})
	f.call(t, "PUT", f.teamPath(f.team, ""), f.orgAdmin, map[string]any{"enabled": true})
	f.call(t, "PUT", f.teamPath(f.team2, ""), f.orgAdmin, map[string]any{"enabled": true})
	f.breakPolicy(t, "team_id", f.team2.ID)
	reloadPII(t, f)
	check := func(unreadable int) {
		t.Helper()
		_, report, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
		teams, _ := report["teams"].(map[string]any)
		ids, _ := teams["unreadable_team_ids"].([]any)
		if teams["total"] != float64(2) || len(ids) != unreadable || report["stored_policies_match"] != false {
			t.Errorf("teams = %v (%s), want total 2 with %d unreadable and no match", teams, raw, unreadable)
		}
	}
	check(1)

	// Under an unreadable organization policy every stored team still counts.
	f.breakPolicy(t, "scope = 'org' AND org_id", f.org.ID)
	reloadPII(t, f)
	check(0)

	// The cache still refuses what is no longer stored.
	if _, err := f.database.SQL().Exec("DELETE FROM pii_policies"); err != nil {
		t.Fatalf("delete rows: %v", err)
	}
	_, report, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	if report["stored_policies_match"] != false {
		t.Errorf("report matches an unreadable policy in force: %s", raw)
	}
}

// TestPIIPolicyEqualTerms checks that a stored policy holding two spellings of
// one term still loads, reads and saves.
func TestPIIPolicyEqualTerms(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-equal-terms", true, true)
	terms := []piipolicy.Term{
		{Term: "M\u00fcller", Type: piipolicy.TypeName},
		{Term: "Mu\u0308ller", Type: piipolicy.TypeName},
	}
	for _, p := range []db.PutPIIPolicyParams{
		{Scope: db.PIIScopeOrg, OrgID: f.org.ID},
		{Scope: db.PIIScopeTeam, OrgID: f.org.ID, TeamID: f.team.ID},
	} {
		p.Policy = piipolicy.Policy{AlwaysMask: terms}
		if _, err := f.database.PutPIIPolicy(context.Background(), piiTestKey, p); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	returned := func(out map[string]any) []string {
		policy, _ := out["policy"].(map[string]any)
		list, _ := policy["always_mask"].([]any)
		var got []string
		for _, e := range list {
			entry, _ := e.(map[string]any)
			term, _ := entry["term"].(string)
			got = append(got, term)
		}
		return got
	}
	both := []string{terms[0].Term, terms[1].Term}
	for _, path := range []string{f.orgPath(""), f.teamPath(f.team, "")} {
		status, out, raw := f.call(t, "GET", path, f.orgAdmin, nil)
		if status != http.StatusOK || !slices.Equal(returned(out), both) {
			t.Errorf("GET %s: %d %s, want both terms as stored", path, status, raw)
		}
		status, out, raw = f.call(t, "PUT", path, f.orgAdmin, map[string]any{"always_mask": terms})
		if status != http.StatusOK || out["active"] != true || !slices.Equal(returned(out), both[:1]) {
			t.Errorf("PUT %s: %d %s, want the first spelling only", path, status, raw)
		}
		status, out, raw = f.call(t, "GET", path, f.orgAdmin, nil)
		if status != http.StatusOK || !slices.Equal(returned(out), both[:1]) {
			t.Errorf("GET %s after saving: %d %s", path, status, raw)
		}
	}
}
