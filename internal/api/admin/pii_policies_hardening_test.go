package admin_test

import (
	"context"
	"net/http"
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
