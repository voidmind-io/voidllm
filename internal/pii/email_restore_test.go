package pii_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii"
)

// TestRestore_EmailsOfOtherScripts streams an answer that holds the pseudonyms
// of such addresses, cut at every position.
func TestRestore_EmailsOfOtherScripts(t *testing.T) {
	t.Parallel()
	rules, err := pii.NewRulesDetector(pii.RulesOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f := pii.NewEngine([]byte("restore-test-secret-32-bytes-000"), []pii.Detector{rules}).NewFilter("o1")
	sent := "jo\u0308rg.m\u00fcller@example.com und jos\u00e9@m\u00fcller-bau.de"
	body := mustJSON(t, object{"model": "m", "messages": []any{object{"role": "user", "content": sent}}})
	out, err := f.AnonymizeJSON([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var req struct {
		Messages []struct{ Content string }
	}
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatal(err)
	}
	model := req.Messages[0].Content
	if strings.Contains(model, "@") || strings.Count(model, "PII_EM_") != 2 {
		t.Fatalf("went out as %q", model)
	}
	c := streamCases()[0]
	for cut := 1; cut < len(model); cut++ {
		events, err := run(t, c.new(f), c.events(t, []string{model[:cut], model[cut:]}))
		if err != nil {
			t.Fatalf("cut %d: %v", cut, err)
		}
		if got := c.got(t, events); got != sent {
			t.Fatalf("cut %d: %q, want %q", cut, got, sent)
		}
	}
}
