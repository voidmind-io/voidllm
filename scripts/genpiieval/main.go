// Command genpiieval regenerates the synthetic PII evaluation corpus
// internal/pii/testdata/eval/corpus.jsonl.
//
// Usage:
//
//	go run ./scripts/genpiieval -packs internal/pii/gazetteer_packs -out internal/pii/testdata/eval/corpus.jsonl
//
// Every sentence is built from a hand written template. Person names come
// from two sources: the CC0 Wikidata packs (names a list can know) and a
// syllable generator (names no list knows), so the corpus measures both what
// the gazetteer adds and what the rules find without it. Identifier numbers
// are generated with their real check digits. The corpus has no real person
// data and no third party text. Output is deterministic for a given seed.
package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// span is an expected detection in byte offsets.
type span struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Type  string `json:"type"`
}

// sample is one corpus line. Spans is empty for hard negatives.
type sample struct {
	Text  string `json:"text"`
	Spans []span `json:"spans"`
	Lang  string `json:"lang"`
	Kind  string `json:"kind"`
}

// builder assembles a sentence and records the offsets of expected spans.
type builder struct {
	sb    strings.Builder
	spans []span
}

func (b *builder) lit(s string) *builder {
	b.sb.WriteString(s)
	return b
}

func (b *builder) val(typ, s string) *builder {
	start := b.sb.Len()
	b.sb.WriteString(s)
	b.spans = append(b.spans, span{Start: start, End: start + len(s), Type: typ})
	return b
}

func (b *builder) plain(s string) *builder { return b.lit(s) }

func (b *builder) sample(lang, kind string) sample {
	return sample{Text: b.sb.String(), Spans: b.spans, Lang: lang, Kind: kind}
}

type names struct {
	deFirst, enFirst, deSur, enSur []string
	collidingNouns                 []string
}

func main() {
	packs := flag.String("packs", "internal/pii/gazetteer_packs", "gazetteer pack directory")
	out := flag.String("out", "internal/pii/testdata/eval/corpus.jsonl", "output file")
	seed := flag.Int64("seed", 20261220, "random seed")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(*packs, *out, *seed); err != nil {
		log.LogAttrs(context.Background(), slog.LevelError, "genpiieval failed", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func run(packDir, out string, seed int64) (err error) {
	n, err := loadNames(packDir)
	if err != nil {
		return err
	}
	rng := rand.New(rand.NewSource(seed))
	g := &gen{rng: rng, n: n, known: map[string]bool{}}
	for _, l := range [][]string{n.deFirst, n.enFirst, n.deSur, n.enSur} {
		for _, s := range l {
			g.known[strings.ToLower(s)] = true
		}
	}
	var all []sample
	all = append(all, g.nameSamples()...)
	all = append(all, g.structuredSamples()...)
	all = append(all, g.negativeSamples()...)
	all = append(all, handwritten()...)
	all = append(all, officialVectors()...)
	all = append(all, developerNegatives()...)
	all = append(all, formattingEdgeCases()...)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	f, err := os.Create(out)
	if err != nil {
		return fmt.Errorf("create %s: %w", out, err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, s := range all {
		if s.Spans == nil {
			s.Spans = []span{}
		}
		if err := enc.Encode(s); err != nil {
			return fmt.Errorf("encode sample: %w", err)
		}
	}
	return w.Flush()
}

func readPack(path string) (plain, colliding []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, nil, fmt.Errorf("gunzip %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, zr.Close()) }()
	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "~"):
			colliding = append(colliding, line[1:])
		default:
			plain = append(plain, line)
		}
	}
	return plain, colliding, sc.Err()
}

func loadNames(dir string) (*names, error) {
	n := &names{}
	var err error
	if n.deFirst, _, err = readPack(filepath.Join(dir, "de-firstnames-large.txt.gz")); err != nil {
		return nil, err
	}
	if n.enFirst, _, err = readPack(filepath.Join(dir, "en-firstnames.txt.gz")); err != nil {
		return nil, err
	}
	if n.deSur, _, err = readPack(filepath.Join(dir, "de-surnames.txt.gz")); err != nil {
		return nil, err
	}
	if n.enSur, _, err = readPack(filepath.Join(dir, "en-surnames.txt.gz")); err != nil {
		return nil, err
	}
	_, coll, err := readPack(filepath.Join(dir, "de-surnames.txt.gz"))
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, c := range coll {
		have[c] = true
	}
	// Hand picked German nouns that are also family names; only those the
	// collision filter actually marked are used, so the corpus tests the
	// filter and not a guess.
	for _, w := range []string{"Koch", "Fischer", "Bauer", "Schneider", "Weber", "Wagner", "Becker", "Richter",
		"Schmied", "Jäger", "Hirsch", "Vogel", "Wolf", "Fuchs", "Roth", "Braun", "Schwarz", "Klein", "Lange", "Jung"} {
		if have[w] {
			n.collidingNouns = append(n.collidingNouns, w)
		}
	}
	sort.Strings(n.collidingNouns)
	for _, l := range [][]string{n.deFirst, n.enFirst, n.deSur, n.enSur, n.collidingNouns} {
		if len(l) == 0 {
			return nil, fmt.Errorf("pack data in %s is empty", dir)
		}
	}
	return n, nil
}

type gen struct {
	rng   *rand.Rand
	n     *names
	known map[string]bool
}

func (g *gen) pick(l []string) string { return l[g.rng.Intn(len(l))] }

// syllableName builds a name that is not in any pack.
func (g *gen) syllableName(minSyl int) string {
	cons := []string{"b", "d", "f", "g", "k", "l", "m", "n", "r", "s", "t", "v", "z", "ch", "kw", "zb", "nd"}
	vow := []string{"a", "e", "i", "o", "u", "au", "ei"}
	for {
		var sb strings.Builder
		for i := 0; i < minSyl+g.rng.Intn(2); i++ {
			sb.WriteString(cons[g.rng.Intn(len(cons))])
			sb.WriteString(vow[g.rng.Intn(len(vow))])
		}
		s := sb.String()
		if !g.known[s] {
			return strings.ToUpper(s[:1]) + s[1:]
		}
	}
}

// person returns a given and family name; unknown selects syllable names.
func (g *gen) person(lang string, unknown bool) (first, sur string) {
	if unknown {
		return g.syllableName(2), g.syllableName(3)
	}
	if lang == "de" {
		return g.pick(g.n.deFirst), g.pick(g.n.deSur)
	}
	return g.pick(g.n.enFirst), g.pick(g.n.enSur)
}

func (g *gen) nameSamples() []sample {
	var out []sample
	for i := 0; i < 25; i++ {
		for _, unknown := range []bool{false, true} {
			nk := "name-known"
			if unknown {
				nk = "name-unknown"
			}
			f, s := g.person("de", unknown)
			out = append(out,
				new(builder).lit("Sehr geehrter Herr ").val("NAME", s).lit(", vielen Dank für Ihre Anfrage.").sample("de", nk),
				new(builder).lit("Sehr geehrte Frau Dr. ").val("NAME", s).lit(", anbei die Unterlagen.").sample("de", nk),
				new(builder).lit("Frau ").val("NAME", f+" "+s).lit(" hat gestern im Büro angerufen.").sample("de", nk),
				new(builder).lit("Mein Name ist ").val("NAME", f+" "+s).lit(" und ich habe eine Frage zur Rechnung.").sample("de", nk),
				new(builder).lit("Ansprechpartner: ").val("NAME", f+" "+s).lit(", erreichbar über die Zentrale.").sample("de", nk),
				new(builder).lit("Prof. ").val("NAME", s).lit(" leitet das Projekt seit zwei Jahren.").sample("de", nk),
				new(builder).lit("Mit freundlichen Grüßen\n").val("NAME", f+" "+s).sample("de", nk),
			)
			if !unknown {
				out = append(out,
					new(builder).lit("Gestern hat ").val("NAME", f+" "+s).lit(" aus der Buchhaltung angerufen.").sample("de", nk),
					new(builder).lit("Bitte leiten Sie die Mail an ").val("NAME", f+" "+s).lit(" weiter.").sample("de", nk),
					new(builder).lit("Hallo ").val("NAME", f).lit(", kannst du mir kurz helfen?").sample("de", nk),
					new(builder).lit("Name: ").val("NAME", f+" "+s).lit("\nAbteilung: Einkauf").sample("de", nk),
				)
			}
			local := strings.ToLower(f + "." + s)
			if !strings.ContainsAny(local, "äöüß") {
				out = append(out, new(builder).lit("Schreiben Sie an ").val("EMAIL", local+"@example.com").lit(". ").val("NAME", s).lit(" meldet sich dann zurück.").sample("de", nk))
			}
			f, s = g.person("en", unknown)
			out = append(out,
				new(builder).lit("Dear Mr. ").val("NAME", s).lit(", thank you for your message.").sample("en", nk),
				new(builder).lit("Ms ").val("NAME", s).lit(" will join the call at noon.").sample("en", nk),
				new(builder).lit("My name is ").val("NAME", f+" "+s).lit(" and I need help with my account.").sample("en", nk),
				new(builder).lit("Contact: ").val("NAME", f+" "+s).lit(", sales department.").sample("en", nk),
				new(builder).lit("Kind regards,\n").val("NAME", f+" "+s).sample("en", nk),
			)
			if !unknown {
				out = append(out,
					new(builder).lit("Please send the report to ").val("NAME", f+" "+s).lit(" tomorrow.").sample("en", nk),
					new(builder).lit("Hi ").val("NAME", f).lit(", could you take a look at this?").sample("en", nk),
					new(builder).lit("Yesterday ").val("NAME", f+" "+s).lit(" from accounting called me.").sample("en", nk),
				)
			}
		}
	}
	return out
}

func (g *gen) digits(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteByte(byte('0' + g.rng.Intn(10)))
	}
	return sb.String()
}

func luhnAppend(body string) string {
	sum := 0
	double := true
	for i := len(body) - 1; i >= 0; i-- {
		d := int(body[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return body + string(byte('0'+(10-sum%10)%10))
}

func (g *gen) card() string {
	prefix := []string{"4", "51", "52", "37", "6011"}[g.rng.Intn(5)]
	length := 16
	if prefix == "37" {
		length = 15
	}
	return luhnAppend(prefix + g.digits(length-len(prefix)-1))
}

func spaced(s string, group int) string {
	var parts []string
	for len(s) > group {
		parts = append(parts, s[:group])
		s = s[group:]
	}
	return strings.Join(append(parts, s), " ")
}

func ibanCheck(country, bban string) string {
	rem := 0
	for _, c := range bban + country + "00" {
		switch {
		case c >= '0' && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		default:
			rem = (rem*100 + int(c-'A') + 10) % 97
		}
	}
	return fmt.Sprintf("%s%02d%s", country, 98-rem, bban)
}

func (g *gen) iban() (compact string) {
	switch g.rng.Intn(6) {
	case 0:
		return ibanCheck("DE", g.digits(18))
	case 1:
		return ibanCheck("AT", g.digits(16))
	case 2:
		return ibanCheck("FR", g.digits(23))
	case 3:
		return ibanCheck("NL", "ABNA"+g.digits(10))
	case 4:
		return ibanCheck("GB", "NWBK"+g.digits(14))
	default:
		return ibanCheck("ES", g.digits(20))
	}
}

// mod1110 returns the ISO 7064 mod 11,10 check digit for the digit string.
func mod1110(digits string) int {
	product := 10
	for i := 0; i < len(digits); i++ {
		total := (int(digits[i]-'0') + product) % 10
		if total == 0 {
			total = 10
		}
		product = (total * 2) % 11
	}
	check := 11 - product
	if check == 10 {
		check = 0
	}
	return check
}

func (g *gen) taxID() string {
	for {
		body := string(byte('1'+g.rng.Intn(9))) + g.digits(9)
		var counts [10]int
		ok := true
		for i := 0; i < len(body); i++ {
			counts[body[i]-'0']++
			if counts[body[i]-'0'] > 3 {
				ok = false
			}
		}
		if ok {
			return body + string(byte('0'+mod1110(body)))
		}
	}
}

func (g *gen) vatID() string {
	body := g.digits(8)
	return "DE" + body + string(byte('0'+mod1110(body)))
}

func icao(body string) string {
	w := [3]int{7, 3, 1}
	sum := 0
	for i := 0; i < len(body); i++ {
		c := body[i]
		v := 0
		if c >= '0' && c <= '9' {
			v = int(c - '0')
		} else {
			v = int(c-'A') + 10
		}
		sum += v * w[i%3]
	}
	return body + string(byte('0'+sum%10))
}

// icaoNumber returns a nine character document number; half of them carry
// the MRZ check digit.
func (g *gen) icaoNumber() string {
	const set = "CFGHJKLMNPRTVWXYZ0123456789"
	b := make([]byte, 9)
	b[0] = "CFGHJKLMNPRTVWXYZ"[g.rng.Intn(17)]
	for i := 1; i < 9; i++ {
		b[i] = set[g.rng.Intn(len(set))]
	}
	if g.rng.Intn(2) == 0 {
		return icao(string(b))
	}
	return string(b)
}

func (g *gen) rvnr() string {
	day := 1 + g.rng.Intn(28)
	month := 1 + g.rng.Intn(12)
	letter := byte('A' + g.rng.Intn(26))
	body := fmt.Sprintf("%02d%02d%02d%02d", 10+g.rng.Intn(80), day, month, g.rng.Intn(100))
	serial := g.digits(2)
	l := int(letter-'A') + 1
	eff := body + fmt.Sprintf("%02d", l) + serial
	w := []int{2, 1, 2, 5, 7, 1, 2, 1, 2, 1, 2, 1}
	sum := 0
	for i := 0; i < len(eff); i++ {
		p := int(eff[i]-'0') * w[i]
		sum += p/10 + p%10
	}
	return body + string(letter) + serial + string(byte('0'+sum%10))
}

func (g *gen) lanr() string {
	body := g.digits(6)
	w := []int{4, 9, 4, 9, 4, 9}
	sum := 0
	for i := 0; i < 6; i++ {
		sum += int(body[i]-'0') * w[i]
	}
	return body + string(byte('0'+(10-sum%10)%10)) + g.digits(2)
}

func (g *gen) kvnr() string {
	letter := byte('A' + g.rng.Intn(26))
	body := g.digits(8)
	l := int(letter-'A') + 1
	eff := fmt.Sprintf("%02d", l) + body
	sum := 0
	for i := 0; i < len(eff); i++ {
		f := 1
		if i%2 == 1 {
			f = 2
		}
		p := int(eff[i]-'0') * f
		sum += p/10 + p%10
	}
	return string(letter) + body + string(byte('0'+sum%10))
}

func (g *gen) plate() string {
	up := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	city := []string{"B", "M", "HH", "K", "S", "F", "KA", "MIL"}[g.rng.Intn(8)]
	mid := string(up[g.rng.Intn(26)]) + string(up[g.rng.Intn(26)])
	sep := []string{" ", "-"}[g.rng.Intn(2)]
	return city + sep + mid + sep + fmt.Sprintf("%d", 1+g.rng.Intn(9999))
}

func (g *gen) phone() string {
	switch g.rng.Intn(3) {
	case 0:
		return "+49 " + []string{"170", "151", "160", "30", "89"}[g.rng.Intn(5)] + " " + g.digits(7)
	case 1:
		return "0" + []string{"30", "40", "89", "221"}[g.rng.Intn(4)] + " " + g.digits(7)
	default:
		return "0" + []string{"170", "151", "176"}[g.rng.Intn(3)] + "-" + g.digits(7)
	}
}

func (g *gen) plz() string {
	return fmt.Sprintf("%05d", 1067+g.rng.Intn(98000))
}

func (g *gen) structuredSamples() []sample {
	var out []sample
	streets := []string{"Hauptstraße", "Bahnhofstraße", "Lindenweg", "Gartenstraße", "Schulstraße"}
	for i := 0; i < 25; i++ {
		ib := g.iban()
		shown := ib
		if i%2 == 1 {
			shown = spaced(ib, 4)
		}
		out = append(out, new(builder).lit("Bitte überweisen Sie den Betrag auf ").val("IBAN", shown).lit(" bis Freitag.").sample("de", "iban"))
		cc := g.card()
		shownCC := cc
		if i%2 == 0 && len(cc) == 16 {
			shownCC = spaced(cc, 4)
		}
		out = append(out, new(builder).lit("Die Zahlung erfolgte mit der Karte ").val("CREDIT_CARD", shownCC).lit(".").sample("de", "card"))
		out = append(out, new(builder).lit("Meine Steuer-ID lautet ").val("TAX_ID", g.taxID()).lit(", bitte vermerken.").sample("de", "taxid"))
		out = append(out, new(builder).lit("Rufen Sie mich unter ").val("PHONE", g.phone()).lit(" an.").sample("de", "phone"))
		out = append(out, new(builder).lit("Write to ").val("EMAIL", strings.ToLower(g.syllableName(2))+"@"+strings.ToLower(g.syllableName(2))+".example.org").lit(" for details.").sample("en", "email"))
		out = append(out, new(builder).lit("Der Server ").val("IP_ADDRESS", fmt.Sprintf("%d.%d.%d.%d", 10+g.rng.Intn(200), g.rng.Intn(255), g.rng.Intn(255), 1+g.rng.Intn(254))).lit(" antwortet nicht.").sample("de", "ip"))
		out = append(out, new(builder).lit("Lieferadresse: ").plain(g.pick(streets)+" "+fmt.Sprint(1+g.rng.Intn(120))+", ").val("DE_PLZ", g.plz()).lit(" Köln").sample("de", "plz"))
		out = append(out, new(builder).lit("Das Kennzeichen lautet ").val("DE_KFZ", g.plate()).lit(", der Wagen steht auf dem Hof.").sample("de", "kfz"))
		out = append(out, new(builder).lit("Eingetragen im Handelsregister unter ").val("DE_HANDELSREGISTER", fmt.Sprintf("HRB %d", 1000+g.rng.Intn(99000))).lit(" beim Amtsgericht Köln.").sample("de", "hr"))
		out = append(out, new(builder).lit("USt-IdNr.: ").val("DE_VAT_ID", g.vatID()).sample("de", "vat"))
		out = append(out, new(builder).lit("Steuernummer ").val("DE_TAX_NUMBER", fmt.Sprintf("%03d/%03d/%05d", 100+g.rng.Intn(900), 100+g.rng.Intn(900), 10000+g.rng.Intn(89999))).lit(" laut Finanzamt.").sample("de", "taxnr"))
		out = append(out, new(builder).lit("Rentenversicherungsnummer ").val("DE_SOCIAL_SECURITY", g.rvnr()).lit(".").sample("de", "rvnr"))
		out = append(out, new(builder).lit("Die LANR des Arztes ist ").val("DE_LANR", g.lanr()).lit(".").sample("de", "lanr"))
		out = append(out, new(builder).lit("Versichertennummer ").val("DE_HEALTH_INSURANCE", g.kvnr()).lit(" auf der Gesundheitskarte.").sample("de", "kvnr"))
		out = append(out, new(builder).lit("Personalausweis ").val("DE_ID_CARD", g.icaoNumber()).lit(" liegt vor.").sample("de", "idcard"))
		out = append(out, new(builder).lit("Reisepass ").val("DE_PASSPORT", g.icaoNumber()).lit(" ist gültig bis 2031.").sample("de", "passport"))
	}
	return out
}

func (g *gen) negativeSamples() []sample {
	var out []sample
	add := func(lang, text string) {
		out = append(out, sample{Text: text, Spans: []span{}, Lang: lang, Kind: "negative"})
	}
	for _, w := range g.n.collidingNouns {
		add("de", fmt.Sprintf("Der %s kommt später und bringt die Unterlagen mit.", w))
		add("de", fmt.Sprintf("Wir suchen einen erfahrenen %s für das Team.", w))
		add("de", fmt.Sprintf("Die Gewerkschaft vertritt jeden %s im Betrieb.", w))
	}
	fixed := []struct{ lang, text string }{
		{"de", "Herr der Ringe ist ein langer Film mit vielen Szenen."},
		{"de", "Der Herr der Fliegen steht im Regal."},
		{"de", "Frau und Mann sind gleichberechtigt."},
		{"de", "Im Mai war das Wetter schön, im März regnete es."},
		{"de", "Er trägt gern Braun und Weiß, selten Schwarz."},
		{"de", "Montag und Dienstag sind Feiertage in diesem Jahr."},
		{"de", "Die Bestellung 2024-0815 wurde um 14:30 Uhr bearbeitet."},
		{"de", "Version 2.4.1 ist verfügbar und behebt mehrere Fehler."},
		{"de", "Wir haben im letzten Quartal 12345 Einheiten verkauft."},
		{"de", "Der Zeitstempel 1700000000000 zeigt den Beginn der Messung."},
		{"de", "Sendungsnummer 1234567890123456 wurde zugestellt."},
		{"de", "Auftrag 12345678901 ist in Bearbeitung."},
		{"de", "Die Rechnung hat die Nummer 123456789 und ist offen."},
		{"de", "Referenz GB00WEST12345698765432 ist ein Testwert."},
		{"de", "Das Treffen findet am 12.03.2025 in Raum B AB 12 statt."},
		{"de", "Der Preis beträgt 99999 Cent und ist fest."},
		{"de", "Die Genauigkeit liegt bei 0,95 und die Latenz bei 12 ms."},
		{"de", "Sehr geehrte Damen und Herren, wir bedanken uns für Ihre Nachricht."},
		{"de", "Bei Fragen wenden Sie sich an den Kundenservice."},
		{"de", "Das Team trifft sich am Dienstag zur Besprechung der Ergebnisse."},
		{"de", "Hallo zusammen, die Unterlagen sind jetzt vollständig."},
		{"de", "Mit freundlichen Grüßen\nIhr Kundenservice"},
		{"de", "Name: Datei nicht gefunden"},
		{"de", "Ansprechpartner: bitte an die Zentrale wenden"},
		{"de", "Die Familie hat ein neues Haus gekauft und zieht im Herbst um."},
		{"de", "Frau hat gesagt, dass der Zug Verspätung hat."},
		{"de", "Berlin, Hamburg und München sind große Städte."},
		{"de", "Die Mannschaft spielt heute Abend gegen den Tabellenführer."},
		{"de", "Ich bin Lehrer und arbeite an einer Grundschule."},
		{"de", "Sie können den Bericht im Anhang finden."},
		{"en", "The quick brown fox jumps over the lazy dog."},
		{"en", "Please pay the Bill before the end of the month."},
		{"en", "The Rose Garden is open from nine to five."},
		{"en", "Art Gallery owners meet on Tuesday."},
		{"de", "Im August Termin beim Arzt. Morgen habe ich einen Termin."},
		{"de", "Ende August Ferien in den Bergen."},
		{"de", "Der Ernst Lage wird im Bericht beschrieben."},
		{"de", "Max Dauer beträgt zwei Stunden, die Dauer ist begrenzt."},
		{"de", "Der Wolf Bestand wächst in diesem Gebiet."},
		{"de", "Der Roman Kapitel für Kapitel gelesen."},
		{"de", "Die Mark Schwankungen waren im Jahr groß."},
		{"en", "The Christian Science Monitor published the story."},
		{"en", "Frank Feedback is welcome at any time."},
		{"en", "Mark All as Read"},
		{"en", "Dear Sir or Madam, we are writing about your order."},
		{"en", "Mark the box if you agree with the terms."},
		{"en", "Will you join us for lunch on Friday?"},
		{"en", "The Baker Street station is closed for repairs."},
		{"en", "Order 2024-0815 was processed at 14:30 and shipped on 12 March."},
		{"en", "Version 2.4.1 fixes several bugs reported last week."},
		{"en", "We sold 12345 units in the last quarter."},
		{"en", "Tracking number 1234567890123456 was delivered."},
		{"en", "Regards,\nThe Support Team"},
		{"en", "Contact: support team during business hours"},
		{"en", "Hi everyone, the documents are complete now."},
		{"en", "I am a teacher and work at a primary school."},
		{"en", "This is a test of the system under heavy load."},
		{"en", "Thanks for your help and have a great weekend."},
	}
	for _, f := range fixed {
		add(f.lang, f.text)
	}
	return out
}

// markedSample parses text with {{TYPE|value}} markers into a sample.
func markedSample(lang, kind, marked string) sample {
	b := new(builder)
	rest := marked
	for {
		i := strings.Index(rest, "{{")
		if i < 0 {
			b.lit(rest)
			break
		}
		j := strings.Index(rest[i:], "}}")
		typ, val, _ := strings.Cut(rest[i+2:i+j], "|")
		b.lit(rest[:i])
		b.val(typ, val)
		rest = rest[i+j+2:]
	}
	return b.sample(lang, kind)
}

// handwritten returns running text written by hand, with markers for the
// expected detections. It is less regular than the template sentences and
// includes names inside longer sentences, hyphenated and non-ASCII names, and
// sentences that mix several identifier types.
func handwritten() []sample {
	pos := []struct{ lang, text string }{
		{"de", "Ich habe gestern mit {{NAME|Katharina Weiß}} über das Projekt gesprochen, sie meldet sich nächste Woche."},
		{"de", "Laut Dr. {{NAME|Okonkwo}} ist das Medikament für die meisten Patienten gut verträglich."},
		{"de", "Die Mail von {{NAME|Sabine Kowalski}} kam gestern Abend an und ist noch unbeantwortet."},
		{"de", "Bitte bestätige den Termin mit {{NAME|Fatma Yılmaz}} bis Mittwoch."},
		{"de", "Der Kunde, Herr {{NAME|Kowalczyk}}, möchte seinen Vertrag zum Jahresende kündigen."},
		{"de", "Rückfragen bitte an {{NAME|Lena Hoffmann-Berger}} unter {{PHONE|0170 1234567}}."},
		{"de", "Von: {{NAME|Max Mustermann}} <{{EMAIL|max.mustermann@example.com}}>\nBetreff: Rechnung"},
		{"de", "Das Protokoll hat {{NAME|Svenja}} geschrieben und an alle verschickt."},
		{"de", "Familie {{NAME|Özdemir}} zieht im Frühjahr nach Hamburg um."},
		{"de", "Wir haben {{NAME|Hans-Peter Albrecht}} als neuen Leiter der Abteilung gewonnen."},
		{"de", "Sehr geehrte Frau {{NAME|Brandt}}, wir bestätigen den Eingang Ihrer Unterlagen."},
		{"de", "Die Überweisung geht an {{NAME|Thomas Lindner}}, IBAN {{IBAN|DE89 3704 0044 0532 0130 00}}."},
		{"de", "Notiere bitte: {{NAME|Dominik Reuter}} hat Urlaub vom 5. bis zum 19. August."},
		{"de", "Weiterleiten an Frau Dr. {{NAME|Ingrid Vogelsang}}"},
		{"en", "I spoke with {{NAME|Michael Johnson}} yesterday about the contract renewal."},
		{"en", "Thanks, {{NAME|Priya}}! That helps a lot."},
		{"en", "The report was written by {{NAME|Wei Zhang}} and reviewed by {{NAME|Fatima Al-Hassan}}."},
		{"en", "Hello team, this is {{NAME|Oluwaseun Adeyemi}} from finance with a quick update."},
		{"en", "Please ask Dr. {{NAME|Patel}} to sign the form before Friday."},
		{"en", "Our new hire {{NAME|Sarah Connor-Brooks}} starts on Monday, her email is {{EMAIL|sarah.connor@example.org}}."},
		{"en", "From: {{NAME|Daniel Fischer}}\nSent: Tuesday\nSubject: Quarterly numbers"},
		{"en", "Could you forward this to {{NAME|Emma Wilson}} and cc {{NAME|Liam O'Brien}}?"},
	}
	var out []sample
	for _, p := range pos {
		out = append(out, markedSample(p.lang, "hand-pos", p.text))
	}
	neg := []struct{ lang, text string }{
		{"de", "Die Anwendung speichert keine Prompts. Alle Anfragen laufen durch einen Proxy, der Metadaten wie Token-Zahlen und Antwortzeiten erfasst. Der Betrieb ist für kleine Teams gedacht, die ihre Modelle selbst hosten, und lässt sich mit einer einzigen Konfigurationsdatei einrichten."},
		{"de", "Im ersten Quartal wurden 340 Tickets bearbeitet. Die durchschnittliche Bearbeitungszeit sank von vier Stunden auf zwei Stunden und zehn Minuten. Besonders die Anfragen zur Rechnungsstellung konnten schneller beantwortet werden, weil die Vorlagen überarbeitet wurden."},
		{"de", "Der Koch bereitet das Menü vor, während der Bäcker die Brötchen liefert. Die Fischer fahren früh aus, und der Bauer bringt Milch und Eier zum Markt. Am Abend trifft sich das ganze Dorf auf dem Platz."},
		{"de", "Bitte prüfe, ob der Build auf Version 2.4.1 durchläuft. Falls der Test in Zeile 120 fehlschlägt, starte den Container neu und setze die Variable LOG_LEVEL auf debug. Die Logs findest du unter /var/log/app."},
		{"de", "Wir planen die Roadmap für das nächste Halbjahr. Wichtig sind die Themen Sicherheit, Performance und Dokumentation. Außerdem soll das Onboarding für neue Kolleginnen und Kollegen vereinfacht werden."},
		{"de", "Montag bis Freitag ist das Büro von 8 bis 17 Uhr besetzt. Am Samstag und Sonntag ist geschlossen. Im Dezember gelten abweichende Zeiten, die wir rechtzeitig bekannt geben."},
		{"de", "Der Vertrag läuft bis zum 31.12.2026 und verlängert sich automatisch um ein Jahr. Eine Kündigung ist drei Monate vor Ablauf schriftlich möglich. Änderungen der Preise werden sechs Wochen im Voraus mitgeteilt."},
		{"de", "Schwarz, Rot und Gold sind die Farben der Flagge. Die Braun-Töne im Logo wurden durch ein helles Grau ersetzt, und der Hintergrund bleibt Weiß. Klein gedruckte Hinweise wurden vergrößert."},
		{"en", "The service does not store prompts. Every request goes through a proxy that records metadata such as token counts and latency. It is meant for small teams that host their own models and can be configured with a single file."},
		{"en", "In the first quarter we closed 340 tickets. The average handling time dropped from four hours to two hours and ten minutes. Billing questions in particular were answered faster because the templates were rewritten."},
		{"en", "Please check whether the build passes on version 2.4.1. If the test on line 120 fails, restart the container and set LOG_LEVEL to debug. The logs are under /var/log/app."},
		{"en", "We are planning the roadmap for the next half year. Security, performance and documentation matter most. The onboarding for new colleagues should also get simpler, and the Rose Garden office will be renovated."},
		{"en", "The office is open Monday to Friday from 8 to 5. It is closed on Saturday and Sunday. In December different hours apply, which we will announce in time. Please pay the Bill before the end of the month."},
		{"en", "The contract runs until 31 December 2026 and renews automatically for one year. Notice must be given in writing three months before expiry. Price changes are announced six weeks in advance."},
		{"en", "Mark the checkbox if you agree. Will you join the call on Thursday? The Baker Street branch handles returns, and the Art Gallery on the second floor is open to visitors."},
	}
	for _, n := range neg {
		out = append(out, sample{Text: n.text, Spans: []span{}, Lang: n.lang, Kind: "hand-neg"})
	}
	return out
}

// officialVectors are positives built on published specimen and test numbers
// that this project did not generate: IBAN examples of the IBAN registry and
// national banks, payment card test numbers, the ICAO Doc 9303 specimen
// document number, and the example federal tax numbers of the state tax
// authorities. The kind is "official".
func officialVectors() []sample {
	pos := []struct{ lang, text string }{
		{"de", "Bitte überweisen Sie auf {{IBAN|DE89 3704 0044 0532 0130 00}} bis Freitag."},
		{"en", "Wire the amount to {{IBAN|GB82 WEST 1234 5698 7654 32}} please."},
		{"de", "Konto: {{IBAN|FR76 3000 6000 0112 3456 7890 189}}"},
		{"de", "Zahlung an {{IBAN|IT60 X054 2811 1010 0000 0123 456}} erbeten."},
		{"en", "Our Spanish account is {{IBAN|ES91 2100 0418 4502 0005 1332}}."},
		{"de", "Schweizer Konto {{IBAN|CH93 0076 2011 6238 5295 7}} nutzen."},
		{"de", "NL-Konto {{IBAN|NL91ABNA0417164300}} ist hinterlegt."},
		{"en", "Test card {{CREDIT_CARD|4111 1111 1111 1111}} was declined."},
		{"en", "Mastercard test number {{CREDIT_CARD|5555 5555 5555 4444}} works in the sandbox."},
		{"en", "Amex test number {{CREDIT_CARD|3782 822463 10005}} works in the sandbox."},
		{"en", "JCB test number {{CREDIT_CARD|3530 1113 3330 0000}} works in the sandbox."},
		{"en", "Discover test number {{CREDIT_CARD|6011111111111117}} works in the sandbox."},
		{"en", "Passport number {{DE_PASSPORT|L898902C36}} in the machine readable zone."},
		{"de", "Personalausweis {{DE_ID_CARD|LZ6311T47}} liegt dem Antrag bei."},
		{"de", "Personalausweis IDD<<{{DE_ID_CARD|L01X00T471}}<<<<<<<<<<<<<<<"},
		{"de", "Steuernummer {{DE_TAX_NUMBER|2893081508152}} (Baden-Württemberg)."},
		{"de", "Steuernummer {{DE_TAX_NUMBER|2129081508158}} (Schleswig-Holstein)."},
		{"de", "Steuernummer {{DE_TAX_NUMBER|4151081508156}} (Thüringen)."},
	}
	var out []sample
	for _, p := range pos {
		out = append(out, markedSample(p.lang, "official", p.text))
	}
	return out
}

// developerNegatives are texts developers paste into prompts: stack traces,
// logs, JSON, SQL and configuration. They contain numbers and dotted names but
// no personal data.
func developerNegatives() []sample {
	texts := []string{
		"at com.example.service.UserService.load(UserService.java:142)\n\tat java.base/java.lang.Thread.run(Thread.java:833)",
		"Traceback (most recent call last):\n  File \"/app/main.py\", line 88, in handle\n    raise ValueError(\"bad id 4711\")",
		"{\"id\": 1700000000123, \"orderId\": \"A-2024-000815\", \"count\": 12345, \"version\": \"2.4.1.3\"}",
		"service/api ClusterIP 10.96.12.5 <none> 8080/TCP 12d",
		"pod/api-7d9f8c5b6-x2k4p 1/1 Running 0 3d 10.244.1.17 node-3",
		"SELECT id, name FROM users WHERE created_at > '2024-03-12 14:30:00' AND id IN (1001, 1002, 1003);",
		"ports:\n  - \"8080:80\"\n  - \"127.0.0.1:5432:5432\"\nimage: postgres:16.2",
		"Upgrade from v1.12.3 to 2.0.0-rc.1 (build 20240312.5)",
		"commit 3f2a9c1d4e5b6a7f8091a2b3c4d5e6f708192a3b by the build bot",
		"request_id=550e8400-e29b-41d4-a716-446655440000 status=200",
		"eth0 link/ether 02:42:ac:11:00:02 brd ff:ff:ff:ff:ff:ff",
		"2024-03-12 14:30:05,123 INFO [main] started in 4.567 seconds",
		"TODO fill in order 0815 and customer 4711 before release",
		"std::vector<int> v; A::B::run(); Foo::Bar baz;",
		"digest sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"level=info msg=\"cache hit\" key=user:42 ttl=3600 size=12345",
		"func (s *Server) Handle(ctx context.Context) error { return nil }",
		"192.168.1.10 - - [12/Mar/2024:14:30:05 +0000] \"GET /api/v1/items?id=1234567890 HTTP/1.1\" 200 5123",
		"timeout: 30s\nretries: 3\nmax_connections: 100000",
		"id,qty,price\n1001,12,19.99\n1002,7,5.49",
		"{\"timestamp\": 1710254405123, \"bytes\": 123456789}",
		"[assembly: AssemblyVersion(\"1.2.3.4\")]",
		"REF-2024-0815-001 was closed by the nightly job",
		"kubectl get svc -n kube-system | grep 10.0.0.1",
		"{\"timestamp\":1767225600009}",
		"Ref 2024-0815-0001-0023 was archived",
		"Ref 4111-1111-1111-1112 was archived",
		"Ref 9111 1111 1111 1112 was archived",
		"Order 135436789012345 shipped",
		"version 1.2.3.4 shipped",
		"call A::B and Fa::Ca and std::map<int>",
		"Ticket 2024-0815-001 and REF-2024-0815-001 closed",
		"Am 01/02/2024 und 12/03/2023 war das Büro geschlossen.",
		"code lz6311t475 wurde gebucht",
		"Dr Dr Dr Dr Dr Dr Dr Dr Dr Dr",
	}
	out := make([]sample, 0, len(texts))
	for _, t := range texts {
		out = append(out, sample{Text: t, Spans: []span{}, Lang: "en", Kind: "dev-neg"})
	}
	return out
}

// formattingEdgeCases are identifiers written the way people really type them.
func formattingEdgeCases() []sample {
	pos := []struct{ lang, text string }{
		{"de", "iban: {{IBAN|de89 3704 0044 0532 0130 00}}"},
		{"de", "IBAN {{IBAN|DE89  3704  0044  0532  0130  00}} (doppelte Leerzeichen)"},
		{"de", "IBAN {{IBAN|DE89	3704	0044	0532	0130	00}} (Tabs)"},
		{"de", "Konto ({{IBAN|DE89370400440532013000}}), bitte prüfen."},
		{"en", "Card {{CREDIT_CARD|4111-1111-1111-1111}} expires soon."},
		{"en", "Mail {{EMAIL|Max.Mustermann+tag@Example.COM}} for details."},
		{"de", "Kennzeichen {{DE_KFZ|HH-AB 1234}} steht vor der Tür."},
		{"en", "Card {{CREDIT_CARD|4111 1111 1111 1111}} 128 CVV was entered."},
		{"en", "Card {{CREDIT_CARD|4111 1111 1111 1111}} 1234 CVV was entered."},
		{"en", "Kreditkarte {{CREDIT_CARD|135436789012345}} wurde belastet."},
		{"de", "Tel/{{PHONE|0170-1234567}} bitte zurückrufen."},
		{"de", "Tel.:{{PHONE|0170 1234567}} bitte zurückrufen."},
		{"de", "Fax/{{PHONE|030 12345678}} ist erreichbar."},
		{"en", "Reisepass MRZ Zeile 2: {{DE_PASSPORT|C26311T473}}D<<9001011M2801013<<<<<<<<<<<<<<04"},
		{"en", "link-local {{IP_ADDRESS|fe80::1}} and documentation {{IP_ADDRESS|2001::1}} are reachable."},
		{"en", "Release notes mention version 1.2.3.4, but client IP: {{IP_ADDRESS|8.8.4.4}} sent the request."},
		{"de", "Zwei Testkarten {{CREDIT_CARD|4111 1111 1111 1111}} {{CREDIT_CARD|5555 5555 5555 4444}} liegen vor."},
		{"de", "Zwei Konten {{IBAN|DE89 3704 0044 0532 0130 00}} {{IBAN|GB82 WEST 1234 5698 7654 32}} sind hinterlegt."},
		{"en", "Card {{CREDIT_CARD|4111 1111 1111 1111}}, 123 expires 12/29."},
		{"en", "Card {{CREDIT_CARD|4111 1111 1111 1111}}/123 expires 12/29."},
		{"en", "UATP {{CREDIT_CARD|135436789012345}} was used for the booking."},
		{"de", "Tel. {{PHONE|030/12345678}} erreichbar bis 17 Uhr."},
		{"de", "Büro {{PHONE|0711/123456}} oder mobil."},
		{"de", "Reisepass {{DE_PASSPORT|c26311t47}} wurde kopiert."},
	}
	var out []sample
	for _, p := range pos {
		out = append(out, markedSample(p.lang, "format", p.text))
	}
	return out
}
