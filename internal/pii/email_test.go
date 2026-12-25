package pii

import (
	"encoding/json"
	"math/rand"
	"regexp"
	"strings"
	"testing"
)

// oldEmailExpr is the expression that found email addresses before findEmails.
// Everything it matches must stay covered.
const oldEmailExpr = `\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`

var oldEmailRe = regexp.MustCompile(oldEmailExpr)

func found(text string) []string {
	var out []string
	for _, w := range findEmails(text) {
		out = append(out, text[w.start:w.end])
	}
	return out
}

func TestFindEmails(t *testing.T) {
	t.Parallel()
	const (
		composedJose   = "jos\u00e9@example.com"
		decomposedJose = "jose\u0301@example.com"
		composedDom    = "anna@m\u00fcller-bau.de"
		decomposedDom  = "anna@mu\u0308ller-bau.de"
		composedName   = "j\u00f6rg.m\u00fcller@example.com"
		decomposedName = "jo\u0308rg.mu\u0308ller@example.com"
	)
	cases := []struct {
		text string
		want []string
	}{
		{"Mail an m\u00fcller@example.com bitte", []string{"m\u00fcller@example.com"}},
		{composedName, []string{composedName}},
		{decomposedName, []string{decomposedName}},
		{composedJose, []string{composedJose}},
		{decomposedJose, []string{decomposedJose}},
		{composedDom, []string{composedDom}},
		{decomposedDom, []string{decomposedDom}},
		{"\u0438\u0432\u0430\u043d@\u043f\u043e\u0447\u0442\u0430.\u0440\u0444 ok", []string{"\u0438\u0432\u0430\u043d@\u043f\u043e\u0447\u0442\u0430.\u0440\u0444"}},
		{"\uae40@\uc608\uc81c.\ud55c\uad6d", []string{"\uae40@\uc608\uc81c.\ud55c\uad6d"}},
		// Chinese, Japanese and Korean text directly around an address.
		{"\u8bf7\u8054\u7cfbanna@example.com\u8c22\u8c22", []string{"anna@example.com"}},
		{"\u30e1\u30fc\u30ebanna@example.com\u3067\u3059", []string{"anna@example.com"}},
		{"\u30e6\u30fc\u30b6\u30fcanna@example.com\u3002", []string{"anna@example.com"}},
		{"\u304b\u3099anna@example.com", []string{"anna@example.com"}},
		{"\u8bf7.anna@example.com", []string{"anna@example.com"}},
		{"anna@example.com\uc73c\ub85c \ubcf4\ub0b4", []string{"anna@example.com"}},
		{"anna@example.com\uc73c\ub85c.", []string{"anna@example.com"}},
		{"anna@example.co.kr\uc5d0\uc11c", []string{"anna@example.co.kr"}},
		{"anna@example.com\u00fc", []string{"anna@example.com"}},
		{"anna@example.com.", []string{"anna@example.com"}},
		{"a@b.de@c.de", []string{"a@b.de@c.de"}},
		{"a@b.de.m\u00fcller.xy@c.de", []string{"a@b.de.m\u00fcller.xy@c.de"}},
		{"anna@example.com\uc744bob@example.com", []string{"anna@example.com", "\uc744bob@example.com"}},
		{"..-anna@example.com", []string{"anna@example.com"}},
		{"\u2709\ufe0fanna@example.com", []string{"anna@example.com"}},
		{"\u00fc.anna@example.com", []string{"\u00fc.anna@example.com"}},
		{strings.Repeat("\u00e4", 200) + "@" + strings.Repeat("ab.", 120) + "de", []string{strings.Repeat("\u00e4", 200) + "@" + strings.Repeat("ab.", 120) + "de"}},
		{"\u0e15\u0e34\u0e14\u0e15\u0e48\u0e2danna@example.com\u0e04\u0e23\u0e31\u0e1a", []string{"anna@example.com"}},
		{"\u0e95\u0eb4\u0e94anna@example.com\u0ec1\u0ea5", []string{"anna@example.com"}},
		{"\u1791\u17c6\u1793\u17b6\u1780\u17cbanna@example.com\u1793\u17c5", []string{"anna@example.com"}},
		{"\u1006\u1000\u103aanna@example.com\u1015\u102b", []string{"anna@example.com"}},
		{"a@b.\u00e9\u00e9 x", []string{"a@b.\u00e9\u00e9"}},
		{"a@b.e\u0301e\u0301 x", []string{"a@b.e\u0301e\u0301"}},
		{"a@b.de.e\u0301e\u0301", []string{"a@b.de.e\u0301e\u0301"}},
		{"a@b.e\u0301 a@b.\u00e9", nil},
		// Documented limits.
		{"anna@\u4f8b\u3048.jp", nil},
		{"\u7530\u4e2d@example.com", nil},
		{"anna@example.com1", nil},
		{"@ a@ @b.de a@b a@.de a@b.c", nil},
	}
	for _, c := range cases {
		if got := found(c.text); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("findEmails(%+q) = %+q, want %+q", c.text, got, c.want)
		}
	}
}

// randomAddressText builds text that is dense in addresses and near misses.
func randomAddressText(rng *rand.Rand, atoms []string) string {
	var b strings.Builder
	for range rng.Intn(24) {
		b.WriteString(atoms[rng.Intn(len(atoms))])
	}
	return b.String()
}

var asciiAddressAtoms = []string{"a@b", "x.y@", "@d.org", ".net", "a", "bc", "Xy", "1", "22", "_", "%", "+", "-", ".", "..", "@", "@", "@", " ", ".de", ".com", ",", ":", "/", "\n"}

var anyAddressAtoms = append([]string{
	"\u00fc", "\u00e9", "e\u0301", "\u0308", "\u00df", "\u0436", "\u03b1", "\u0645", "\u092d\u093e", "\uc73c\ub85c", "\uae40",
	"\u8bf7", "\u3042", "\u30ab", "\u30fc", "\u3099", "\u0e01", "\u00a0", "\u2026", "\ufe0f", "\uff11", "\U0001F600", "\xff", `\u00fc`, `\n`,
}, asciiAddressAtoms...)

// covered reports whether one of the windows holds all of [start, end).
func covered(ws []window, start, end int) bool {
	for _, w := range ws {
		if w.start <= start && end <= w.end {
			return true
		}
	}
	return false
}

// TestFindEmails_CoversOldExpression checks that no address the old expression
// found is lost, not even in part.
func TestFindEmails_CoversOldExpression(t *testing.T) {
	t.Parallel()
	rules := newTestRules(t, RulesOptions{})
	rng := rand.New(rand.NewSource(5))
	matches := 0
	for range 40000 {
		text := randomAddressText(rng, anyAddressAtoms)
		got := findEmails(text)
		for i, w := range got {
			if w.start >= w.end || w.end > len(text) || (i > 0 && w.start < got[i-1].end) {
				t.Fatalf("findEmails(%+q) = %v: not ordered", text, got)
			}
		}
		spans, err := rules.FindAll(text)
		if err != nil {
			t.Fatal(err)
		}
		var emails []window
		for _, s := range spans {
			if s.Type == "EMAIL" {
				emails = append(emails, window{s.Start, s.End})
			}
		}
		for _, loc := range oldEmailRe.FindAllStringIndex(text, -1) {
			matches++
			// Two old matches can be one address now, so their bytes are
			// checked, not their bounds.
			if !covered(got, loc[0], loc[1]) && !bytesCovered(got, loc[0], loc[1]) {
				t.Fatalf("findEmails(%+q) = %v misses %v", text, got, loc)
			}
		}
		// The rules report what the shared search finds.
		if len(emails) != len(got) {
			t.Fatalf("%+q: rules %v, search %v", text, emails, got)
		}
		for i := range got {
			if emails[i] != got[i] {
				t.Fatalf("%+q: rules %v, search %v", text, emails, got)
			}
		}
	}
	if matches < 1000 {
		t.Fatalf("only %d old matches, the texts do not test much", matches)
	}
}

func bytesCovered(ws []window, start, end int) bool {
	for i := start; i < end; i++ {
		if !covered(ws, i, i+1) {
			return false
		}
	}
	return true
}

// TestFindEmails_ASCIIUnchanged checks that ASCII text gives the matches of the
// old expression. The one difference is an address whose local part belongs to
// the address before it, which is now taken into that one.
func TestFindEmails_ASCIIUnchanged(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewSource(9))
	compared := 0
	for range 60000 {
		text := randomAddressText(rng, asciiAddressAtoms)
		old := oldEmailRe.FindAllStringIndex(text, -1)
		var want []window
		chained := false
		for _, loc := range old {
			want = append(want, window{loc[0], loc[1]})
			chained = chained || (loc[1] < len(text) && text[loc[1]] == '@')
		}
		if chained {
			continue
		}
		got := findEmails(text)
		if len(got) != len(want) {
			t.Fatalf("findEmails(%q) = %v, old %v", text, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("findEmails(%q) = %v, old %v", text, got, want)
			}
		}
		compared += len(want)
	}
	if compared < 1000 {
		t.Fatalf("only %d matches compared", compared)
	}
}

func emailEngine(t *testing.T) *Engine {
	t.Helper()
	names, err := NewNameDetector(nil)
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(testSecret, []Detector{newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true}), names})
}

var pseudonymEmailRe = regexp.MustCompile(`PII_EM_[0-9a-f]{24}`)

func TestAnonymize_EmailsWithLettersOfOtherScripts(t *testing.T) {
	t.Parallel()
	engine := emailEngine(t)
	// anonymize returns the content that goes out and checks that restoring it
	// gives back want.
	anonymize := func(t *testing.T, content, want string) string {
		t.Helper()
		f := engine.NewFilter(testOrgID)
		body, err := json.Marshal(map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": content}}})
		if err != nil {
			t.Fatal(err)
		}
		out := mustAnonymize(t, f, body)
		var sent struct {
			Messages []struct{ Content string }
		}
		if err := json.Unmarshal(out, &sent); err != nil {
			t.Fatal(err)
		}
		if got := string(f.Restore([]byte(sent.Messages[0].Content))); got != want {
			t.Errorf("restored %+q, sent %+q", got, content)
		}
		return sent.Messages[0].Content
	}
	addresses := []string{
		"m\u00fcller@example.com", "j\u00f6rg.m\u00fcller@example.com", "jos\u00e9@example.com", "anna@m\u00fcller-bau.de",
		"mu\u0308ller@example.com", "jo\u0308rg.mu\u0308ller@example.com", "jose\u0301@example.com", "anna@mu\u0308ller-bau.de",
		"anna.schmidt@example.com",
		// The same spelled with escapes, as in serialized JSON.
		`m\u00fcller@example.com`, `j\u00f6rg.m\u00fcller@example.com`, `jos\u00e9@example.com`, `anna@m\u00fcller-bau.de`,
		`jose\u0301@example.com`, `\u00f6mer@example.com`,
	}
	for _, a := range addresses {
		// A value spelled with escapes is restored in its decoded form.
		decoded, err := decodedText(a)
		if err != nil {
			t.Fatal(err)
		}
		got := anonymize(t, "Mail an "+a+" bitte", "Mail an "+decoded+" bitte")
		if want := "Mail an " + pseudonymEmailRe.FindString(got) + " bitte"; got != want {
			t.Errorf("%+q went out as %+q", a, got)
		}
	}

	// The same pseudonym with and without attached text, plain and escaped.
	plain := pseudonymEmailRe.FindString(anonymize(t, "anna@example.com", "anna@example.com"))
	for _, c := range []struct{ before, after string }{
		{"\u8bf7\u8054\u7cfb", "\u8c22\u8c22"}, {"\u9023\u7d61\u306f", "\u307e\u3067"}, {"\u30e1\u30fc\u30eb", "\u3067\u3059"},
		{"", "\uc73c\ub85c"}, {`\u8bf7`, `\u8c22`}, {"", `\uc73c\ub85c`}, {`\n`, `\n`},
	} {
		text := c.before + "anna@example.com" + c.after
		got := anonymize(t, text, text)
		if got != c.before+plain+c.after {
			t.Errorf("between %+q and %+q: %+q, want %s in between", c.before, c.after, got, plain)
		}
	}
	// An escaped line break in front of a full stop and an address stays. The
	// full stop is taken into the address, unlike in plain text.
	dotted := anonymize(t, `x\n.anna@example.com`, `x\n.anna@example.com`)
	if want := `x\n` + pseudonymEmailRe.FindString(dotted); dotted != want {
		t.Errorf("went out as %+q, want %+q", dotted, want)
	}
	// The escaped spelling of an address has the pseudonym of the plain one.
	a := pseudonymEmailRe.FindString(anonymize(t, "j\u00f6rg@example.com", "j\u00f6rg@example.com"))
	if b := pseudonymEmailRe.FindString(anonymize(t, `j\u00f6rg@example.com`, "j\u00f6rg@example.com")); a != b {
		t.Errorf("plain %s, escaped %s", a, b)
	}
	// The name rules read the whole local part.
	asked := "j\u00fcrgen.kowalzik@example.com: Kowalzik fragt nach J\u00fcrgen."
	got := anonymize(t, asked, asked)
	if strings.Contains(got, "Kowalzik") || strings.Contains(got, "J\u00fcrgen") {
		t.Errorf("name words of the address are left: %+q", got)
	}
}
