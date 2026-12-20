package pii

import "testing"

func TestConsecutiveNumbers(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true})
	assertSpans(t, d, "4111 1111 1111 1111 5555 5555 5555 4444",
		"CREDIT_CARD:4111 1111 1111 1111", "CREDIT_CARD:5555 5555 5555 4444")
	assertSpans(t, d, "DE89 3704 0044 0532 0130 00 GB82 WEST 1234 5698 7654 32",
		"IBAN:DE89 3704 0044 0532 0130 00", "IBAN:GB82 WEST 1234 5698 7654 32")
	assertSpans(t, d, "GB82 WEST 1234 5698 7654 32 NL91 ABNA 0417 1643 00",
		"IBAN:GB82 WEST 1234 5698 7654 32", "IBAN:NL91 ABNA 0417 1643 00")
}

func TestCVVTrimming(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true})
	cvv := ""
	for _, c := range []string{"128", "123", "737", "999", "456"} {
		if luhnValid("4111111111111111" + c) {
			cvv = c
		}
	}
	if cvv == "" {
		t.Fatal("no Luhn-valid 19 digit number")
	}
	pan := "4111 1111 1111 1111"
	// Without a cue a valid 19 digit number stays whole.
	assertSpans(t, d, "Karte "+pan+" "+cvv+" ok", "CREDIT_CARD:"+pan+" "+cvv)
	// With a CVV cue, or a comma or slash, the group is cut off.
	assertSpans(t, d, "Karte "+pan+" "+cvv+" CVV", "CREDIT_CARD:"+pan)
	assertSpans(t, d, "Karte "+pan+" "+cvv+" Prüfziffer", "CREDIT_CARD:"+pan)
	assertSpans(t, d, "Karte "+pan+", "+cvv+" ok", "CREDIT_CARD:"+pan)
	assertSpans(t, d, "Karte "+pan+"/"+cvv+" ok", "CREDIT_CARD:"+pan)
	assertSpans(t, d, "UATP 135436789012345 ok", "CREDIT_CARD:135436789012345")
}

func TestPhoneWithSlash(t *testing.T) {
	d := newTestRules(t, RulesOptions{})
	assertSpans(t, d, "Tel. 030/12345678 bitte", "PHONE:030/12345678")
	assertSpans(t, d, "Rufen Sie 0711/123456 an", "PHONE:0711/123456")
	assertSpans(t, d, "Am 01/02/2024 und 12/03/2023 war frei")
}

func TestLowercaseDocumentNumbers(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true})
	assertSpans(t, d, "Reisepass c26311t47 liegt vor", "DE_PASSPORT:c26311t47")
	assertSpans(t, d, "Personalausweis lz6311t475 liegt vor", "DE_ID_CARD:lz6311t475")
	assertSpans(t, d, "code lz6311t475 gebucht")
	assertSpans(t, d, "code lz6311t47 gebucht")
}
