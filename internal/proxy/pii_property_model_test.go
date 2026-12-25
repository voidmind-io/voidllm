package proxy

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii"
)

// modelOnlyNames are invented names the rules do not know; only the model
// helper reports them.
var modelOnlyNames = []string{"Qyra Vrombeck", "Xaverq Üblöwski", "Ðarnuq Zsófe", "Oyvrik Quellmann-Stör"}

// TestTextPositionsWithModel_Property is TestTextPositions_Property for values
// only the model detects: the helper must see them decoded, and must not be
// asked more often than for plain text.
func TestTextPositionsWithModel_Property(t *testing.T) {
	t.Parallel()

	rounds := propertyEnv(t, "PII_PROPERTY_MODEL_ROUNDS", 120)
	seed := uint64(propertyEnv(t, "PII_PROPERTY_SEED", 20261224))
	r := rand.New(rand.NewPCG(seed, 2))
	h := startNER(t, 3*time.Second, nil)
	lines := make([]string, len(modelOnlyNames))
	for i, n := range modelOnlyNames {
		lines[i] = "PERSON\t" + n + "\t0.95"
	}
	h.model.SetNames(t, lines...)
	rig := newSendRig(t, pii.NewEngine(piiTestSecret, propertyDetectors(t)).WithModel(h.svc, pii.ModelOptions{}))
	all := positions()

	var found findings
	cases, notPlain, moreTexts := 0, 0, 0
	for round := range rounds {
		p := all[round%len(all)]
		name := modelOnlyNames[r.IntN(len(modelOnlyNames))]
		before, after := pick(r, textBefore...), pick(r, textAfter...)
		plain := fmt.Sprintf("%s%s%s #%da", before, name, after, round)

		calls, texts := h.model.Calls(t), h.model.TextsSent(t)
		status, _, plainOut := rig.send(t, p, plain, false)
		if status == http.StatusUnprocessableEntity && acceptedOnlyByScanner(plain) {
			continue
		}
		if status != http.StatusOK || plainOut == nil {
			t.Fatalf("seed=%d round=%d %s: plain request status %d for %q", seed, round, p.name, status, plain)
		}
		plainCalls, plainTexts := h.model.Calls(t)-calls, h.model.TextsSent(t)-texts
		plainSpellings := spellings(t, plainOut)

		levels := r.IntN(4)
		share := []float64{0, 0.2, 1}[r.IntN(3)]
		value := name
		if share > 0 {
			value = spellEscaped(r, name, share)
		}
		escaped := serialize(r, fmt.Sprintf("%s%s%s #%db", before, value, after, round), levels)
		if r.IntN(2) == 0 {
			escaped = embed(r, escaped)
		}
		info := fmt.Sprintf("seed=%d round=%d pos=%s levels=%d share=%v\n    text=%q", seed, round, p.name, levels, share, escaped)

		calls, texts = h.model.Calls(t), h.model.TextsSent(t)
		status, sent, got := rig.send(t, p, escaped, r.IntN(4) == 0)
		if status == http.StatusUnprocessableEntity && acceptedOnlyByScanner(escaped) {
			continue
		}
		if status != http.StatusOK || got == nil {
			found.add(fmt.Sprintf("refused: %s status %d", p.name, status), info)
			continue
		}
		cases++
		if containsAny(plainSpellings, name) {
			notPlain++
			continue
		}
		gotSpellings := spellings(t, got)
		must := slices.DeleteFunc(fragments(name), func(f string) bool { return containsAny(plainSpellings, f) })
		if i := slices.IndexFunc(must, func(f string) bool { return containsAny(gotSpellings, f) }); i >= 0 {
			found.add("LEAK "+p.name, info+fmt.Sprintf("\n    piece=%q got=%s", must[i], got))
		}
		var a, b any
		if json.Unmarshal(sent, &a) != nil || json.Unmarshal(got, &b) != nil {
			t.Fatalf("provider body is not JSON: %s\n%s", info, got)
		}
		if _, ok := sameValue(a, b); !ok {
			found.add("changed outside the replaced values: "+p.name, info+fmt.Sprintf("\n    got=%s", got))
		}
		if n := h.model.Calls(t) - calls; n > plainCalls {
			found.add("more detect requests than for plain text: "+p.name, info+fmt.Sprintf("\n    %d, plain %d", n, plainCalls))
		}
		if h.model.TextsSent(t)-texts > plainTexts {
			moreTexts++
		}
	}
	t.Logf("seed=%d cases=%d detected=%d not-in-plain=%d requests-with-more-texts-than-plain=%d",
		seed, cases, cases-notPlain, notPlain, moreTexts)
	if (cases-notPlain)*4 < cases*3 {
		t.Errorf("only %d of %d names detected in plain text", cases-notPlain, cases)
	}
	found.report(t, 30)
}
