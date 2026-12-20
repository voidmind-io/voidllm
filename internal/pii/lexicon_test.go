package pii

import (
	"bytes"
	"compress/gzip"
	"sort"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// largePacks are the Wikidata packs the name rules are tested with.
var largePacks = []string{"de-firstnames-large", "en-firstnames", "de-surnames", "en-surnames"}

// TestEmbeddedPackRegistryMatchesConfig keeps the config validation list and
// the embedded registry in step.
func TestEmbeddedPackRegistryMatchesConfig(t *testing.T) {
	var reg []string
	for name := range embeddedPackRegistry {
		reg = append(reg, name)
	}
	sort.Strings(reg)
	known := append([]string(nil), config.KnownGazetteerPacks...)
	sort.Strings(known)
	if strings.Join(reg, ",") != strings.Join(known, ",") {
		t.Errorf("registry %v differs from config.KnownGazetteerPacks %v", reg, known)
	}
}

// TestLargePacksLoad loads every Wikidata pack and checks its role and size.
func TestLargePacksLoad(t *testing.T) {
	wantRole := map[string]string{
		"de-firstnames-large": RoleFirstName, "en-firstnames": RoleFirstName,
		"de-surnames": RoleSurname, "en-surnames": RoleSurname,
		"de-places": RolePlace, "en-places": RolePlace,
	}
	for name, role := range wantRole {
		g, err := loadEmbeddedPack(name)
		if err != nil {
			t.Fatalf("loadEmbeddedPack(%q): %v", name, err)
		}
		if g.Role != role {
			t.Errorf("%s: role %q, want %q", name, g.Role, role)
		}
		if len(g.Terms) < 2000 {
			t.Errorf("%s: only %d terms", name, len(g.Terms))
		}
		if role != RolePlace && len(g.CollidingTerms) == 0 {
			t.Errorf("%s: no colliding terms marked", name)
		}
	}
}

// TestPacksStayLazy verifies that a gazetteer without role packs builds an
// empty lexicon, so the compressed packs are not unpacked.
func TestPacksStayLazy(t *testing.T) {
	g, err := LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: []string{"de-firstnames"}})
	if err != nil {
		t.Fatalf("LoadGazetteerDetector: %v", err)
	}
	if !g.Lexicon().empty() {
		t.Error("lexicon must be empty when no role pack is selected")
	}
}

func TestLexicon_Standalone(t *testing.T) {
	g, err := LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: largePacks})
	if err != nil {
		t.Fatalf("LoadGazetteerDetector: %v", err)
	}
	places, err := LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: []string{"de-places", "en-places"}})
	if err != nil {
		t.Fatalf("LoadGazetteerDetector: %v", err)
	}
	tests := []struct {
		name string
		det  Detector
		text string
		want []string
	}{
		{"surname mid sentence", g, "Das Protokoll schrieb Kowalski gestern.", []string{"NAME:Kowalski"}},
		{"surname at sentence start is no anchor", g, "Kowalski schrieb das Protokoll gestern.", nil},
		{"colliding surname never alone", g, "Wir suchen einen Koch für das Team.", nil},
		{"lower case never", g, "Er sagte kowalski sei da.", nil},
		{"all caps never", g, "Das war KOWALSKI gestern.", nil},
		{"first name mid sentence", g, "Danach rief Manfred an.", []string{"NAME:Manfred"}},
		{"hyphen first name", g, "Danach rief Anna-Lena an.", []string{"NAME:Anna-Lena"}},
		{"short surname skipped", g, "Das sagte Wu gestern.", nil},
		{"place", places, "Das Büro in Hamburg ist offen.", []string{"CITY:Hamburg"}},
		{"place at sentence start", places, "Hamburg ist offen.", []string{"CITY:Hamburg"}},
		{"multi word place", places, "Wir fahren nach Frankfurt am Main morgen.", []string{"CITY:Frankfurt am Main"}},
		{"english place", places, "The office in Manchester is open.", []string{"CITY:Manchester"}},
		{"colliding place dropped", places, "Wir wollen essen gehen. Essen ist laut.", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := spanTexts(t, tc.det, tc.text)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseGazetteerFile_RoleHeaders(t *testing.T) {
	src := "# type: NAME\n# role: Surname\n# match: rules-only\nSmith\n~Baker\n"
	g, err := parseGazetteerFile(strings.NewReader(src), "x")
	if err != nil {
		t.Fatalf("parseGazetteerFile: %v", err)
	}
	if g.Role != RoleSurname || !g.RulesOnly {
		t.Errorf("role %q rulesOnly %v", g.Role, g.RulesOnly)
	}
	if len(g.Terms) != 1 || g.Terms[0] != "Smith" || len(g.CollidingTerms) != 1 || g.CollidingTerms[0] != "Baker" {
		t.Errorf("terms %v colliding %v", g.Terms, g.CollidingTerms)
	}

	// Without a role header a leading tilde is an ordinary character.
	g, err = parseGazetteerFile(strings.NewReader("# type: NAME\n~odd\n"), "y")
	if err != nil {
		t.Fatalf("parseGazetteerFile: %v", err)
	}
	if len(g.Terms) != 1 || g.Terms[0] != "~odd" {
		t.Errorf("terms %v", g.Terms)
	}
}

func TestNewGazetteerDetector_UnknownRole(t *testing.T) {
	_, err := NewGazetteerDetector([]Gazetteer{{Name: "bad", Type: "NAME", Role: "colour", Terms: []string{"x"}}}, GazetteerOptions{})
	if err == nil {
		t.Error("expected an error for an unknown role")
	}
}

func TestParseEmbeddedPack_BadGzip(t *testing.T) {
	if _, err := parseEmbeddedPack(strings.NewReader("not gzip"), "x.txt.gz", "x"); err == nil {
		t.Error("expected an error for corrupt gzip data")
	}
}

func TestParseEmbeddedPack_SizeCap(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	header := "# type: NAME\n# role: surname\n"
	if _, err := zw.Write([]byte(header)); err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("a", 1000) + "\n"
	for i := 0; i < maxPackDecompressedBytes/len(line)+10; i++ {
		if _, err := zw.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	g, err := parseEmbeddedPack(&buf, "big.txt.gz", "big")
	if err != nil {
		t.Fatalf("parseEmbeddedPack: %v", err)
	}
	if got := len(g.Terms) * (len(line) - 1); got > maxPackDecompressedBytes {
		t.Errorf("read %d bytes of terms, cap is %d", got, maxPackDecompressedBytes)
	}
}

func TestTokenizeWords_SentenceStarts(t *testing.T) {
	text := "Dr. Müller kam. Er sagte: Hallo! Anna ging.\n\nNeuer Absatz z. B. Peter."
	toks := tokenizeWords(text)
	starts := map[string]bool{}
	for _, tk := range toks {
		if tk.sentStart {
			starts[text[tk.start:tk.end]] = true
		}
	}
	for _, w := range []string{"Dr", "Er", "Anna", "Neuer"} {
		if !starts[w] {
			t.Errorf("%q should open a sentence", w)
		}
	}
	for _, w := range []string{"Müller", "Hallo", "Peter", "B"} {
		if starts[w] {
			t.Errorf("%q must not open a sentence", w)
		}
	}
}

func TestTokenizeWords_Connectors(t *testing.T) {
	text := "Anna-Lena O'Brien und -x- l'a"
	toks := tokenizeWords(text)
	var got []string
	for _, tk := range toks {
		got = append(got, text[tk.start:tk.end])
	}
	want := []string{"Anna-Lena", "O'Brien", "und", "x", "l'a"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("tokens %v, want %v", got, want)
	}
}
