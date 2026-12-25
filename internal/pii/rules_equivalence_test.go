package pii

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// referenceExpr returns the plain regular expression that a scan optimization
// stands in for, so the optimized scans can be checked against a naive run of
// the original expressions over the whole text.
func referenceExpr(t *testing.T, p specPattern) string {
	t.Helper()
	switch p.scan {
	case scanDigitRun:
		return fmt.Sprintf(`\b\d{%d,%d}\b`, p.runMin, p.runMax)
	case scanToken:
		switch p.shapeKey {
		case "icao9":
			return `(?i)\b[CFGHJKLMNPRTVWXYZ][CFGHJKLMNPRTVWXYZ0-9]{8}\b`
		case "mrz":
			return fmt.Sprintf(`\b((?i:[CFGHJKLMNPRTVWXYZ][CFGHJKLMNPRTVWXYZ0-9]{8}[0-9]))[A-Z]{%d}<`, p.runMin-10)
		case "icao10":
			return `(?i)\b[CFGHJKLMNPRTVWXYZ][CFGHJKLMNPRTVWXYZ0-9]{8}[0-9]\b`
		case "tid":
			return `\bT\d{8}\b`
		case "rvnr":
			return `\b\d{8}[A-Z]\d{3}\b`
		case "kvnr":
			return `\b[A-Z]\d{9}\b`
		case "fs":
			return `\b[A-Z]{2}\d{8}[A-Z0-9]\b`
		}
		t.Fatalf("unknown token shape %q", p.shapeKey)
	case scanAnchored:
		return p.expr
	case scanWhole, scanWindows:
		return p.expr
	}
	t.Fatalf("unknown scan kind %d", p.scan)
	return ""
}

// referenceRegexps holds the compiled reference expressions, which are the
// same for every text.
var referenceRegexps sync.Map

// referenceRegexp compiles expr once.
func referenceRegexp(expr string) *regexp.Regexp {
	if re, ok := referenceRegexps.Load(expr); ok {
		return re.(*regexp.Regexp)
	}
	re, _ := referenceRegexps.LoadOrStore(expr, regexp.MustCompile(expr))
	return re.(*regexp.Regexp)
}

// referenceFind runs every recognizer naively over the whole text.
func referenceFind(t *testing.T, opts RulesOptions, text string) []Span {
	t.Helper()
	var specs []recSpec
	specs = append(specs, baseSpecs()...)
	if opts.Checksums {
		specs = append(specs, checksumSpecs()...)
	} else {
		specs = append(specs, legacyIdentifierSpecs()...)
	}
	if !opts.GermanIDs {
		specs = append(specs, legacyTaxIDSpecs()...)
	}
	if opts.GermanIDs {
		specs = append(specs, germanSpecs()...)
	}
	var cands []candidate
	for i, sp := range specs {
		rec := sp.recognizer()
		for _, p := range sp.patterns {
			var re *regexp.Regexp
			if p.scan != scanEmail {
				re = referenceRegexp(referenceExpr(t, p))
			}
			var locs [][]int
			if p.scan == scanEmail {
				// Address search has no single expression and its own tests
				// against the one it replaced.
				for _, w := range findEmails(text) {
					locs = append(locs, []int{w.start, w.end})
				}
			} else if p.scan == scanAnchored {
				// The phone scan deliberately skips zeros inside a word or
				// digit run, which a plain FindAll would match and then
				// reject, hiding the real number behind it. The reference
				// applies the anchored expression at the same positions
				// without the production length cap.
				cursor := 0
				for pos := 0; pos < len(text); pos++ {
					if pos < cursor || (text[pos] != '0' && text[pos] != '+' && text[pos] != '(') || (pos > 0 && asciiWordByte(text[pos-1])) {
						continue
					}
					if loc := re.FindStringIndex(text[pos:]); loc != nil {
						locs = append(locs, []int{pos, pos + loc[1]})
						cursor = pos + loc[1]
						// The scan resumes at the end of a refined span.
						c, ok := rec.score(text, pos, pos+loc[1], p.score, i)
						if p.guard != nil && !p.guard(text, pos, pos+loc[1]) {
							ok = false
						}
						switch {
						case ok && c.end > pos && c.end < cursor:
							cursor = c.end
						case !ok && p.retryInside:
							cursor = pos + 1
						}
					}
				}
			} else if p.prefixLen > 0 {
				for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
					locs = append(locs, []int{m[2], m[3]})
				}
			} else {
				// One match at a time, resuming at the end of a refined
				// span, like the production scan.
				for pos := 0; pos < len(text); {
					loc := re.FindStringIndex(text[pos:])
					if loc == nil {
						break
					}
					st, en := pos+loc[0], pos+loc[1]
					next := en
					if p.guard == nil || p.guard(text, st, en) {
						if c, ok := rec.score(text, st, en, p.score, i); ok {
							cands = append(cands, c)
							if c.end > st && c.end < en {
								next = c.end
							}
						}
					}
					if next <= pos {
						next = pos + 1
					}
					pos = next
				}
			}
			for _, loc := range locs {
				if p.guard != nil && !p.guard(text, loc[0], loc[1]) {
					continue
				}
				if c, ok := rec.score(text, loc[0], loc[1], p.score, i); ok {
					cands = append(cands, c)
				}
			}
		}
	}
	if len(cands) == 0 {
		return nil
	}
	return resolveCandidates(joinAddresses(cands), len(text))
}

// TestRulesDetector_ScanEquivalence checks the optimized scans against a naive
// run of the original expressions on random text.
func TestRulesDetector_ScanEquivalence(t *testing.T) {
	opts := RulesOptions{Checksums: true, GermanIDs: true}
	d := newTestRules(t, opts)
	rng := rand.New(rand.NewSource(7))
	alphabets := []string{
		"0123456789 -./",
		"0123456789 0123456789 ABCDEFGHKLMNPRTVWXYZ-",
		"0123456789ABCDE HRBT-/@. abcdefghijklmnop\n",
		"+049 123456789-ä DE@.abcxyz ",
	}
	for iter := 0; iter < 6000; iter++ {
		alpha := []rune(alphabets[iter%len(alphabets)])
		n := rng.Intn(90)
		var sb strings.Builder
		for i := 0; i < n; i++ {
			sb.WriteRune(alpha[rng.Intn(len(alpha))])
		}
		text := sb.String()
		got, err := d.Find(text)
		if err != nil {
			t.Fatalf("Find: %v", err)
		}
		want := referenceFind(t, opts, text)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("text %q:\n optimized %v\n reference %v", text, got, want)
		}
	}
}

// TestRulesDetector_ScanEquivalenceStructured repeats the check on text that
// is built from valid identifiers, so the matching paths are exercised and not
// only the rejecting ones.
func TestRulesDetector_ScanEquivalenceStructured(t *testing.T) {
	opts := RulesOptions{Checksums: true, GermanIDs: true}
	d := newTestRules(t, opts)
	rng := rand.New(rand.NewSource(11))
	pieces := []string{
		"DE89370400440532013000", "DE89 3704 0044 0532 0130 00", "GB29 NWBK 6016 1331 9268 19", "4111 1111 1111 1111",
		"4111111111111111", "86095742719", "15070649C103", "L01X00T44", "C01X00T41", "T22000125", "HRB 123456",
		"DE136695976", "DE 136 695 976", "123/456/78901", "M XY 999", "HH-AB-1234E", "10115", "123456601", "A000500015",
		"BO12345678A", "+49 170 1234567", "030 12345678", "0170-1234567", "max.mustermann@example.com", "C26311T473D<<9001011M", "L01X00T471<<<", "Steuernummer",
		"Kennzeichen", "PLZ", "LANR", "Kreditkarte", "Reisepass", "und", "der", "Berlin", "12345", "2893081508152", "0",
	}
	seps := []string{" ", " ", ", ", "\n", ": ", "-", ""}
	for iter := 0; iter < 2000; iter++ {
		var sb strings.Builder
		for i := 0; i < 1+rng.Intn(8); i++ {
			sb.WriteString(pieces[rng.Intn(len(pieces))])
			sb.WriteString(seps[rng.Intn(len(seps))])
		}
		text := sb.String()
		got, err := d.Find(text)
		if err != nil {
			t.Fatalf("Find: %v", err)
		}
		want := referenceFind(t, opts, text)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("text %q:\n optimized %v\n reference %v", text, got, want)
		}
	}
}
