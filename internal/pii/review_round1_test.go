package pii

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
)

// assertSpans checks the exact "TYPE:value" list Find returns.
func assertSpans(t *testing.T, d Detector, text string, want ...string) {
	t.Helper()
	got := spanTexts(t, d, text)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("text %.80q: got %v, want %v", text, got, want)
	}
}

// The limits of TestAdversarial_ManyMatchesStayFast.
const (
	// growth is how much longer the large input is than the small one. Linear
	// work then takes 8 times as long and quadratic work 64 times.
	growth = 8
	// maxGrowthRatio is the largest accepted ratio of the two times. Measured
	// with -race on the combinations above judgedAbove, the linear code gives
	// a median of 8 to 10 and at most 14 on an idle machine and 15 on a loaded
	// one. Making a single step of a detector quadratic gives 31 to 79.
	maxGrowthRatio = 21
	// judgedAbove is the time the large input must take before the ratio
	// says anything. Below it the two times can be a few milliseconds or less,
	// where one scheduler time slice or GC pause decides the ratio. Quadratic
	// work does not stay below it: with -race every large input that failed on
	// a step made quadratic took more than 1 s.
	judgedAbove = 50 * time.Millisecond
	// detectRuns is how many runs a time is the minimum of.
	detectRuns = 3
)

// detectTime returns how long calls consecutive runs of d over text take.
func detectTime(t *testing.T, d Detector, text string, calls int) time.Duration {
	t.Helper()
	start := time.Now()
	for range calls {
		if _, err := d.Find(text); err != nil {
			t.Fatal(err)
		}
	}
	return time.Since(start)
}

// TestAdversarial_ManyMatchesStayFast catches quadratic behavior on inputs
// built to produce very many matches. It compares the time for n/8 units with
// the time for n units and fails when the large input is both slow enough to
// be measurable (judgedAbove) and more than maxGrowthRatio times as slow as
// the small one. A combination that stays below judgedAbove, such as the rules
// detector on a text without any candidate, either did not reach a step whose
// cost grows with the number of matches or did too little work there to be
// measured.
//
// The test is not parallel, so no other test of this package runs while it
// measures.
func TestAdversarial_ManyMatchesStayFast(t *testing.T) {
	rules := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	names := newTestNames(t, largePacks...)
	detectors := map[string]Detector{"rules": rules, "names": names}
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
	for name, u := range units {
		small := strings.Repeat(u.unit, u.n/growth)
		large := strings.Repeat(u.unit, u.n)
		for dn, d := range detectors {
			// growth runs of the small input do as much linear work as one
			// run of the large one, so both measurements last about equally
			// long and get a like share of CPU time and garbage collection.
			ts := detectTime(t, d, small, growth) / growth
			limit := max(judgedAbove, maxGrowthRatio*ts)
			// The large time is the minimum of up to detectRuns runs. Once a
			// run is within the limit, further ones cannot change the verdict.
			tl := detectTime(t, d, large, 1)
			for i := 1; i < detectRuns && tl > limit; i++ {
				tl = min(tl, detectTime(t, d, large, 1))
			}
			if tl > limit {
				t.Errorf("%s/%s: %dx the input took %.1fx the time (%v -> %v), want about %dx",
					name, dn, growth, float64(tl)/float64(ts), ts, tl, growth)
			}
		}
	}
}

func BenchmarkAdversarialEmails(b *testing.B) {
	rules, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true})
	if err != nil {
		b.Fatal(err)
	}
	benchDetector(b, rules, strings.Repeat("a@b.co ", 100_000))
}

func BenchmarkAdversarialEmailsAndTitles(b *testing.B) {
	names, err := NewNameDetector(nil)
	if err != nil {
		b.Fatal(err)
	}
	benchDetector(b, names, strings.Repeat("a@b.co Mr Smith\n", 50_000))
}

func TestGermanIDCard_OfficialSpecimens(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true})
	assertSpans(t, d, "Personalausweis LZ6311T47 liegt vor", "DE_ID_CARD:LZ6311T47")
	assertSpans(t, d, "Reisepass C26311T47 liegt vor", "DE_PASSPORT:C26311T47")
	// MRZ form: nine character number plus check digit.
	assertSpans(t, d, "IDD<<L01X00T471<<<", "DE_ID_CARD:L01X00T471")
	assertSpans(t, d, "passport number L898902C36", "DE_PASSPORT:L898902C36")
	assertSpans(t, d, "Ausweis LZ6311T475", "DE_ID_CARD:LZ6311T475")
	// A wrong check digit in the ten character form is no match.
	assertSpans(t, d, "L01X00T479")
	// Without any cue a bare serial is not reported.
	assertSpans(t, d, "Code LZ6311T47 gebucht")
}

func TestElsterTaxNumber_StateCodes(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true})
	assertSpans(t, d, "Steuernummer: 2893081508152", "DE_TAX_NUMBER:2893081508152")
	for _, p := range []string{"1181508150123", "2181508150123", "2681508150123", "3081508150123", "4081508150123", "5181508150123", "9181508150123", "3281508150123"} {
		assertSpans(t, d, "Steuernummer "+p, "DE_TAX_NUMBER:"+p)
	}
	assertSpans(t, d, "Steuernummer 1700000000000")
}

func TestLongEmailFullyMasked(t *testing.T) {
	d := newTestRules(t, RulesOptions{})
	local := strings.Repeat("a", 64)
	domain := strings.Repeat(strings.Repeat("d", 60)+".", 4) + "com"
	email := local + "@" + domain
	assertSpans(t, d, "Mail an "+email+" bitte", "EMAIL:"+email)
}

func TestCardPolicy(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true})
	assertSpans(t, d, "Karte 4111 1111 1111 1112 offen", "CREDIT_CARD:4111 1111 1111 1112")
	assertSpans(t, d, "Karte 3782 822463 10006 offen", "CREDIT_CARD:3782 822463 10006")
	assertSpans(t, d, "Nr 4111111111111112 offen")
	assertSpans(t, d, "Kreditkarte 4111111111111112", "CREDIT_CARD:4111111111111112")
	assertSpans(t, d, "Karte 4111 1111 1111 1111 123 CVV", "CREDIT_CARD:4111 1111 1111 1111")
	// UATP numbers start with 1.
	assertSpans(t, d, "Karte 135436789012345 ok", "CREDIT_CARD:135436789012345")
}

func TestCapitalNamesAfterStrongCue(t *testing.T) {
	d := newTestNames(t)
	assertSpans(t, d, "Ansprechpartner: ANNA MÜLLER", "NAME:ANNA MÜLLER")
	assertSpans(t, d, "Contact person: JOHN SMITH", "NAME:JOHN SMITH")
	assertSpans(t, d, "Name: ANNA MÜLLER")
	assertSpans(t, d, "Das ist ANNA MÜLLER hier")
}

func TestShortTitleAcronyms(t *testing.T) {
	d := newTestNames(t, largePacks...)
	assertSpans(t, d, "Wir nutzen MS SQL Server im Rechenzentrum.")
	assertSpans(t, d, "Die HR API liefert Daten.")
	assertSpans(t, d, "Bitte MS Kowalski anrufen.", "NAME:Kowalski")
	assertSpans(t, d, "Mr Brown ist da.", "NAME:Brown")
	assertSpans(t, d, "Hr. Okonkwo ist da.", "NAME:Okonkwo")
}

func TestIPEdgeCases(t *testing.T) {
	d := newTestRules(t, RulesOptions{IPAddresses: true})
	assertSpans(t, d, `[assembly: AssemblyVersion("1.2.3.4")]`)
	assertSpans(t, d, `{"version": "2.4.1.3"}`)
	assertSpans(t, d, "call A::B and std::vector now")
	assertSpans(t, d, "NAT64 64:ff9b::192.0.2.1 here", "IP_ADDRESS:64:ff9b::192.0.2.1")
	assertSpans(t, d, "Gateway 10.0.0.5 down", "IP_ADDRESS:10.0.0.5")
	assertSpans(t, d, "service ClusterIP 10.96.12.5 none")
	assertSpans(t, d, "Server 8.8.8.8 antwortet", "IP_ADDRESS:8.8.8.8")
}

func TestPhoneNotInReferenceCodes(t *testing.T) {
	d := newTestRules(t, RulesOptions{})
	assertSpans(t, d, "Ticket REF-2024-0815-001 offen")
	assertSpans(t, d, "Rufen Sie 0170-1234567 an", "PHONE:0170-1234567")
}

func TestPlzValidShortInput(t *testing.T) {
	if plzValid("1") != validFail || plzValid("") != validFail {
		t.Error("short input must fail validation")
	}
}

func TestNameAcrossChunkSeam(t *testing.T) {
	d := newTestNames(t, largePacks...)
	prefix := strings.Repeat("a ", (nameChunkBytes-5)/2) + "a"
	for len(prefix) < nameChunkBytes-5 {
		prefix += "a"
	}
	prefix = prefix[:nameChunkBytes-5-1] + " "
	text := prefix + "Jens Schwarzkopf hat angerufen. " + strings.Repeat("b ", 100) + " Schwarzkopf"
	got := spanTexts(t, d, text)
	if !containsAll(got, "NAME:Jens Schwarzkopf") {
		t.Errorf("name across the seam not found: %v", got)
	}
}

// TestDefaultsCoverLegacyDetections verifies that the default configuration
// (rules and name rules, no packs) detects everything the legacy patterns
// detected, except the documented cases: a bare number that fails its check
// digit and has no cue word, and a phone number match that was cut out of a
// longer digit run.
func TestDefaultsCoverLegacyDetections(t *testing.T) {
	legacy, err := NewRegexDetector(DefaultPatterns())
	if err != nil {
		t.Fatal(err)
	}
	rules := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true})
	names := newTestNames(t)
	defaults := []Detector{rules, names}

	texts := []string{
		"Mail an max.mustermann@example.com und IBAN DE89370400440532013000 bitte",
		"Karte 4111111111111111, Steuer-ID 86095742719, Tel +49170 1234567 oder 030 12345678",
		"Kontakt: erika@example.org, 0170-1234567, DE02120300000000202051",
	}
	for _, s := range loadEvalCorpus(t) {
		texts = append(texts, s.Text)
	}
	for _, text := range texts {
		covered := pipelineSpans(t, defaults, text)
		spans, err := legacy.Find(text)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range spans {
			if overlapsAny(covered, l) || legacyExclusion(text, l) {
				continue
			}
			t.Errorf("legacy %s %q is not detected by the defaults in %.100q", l.Type, text[l.Start:l.End], text)
		}
	}
}

func overlapsAny(spans []Span, s Span) bool {
	for _, o := range spans {
		if o.Start < s.End && s.Start < o.End {
			return true
		}
	}
	return false
}

// legacyExclusion reports whether the legacy span is one the defaults drop on
// purpose.
func legacyExclusion(text string, s Span) bool {
	v := text[s.Start:s.End]
	switch s.Type {
	case "CREDIT_CARD":
		return cardBareValidation(v) != validPass
	case "TAX_ID":
		return taxIDValid(v) != validPass
	case "PHONE":
		return !phoneStandsAlone(text, s.Start, s.End)
	}
	return false
}

func TestCorePacksLoad(t *testing.T) {
	for _, path := range corePackPaths {
		f, err := embeddedPacks.Open(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		g, err := parseEmbeddedPack(f, path, path)
		if cerr := f.Close(); cerr != nil {
			t.Fatalf("close %s: %v", path, cerr)
		}
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		if g.Role != RoleFirstName || !g.RulesOnly || len(g.Terms)+len(g.CollidingTerms) < 300 {
			t.Errorf("%s: role %q rulesOnly %v terms %d", path, g.Role, g.RulesOnly, len(g.Terms)+len(g.CollidingTerms))
		}
	}
	d, err := NewNameDetector(nil)
	if err != nil {
		t.Fatalf("NewNameDetector: %v", err)
	}
	if d.core.empty() {
		t.Error("core lexicon is empty")
	}
}

// TestIPScanEquivalence checks the windowed IPv4 scan against a whole-text
// run of the same expression and filter, and the span contract of all IPs.
func TestIPScanEquivalence(t *testing.T) {
	d := newTestRules(t, RulesOptions{IPAddresses: true})
	rng := rand.New(rand.NewSource(5))
	alpha := []rune("0123456789.....: abcdefABCDEF\nv")
	for iter := 0; iter < 8000; iter++ {
		var sb strings.Builder
		for i := 0; i < rng.Intn(80); i++ {
			sb.WriteRune(alpha[rng.Intn(len(alpha))])
		}
		text := sb.String()
		got, err := d.Find(text)
		if err != nil {
			t.Fatal(err)
		}
		checkSpans(t, "ip", text, got)
		var want []candidate
		for _, loc := range ipv4Re.FindAllStringIndex(text, -1) {
			want = appendIPv4(want, text, loc[0], loc[1], 0)
		}
		want = appendIPv6Candidates(want, text, 0)
		var wantSpans []Span
		if len(want) > 0 {
			wantSpans = resolveCandidates(want, len(text))
		}
		if fmt.Sprint(got) != fmt.Sprint(wantSpans) {
			t.Fatalf("text %q:\n windowed %v\n whole    %v", text, got, wantSpans)
		}
	}
}

func TestIsNameBased(t *testing.T) {
	rules := newTestRules(t, RulesOptions{})
	names := newTestNames(t)
	gaz, err := LoadGazetteerDetector(config.PIIGazetteerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	regex, err := NewRegexDetector(DefaultPatterns())
	if err != nil {
		t.Fatal(err)
	}
	for d, want := range map[Detector]bool{rules: false, regex: false, names: true, gaz: true} {
		if got := IsNameBased(d); got != want {
			t.Errorf("IsNameBased(%T) = %v, want %v", d, got, want)
		}
	}
}
