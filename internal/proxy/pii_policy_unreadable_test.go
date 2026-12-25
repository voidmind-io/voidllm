package proxy

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

func unreadableEntry(id, orgID, teamID string) piipolicy.Entry {
	e := entry(orgID, teamID, piipolicy.Policy{}, 1)
	e.ID, e.Unreadable = id, true
	return e
}

// status posts a chat request and returns the status code.
func (r *policyRig) status(t *testing.T, rawKey string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody("ext-model", "hallo")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+rawKey)
	resp, err := r.app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close body: %v", err)
	}
	return resp.StatusCode
}

// TestPIIPolicy_UnreadableRefusesOnlyItsScope checks that an unreadable team
// row refuses that team, an unreadable organization row the organization and
// its teams, and nothing else, also with PII off globally.
func TestPIIPolicy_UnreadableRefusesOnlyItsScope(t *testing.T) {
	t.Parallel()
	rig := newPolicyRig(t, globalPolicy(false), proLicense(), []piipolicy.Entry{
		unreadableEntry("row-t", "o1", "t1"),
		unreadableEntry("row-o", "o2", ""),
		entry("o2", "t3", piipolicy.Policy{Enabled: policyBoolPtr(true)}, 1),
	})
	for _, tt := range []struct {
		org, team string
		want      int
	}{
		{"o1", "t1", http.StatusUnprocessableEntity},
		{"o1", "t2", http.StatusOK},
		{"o1", "", http.StatusOK},
		{"o2", "", http.StatusUnprocessableEntity},
		{"o2", "t3", http.StatusUnprocessableEntity},
		{"o2", "t4", http.StatusUnprocessableEntity},
		{"o3", "", http.StatusOK},
	} {
		before := atomic.LoadInt32(rig.calls)
		if got := rig.status(t, rig.key(t, tt.org, tt.team)); got != tt.want {
			t.Errorf("%s/%s: status %d, want %d", tt.org, tt.team, got, tt.want)
		}
		if tt.want != http.StatusOK && atomic.LoadInt32(rig.calls) != before {
			t.Errorf("%s/%s: a refused request reached the upstream", tt.org, tt.team)
		}
	}

	rep := rig.h.PIIPolicies.Enforcement("o2")
	if !rep.OrgUnreadable || rep.Org != nil || len(rep.Teams) != 0 {
		t.Errorf("enforcement o2 = %+v", rep)
	}
	if rep = rig.h.PIIPolicies.Enforcement("o1"); rep.OrgUnreadable || len(rep.UnreadableTeams) != 1 || rep.UnreadableTeams[0] != "t1" {
		t.Errorf("enforcement o1 = %+v", rep)
	}
}

// Every reload reads the same row again; it is named once, by ids.
func TestPIIPolicyCache_LogsUnreadableRowsOnce(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	c := NewPIIPolicyCache(globalPolicy(false))
	c.Log = slog.New(slog.NewTextHandler(&logs, nil))
	entries := []piipolicy.Entry{unreadableEntry("row-1", "o1", "t1")}
	c.Load(entries)
	c.Load(entries)
	if got := logs.String(); strings.Count(got, "policy_id=row-1") != 1 || !strings.Contains(got, "org_id=o1") || !strings.Contains(got, "team_id=t1") {
		t.Errorf("log = %q", got)
	}
}
