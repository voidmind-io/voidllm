// Command genpiipacks regenerates the embedded PII gazetteer packs under
// internal/pii/gazetteer_packs from Wikidata (CC0) through the public QLever
// SPARQL endpoint.
//
// Usage:
//
//	go run ./scripts/genpiipacks -out internal/pii/gazetteer_packs
//
// Every pack is written as a gzip-compressed text file in the gazetteer file
// format (header comments, one term per line). The output is deterministic for
// a given Wikidata snapshot: terms are sorted, and the gzip header carries no
// timestamp. Two sources are combined:
//
//   - Wikidata items (given names, family names, settlements) with the number
//     of bearers or the population used as a frequency threshold.
//   - Wikidata lexemes (German and English common words, CC0) used as a
//     collision filter, checked against German and English words together. A surname, given name or place that is also an
//     ordinary word is written with a "~" prefix (names) or dropped
//     (places), so it never matches on its own and is used only as evidence
//     by the name rules.
//
// No data from any non-CC0 source is used. The script needs network access
// to the QLever endpoint and runs for a few seconds.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const defaultEndpoint = "https://qlever.dev/api/wikidata"

const prefixes = `PREFIX wd: <http://www.wikidata.org/entity/>
PREFIX wdt: <http://www.wikidata.org/prop/direct/>
PREFIX rdfs: <http://www.w3.org/2000/01/rdf-schema#>
PREFIX dct: <http://purl.org/dc/terms/>
PREFIX ontolex: <http://www.w3.org/ns/lemon/ontolex#>
PREFIX wikibase: <http://wikiba.se/ontology#>
`

// Country item ids used by the queries.
const (
	deCountries = "wd:Q183 wd:Q40 wd:Q39"                        // DE AT CH
	enCountries = "wd:Q30 wd:Q145 wd:Q27 wd:Q16 wd:Q408 wd:Q664" // US GB IE CA AU NZ
	langDE      = "wd:Q188"
	langEN      = "wd:Q1860"
)

// packSpec describes one output pack.
type packSpec struct {
	name     string
	locale   string
	typ      string
	role     string
	describe string
	query    string
	lang     string
	// minLen is the minimum rune length of a term.
	minLen int
	// dropCollisions drops colliding terms instead of marking them rule-only.
	dropCollisions bool
	// rulesOnly marks the pack as evidence for the name rules only.
	rulesOnly bool
}

func main() {
	out := flag.String("out", "internal/pii/gazetteer_packs", "output directory")
	endpoint := flag.String("endpoint", defaultEndpoint, "SPARQL endpoint (QLever Wikidata)")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(context.Background(), log, *endpoint, *out); err != nil {
		log.LogAttrs(context.Background(), slog.LevelError, "genpiipacks failed", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, endpoint, outDir string) error {
	c := &client{endpoint: endpoint, http: &http.Client{Timeout: 5 * time.Minute}}

	collide := make(map[string]struct{})
	for lang, item := range map[string]string{"de": langDE, "en": langEN} {
		words, err := c.column(ctx, commonWordsQuery(item), 0)
		if err != nil {
			return fmt.Errorf("common words %s: %w", lang, err)
		}
		for _, w := range words {
			collide[strings.ToLower(w)] = struct{}{}
		}
		log.LogAttrs(ctx, slog.LevelInfo, "collision words loaded", slog.String("lang", lang), slog.Int("words", len(words)))
	}

	for _, w := range curatedCollisions {
		collide[strings.ToLower(w)] = struct{}{}
	}

	date := time.Now().UTC().Format("2006-01-02")
	for _, spec := range packSpecs() {
		terms, err := c.column(ctx, spec.query, 0)
		if err != nil {
			return fmt.Errorf("pack %s: %w", spec.name, err)
		}
		body := buildPack(spec, terms, collide, date)
		path := filepath.Join(outDir, spec.name+".txt.gz")
		if err := writeGzip(path, body); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
		log.LogAttrs(ctx, slog.LevelInfo, "pack written",
			slog.String("pack", spec.name), slog.Int("terms", len(terms)), slog.Int("raw_bytes", len(body)))
	}
	return nil
}

// curatedCollisions are words that are proper nouns in Wikidata lexemes (and
// therefore not in the common word set) but still ordinary words in text:
// weekdays and months. The list is hand written and contains no third party
// data.
var curatedCollisions = []string{
	"Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag", "Sonntag", "Sonnabend",
	"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember",
	"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday",
	"January", "February", "March", "June", "July", "October", "December",
	"Christmas", "Easter", "Ostern", "Weihnachten", "Pfingsten",
}

func commonWordsQuery(lang string) string {
	return prefixes + `SELECT DISTINCT ?w WHERE {
  ?lex a ontolex:LexicalEntry ; dct:language ` + lang + ` ; wikibase:lexicalCategory ?cat .
  FILTER(?cat NOT IN (wd:Q147276))
  { ?lex wikibase:lemma ?w } UNION { ?lex ontolex:lexicalForm/ontolex:representation ?w }
}`
}

func nameQuery(prop, class, countries, lang string, minBearers, limit int) string {
	tail := ""
	if limit > 0 {
		tail = fmt.Sprintf("ORDER BY DESC(?c) LIMIT %d", limit)
	}
	return prefixes + fmt.Sprintf(`SELECT ?t ?c WHERE {
  {
    SELECT ?n (COUNT(DISTINCT ?p) AS ?c) WHERE {
      ?p wdt:%s ?n ; wdt:P27 ?country .
      VALUES ?country { %s }
    } GROUP BY ?n HAVING(COUNT(DISTINCT ?p) >= %d)
  }
  ?n wdt:P31/wdt:P279* wd:%s ; rdfs:label ?t .
  FILTER(LANG(?t) = "%s")
} %s`, prop, countries, minBearers, class, lang, tail)
}

func placeQuery(countries, lang string, minPop, worldPop int) string {
	return prefixes + fmt.Sprintf(`SELECT DISTINCT ?t WHERE {
  ?s wdt:P31/wdt:P279* wd:Q486972 ; wdt:P1082 ?pop ; rdfs:label ?t .
  FILTER(LANG(?t) = "%s")
  OPTIONAL { ?s wdt:P17 ?country }
  FILTER(?pop >= %d || (?pop >= %d && ?country IN (%s)))
}`, lang, worldPop, minPop, strings.ReplaceAll(countries, " ", ", "))
}

func packSpecs() []packSpec {
	return []packSpec{
		{name: "de-firstnames-large", locale: "de", typ: "NAME", role: "firstname", lang: "de", minLen: 3,
			describe: "Given names borne by at least 3 Wikidata persons with German, Austrian or Swiss citizenship.",
			query:    nameQuery("P735", "Q202444", deCountries, "de", 3, 0)},
		{name: "en-firstnames", locale: "en", typ: "NAME", role: "firstname", lang: "en", minLen: 3,
			describe: "Given names borne by at least 10 Wikidata persons with US, UK, Irish, Canadian, Australian or New Zealand citizenship.",
			query:    nameQuery("P735", "Q202444", enCountries, "en", 10, 0)},
		{name: "de-surnames", locale: "de", typ: "NAME", role: "surname", lang: "de", minLen: 3,
			describe: "Family names borne by at least 3 Wikidata persons with German, Austrian or Swiss citizenship.",
			query:    nameQuery("P734", "Q101352", deCountries, "de", 3, 0)},
		{name: "en-surnames", locale: "en", typ: "NAME", role: "surname", lang: "en", minLen: 3,
			describe: "Family names borne by at least 10 Wikidata persons with US, UK, Irish, Canadian, Australian or New Zealand citizenship.",
			query:    nameQuery("P734", "Q101352", enCountries, "en", 10, 0)},
		{name: "core-firstnames-de", locale: "de", typ: "NAME", role: "firstname", lang: "de", minLen: 3, rulesOnly: true,
			describe: "The 400 given names with the most German, Austrian or Swiss Wikidata bearers. Always loaded by the name rules.",
			query:    nameQuery("P735", "Q202444", deCountries, "de", 3, 400)},
		{name: "core-firstnames-en", locale: "en", typ: "NAME", role: "firstname", lang: "en", minLen: 3, rulesOnly: true,
			describe: "The 400 given names with the most US, UK, Irish, Canadian, Australian or New Zealand Wikidata bearers. Always loaded by the name rules.",
			query:    nameQuery("P735", "Q202444", enCountries, "en", 10, 400)},
		{name: "de-places", locale: "de", typ: "CITY", role: "place", lang: "de", minLen: 3, dropCollisions: true,
			describe: "Settlements in Germany, Austria and Switzerland with at least 5000 inhabitants and settlements worldwide with at least 1 million inhabitants (German labels).",
			query:    placeQuery(deCountries, "de", 5000, 1000000)},
		{name: "en-places", locale: "en", typ: "CITY", role: "place", lang: "en", minLen: 3, dropCollisions: true,
			describe: "Settlements in the US, UK, Ireland, Canada, Australia and New Zealand with at least 50000 inhabitants and settlements worldwide with at least 1 million inhabitants (English labels).",
			query:    placeQuery(enCountries, "en", 50000, 1000000)},
	}
}

func buildPack(spec packSpec, terms []string, collide map[string]struct{}, date string) []byte {
	seen := make(map[string]struct{}, len(terms))
	var plain, marked []string
	for _, t := range terms {
		t = strings.TrimSpace(t)
		if !validTerm(t, spec.minLen) {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		if _, hit := collide[strings.ToLower(t)]; hit {
			if spec.dropCollisions {
				continue
			}
			marked = append(marked, t)
			continue
		}
		plain = append(plain, t)
	}
	sort.Strings(plain)
	sort.Strings(marked)

	var b bytes.Buffer
	fmt.Fprintf(&b, "# locale: %s\n# type: %s\n# role: %s\n#\n", spec.locale, spec.typ, spec.role)
	fmt.Fprintf(&b, "# %s\n", spec.describe)
	if spec.rulesOnly {
		b.WriteString("# match: rules-only\n")
	}
	fmt.Fprintf(&b, "# Source: Wikidata (CC0 1.0), queried via QLever on %s. Generated by scripts/genpiipacks.\n", date)
	if spec.dropCollisions {
		b.WriteString("# Places that are also ordinary German or English words (Wikidata lexemes, CC0) are omitted.\n")
	} else {
		b.WriteString("# Terms prefixed with ~ are also ordinary German or English words (Wikidata lexemes, CC0).\n")
		b.WriteString("# They never match on their own and only serve as evidence for the name rules.\n")
	}
	b.WriteString("#\n")
	for _, t := range plain {
		b.WriteString(t)
		b.WriteByte('\n')
	}
	for _, t := range marked {
		b.WriteByte('~')
		b.WriteString(t)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// validTerm keeps plain single or multi word names: letters, spaces, hyphen,
// apostrophe and full stop. Anything with digits or brackets is a Wikidata
// disambiguation label and is dropped.
func validTerm(t string, minLen int) bool {
	n := 0
	for _, r := range t {
		n++
		switch {
		case r == ' ', r == '-', r == '\'', r == '.', r == '’':
		case isLetter(r):
		default:
			return false
		}
	}
	return n >= minLen && n <= 40
}

func isLetter(r rune) bool {
	return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r >= 0xC0 && r != 0xD7 && r != 0xF7
}

func writeGzip(path string, data []byte) error {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return fmt.Errorf("gzip writer: %w", err)
	}
	if _, err := zw.Write(data); err != nil {
		return fmt.Errorf("gzip write: %w", err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("gzip close: %w", err)
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

type client struct {
	endpoint string
	http     *http.Client
}

// column runs query and returns the unquoted string values of column col.
func (c *client) column(ctx context.Context, query string, col int) (rows []string, err error) {
	form := url.Values{"query": {query}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "text/tab-separated-values")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		msg, readErr := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, errors.Join(fmt.Errorf("endpoint status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg))), readErr)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var out []string
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		rec := strings.Split(sc.Text(), "\t")
		if col >= len(rec) {
			continue
		}
		if v, ok := literal(rec[col]); ok {
			out = append(out, v)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	if len(out) == 0 {
		return nil, errors.New("query returned no rows")
	}
	return out, nil
}

// literal extracts the lexical value of an RDF literal such as "Müller"@de.
func literal(s string) (string, bool) {
	if i := strings.LastIndex(s, "\"@"); i >= 0 {
		s = s[:i+1]
	}
	if !strings.HasPrefix(s, "\"") {
		return "", false
	}
	if v, err := strconv.Unquote(s); err == nil {
		return v, true
	}
	if len(s) >= 2 && strings.HasSuffix(s, "\"") {
		return s[1 : len(s)-1], true
	}
	return "", false
}
