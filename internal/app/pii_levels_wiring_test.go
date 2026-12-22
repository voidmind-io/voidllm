package app

import (
	"net/http"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// TestPIIWiring_LowerLevelNeverUnmasks sends numbers that only the format-only
// detectors match and checks the upstream body, with the engine built as New
// builds it.
func TestPIIWiring_LowerLevelNeverUnmasks(t *testing.T) {
	t.Parallel()

	const (
		// A card shaped number that fails the Luhn check.
		card = "4111111111111112"
		// An eleven digit number that fails the tax id check.
		taxID = "12345678901"
	)
	yes, no := true, false
	turnOn := piipolicy.Policy{Rules: &piipolicy.RulesPolicy{Checksums: &yes, GermanIDs: &yes}}

	tests := []struct {
		name    string
		rules   config.PIIRulesConfig
		entries []piipolicy.Entry
		want    []string
		kept    []string
	}{
		{
			name:  "tax id without german_ids while checksums are on",
			rules: config.PIIRulesConfig{GermanIDs: &no},
			want:  []string{taxID},
			kept:  []string{card},
		},
		{
			name:  "organization turns the families on",
			rules: config.PIIRulesConfig{Checksums: &no, GermanIDs: &no},
			entries: []piipolicy.Entry{
				{OrgID: "org-1", Layer: piipolicy.Layer{Policy: turnOn, Version: 1}},
			},
			want: []string{card, taxID},
		},
		{
			name:  "team turns the families on",
			rules: config.PIIRulesConfig{Checksums: &no, GermanIDs: &no},
			entries: []piipolicy.Entry{
				{OrgID: "org-1", TeamID: "team-1", Layer: piipolicy.Layer{Policy: turnOn, Version: 1}},
			},
			want: []string{card, taxID},
		},
		{
			name: "validated recognizers alone when no level above is format-only",
			kept: []string{card},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a, up := newPIIPolicyApp(t, config.PIIConfig{Enabled: &yes, Rules: tc.rules}, tc.entries, true)
			key := issueTunnelTestKey(t, a, auth.KeyInfo{ID: "key-l", OrgID: "org-1", TeamID: "team-1", Role: "member"})
			status, _, body := previewRequest(t, a.proxyApp, "/v1/chat/completions", key,
				`{"model":"test-model","messages":[{"role":"user","content":"a `+card+` b `+taxID+` c"}]}`)
			if status != http.StatusOK {
				t.Fatalf("status = %d, body %s", status, body)
			}
			sent := up.last()
			for _, v := range tc.want {
				if strings.Contains(sent, v) {
					t.Errorf("upstream received %s: %s", v, sent)
				}
			}
			for _, v := range tc.kept {
				if !strings.Contains(sent, v) {
					t.Errorf("upstream lost %s: %s", v, sent)
				}
			}
		})
	}
}

// TestPIIWiring_LowerLevelNeverTurnsARefusalIntoForwarding sends reasoning the
// proxy can only forward verbatim or refuse. A team that adds IP detection must
// not get it forwarded, although the IP address overlaps the license plate the
// organization level matches.
func TestPIIWiring_LowerLevelNeverTurnsARefusalIntoForwarding(t *testing.T) {
	t.Parallel()

	yes := true
	addIPs := piipolicy.Entry{OrgID: "org-1", TeamID: "team-1", Layer: piipolicy.Layer{
		Policy: piipolicy.Policy{Rules: &piipolicy.RulesPolicy{IPAddresses: &yes}}, Version: 1,
	}}
	body := `{"model":"test-model","input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"Kennzeichen B AB 2001:db8::1"}]}]}`
	for name, entries := range map[string][]piipolicy.Entry{"organization": nil, "team": {addIPs}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a, up := newPIIPolicyApp(t, config.PIIConfig{Enabled: &yes}, entries, true)
			key := issueTunnelTestKey(t, a, auth.KeyInfo{ID: "key-r", OrgID: "org-1", TeamID: "team-1", Role: "member"})
			status, _, resp := previewRequest(t, a.proxyApp, "/v1/responses", key, body)
			if status != http.StatusUnprocessableEntity || up.last() != "" {
				t.Errorf("status = %d body %s, upstream %q, want 422 and nothing sent", status, resp, up.last())
			}
		})
	}
}
