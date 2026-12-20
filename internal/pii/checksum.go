package pii

// The check digit algorithms for the German identifiers in this file (tax ID,
// pension insurance number, ID card, passport, doctor number, health insurance
// number, VAT ID) are derived from the German recognizers of Presidio, MIT
// License, Copyright (c) Presidio Contributors. See the NOTICE file at the
// repository root.

import (
	"net/netip"
	"strings"
)

// ibanLengths maps an ISO 3166 country code to the total IBAN length
// (country code + check digits + BBAN) defined by the IBAN registry.
var ibanLengths = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28, "BA": 20, "BE": 16, "BG": 22,
	"BH": 22, "BI": 27, "BR": 29, "BY": 28, "CH": 21, "CR": 22, "CY": 28, "CZ": 24,
	"DE": 22, "DJ": 27, "DK": 18, "DO": 28, "EE": 20, "EG": 29, "ES": 24, "FI": 18,
	"FK": 18, "FO": 18, "FR": 27, "GB": 22, "GE": 22, "GI": 23, "GL": 18, "GR": 27,
	"GT": 28, "HR": 21, "HU": 28, "IE": 22, "IL": 23, "IQ": 23, "IS": 26, "IT": 27,
	"JO": 30, "KW": 30, "KZ": 20, "LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20,
	"LV": 21, "LY": 25, "MC": 27, "MD": 24, "ME": 22, "MK": 19, "MN": 20, "MR": 27,
	"MT": 31, "MU": 30, "NI": 28, "NL": 18, "NO": 15, "OM": 23, "PK": 24, "PL": 28,
	"PS": 29, "PT": 25, "QA": 29, "RO": 24, "RS": 22, "RU": 33, "SA": 24, "SC": 31,
	"SD": 18, "SE": 24, "SI": 19, "SK": 24, "SM": 27, "SO": 23, "ST": 25, "SV": 28,
	"TL": 23, "TN": 24, "TR": 26, "UA": 29, "VA": 22, "VG": 24, "XK": 20, "YE": 30,
}

// ibanValid reports whether compact (no separators, upper case) is an IBAN
// with a known country code, the registered length for that country and a
// valid ISO 7064 mod 97-10 check.
func ibanValid(compact string) bool {
	if len(compact) < 15 || len(compact) > 34 {
		return false
	}
	want, ok := ibanLengths[compact[:2]]
	if !ok || want != len(compact) {
		return false
	}
	// Move the first four characters to the end, map letters to 10..35 and
	// compute the remainder modulo 97 incrementally.
	rem := 0
	for i := 0; i < len(compact); i++ {
		c := compact[(i+4)%len(compact)]
		switch {
		case c >= '0' && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			rem = (rem*100 + int(c-'A') + 10) % 97
		default:
			return false
		}
	}
	return rem == 1
}

// luhnValid reports whether digits (ASCII 0-9 only) passes the Luhn check.
func luhnValid(digits string) bool {
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if d < 0 || d > 9 {
			return false
		}
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return len(digits) > 0 && sum%10 == 0
}

// onlyDigits returns s without the characters ' ', '\t' and '-'. The second result
// is false when any other non-digit byte remains.
func onlyDigits(s string) (string, bool) {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			b.WriteByte(c)
		case c == ' ' || c == '-' || c == '\t':
		default:
			return "", false
		}
	}
	return b.String(), true
}

// validation is the tri-state result of a recognizer check, mirroring the
// Optional[bool] contract of the original recognizers: valid raises the score
// to its maximum, invalid discards the match and unknown keeps the pattern
// score.
type validation int

const (
	validUnknown validation = iota
	validPass
	validFail
)

func boolValidation(ok bool) validation {
	if ok {
		return validPass
	}
	return validFail
}

// taxIDValid checks a Steueridentifikationsnummer: 11 digits, first digit not
// 0, no digit more than three times among the first ten, ISO 7064 mod 11,10.
func taxIDValid(s string) validation {
	if len(s) != 11 || s[0] == '0' {
		return validFail
	}
	var counts [10]int
	for i := 0; i < 11; i++ {
		if s[i] < '0' || s[i] > '9' {
			return validFail
		}
		if i < 10 {
			counts[s[i]-'0']++
		}
	}
	for _, c := range counts {
		if c > 3 {
			return validFail
		}
	}
	product := 10
	for i := 0; i < 10; i++ {
		total := (int(s[i]-'0') + product) % 10
		if total == 0 {
			total = 10
		}
		product = (total * 2) % 11
	}
	check := 11 - product
	if check == 10 {
		check = 0
	}
	return boolValidation(check == int(s[10]-'0'))
}

// vatIDValid checks a normalised USt-IdNr (upper case, no separators). A
// structural failure discards the match; a failed heuristic check digit keeps
// the pattern score, because the check digit algorithm is not normative.
func vatIDValid(raw string) validation {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		if r == ' ' || r == '.' || r == '-' || r == '\t' || r == '\n' {
			continue
		}
		b.WriteRune(r)
	}
	n := b.String()
	if len(n) != 11 || !strings.HasPrefix(n, "DE") {
		return validFail
	}
	digits := n[2:]
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return validFail
		}
	}
	product := 10
	for i := 0; i < 8; i++ {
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
	if check == int(digits[8]-'0') {
		return validPass
	}
	return validUnknown
}

// icaoCheck verifies an ICAO Doc 9303 document number with its check digit:
// the last character is the check digit of the characters before it. Weights
// 7, 3, 1 repeat over the number, letters map to 10..35, and the sum modulo 10
// equals the check digit. A German ID card or passport has a nine character
// number, so the checked form has ten characters, as in the machine readable
// zone.
func icaoCheck(s string) bool {
	n := len(s) - 1
	if n < 1 || s[n] < '0' || s[n] > '9' {
		return false
	}
	weights := [3]int{7, 3, 1}
	total := 0
	for i := 0; i < n; i++ {
		c := s[i]
		var v int
		switch {
		case c >= '0' && c <= '9':
			v = int(c - '0')
		case c >= 'A' && c <= 'Z':
			v = int(c-'A') + 10
		default:
			return false
		}
		total += v * weights[i%3]
	}
	return total%10 == int(s[n]-'0')
}

// documentNumberValid checks a German ID card or passport number. The ten
// character form (nine character number plus check digit, as printed in the
// machine readable zone) is verified. The nine character number printed on
// the document has no check digit, so it stays unknown and needs a cue word.
func documentNumberValid(s string) validation {
	s = strings.ToUpper(s)
	switch len(s) {
	case 10:
		return boolValidation(icaoCheck(s))
	case 9:
		return validUnknown
	}
	return validFail
}

// rvnrValid checks a Rentenversicherungsnummer (12 characters): plausible
// birth day and month plus the weighted cross-sum check digit.
func rvnrValid(s string) validation {
	s = strings.ToUpper(s)
	if len(s) != 12 || !allDigits(s[:8]) || s[8] < 'A' || s[8] > 'Z' || !allDigits(s[9:]) {
		return validFail
	}
	day := int(s[2]-'0')*10 + int(s[3]-'0')
	month := int(s[4]-'0')*10 + int(s[5]-'0')
	if (day < 1 || (day > 31 && day < 51) || day > 81) || month < 1 || month > 12 {
		return validFail
	}
	letter := int(s[8]-'A') + 1
	effective := make([]int, 0, 12)
	for i := 0; i < 8; i++ {
		effective = append(effective, int(s[i]-'0'))
	}
	effective = append(effective, letter/10, letter%10, int(s[9]-'0'), int(s[10]-'0'))
	weights := [12]int{2, 1, 2, 5, 7, 1, 2, 1, 2, 1, 2, 1}
	total := 0
	for i, d := range effective {
		p := d * weights[i]
		total += p/10 + p%10
	}
	return boolValidation(total%10 == int(s[11]-'0'))
}

// lanrValid checks the KBV check digit of a Lebenslange Arztnummer: weights
// 4,9,4,9,4,9 over the first six digits, check digit is (10 - sum mod 10) mod 10
// at position seven.
func lanrValid(s string) validation {
	if len(s) != 9 || !allDigits(s) {
		return validFail
	}
	weights := [6]int{4, 9, 4, 9, 4, 9}
	total := 0
	for i, w := range weights {
		total += int(s[i]-'0') * w
	}
	return boolValidation(int(s[6]-'0') == (10-total%10)%10)
}

// bsnrValid drops structurally impossible Betriebsstaettennummern. No check
// digit is published, so a plausible number stays unknown.
func bsnrValid(s string) validation {
	if len(s) != 9 || !allDigits(s) || s == "000000000" {
		return validFail
	}
	return validUnknown
}

// kvnrValid checks a Krankenversichertennummer: one letter, eight digits and a
// check digit computed with alternating factors 1,2 over the letter's two
// digit ordinal followed by the eight digits.
func kvnrValid(s string) validation {
	s = strings.ToUpper(s)
	if len(s) != 10 || s[0] < 'A' || s[0] > 'Z' || !allDigits(s[1:]) {
		return validFail
	}
	letter := int(s[0]-'A') + 1
	effective := [10]int{letter / 10, letter % 10}
	for i := 0; i < 8; i++ {
		effective[i+2] = int(s[i+1] - '0')
	}
	total := 0
	for i, d := range effective {
		f := 1
		if i%2 == 1 {
			f = 2
		}
		p := d * f
		total += p/10 + p%10
	}
	return boolValidation(total%10 == int(s[9]-'0'))
}

// plzValid rejects values outside 01001-99998, the assigned postal code range.
func plzValid(s string) validation {
	if len(s) != 5 || s == "01000" || s == "99999" || s[:2] == "00" {
		return validFail
	}
	return validUnknown
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ipv6Valid reports whether s parses as a global-looking IPv6 address:
// loopback, unspecified and IPv4-mapped forms are not treated as PII.
func ipv6Valid(s string) bool {
	addr, err := netip.ParseAddr(s)
	if err != nil || !addr.Is6() || addr.Zone() != "" {
		return false
	}
	return !addr.IsLoopback() && !addr.IsUnspecified() && !addr.Is4In6()
}

// ipv4Valid reports whether s is a dotted quad that is not loopback,
// unspecified or the limited broadcast address.
func ipv4Valid(s string) bool {
	addr, err := netip.ParseAddr(s)
	if err != nil || !addr.Is4() {
		return false
	}
	return !addr.IsLoopback() && !addr.IsUnspecified() && s != "255.255.255.255"
}

// ean13Valid reports whether digits (exactly 13 ASCII digits) carries a valid
// EAN-13 check digit: the digits at odd positions count once, those at even
// positions three times, and the total including the check digit is a
// multiple of 10.
func ean13Valid(digits string) bool {
	if len(digits) != 13 || !allDigits(digits) {
		return false
	}
	sum := 0
	for i := 0; i < 13; i++ {
		d := int(digits[i] - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return sum%10 == 0
}

// ahvValid checks a Swiss AHV number (Versichertennummer) written with dots,
// spaces or none: 13 digits starting with 756 (the country code of
// Switzerland) and a valid EAN-13 check digit.
func ahvValid(match string) validation {
	var b strings.Builder
	for i := 0; i < len(match); i++ {
		if c := match[i]; c >= '0' && c <= '9' {
			b.WriteByte(c)
		}
	}
	n := b.String()
	return boolValidation(strings.HasPrefix(n, "756") && ean13Valid(n))
}

// uidValid checks a Swiss company identification number (UID, "CHE-123.456.789",
// with or without separators and with an optional MWST, TVA or IVA suffix).
// The check digit is 11 minus the weighted sum of the first eight digits
// (weights 5, 4, 3, 2, 7, 6, 5, 4) modulo 11. A result of 10 is never issued,
// so such a number is invalid.
func uidValid(match string) validation {
	var digits [9]int
	n := 0
	for i := 0; i < len(match); i++ {
		c := match[i]
		if c < '0' || c > '9' {
			continue
		}
		if n == len(digits) {
			return validFail
		}
		digits[n] = int(c - '0')
		n++
	}
	if n != len(digits) {
		return validFail
	}
	weights := [8]int{5, 4, 3, 2, 7, 6, 5, 4}
	sum := 0
	for i, w := range weights {
		sum += w * digits[i]
	}
	check := (11 - sum%11) % 11
	return boolValidation(check < 10 && check == digits[8])
}

// svnrValid checks an Austrian Versicherungsnummer, written "1237 010180" or
// without the space (a no-break space or narrow no-break space also works): a
// three digit serial number from 100 to 999, the check digit, and the birth
// date as DDMMYY with a day from 01 to 31 and a month from 01 to 12. The check
// digit is the sum of the nine other digits weighted 3, 7, 9, (check digit),
// 5, 8, 4, 2, 1, 6 modulo 11; a remainder of 10 is never issued.
func svnrValid(match string) validation {
	match = strings.NewReplacer("\u00a0", "", "\u202f", "").Replace(match)
	var digits [10]int
	n := 0
	for i := 0; i < len(match); i++ {
		c := match[i]
		if c == ' ' {
			continue
		}
		if c < '0' || c > '9' || n == len(digits) {
			return validFail
		}
		digits[n] = int(c - '0')
		n++
	}
	if n != len(digits) || digits[0] == 0 {
		return validFail
	}
	day := digits[4]*10 + digits[5]
	month := digits[6]*10 + digits[7]
	if day < 1 || day > 31 || month < 1 || month > 12 {
		return validFail
	}
	weights := [10]int{3, 7, 9, 0, 5, 8, 4, 2, 1, 6}
	sum := 0
	for i, w := range weights {
		sum += w * digits[i]
	}
	check := sum % 11
	return boolValidation(check < 10 && check == digits[3])
}
