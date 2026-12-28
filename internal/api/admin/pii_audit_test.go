// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/config"
)

// auditedPIIFixture is a PII fixture whose routes record audit events.
type auditedPIIFixture struct {
	*piiFixture
	logger  *audit.Logger
	stopped bool
}

func newAuditedPIIFixture(t *testing.T, name string) *auditedPIIFixture {
	t.Helper()
	return newAuditedPIIFixtureWith(t, name, true)
}

// newAuditedPIIFixtureWith is newAuditedPIIFixture with the global PII switch.
func newAuditedPIIFixtureWith(t *testing.T, name string, globalOn bool) *auditedPIIFixture {
	t.Helper()
	base, _ := newReportFixture(t, name, piiGlobalConfig(globalOn))
	f := &auditedPIIFixture{piiFixture: base}
	log := slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.logger = audit.NewLogger(f.database, config.AuditConfig{BufferSize: 100, FlushInterval: time.Hour}, log)
	f.logger.Start()
	t.Cleanup(func() {
		if !f.stopped {
			f.logger.Stop()
		}
	})
	f.handler.AuditLogger = f.logger
	app := fiber.New()
	admin.RegisterRoutes(app, f.handler, f.keyCache, testHMACSecret, f.logger)
	f.app = app
	return f
}

// events flushes the logger and returns every stored event, oldest first.
func (f *auditedPIIFixture) events(t *testing.T) []audit.Event {
	t.Helper()
	f.logger.Stop()
	f.stopped = true
	res, err := audit.Query(t.Context(), f.database, audit.QueryParams{Limit: 200})
	if err != nil {
		t.Fatalf("query audit log: %v", err)
	}
	slices.Reverse(res.Events)
	return res.Events
}

// write calls the API and fails unless it answers with status.
func (f *auditedPIIFixture) write(t *testing.T, method, path, token string, body any, status int) {
	t.Helper()
	got, _, raw := f.call(t, method, path, token, body)
	if got != status {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, got, status, raw)
	}
}

func change(t *testing.T, ev audit.Event) audit.PIIPolicyChange {
	t.Helper()
	var c audit.PIIPolicyChange
	dec := json.NewDecoder(strings.NewReader(ev.Description))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		t.Fatalf("description %q: %v", ev.Description, err)
	}
	return c
}

func TestPIIAudit_EveryKindOfChange(t *testing.T) {
	t.Parallel()
	f := newAuditedPIIFixture(t, "TestPIIAudit_EveryKindOfChange")

	const (
		orgTerm1, orgTerm2, teamTerm = "Zylkorp Holding", "Ottilie Vexler", "Projekt Nachtfalter"
		neverWord                    = "Quibblewick"
	)
	terms := func(t ...string) []map[string]string {
		out := []map[string]string{}
		for _, s := range t {
			out = append(out, map[string]string{"term": s, "type": "CUSTOM"})
		}
		return out
	}
	orgPath := "/api/v1/orgs/" + f.org.ID + "/pii-policy"
	teamPath := "/api/v1/teams/" + f.team.ID + "/pii-policy"

	// 1: create, tightens.
	f.write(t, "PUT", orgPath, f.orgAdmin, map[string]any{
		"always_mask": terms(orgTerm1), "rules": map[string]any{"ip_addresses": true},
	}, 200)
	// 2: loosens: a never_mask word and a higher threshold.
	f.write(t, "PUT", orgPath, f.orgAdmin, map[string]any{
		"always_mask": terms(orgTerm1), "rules": map[string]any{"ip_addresses": true},
		"never_mask": []string{neverWord}, "ner": map[string]any{"min_score": 0.8},
	}, 200)
	// 3: both: one term replaced, by a system admin of the same org.
	f.write(t, "PUT", orgPath, f.sysAdmin, map[string]any{
		"always_mask": terms(orgTerm2), "rules": map[string]any{"ip_addresses": true},
		"never_mask": []string{neverWord}, "ner": map[string]any{"min_score": 0.8},
	}, 200)
	// Refused writes are not audited.
	f.write(t, "PUT", orgPath, f.orgAdmin, map[string]any{"rules": map[string]any{"names": false}}, 400)
	f.write(t, "PUT", orgPath, f.orgAdmin, `{"always_mask":[{"term":"`+orgTerm1+`","type":"NOPE"}]}`, 400)
	if got, _, raw := f.callIfMatch(t, "PUT", orgPath, f.orgAdmin, map[string]any{}, `"stale.1"`); got != 409 {
		t.Fatalf("stale write = %d: %s", got, raw)
	}
	f.write(t, "DELETE", teamPath, f.orgAdmin, nil, 404)
	// 4 and 5: team policy created and deleted.
	f.write(t, "PUT", teamPath, f.teamAdmin, map[string]any{"always_mask": terms(teamTerm)}, 200)
	f.write(t, "DELETE", teamPath, f.orgAdmin, nil, 204)
	// Reads are not audited.
	f.write(t, "GET", orgPath, f.orgAdmin, nil, 200)
	f.write(t, "GET", orgPath+"/effective", f.member, nil, 200)
	f.write(t, "GET", "/api/v1/orgs/"+f.org.ID+"/pii/report", f.orgAdmin, nil, 200)
	csv := httptest.NewRequest("GET", "/api/v1/orgs/"+f.org.ID+"/pii/report.csv", nil)
	csv.Header.Set("Authorization", "Bearer "+f.orgAdmin)
	resp, err := f.app.Test(csv, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("csv download = %d", resp.StatusCode)
	}
	// 6: the org policy deleted.
	f.write(t, "DELETE", orgPath, f.orgAdmin, nil, 204)

	events := f.events(t)
	type want struct {
		action, scope, team, direction string
		always, never                  audit.TermDelta
		beforeNone, afterNone          bool
	}
	wants := []want{
		{"update", "org", "", "tightened", audit.TermDelta{Added: 1}, audit.TermDelta{}, true, false},
		{"update", "org", "", "loosened", audit.TermDelta{}, audit.TermDelta{Added: 1}, false, false},
		{"update", "org", "", "both", audit.TermDelta{Added: 1, Removed: 1}, audit.TermDelta{}, false, false},
		{"update", "team", f.team.ID, "tightened", audit.TermDelta{Added: 1}, audit.TermDelta{}, true, false},
		{"delete", "team", f.team.ID, "loosened", audit.TermDelta{Removed: 1}, audit.TermDelta{}, false, true},
		// Removing never_mask adds protection, removing the rest takes it away.
		{"delete", "org", "", "both", audit.TermDelta{Removed: 1}, audit.TermDelta{Removed: 1}, false, true},
	}
	if len(events) != len(wants) {
		t.Fatalf("events = %d, want %d: %+v", len(events), len(wants), events)
	}
	revision := ""
	for i, w := range wants {
		ev := events[i]
		c := change(t, ev)
		resource := f.org.ID
		if w.team != "" {
			resource = w.team
		}
		if ev.ResourceType != audit.ResourcePIIPolicy || ev.Action != w.action || ev.OrgID != f.org.ID ||
			ev.ResourceID != resource || ev.ActorKeyID == "" {
			t.Errorf("event %d = %+v", i+1, ev)
		}
		if c.Scope != w.scope || c.OrgID != f.org.ID || c.TeamID != w.team || string(c.Direction) != w.direction ||
			c.AlwaysMask != w.always || c.NeverMask != w.never {
			t.Errorf("change %d = %s", i+1, ev.Description)
		}
		if (c.RevisionBefore == "none") != w.beforeNone || (c.RevisionAfter == "none") != w.afterNone ||
			c.RevisionBefore == c.RevisionAfter {
			t.Errorf("change %d revisions %q -> %q", i+1, c.RevisionBefore, c.RevisionAfter)
		}
		if w.scope == "org" && !w.beforeNone && c.RevisionBefore != revision {
			t.Errorf("change %d revision_before = %q, want %q", i+1, c.RevisionBefore, revision)
		}
		if w.scope == "org" {
			revision = c.RevisionAfter
		}
	}

	second := change(t, events[1])
	if second.MinScore == nil || second.MinScore.Old != nil || second.MinScore.New == nil || *second.MinScore.New != 0.8 ||
		second.Rules != nil || second.Enabled != nil {
		t.Errorf("fields of change 2 = %s", events[1].Description)
	}
	first := change(t, events[0])
	if first.Rules == nil || first.Rules.IPAddresses == nil || first.Rules.IPAddresses.Old != nil ||
		!*first.Rules.IPAddresses.New || first.Rules.Names != nil {
		t.Errorf("fields of change 1 = %s", events[0].Description)
	}

	var all strings.Builder
	for _, ev := range events {
		all.WriteString(ev.Description)
	}
	all.WriteString(f.logs.String())
	for _, secret := range []string{orgTerm1, orgTerm2, teamTerm, neverWord, "Zylkorp", "Vexler", "Nachtfalter"} {
		if strings.Contains(strings.ToLower(all.String()), strings.ToLower(secret)) {
			t.Errorf("audit entries or logs hold the term %q", secret)
		}
	}
}

func TestPIIAudit_UnreadablePolicyCanStillBeDeleted(t *testing.T) {
	t.Parallel()
	f := newAuditedPIIFixture(t, "TestPIIAudit_UnreadablePolicyCanStillBeDeleted")
	orgPath := "/api/v1/orgs/" + f.org.ID + "/pii-policy"
	f.write(t, "PUT", orgPath, f.orgAdmin, map[string]any{"enabled": true}, 200)
	if _, err := f.database.SQL().ExecContext(t.Context(), "UPDATE pii_policies SET terms_encrypted = 'broken'"); err != nil {
		t.Fatalf("break policy: %v", err)
	}
	f.write(t, "DELETE", orgPath, f.orgAdmin, nil, 204)

	events := f.events(t)
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	if c := change(t, events[1]); c.Direction != "unknown" || c.RevisionBefore != "unreadable" || c.RevisionAfter != "none" {
		t.Errorf("change = %s", events[1].Description)
	}
}

func TestPIIAudit_UnreadablePolicyReplaced(t *testing.T) {
	t.Parallel()
	f := newAuditedPIIFixture(t, "TestPIIAudit_UnreadablePolicyReplaced")
	orgPath := "/api/v1/orgs/" + f.org.ID + "/pii-policy"
	f.write(t, "PUT", orgPath, f.orgAdmin, map[string]any{"enabled": true}, 200)
	if _, err := f.database.SQL().ExecContext(t.Context(), "UPDATE pii_policies SET terms_encrypted = 'broken'"); err != nil {
		t.Fatalf("break policy: %v", err)
	}
	f.write(t, "PUT", orgPath, f.orgAdmin, map[string]any{"enabled": true}, 200)

	events := f.events(t)
	if len(events) != 2 {
		t.Fatalf("events = %+v", events)
	}
	if c := change(t, events[1]); c.Direction != "unknown" || c.RevisionBefore != "unreadable" || !strings.HasSuffix(c.RevisionAfter, ".2") {
		t.Errorf("change = %s", events[1].Description)
	}
}

// Without the audit logger, which only a license with audit_logs starts, a
// policy write leaves no entry.
func TestPIIAudit_NoEntryWithoutAuditLogging(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "TestPIIAudit_NoEntryWithoutAuditLogging", true, true)
	orgPath := "/api/v1/orgs/" + f.org.ID + "/pii-policy"
	if status, _, raw := f.call(t, "PUT", orgPath, f.orgAdmin, map[string]any{"enabled": true}); status != 200 {
		t.Fatalf("put = %d: %s", status, raw)
	}
	if status, _, raw := f.call(t, "DELETE", orgPath, f.orgAdmin, nil); status != 204 {
		t.Fatalf("delete = %d: %s", status, raw)
	}
	res, err := audit.Query(t.Context(), f.database, audit.QueryParams{Limit: 10})
	if err != nil || len(res.Events) != 0 {
		t.Errorf("events = %+v, err = %v", res.Events, err)
	}
}

// Records written under a license stay readable after it ends.
func TestListAuditLogs_ReadableWithoutLicense(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "TestListAuditLogs_ReadableWithoutLicense", false, true)
	logger := audit.NewLogger(f.database, config.AuditConfig{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	logger.Start()
	logger.Log(audit.Event{Timestamp: time.Now().UTC(), OrgID: f.org.ID, ActorType: "user", Action: "update", ResourceType: audit.ResourcePIIPolicy})
	logger.Stop()

	req := httptest.NewRequest("GET", "/api/v1/audit-logs", nil)
	req.Header.Set("Authorization", "Bearer "+f.orgAdmin)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	var out struct {
		Data []struct {
			ResourceType string `json:"resource_type"`
		} `json:"data"`
		Recording *bool `json:"recording"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 {
		t.Fatalf("status = %d, err = %v", resp.StatusCode, err)
	}
	if len(out.Data) != 1 || out.Data[0].ResourceType != audit.ResourcePIIPolicy {
		t.Errorf("data = %+v", out.Data)
	}
	if out.Recording == nil || *out.Recording {
		t.Errorf("recording = %v, want false without an audit logger", out.Recording)
	}
}

// The direction of a team change follows the filter switch: nothing below a
// team inherits its settings.
func TestPIIAudit_TeamDirection(t *testing.T) {
	t.Parallel()
	type write struct {
		method, direction string
		body              map[string]any
	}
	strict := []map[string]string{{"term": "Zylkorp Holding", "type": "CUSTOM"}}
	for _, tc := range []struct {
		name     string
		globalOn bool
		writes   []write
	}{
		{"global off", false, []write{
			{"PUT", "none", map[string]any{"always_mask": strict}},
			{"PUT", "none", map[string]any{"rules": map[string]any{"ip_addresses": true}}},
			{"PUT", "tightened", map[string]any{"enabled": true}},
			{"PUT", "tightened", map[string]any{"enabled": true, "always_mask": strict}},
			// Off again, although the write also adds a rule family.
			{"PUT", "loosened", map[string]any{"always_mask": strict, "rules": map[string]any{"ip_addresses": true}}},
			{"PUT", "tightened", map[string]any{"enabled": true}},
			{"DELETE", "loosened", nil},
		}},
		{"global on", true, []write{
			{"PUT", "tightened", map[string]any{"always_mask": strict}},
			{"PUT", "none", map[string]any{"enabled": true, "always_mask": strict}},
			{"PUT", "loosened", map[string]any{"enabled": true}},
			{"PUT", "tightened", map[string]any{"rules": map[string]any{"ip_addresses": true}}},
			{"DELETE", "loosened", nil},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAuditedPIIFixtureWith(t, "TestPIIAudit_TeamDirection-"+strings.ReplaceAll(tc.name, " ", "-"), tc.globalOn)
			path := "/api/v1/teams/" + f.team.ID + "/pii-policy"
			for _, w := range tc.writes {
				status, body := 200, any(w.body)
				if w.method == "DELETE" {
					status, body = 204, nil
				}
				f.write(t, w.method, path, f.orgAdmin, body, status)
			}
			events := f.events(t)
			if len(events) != len(tc.writes) {
				t.Fatalf("events = %+v", events)
			}
			for i, w := range tc.writes {
				if got := string(change(t, events[i]).Direction); got != w.direction {
					t.Errorf("write %d: direction = %q, want %q: %s", i+1, got, w.direction, events[i].Description)
				}
			}
		})
	}
}

// An organization policy counts with all its settings, also while the filter is
// off, because teams can switch it on and inherit them.
func TestPIIAudit_OrgDirectionWhileFilterIsOff(t *testing.T) {
	t.Parallel()
	f := newAuditedPIIFixtureWith(t, "TestPIIAudit_OrgDirectionWhileFilterIsOff", false)
	path := "/api/v1/orgs/" + f.org.ID + "/pii-policy"
	f.write(t, "PUT", path, f.orgAdmin, map[string]any{"never_mask": []string{"Quibblewick"}}, 200)
	events := f.events(t)
	if len(events) != 1 || change(t, events[0]).Direction != "loosened" {
		t.Errorf("events = %+v", events)
	}
}

// When only the organization policy cannot be read, the entry of a team delete
// keeps the revisions and field changes and leaves the direction open.
func TestPIIAudit_TeamDeleteWithUnreadableOrgPolicy(t *testing.T) {
	t.Parallel()
	f := newAuditedPIIFixture(t, "TestPIIAudit_TeamDeleteWithUnreadableOrgPolicy")
	f.write(t, "PUT", "/api/v1/orgs/"+f.org.ID+"/pii-policy", f.orgAdmin, map[string]any{"enabled": true}, 200)
	teamPath := "/api/v1/teams/" + f.team.ID + "/pii-policy"
	f.write(t, "PUT", teamPath, f.teamAdmin, map[string]any{"rules": map[string]any{"ip_addresses": true}}, 200)
	if _, err := f.database.SQL().ExecContext(t.Context(), "UPDATE pii_policies SET terms_encrypted = 'broken' WHERE scope = 'org'"); err != nil {
		t.Fatalf("break policy: %v", err)
	}
	f.write(t, "DELETE", teamPath, f.orgAdmin, nil, 204)

	events := f.events(t)
	if len(events) != 3 {
		t.Fatalf("events = %+v", events)
	}
	c := change(t, events[2])
	if c.Direction != "unknown" || c.RevisionBefore != change(t, events[1]).RevisionAfter || c.RevisionAfter != "none" ||
		c.Rules == nil || c.Rules.IPAddresses == nil {
		t.Errorf("change = %s", events[2].Description)
	}
}

// The entry belongs to the organization of the policy, not to the one of the
// caller, and an organization admin cannot read another organization's entries
// by naming it.
func TestPIIAudit_OtherOrganization(t *testing.T) {
	t.Parallel()
	f := newAuditedPIIFixture(t, "TestPIIAudit_OtherOrganization")
	f.write(t, "PUT", "/api/v1/orgs/"+f.other.ID+"/pii-policy", f.sysAdmin, map[string]any{"enabled": true}, 200)
	f.logger.Stop()
	f.stopped = true

	list := func(token, orgID string) (entries []string, recording bool) {
		t.Helper()
		status, _, raw := f.call(t, "GET", "/api/v1/audit-logs?org_id="+orgID, token, nil)
		var out struct {
			Data []struct {
				OrgID      string `json:"org_id"`
				ResourceID string `json:"resource_id"`
			} `json:"data"`
			Recording bool `json:"recording"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil || status != 200 {
			t.Fatalf("list = %d %s: %v", status, raw, err)
		}
		for _, e := range out.Data {
			entries = append(entries, e.OrgID+"/"+e.ResourceID)
		}
		return entries, out.Recording
	}

	entries, recording := list(f.sysAdmin, f.other.ID)
	if !slices.Equal(entries, []string{f.other.ID + "/" + f.other.ID}) || !recording {
		t.Errorf("entries of the other org = %v, recording %v", entries, recording)
	}
	if entries, _ := list(f.orgAdmin, f.other.ID); len(entries) != 0 {
		t.Errorf("org admin reads another organization: %v", entries)
	}
}
