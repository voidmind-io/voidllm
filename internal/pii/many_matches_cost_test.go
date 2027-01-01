package pii_test

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii"
)

// The limits of TestAdversarial_ManyMatchesStayFast.
const (
	// growth is how much longer the large input is than the small one. Linear
	// work then takes about 8 times as long and quadratic work 64 times.
	growth = 8
	// maxGrowthRatio is the largest accepted ratio of the two times. Measured
	// with -race on a 24 core amd64 machine, the combinations above judgedAbove
	// give a median of 8 to 9 and at most 9 on an idle machine, and at most 11
	// on a loaded one. The rules detector on "emails" and "emails+titles" gives
	// a median of about 14, at most 16 idle and 19 loaded, with a large input
	// of at most 29 ms: its cost per unit is higher at the large size than at
	// the small one, but does not keep rising beyond it. Making a single step
	// of a detector quadratic gave 33 to 61.
	maxGrowthRatio = 21
	// judgedAbove is the CPU time the large input must take before the ratio
	// says anything. Below it the two times can be a few milliseconds or less,
	// where one GC cycle decides the ratio. Quadratic work does not stay below
	// it: with -race every large input that failed on a step made quadratic
	// took more than 600 ms.
	judgedAbove = 50 * time.Millisecond
	// detectRuns is how often the large input is measured at most.
	detectRuns = 3
)

// detectCost returns the CPU time of calls consecutive runs of d over text.
func detectCost(t *testing.T, d pii.Detector, text string, calls int) time.Duration {
	t.Helper()
	return measureCost(t, func() {
		for range calls {
			if _, err := d.Find(text); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// TestAdversarial_ManyMatchesStayFast catches quadratic behavior on inputs
// built to produce very many matches. It compares the CPU time for n/8 units
// with the CPU time for n units and fails when the large input is both slow
// enough to be measurable (judgedAbove) and more than maxGrowthRatio times as
// slow as the small one. A combination that stays below judgedAbove, such as
// the rules detector on a text without any candidate, either did not reach a
// step whose cost grows with the number of matches or did too little work there
// to be measured.
//
// The test is not parallel, so no other test of this package runs while it
// measures. It also runs on one processor: the CPU time covers the whole
// process, and with several processors the idle ones take part in garbage
// collection, which adds an uneven amount of CPU time to a measurement.
func TestAdversarial_ManyMatchesStayFast(t *testing.T) {
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	if err != nil {
		t.Fatal(err)
	}
	packs, err := pii.LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: pii.LargePacks})
	if err != nil {
		t.Fatal(err)
	}
	names, err := pii.NewNameDetector(packs.Lexicon())
	if err != nil {
		t.Fatal(err)
	}
	detectors := map[string]pii.Detector{"rules": rules, "names": names}
	units := map[string]struct {
		unit string
		n    int
	}{
		"emails":        {"a@b.co ", 12_000},
		"emails+titles": {"a@b.co Mr Smith\n", 12_000},
		"numbers":       {"10115 ", 12_000},
		"ips":           {"8.8.8.8 ", 24_000},
		"titles":        {"Dr ", 16_000},
		"title mix":     {"Herr Dr. Prof. ", 8_000},
		"cards":         {"4111111111111111 ", 24_000},
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for name, u := range units {
		small := strings.Repeat(u.unit, u.n/growth)
		large := strings.Repeat(u.unit, u.n)
		for dn, d := range detectors {
			// growth runs of the small input do as much linear work as one
			// run of the large one, so both measurements last about equally
			// long and get a like share of garbage collection.
			ts := detectCost(t, d, small, growth) / growth
			limit := max(judgedAbove, maxGrowthRatio*ts)
			// The large time is the minimum of up to detectRuns runs. Once a
			// run is within the limit, further ones cannot change the verdict.
			tl := detectCost(t, d, large, 1)
			for i := 1; i < detectRuns && tl > limit; i++ {
				tl = min(tl, detectCost(t, d, large, 1))
			}
			t.Logf("%s/%s: small %v, large %v, ratio %.1f", name, dn, ts, tl, float64(tl)/float64(ts))
			if tl > limit {
				t.Errorf("%s/%s: %dx the input took %.1fx the CPU time (%v -> %v), want about %dx",
					name, dn, growth, float64(tl)/float64(ts), ts, tl, growth)
			}
		}
	}
}
