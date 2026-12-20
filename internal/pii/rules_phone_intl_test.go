package pii

import (
	"regexp"
	"strings"
	"testing"
)

func TestRulesDetector_PhoneInternational(t *testing.T) {
	t.Parallel()
	d := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true})
	tests := []struct {
		name string
		text string
		want []string
	}{
		{"swiss mobile", "Mobil +41 79 123 45 67 bitte", []string{"PHONE:+41 79 123 45 67"}},
		{"swiss compact", "Tel +41791234567 erreichbar", []string{"PHONE:+41791234567"}},
		{"austrian", "Rufen Sie +43 1 5876543 an", []string{"PHONE:+43 1 5876543"}},
		{"austrian hyphen", "+43-664-1234567", []string{"PHONE:+43-664-1234567"}},
		{"french with trunk zero", "Appel +33 (0)4 67 05 44 12 ok", []string{"PHONE:+33 (0)4 67 05 44 12"}},
		{"german trunk zero", "+49 (0)30 1234567", []string{"PHONE:+49 (0)30 1234567"}},
		{"german parenthesized area code", "+49 (30) 1234567", []string{"PHONE:+49 (30) 1234567"}},
		{"nanp with plus one", "Office +1 (212) 555-0142 open", []string{"PHONE:+1 (212) 555-0142"}},
		{"nanp plus one hyphens", "+1-212-555-0142", []string{"PHONE:+1-212-555-0142"}},
		{"uk", "Call +44 20 7946 0958 today", []string{"PHONE:+44 20 7946 0958"}},
		{"nanp cue parens", "Phone: (212) 555-0142", []string{"PHONE:(212) 555-0142"}},
		{"nanp cue hyphen", "Call 212-555-0142 now", []string{"PHONE:212-555-0142"}},
		{"nanp cue dots", "Mobile 212.555.0142", []string{"PHONE:212.555.0142"}},
		{"nanp cue german", "Telefon 212-555-0142", []string{"PHONE:212-555-0142"}},
		{"nanp without cue", "Reference 212-555-0142 attached", nil},
		{"nanp parens without cue", "Order (212) 555-0142 shipped", nil},
		{"nanp extension", "Tel 212-555-0142 x123", []string{"PHONE:212-555-0142 x123"}},
		{"german extension x", "Tel 030 123456 x123 danach", []string{"PHONE:030 123456 x123"}},
		{"german extension word", "030 123456 Durchwahl 12", []string{"PHONE:030 123456 Durchwahl 12"}},
		{"german extension ext", "Tel +49 30 123456 ext. 77", []string{"PHONE:+49 30 123456 ext. 77"}},
		{"slash extension", "030/123456-12", []string{"PHONE:030/123456-12"}},
		{"extension too long stays out", "Tel 030 123456 x1234567", []string{"PHONE:030 123456"}},
		{"german unchanged", "Rufen Sie +49170 1234567 oder 030 12345678 an", []string{"PHONE:+49170 1234567", "PHONE:030 12345678"}},
		{"signed date", "Stand +20230215 geaendert", nil},
		{"version number", "Version +1.2.3.4.5 released", nil},
		{"short plus number", "+41 79 12", nil},
		{"too many digits", "+4179123456789012345678", nil},
		{"plus inside word", "abc+41791234567", nil},
		{"order number", "Bestellung 4711-0815-2024 geliefert", nil},
		{"time", "ab 8 Uhr geoeffnet, Mo 17:30", nil},
		{"developer id", "Snowflake 1797729593348 und 175512345678901", nil},
		{"timestamp", "ts=1700000000 ms=1700000000123", nil},
		{"decimal", "Preis +12.345678 Euro", nil},
		{"trailing year after +49 stays as before", "Tel: +49 30 12345678 2024", []string{"PHONE:+49 30 12345678 2024"}},
		{"trailing year retries prefix", "Tel: +41 79 123 45 67 8901 2345", []string{"PHONE:+41 79 123 45 67"}},
		{"shortened 00 prefix is no phone", "Konto 0045 4199 0701 5555 1234", []string{"CREDIT_CARD:0045 4199 0701 5555"}},
		{"iso date after plus", "Stand +2024-12-20", nil},
		{"compact timestamp after plus", "ts=+1700000000", nil},
		{"plus decimal", "Preis +123456789.50 EUR", nil},
		{"plus decimal comma", "Preis +123456789,50 EUR", nil},
		{"parenthesized area code 030", "Rufen Sie (030) 12345678 an", []string{"PHONE:(030) 12345678"}},
		{"parenthesized area code 0711", "(0711) 123456", []string{"PHONE:(0711) 123456"}},
		{"parenthesized area code 089", "Tel (089) 1234567.", []string{"PHONE:(089) 1234567"}},
		{"parenthesized year is no phone", "Stand (2024) 12345678", nil},
		{"nbsp separators", "Mobil +41\u00a079\u00a0123\u00a045\u00a067 bitte", []string{"PHONE:+41\u00a079\u00a0123\u00a045\u00a067"}},
		{"narrow nbsp separators", "Mobil +41\u202f79\u202f123\u202f45\u202f67 bitte", []string{"PHONE:+41\u202f79\u202f123\u202f45\u202f67"}},
		{"plus one dots", "+1.212.555.0142", []string{"PHONE:+1.212.555.0142"}},
		{"rfc 3966 extension", "tel:+41-79-123-45-67;ext=77", []string{"PHONE:+41-79-123-45-67;ext=77"}},
		{"nanp cue after", "(212) 555-0142 (phone)", []string{"PHONE:(212) 555-0142"}},
		{"nanp cue after far", "Order (212) 555-0142 shipped by tomorrow to the phone", nil},
		{"nanp dotted version", "mobile build 212.555.0142.7", nil},
		{"nanp dotted version before", "mobile build 1.212.555.0142", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := spanTexts(t, d, tt.text)
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Errorf("Find(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

// TestPhoneExprFitsAnchoredMaxLen builds the longest text the phone expression
// can match, with three byte separators and an RFC 3966 extension, and checks
// that the anchored scan window is large enough for it.
func TestPhoneExprFitsAnchoredMaxLen(t *testing.T) {
	t.Parallel()
	sep := "\u202f"
	longest := "+123" + sep + "(0)" + sep + "(12345)" + sep + "1" + strings.Repeat(sep, 14) + "1" + " durchwahl: 12345"
	if len(longest) > anchoredMaxLen {
		t.Fatalf("longest phone form has %d bytes, anchoredMaxLen is %d", len(longest), anchoredMaxLen)
	}
	re := regexp.MustCompile(phoneExprExt)
	loc := re.FindStringIndex(longest)
	if loc == nil || loc[1] != len(longest) {
		t.Errorf("phone expression matches %v of %d bytes", loc, len(longest))
	}
}
