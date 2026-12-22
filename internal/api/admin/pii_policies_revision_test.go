package admin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// callIfMatch is call with If-Match header lines; each value is one line.
func (f *piiFixture) callIfMatch(t *testing.T, method, path, token string, body any, values ...string) (int, map[string]any, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if body != nil {
		req = httptest.NewRequest(method, path, bodyJSON(t, body))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	for _, v := range values {
		req.Header.Add("If-Match", v)
	}
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: 20 * time.Second})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	out := map[string]any{}
	if resp.StatusCode != http.StatusNoContent {
		decodeBody(t, resp.Body, &out)
	}
	return resp.StatusCode, out, ""
}

// revision reads the current policy of path and returns its revision and body.
func (f *piiFixture) revision(t *testing.T, path string) (string, string) {
	t.Helper()
	status, m, raw := f.call(t, "GET", path, f.orgAdmin, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", path, status, raw)
	}
	rev, _ := m["revision"].(string)
	if rev == "" {
		t.Fatalf("GET %s: no revision: %s", path, raw)
	}
	return rev, raw
}

func (f *piiFixture) mustPut(t *testing.T, path string, body any, values ...string) string {
	t.Helper()
	status, m, _ := f.callIfMatch(t, "PUT", path, f.orgAdmin, body, values...)
	if status != http.StatusOK {
		t.Fatalf("PUT %s %v: status %d: %v", path, values, status, m)
	}
	rev, _ := m["revision"].(string)
	return rev
}

func TestPIIPolicy_Revision(t *testing.T) {
	t.Parallel()
	first := map[string]any{"enabled": true}
	second := map[string]any{"enabled": true, "rules": map[string]any{"ip_addresses": true}}

	for _, scope := range []string{"org", "team"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			f := newPIIFixture(t, "pii-revision-"+scope, true, false)
			path := f.orgPath("")
			if scope == "team" {
				path = f.teamPath(f.team, "")
			}

			assertConflict := func(method string, values ...string) {
				t.Helper()
				_, before := f.revision(t, path)
				var body any
				if method == "PUT" {
					body = second
				}
				status, m, _ := f.callIfMatch(t, method, path, f.orgAdmin, body, values...)
				if status != http.StatusConflict || piiErrorCode(m) != "pii_policy_conflict" {
					t.Errorf("%s %v: status %d body %v, want 409 pii_policy_conflict", method, values, status, m)
				}
				if _, after := f.revision(t, path); after != before {
					t.Errorf("%s %v changed the policy: %s -> %s", method, values, before, after)
				}
			}

			none, _ := f.revision(t, path)
			assertConflict("PUT", "*")
			assertConflict("DELETE", "*")
			assertConflict("PUT", `"something-else"`)
			assertConflict("DELETE", `"something-else"`)
			if status, m, _ := f.callIfMatch(t, "DELETE", path, f.orgAdmin, nil, none); status != http.StatusNotFound {
				t.Errorf("DELETE with the no-policy revision: status %d %v, want 404", status, m)
			}

			rev1 := f.mustPut(t, path, first, `"`+none+`"`)
			if rev1 == none {
				t.Fatalf("revision unchanged after create")
			}
			assertConflict("PUT", none)
			assertConflict("DELETE", none)

			rev2 := f.mustPut(t, path, first, `"`+rev1+`"`)
			assertConflict("PUT", `"`+rev1+`"`)
			assertConflict("DELETE", `"`+rev1+`"`)

			for _, bad := range [][]string{
				{""}, {`"`}, {`""`}, {`"` + rev2}, {rev2 + `"`}, {`W/"` + rev2 + `"`},
				{`"` + rev2 + `", "x"`}, {"a b"}, {`"*"`}, {rev2, rev2},
			} {
				for _, method := range []string{"PUT", "DELETE"} {
					var body any
					if method == "PUT" {
						body = second
					}
					status, m, _ := f.callIfMatch(t, method, path, f.orgAdmin, body, bad...)
					if status != http.StatusBadRequest || piiErrorCode(m) != "invalid_if_match" {
						t.Errorf("%s %q: status %d body %v, want 400 invalid_if_match", method, bad, status, m)
					}
				}
			}
			if got, _ := f.revision(t, path); got != rev2 {
				t.Fatalf("malformed headers changed the policy")
			}

			rev3 := f.mustPut(t, path, second, "*")
			rev4 := f.mustPut(t, path, first)
			if rev3 == rev2 || rev4 == rev3 {
				t.Errorf("revisions did not change: %s %s %s", rev2, rev3, rev4)
			}

			// Delete and recreate: same version number, different row.
			if status, m, _ := f.callIfMatch(t, "DELETE", path, f.orgAdmin, nil, `"`+rev4+`"`); status != http.StatusNoContent {
				t.Fatalf("DELETE with matching revision: status %d %v", status, m)
			}
			if got, _ := f.revision(t, path); got != none {
				t.Errorf("revision after delete = %q, want %q", got, none)
			}
			created := f.mustPut(t, path, first)
			if !strings.HasSuffix(created, ".1") || !strings.HasSuffix(rev1, ".1") || created == rev1 {
				t.Fatalf("recreated revision %q, first %q: want version 1 of a new row", created, rev1)
			}
			assertConflict("PUT", rev1)
			assertConflict("DELETE", rev1)

			if status, m, _ := f.callIfMatch(t, "DELETE", path, f.orgAdmin, nil, "*"); status != http.StatusNoContent {
				t.Fatalf("DELETE with *: status %d %v", status, m)
			}
			f.mustPut(t, path, first)
			if status, m, _ := f.callIfMatch(t, "DELETE", path, f.orgAdmin, nil); status != http.StatusNoContent {
				t.Fatalf("DELETE without header: status %d %v", status, m)
			}
			if status, _, _ := f.callIfMatch(t, "DELETE", path, f.orgAdmin, nil); status != http.StatusNotFound {
				t.Errorf("DELETE of nothing without header: status %d, want 404", status)
			}
		})
	}
}

func TestPIIPolicy_IfMatchAfterAuthorizationAndValidation(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-revision-order", true, false)
	body := map[string]any{"enabled": true}
	for _, method := range []string{"PUT", "DELETE"} {
		if status, _, _ := f.callIfMatch(t, method, f.orgPath(""), f.foreignAdmin, body, `"x"`); status != http.StatusForbidden {
			t.Errorf("foreign %s: status %d, want 403", method, status)
		}
	}
	if status, _, _ := f.callIfMatch(t, "DELETE", f.teamPath(f.team, ""), f.teamAdmin, nil, `"x"`); status != http.StatusForbidden {
		t.Errorf("team admin DELETE: status %d, want 403", status)
	}
	bad := map[string]any{"nope": true}
	if status, _, _ := f.callIfMatch(t, "PUT", f.orgPath(""), f.orgAdmin, bad, `"x"`); status != http.StatusBadRequest {
		t.Errorf("invalid document with stale revision: status %d, want 400", status)
	}

	unlicensed := newPIIFixture(t, "pii-revision-unlicensed", false, false)
	for _, method := range []string{"PUT", "DELETE"} {
		if status, _, _ := unlicensed.callIfMatch(t, method, unlicensed.orgPath(""), unlicensed.orgAdmin, body, ""); status != http.StatusForbidden {
			t.Errorf("unlicensed %s: status %d, want 403", method, status)
		}
	}
}

func TestPIIPolicy_ModelDetection(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"on": true, "off": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			global := piiGlobalConfig(true)
			global.ModelDetection = want
			f := newPIIFixtureWith(t, "pii-model-detection-"+name, true, global, nil)
			for _, path := range []string{f.orgPath(""), f.orgPath("/effective"), f.teamPath(f.team, ""), f.teamPath(f.team, "/effective")} {
				status, m, raw := f.call(t, "GET", path, f.orgAdmin, nil)
				if status != http.StatusOK {
					t.Fatalf("GET %s: status %d: %s", path, status, raw)
				}
				if got, ok := m["model_detection"].(bool); !ok || got != want {
					t.Errorf("GET %s: model_detection = %v, want %v", path, m["model_detection"], want)
				}
			}
		})
	}
}

func TestPIIPolicy_TeamValueOvertakenByOrg(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-overtaken-team", true, true)
	org, team := f.orgPath(""), f.teamPath(f.team, "")
	ner := func(min, common float64) map[string]any {
		return map[string]any{"min_score": min, "common_word_min_score": common}
	}
	f.mustPut(t, org, map[string]any{"ner": ner(0.7, 0.9)})
	old := f.mustPut(t, team, map[string]any{"ner": ner(0.6123456789012345, 0.8)})
	f.mustPut(t, org, map[string]any{"ner": ner(0.5, 0.7)})

	terms := []map[string]any{{"term": "Projekt Falke", "type": "CUSTOM"}}
	edit := map[string]any{"ner": ner(0.6123456789012345, 0.8), "always_mask": terms}
	status, m, raw := f.call(t, "PUT", team, f.teamAdmin, edit)
	if status != http.StatusOK {
		t.Fatalf("edit keeping overtaken values: %d %s", status, raw)
	}
	eff, _ := m["effective"].(map[string]any)
	got, _ := eff["ner"].(map[string]any)
	if got["min_score"] != 0.5 || got["common_word_min_score"] != 0.7 {
		t.Errorf("effective ner = %v, want the organization values", got)
	}
	rev, _ := m["revision"].(string)

	changed := map[string]any{"ner": ner(0.55, 0.8), "always_mask": terms}
	for _, token := range []string{f.teamAdmin, f.orgAdmin} {
		if status, m, _ := f.callIfMatch(t, "PUT", team, token, changed, rev); status != http.StatusBadRequest || piiErrorCode(m) != "pii_policy_tighten_only" {
			t.Errorf("changed value above the organization: %d %v", status, m)
		}
		// A stale revision wins over both parent-relative rejections.
		if status, m, _ := f.callIfMatch(t, "PUT", team, token, changed, old); status != http.StatusConflict || piiErrorCode(m) != "pii_policy_conflict" {
			t.Errorf("stale revision: %d %v, want 409", status, m)
		}
	}

	// Relaxing the organization brings the stored values back into effect.
	f.mustPut(t, org, map[string]any{"ner": ner(0.7, 0.9)})
	_, m, raw = f.call(t, "GET", f.teamPath(f.team, "/effective"), f.orgAdmin, nil)
	eff, _ = m["effective"].(map[string]any)
	got, _ = eff["ner"].(map[string]any)
	if got["min_score"] != 0.6123456789012345 || got["common_word_min_score"] != 0.8 {
		t.Errorf("after relaxing: %s", raw)
	}
}

func TestPIIPolicy_OrgValueOvertakenByGlobal(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-overtaken-org", true, true)
	path := f.orgPath("")
	// Stored while the global floor did not exist yet.
	overtaken := map[string]any{"enabled": false, "rules": map[string]any{"names": false}}
	no := false
	if _, err := f.database.PutPIIPolicy(context.Background(), piiTestKey, db.PutPIIPolicyParams{
		Scope: db.PIIScopeOrg, OrgID: f.org.ID,
		Policy: piipolicy.Policy{Enabled: &no, Rules: &piipolicy.RulesPolicy{Names: &no}},
	}); err != nil {
		t.Fatalf("store policy: %v", err)
	}
	rev, _ := f.revision(t, path)
	edit := map[string]any{"enabled": false, "rules": map[string]any{"names": false}, "never_mask": []string{"Acme"}}
	next := f.mustPut(t, path, edit, rev)
	_, m, raw := f.call(t, "GET", path+"/effective", f.orgAdmin, nil)
	eff, _ := m["effective"].(map[string]any)
	rules, _ := eff["rules"].(map[string]any)
	if eff["enabled"] != true || rules["names"] != true {
		t.Errorf("stored off lowered the floor: %s", raw)
	}

	added := map[string]any{"enabled": false, "rules": map[string]any{"names": false, "checksums": false}}
	if status, m, _ := f.callIfMatch(t, "PUT", path, f.orgAdmin, added, next); status != http.StatusBadRequest || piiErrorCode(m) != "pii_policy_floor" {
		t.Errorf("new value below the floor: %d %v", status, m)
	}
	if status, m, _ := f.callIfMatch(t, "PUT", path, f.orgAdmin, added, rev); status != http.StatusConflict {
		t.Errorf("stale revision: %d %v, want 409", status, m)
	}

	// Once dropped, the value counts as new again.
	f.mustPut(t, path, map[string]any{})
	if status, m, _ := f.callIfMatch(t, "PUT", path, f.orgAdmin, overtaken); status != http.StatusBadRequest || piiErrorCode(m) != "pii_policy_floor" {
		t.Errorf("value that is no longer stored: %d %v", status, m)
	}
}
