package pii_test

// The cost of anonymizing and restoring grows linearly with the size of the
// text, also for text that is escaped or built to be expensive. 256 KiB is
// compared with 1 MiB instead of a fixed time limit (smaller sizes with the race
// detector, which slows the detectors down about tenfold).

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii"
)

// repeated returns unit repeated up to about size bytes.
func repeated(unit string, size int) string {
	return strings.Repeat(unit, max(1, size/len(unit)))
}

var costShapes = []struct {
	name string
	text func(size int) string
}{
	{"plain prose with values", func(n int) string {
		return repeated("Frau Brinkhorst, mail jens.quell@rpsf.de, IBAN DE89370400440532013000 und weiter im Text. ", n)
	}},
	{"escaped log lines with values", func(n int) string {
		return repeated(`{\"user\":\"J\u00fcrgen M\u00fcllerhain\",\"tel\":\"0171 2345678\"}\n`, n)
	}},
	{"escapes without values", func(n int) string { return repeated(`abc\ndef\tghi\u00fc `, n) }},
	{"only backslashes", func(n int) string { return repeated(`\`, n) }},
	{"backslash pairs", func(n int) string { return repeated(`\\`, n) }},
	{"escape every word", func(n int) string { return repeated(`a\n`, n) }},
	{"unterminated unicode escapes", func(n int) string { return repeated(`\u00`, n) }},
	{"lone surrogates", func(n int) string { return repeated(`\ud800`, n) }},
	{"seven levels", func(n int) string { return repeated(strings.Repeat(`\`, 64)+"n x ", n) }},
	{"one word with escapes", func(n int) string { return repeated(`4111\/`, n) }},
	{"values and escapes without spaces", func(n int) string { return repeated(`a.b@rpsf.de\n`, n) }},
	{"one name next to many escapes", func(n int) string { return "Herr Kowalzik. " + repeated(`Kowalzik\n `, n) }},
	{"sparse escapes", func(n int) string { return repeated(strings.Repeat("wort ", 200)+`\u00fc `, n) }},
	{"digits and at signs", func(n int) string { return repeated(`0171 0171@@..\n`, n) }},
	{"cue words", func(n int) string { return repeated(`PLZ IBAN Karte SVNR 12345\n`, n) }},
	{"one long local part", func(n int) string { return repeated("a\u00e4", n) + "@rpsf.de" }},
	{"one long domain of dots", func(n int) string { return "a@" + repeated("bb.\u00e4\u00e4.", n) }},
	{"many at signs", func(n int) string { return repeated("\u00e4@", n) }},
	{"chained addresses", func(n int) string { return repeated("a@bb.de", n) }},
	{"a long word and many full stops", func(n int) string { return repeated("\u00e4", n/2) + repeated(".", n/2) }},
	{"long runs between at signs", func(n int) string { return repeated(strings.Repeat("\u00e4", 500)+"@"+strings.Repeat(".", 500), n) }},
}

func costEngine(t *testing.T) *pii.Engine {
	t.Helper()
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	if err != nil {
		t.Fatal(err)
	}
	names, err := pii.NewNameDetector(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pii.NewEngine([]byte("cost-test-secret-32-bytes-000000"), []pii.Detector{rules, names})
}

// costRuns is how often the large size is measured at most.
const costRuns = 3

// measureCost returns the CPU time of one run. CPU time covers the whole
// process, so the cost tests must not run in parallel with other tests. The
// collection before the run keeps earlier garbage out of the measurement.
func measureCost(t *testing.T, run func()) time.Duration {
	t.Helper()
	runtime.GC()
	start := cpuTime(t)
	run()
	return cpuTime(t) - start
}

// checkLinear fails when the large run costs far more than four times the small
// one. The shortest run of each size counts, which leaves out most of the noise.
// The small size runs twice. The large one is repeated only while it would fail
// the test, so no single run of it can do that. Runs too short to measure are
// not judged.
func checkLinear(t *testing.T, smallRun, largeRun func()) {
	t.Helper()
	small := min(measureCost(t, smallRun), measureCost(t, smallRun))
	tooCostly := func(large time.Duration) bool {
		return large > 40*time.Millisecond && large > 10*max(small, time.Millisecond)
	}
	large := measureCost(t, largeRun)
	for i := 1; i < costRuns && tooCostly(large); i++ {
		large = min(large, measureCost(t, largeRun))
	}
	t.Logf("quarter size %v, full size %v, ratio %.1f", small, large, float64(large)/float64(small))
	if tooCostly(large) {
		t.Errorf("full size takes %v, a quarter %v: the cost does not grow linearly", large, small)
	}
}

// scanGrowth measures the shapes first to last of costShapes one after the
// other: parallel runs would disturb the measurement.
func scanGrowth(t *testing.T, first, last int) {
	t.Helper()
	engine := costEngine(t)
	for _, shape := range costShapes[first:last] {
		t.Run(shape.name, func(t *testing.T) {
			measure := func(size int) func() {
				body, err := json.Marshal(object{"model": "m", "messages": []any{object{"role": "user", "content": shape.text(size)}}})
				if err != nil {
					t.Fatal(err)
				}
				return func() {
					// A refusal is a result too; only its cost counts here.
					if _, err := engine.NewFilter("o").AnonymizeJSON(body); err != nil {
						t.Logf("refused: %v", err)
					}
				}
			}
			checkLinear(t, measure(costLarge/4), measure(costLarge))
		})
	}
}

// The groups keep each test short.
func TestScan_CostGrowthText(t *testing.T)         { scanGrowth(t, 0, 3) }
func TestScan_CostGrowthPathological(t *testing.T) { scanGrowth(t, 3, 10) }
func TestScan_CostGrowthDense(t *testing.T)        { scanGrowth(t, 10, 13) }
func TestScan_CostGrowthNumbers(t *testing.T)      { scanGrowth(t, 13, 15) }
func TestScan_CostGrowthAddresses(t *testing.T)    { scanGrowth(t, 15, len(costShapes)) }

func TestRestore_CostGrowthChat(t *testing.T)     { restoreGrowth(t, 0, 3) }
func TestRestore_CostGrowthMessages(t *testing.T) { restoreGrowth(t, 3, 5) }
func TestRestore_CostGrowthResponses(t *testing.T) {
	restoreGrowth(t, 5, len(streamCases()))
}

// restoreGrowth measures the stream cases first to last one after the other.
func restoreGrowth(t *testing.T, first, last int) {
	t.Helper()
	f := newRestoreFixture(t)
	for _, c := range streamCases()[first:last] {
		t.Run(c.name, func(t *testing.T) {
			measure := func(fragments int) func() {
				frags := make([]string, fragments)
				for i := range frags {
					frags[i] = " x " + f.pseudo[i%len(f.pseudo)][:17]
					if i%2 == 1 {
						frags[i] = f.pseudo[(i-1)%len(f.pseudo)][17:] + " y P"
					}
				}
				if c.args {
					frags[0] = `{"a":"` + frags[0]
					frags[len(frags)-1] += `"}`
				}
				events := c.events(t, frags)
				return func() {
					r := c.new(f.filter)
					for _, e := range events {
						for _, line := range [][]byte{[]byte("data: " + e), {}} {
							_, terminal, err := r.Push(line)
							if err != nil {
								t.Fatal(err)
							}
							if terminal {
								return
							}
						}
					}
				}
			}
			checkLinear(t, measure(costFragments/4), measure(costFragments))
		})
	}
}
