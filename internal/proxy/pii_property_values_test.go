package proxy

// Generators of invented values, surroundings and serializations for the
// property tests of the request filter. Every value is made up; the check
// digits are computed so that the recognizers accept the numbers.

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"unicode/utf16"
)

// sample is one generated value with the words that mark it in running text.
type sample struct {
	kind  string
	cue   string
	value string
}

func digits(r *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('0' + r.IntN(10))
	}
	return string(b)
}

func pick(r *rand.Rand, list ...string) string { return list[r.IntN(len(list))] }

func letters(r *rand.Rand, set string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = set[r.IntN(len(set))]
	}
	return string(b)
}

func luhnComplete(body string) string {
	sum := 0
	for i := 0; i < len(body); i++ {
		d := int(body[len(body)-1-i] - '0')
		if i%2 == 0 {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return body + fmt.Sprint((10-sum%10)%10)
}

func ibanFor(country, bban string) string {
	rem := 0
	for _, c := range bban + country + "00" {
		v := int(c - '0')
		if c >= 'A' {
			v = int(c-'A') + 10
			rem = (rem*100 + v) % 97
			continue
		}
		rem = (rem*10 + v) % 97
	}
	return fmt.Sprintf("%s%02d%s", country, 98-rem, bban)
}

func group(s, sep string, n int) string {
	var parts []string
	for len(s) > n {
		parts = append(parts, s[:n])
		s = s[n:]
	}
	return strings.Join(append(parts, s), sep)
}

func mod1110(body string) int {
	product := 10
	for i := 0; i < len(body); i++ {
		total := (int(body[i]-'0') + product) % 10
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

func taxID(r *rand.Rand) string {
	for {
		body := fmt.Sprint(1+r.IntN(9)) + digits(r, 9)
		ok := true
		for d := '0'; d <= '9'; d++ {
			ok = ok && strings.Count(body, string(d)) <= 3
		}
		if ok {
			return body + fmt.Sprint(mod1110(body))
		}
	}
}

func icaoNumber(r *rand.Rand) string {
	const set = "CFGHJKLMNPRTVWXYZ"
	s := letters(r, set, 1) + letters(r, set+"0123456789", 7) + digits(r, 1)
	total := 0
	for i, c := range s {
		v := int(c - '0')
		if c >= 'A' {
			v = int(c-'A') + 10
		}
		total += v * []int{7, 3, 1}[i%3]
	}
	return s + fmt.Sprint(total%10)
}

func weighted(ds []int, weights []int) int {
	total := 0
	for i, d := range ds {
		p := d * weights[i]
		total += p/10 + p%10
	}
	return total % 10
}

func ints(s string) []int {
	out := make([]int, len(s))
	for i := range s {
		out[i] = int(s[i] - '0')
	}
	return out
}

func rvnr(r *rand.Rand) string {
	head := digits(r, 2) + fmt.Sprintf("%02d%02d%02d", 1+r.IntN(28), 1+r.IntN(12), r.IntN(100))
	letter := r.IntN(26)
	serial := digits(r, 2)
	ds := append(ints(head), (letter+1)/10, (letter+1)%10)
	ds = append(ds, ints(serial)...)
	return head + string(rune('A'+letter)) + serial + fmt.Sprint(weighted(ds, []int{2, 1, 2, 5, 7, 1, 2, 1, 2, 1, 2, 1}))
}

func kvnr(r *rand.Rand) string {
	letter := r.IntN(26)
	body := digits(r, 8)
	ds := append([]int{(letter + 1) / 10, (letter + 1) % 10}, ints(body)...)
	return string(rune('A'+letter)) + body + fmt.Sprint(weighted(ds, []int{1, 2, 1, 2, 1, 2, 1, 2, 1, 2}))
}

func lanr(r *rand.Rand) string {
	body := digits(r, 6)
	total := 0
	for i, d := range ints(body) {
		total += d * []int{4, 9}[i%2]
	}
	return body + fmt.Sprint((10-total%10)%10) + digits(r, 2)
}

func ahv(r *rand.Rand) string {
	body := "756" + digits(r, 9)
	sum := 0
	for i, d := range ints(body) {
		sum += d * []int{1, 3}[i%2]
	}
	n := body + fmt.Sprint((10-sum%10)%10)
	sep := pick(r, ".", " ", "")
	return n[:3] + sep + n[3:7] + sep + n[7:11] + sep + n[11:]
}

func uid(r *rand.Rand) string {
	for {
		body := digits(r, 8)
		sum := 0
		for i, d := range ints(body) {
			sum += d * []int{5, 4, 3, 2, 7, 6, 5, 4}[i]
		}
		if check := (11 - sum%11) % 11; check < 10 {
			n := body + fmt.Sprint(check)
			return "CHE-" + n[:3] + "." + n[3:6] + "." + n[6:]
		}
	}
}

func svnr(r *rand.Rand) string {
	for {
		serial := fmt.Sprint(100 + r.IntN(900))
		date := fmt.Sprintf("%02d%02d%02d", 1+r.IntN(28), 1+r.IntN(12), r.IntN(100))
		sum := 0
		for i, d := range ints(serial) {
			sum += d * []int{3, 7, 9}[i]
		}
		for i, d := range ints(date) {
			sum += d * []int{5, 8, 4, 2, 1, 6}[i]
		}
		if check := sum % 11; check < 10 {
			return serial + fmt.Sprint(check) + pick(r, " ", "") + date
		}
	}
}

var (
	givenNames  = []string{"Jens", "Frieda", "Jürgen", "Sabine", "Mareike", "Thorsten", "Björn", "Katharina"}
	familyNames = []string{"Schwarzkopf", "Müllerhain", "Quastberg", "Öztürkmann", "Grünewaldt", "Weißenfels", "Brinkhorst"}
)

// policyTermList holds the own terms of the test organization, one of each
// kind with characters that need escaping among them.
var policyTermList = []struct{ term, typ string }{
	{"Quinby Vexhold", "NAME"},
	{"Zorvan Metallwerke", "ORG"},
	{"Obertraufach", "LOCATION"},
	{"Projekt Nachtfalke-7", "CUSTOM"},
	{`Verbund "Blauhecht" Nord`, "CUSTOM"},
	{`Ablage QZX\VRM`, "CUSTOM"},
	{"Grünspechtkammer Süd", "CUSTOM"},
}

// valueKinds lists every generator.
var valueKinds = []func(r *rand.Rand) sample{
	func(r *rand.Rand) sample {
		local := pick(r, "jens.", "f_", "k-", "") + letters(r, "abcdefghkmnpqrstvwxz", 7)
		return sample{"EMAIL", pick(r, "", "Mail", "Kontakt"), local + "@" + letters(r, "abcdefghkmnpqrstvwxz", 8) + pick(r, ".de", ".example", ".co.uk")}
	},
	func(r *rand.Rand) sample {
		v := pick(r, "+49 171 ", "0171 ", "+49 30 ", "030/", "+43 1 ", "+41 44 ", "0049 89 ", "+1 415 ") + digits(r, 3) + pick(r, "", " ", "-") + digits(r, 4)
		return sample{"PHONE", pick(r, "", "Telefon", "Tel.", "Handy"), v}
	},
	func(r *rand.Rand) sample {
		return sample{"PHONE_US", pick(r, "Phone", "Call"), fmt.Sprintf("(%d) %d-%s", 201+r.IntN(700), 201+r.IntN(700), digits(r, 4))}
	},
	func(r *rand.Rand) sample {
		iban := ibanFor("DE", digits(r, 18))
		switch r.IntN(5) {
		case 0:
			iban = ibanFor("AT", digits(r, 16))
		case 1:
			iban = ibanFor("CH", digits(r, 17))
		case 2:
			iban = ibanFor("GB", letters(r, "ABCDEFGH", 4)+digits(r, 14))
		}
		if sep := pick(r, "", " ", "\t", "  "); sep != "" {
			iban = group(iban, sep, 4)
		}
		return sample{"IBAN", pick(r, "", "IBAN", "Konto"), iban}
	},
	func(r *rand.Rand) sample {
		n := luhnComplete(pick(r, "4", "51", "55") + digits(r, 14))[:16]
		n = luhnComplete(n[:15])
		if sep := pick(r, "", " ", "-"); sep != "" {
			n = group(n, sep, 4)
		}
		return sample{"CREDIT_CARD", pick(r, "", "Karte", "Visa"), n}
	},
	func(r *rand.Rand) sample { return sample{"TAX_ID", pick(r, "", "Steuer-ID"), taxID(r)} },
	func(r *rand.Rand) sample {
		return sample{"DE_TAX_NUMBER", "Steuernummer", digits(r, 3) + "/" + digits(r, 3) + "/" + digits(r, 5)}
	},
	func(r *rand.Rand) sample { return sample{"DE_SOCIAL_SECURITY", "Rentenversicherungsnummer", rvnr(r)} },
	func(r *rand.Rand) sample {
		return sample{"DE_KFZ", "Kennzeichen", pick(r, "B", "HH", "MÜ", "TÖL") + "-" + letters(r, "ABCDEFGHK", 2) + " " + fmt.Sprint(100+r.IntN(9000))}
	},
	func(r *rand.Rand) sample { return sample{"DE_ID_CARD", "Personalausweis", icaoNumber(r)} },
	func(r *rand.Rand) sample { return sample{"DE_PASSPORT", "Reisepass", icaoNumber(r)} },
	func(r *rand.Rand) sample {
		return sample{"DE_PLZ", "PLZ", fmt.Sprintf("%05d", 1100+r.IntN(98000))}
	},
	func(r *rand.Rand) sample {
		return sample{"DE_HANDELSREGISTER", "Amtsgericht", pick(r, "HRB ", "HRA ") + fmt.Sprint(10000+r.IntN(90000))}
	},
	func(r *rand.Rand) sample {
		body := fmt.Sprint(1+r.IntN(9)) + digits(r, 7)
		return sample{"DE_VAT_ID", "USt-IdNr", "DE" + body + fmt.Sprint(mod1110(body))}
	},
	func(r *rand.Rand) sample { return sample{"DE_LANR", "LANR", lanr(r)} },
	func(r *rand.Rand) sample { return sample{"DE_BSNR", "BSNR", fmt.Sprint(1+r.IntN(9)) + digits(r, 8)} },
	func(r *rand.Rand) sample { return sample{"DE_HEALTH_INSURANCE", "Versichertennummer", kvnr(r)} },
	func(r *rand.Rand) sample {
		return sample{"DE_FUEHRERSCHEIN", "Führerscheinnummer", letters(r, "BFGHJ", 2) + digits(r, 8) + digits(r, 1)}
	},
	func(r *rand.Rand) sample { return sample{"CH_AHV", pick(r, "", "AHV"), ahv(r)} },
	func(r *rand.Rand) sample { return sample{"CH_UID", pick(r, "", "UID"), uid(r)} },
	func(r *rand.Rand) sample { return sample{"AT_SVNR", "SVNR", svnr(r)} },
	func(r *rand.Rand) sample {
		return sample{"IPV4", pick(r, "Server", "IP"), fmt.Sprintf("%d.%d.%d.%d", 80+r.IntN(100), 10+r.IntN(240), 10+r.IntN(240), 10+r.IntN(240))}
	},
	func(r *rand.Rand) sample {
		return sample{"IPV6", pick(r, "", "IP"), "2a02:" + letters(r, "123456789abcdef", 4) + ":" + letters(r, "123456789abcdef", 4) + "::" + letters(r, "123456789abcdef", 3)}
	},
	func(r *rand.Rand) sample {
		return sample{"NAME_TITLE", pick(r, "Herr", "Frau", "Frau Dr."), pick(r, familyNames...)}
	},
	func(r *rand.Rand) sample {
		return sample{"NAME_FULL", pick(r, "", "Ansprechpartner:", "Kunde:"), pick(r, givenNames...) + " " + pick(r, familyNames...)}
	},
	func(r *rand.Rand) sample {
		term := policyTermList[r.IntN(len(policyTermList))]
		return sample{"TERM_" + term.typ, "", term.term}
	},
}

// surroundings put around a value in the innermost text.
var (
	textBefore = []string{"", "", "Text ", "erste Zeile\n", "x\t", "\"", "(", "[", "{", "Notiz: ", "ü", "ü ", "😀", "😀 ", "Öl\n", "\r\n", "- ", "| ", "=", `C:\neu\ `, "\n\n", "er sagte \"", "a/", "Ärger:\t"}
	textAfter  = []string{"", "", " ok", "\nnaechste Zeile", "\t1", "\"", ")", "]", "}", ":", ",", ".", "ü", " ü", "😀", "\r\n", " |", `\`, "/b", " \\o/", "\n"}
	cueJoints  = []string{" ", " ", ": ", "\n", ":\n", "\t", " = \"", " \"", " (", ":"}
)

// plainCase is the innermost text of one case and the values in it.
type plainCase struct {
	before, after string
	values        []sample
	joints        []string
}

func newPlainCase(r *rand.Rand) plainCase {
	c := plainCase{before: pick(r, textBefore...), after: pick(r, textAfter...)}
	n := 1
	if r.IntN(5) == 0 {
		n = 2 + r.IntN(2)
	}
	for range n {
		c.values = append(c.values, valueKinds[r.IntN(len(valueKinds))](r))
		c.joints = append(c.joints, pick(r, cueJoints...))
	}
	return c
}

// text renders the case; spell renders each value.
func (c plainCase) text(spell func(string) string) string {
	var b strings.Builder
	b.WriteString(c.before)
	for i, s := range c.values {
		if i > 0 {
			b.WriteString(pick2(i, " und ", "; ", "\n"))
		}
		if s.cue != "" {
			joint := c.joints[i]
			if s.kind == "NAME_TITLE" {
				joint = " "
			}
			b.WriteString(s.cue + joint)
		}
		b.WriteString(spell(s.value))
	}
	b.WriteString(c.after)
	return b.String()
}

func pick2(i int, list ...string) string { return list[i%len(list)] }

func asIs(s string) string { return s }

// spellEscaped writes characters of s as \uXXXX sequences, each with
// probability share.
func spellEscaped(r *rand.Rand, s string, share float64) string {
	format := pick(r, `\u%04x`, `\u%04X`)
	var b strings.Builder
	for _, c := range s {
		switch {
		case r.Float64() >= share:
			// Characters that would change the meaning next to escapes stay
			// escaped.
			switch c {
			case '\\':
				b.WriteString(`\\`)
			case '"':
				b.WriteString(`\"`)
			case '\t':
				b.WriteString(`\t`)
			default:
				b.WriteRune(c)
			}
		case c > 0xffff:
			hi, lo := utf16.EncodeRune(c)
			fmt.Fprintf(&b, format+format, hi, lo)
		default:
			fmt.Fprintf(&b, format, c)
		}
	}
	return b.String()
}

func marshalString(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// asciiJSON writes every non-ASCII character of the JSON document s as an
// escape, which is the same document.
func asciiJSON(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch {
		case c < 0x80:
			b.WriteRune(c)
		case c > 0xffff:
			hi, lo := utf16.EncodeRune(c)
			fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(&b, `\u%04x`, c)
		}
	}
	return b.String()
}

// serialize wraps s in levels of JSON serialization.
func serialize(r *rand.Rand, s string, levels int) string {
	for range levels {
		switch r.IntN(4) {
		case 0:
			s = marshalString(map[string]string{"note": s})
		case 1:
			s = marshalString([]string{"row", s})
		case 2:
			s = marshalString(s)
		default:
			b, err := json.MarshalIndent(map[string]any{"ok": true, "note": s}, "", "  ")
			if err != nil {
				panic(err)
			}
			s = string(b)
		}
		if r.IntN(4) == 0 {
			s = asciiJSON(s)
		}
		if r.IntN(6) == 0 {
			s = strings.ReplaceAll(s, "/", `\/`)
		}
	}
	return s
}

// embed puts s into prose, a log line or source code.
func embed(r *rand.Rand, s string) string {
	switch r.IntN(7) {
	case 0:
		return "Ergebnis: " + s + " (fertig)"
	case 1:
		return "2026-01-02T10:00:00Z INFO payload=" + s + " status=200"
	case 2:
		return "const payload = " + s + ";\nsend(payload);"
	case 3:
		return "```json\n" + s + "\n```"
	}
	return s
}
