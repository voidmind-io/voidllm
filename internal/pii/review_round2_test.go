package pii

import (
	"strconv"
	"testing"
)

// luhnComplete appends the Luhn check digit to body.
func luhnComplete(t *testing.T, body string) string {
	t.Helper()
	for d := 0; d < 10; d++ {
		if c := body + strconv.Itoa(d); luhnValid(c) {
			return c
		}
	}
	t.Fatalf("no check digit for %s", body)
	return ""
}

func TestCardPolicyRound2(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true})
	assertSpans(t, d, `{"timestamp":1767225600009}`)
	assertSpans(t, d, `{"timestamp":1767225600}`)
	// A Luhn-valid 13 digit number in the millisecond range with a card
	// prefix is still a timestamp.
	ts := luhnComplete(t, "230000000000")
	assertSpans(t, d, "ts "+ts+" done")
	assertSpans(t, d, "Kreditkarte "+ts, "CREDIT_CARD:"+ts)
	// Bare run: Luhn plus a real prefix is a card; other prefixes need a cue.
	assertSpans(t, d, "Nr 4111111111111111 offen", "CREDIT_CARD:4111111111111111")
	assertSpans(t, d, "Nr 5555555555554444 offen", "CREDIT_CARD:5555555555554444")
	assertSpans(t, d, "Nr 2223000048400011 offen", "CREDIT_CARD:2223000048400011")
	assertSpans(t, d, "Nr 135436789012345 offen")
	assertSpans(t, d, "Karte 135436789012345 offen", "CREDIT_CARD:135436789012345")
	assertSpans(t, d, "Nr 7000000000000000 offen")
	// Grouped, failing Luhn: only plausible groupings with a card prefix.
	assertSpans(t, d, "Karte 4111 1111 1111 1112 offen", "CREDIT_CARD:4111 1111 1111 1112")
	assertSpans(t, d, "Karte 3782 822463 10006 offen", "CREDIT_CARD:3782 822463 10006")
	assertSpans(t, d, "Ref 9111 1111 1111 1112 offen")
	assertSpans(t, d, "Ref 4111-1111-1111-1112 offen")
	assertSpans(t, d, "Ref 2024-0815-0001-0023 offen")
	assertSpans(t, d, "Karte 4111-1111-1111-1111 offen", "CREDIT_CARD:4111-1111-1111-1111")
	// CVV after a valid PAN is always cut off.
	cvv := ""
	for _, c := range []string{"128", "123", "737", "999", "456"} {
		if luhnValid("4111111111111111" + c) {
			cvv = c
		}
	}
	if cvv == "" {
		t.Fatal("no CVV that makes the 19 digits Luhn valid")
	}
	assertSpans(t, d, "Karte 4111 1111 1111 1111 "+cvv+" CVV", "CREDIT_CARD:4111 1111 1111 1111")
	assertSpans(t, d, "Karte 4111 1111 1111 1111 123 CVV", "CREDIT_CARD:4111 1111 1111 1111")
	assertSpans(t, d, "Amex 3782 822463 10005 1234", "CREDIT_CARD:3782 822463 10005")
}

func TestPhoneGuardRound2(t *testing.T) {
	d := newTestRules(t, RulesOptions{})
	assertSpans(t, d, "Tel/0170-1234567 bitte", "PHONE:0170-1234567")
	assertSpans(t, d, "Tel.:0170-1234567 bitte", "PHONE:0170-1234567")
	assertSpans(t, d, "Fax/030 12345678 bitte", "PHONE:030 12345678")
	assertSpans(t, d, "Ticket 2024-0815-001 offen")
	assertSpans(t, d, "Ticket REF-2024-0815-001 offen")
}

func TestPassportMRZLine(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true})
	line := "C26311T473D<<9001011M2801013<<<<<<<<<<<<<<04"
	got := spanTexts(t, d, line)
	if len(got) == 0 || (got[0] != "DE_PASSPORT:C26311T473" && got[0] != "DE_ID_CARD:C26311T473") {
		t.Errorf("MRZ line: got %v, want the serial and check digit C26311T473", got)
	}
	assertSpans(t, d, "ZZ1234567890ABCDEFG")
}

func TestIPv6AndCuesRound2(t *testing.T) {
	d := newTestRules(t, RulesOptions{IPAddresses: true})
	assertSpans(t, d, "addr 2001::1 up", "IP_ADDRESS:2001::1")
	assertSpans(t, d, "link fe80::1 up", "IP_ADDRESS:fe80::1")
	assertSpans(t, d, "call A::B now")
	assertSpans(t, d, "call Fa::Ca now")
	assertSpans(t, d, "call std::vector now")
	assertSpans(t, d, `{"version": "1.2.3.4", "client IP: 8.8.4.4"}`, "IP_ADDRESS:8.8.4.4")
	assertSpans(t, d, "release notes for the build, client IP: 8.8.4.4", "IP_ADDRESS:8.8.4.4")
	assertSpans(t, d, "version 1.2.3.4")
	assertSpans(t, d, `AssemblyVersion("1.2.3.4")`)
}
