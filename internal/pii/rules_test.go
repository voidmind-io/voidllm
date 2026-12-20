package pii

import (
	"strings"
	"testing"
)

func newTestRules(t *testing.T, opts RulesOptions) *RulesDetector {
	t.Helper()
	d, err := NewRulesDetector(opts)
	if err != nil {
		t.Fatalf("NewRulesDetector: %v", err)
	}
	return d
}

// spanTexts returns "TYPE:value" for every span in text.
func spanTexts(t *testing.T, d Detector, text string) []string {
	t.Helper()
	spans, err := d.Find(text)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	out := make([]string, 0, len(spans))
	for _, s := range spans {
		out = append(out, s.Type+":"+text[s.Start:s.End])
	}
	return out
}

func containsAll(got []string, want ...string) bool {
	set := make(map[string]bool, len(got))
	for _, g := range got {
		set[g] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func TestRulesDetector_ZeroOptionsMatchDefaultPatterns(t *testing.T) {
	legacy, err := NewRegexDetector(DefaultPatterns())
	if err != nil {
		t.Fatalf("NewRegexDetector: %v", err)
	}
	rules := newTestRules(t, RulesOptions{})
	texts := []string{
		"Mail an max.mustermann@example.com bitte",
		"IBAN DE89370400440532013000 und Karte 4111111111111111 Steuer 86095742719",
		"Rufen Sie +49170 1234567 oder 030 12345678 an",
		"Nothing to see here 1234 5678",
	}
	for _, text := range texts {
		want := spanTexts(t, legacy, text)
		got := spanTexts(t, rules, text)
		if strings.Join(want, "|") != strings.Join(got, "|") {
			t.Errorf("text %q: legacy %v, rules %v", text, want, got)
		}
	}
}

func TestRulesDetector_IBAN(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true})
	tests := []struct {
		name string
		text string
		want []string
	}{
		{"de compact", "IBAN DE89370400440532013000 bitte", []string{"IBAN:DE89370400440532013000"}},
		{"de spaced", "IBAN DE89 3704 0044 0532 0130 00 bitte", []string{"IBAN:DE89 3704 0044 0532 0130 00"}},
		{"gb spaced", "pay GB29 NWBK 6016 1331 9268 19 AND more", []string{"IBAN:GB29 NWBK 6016 1331 9268 19"}},
		{"fr compact", "FR1420041010050500013M02606", []string{"IBAN:FR1420041010050500013M02606"}},
		{"nl", "NL91ABNA0417164300", []string{"IBAN:NL91ABNA0417164300"}},
		{"bad checksum foreign", "GB29 NWBK 6016 1331 9268 18 x", nil},
		{"de bad checksum still reported", "DE00370400440532013000", []string{"IBAN:DE00370400440532013000"}},
		{"unknown country", "ZZ89370400440532013000", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := spanTexts(t, d, tc.text)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRulesDetector_CreditCard(t *testing.T) {
	d := newTestRules(t, RulesOptions{Checksums: true})
	tests := []struct {
		name string
		text string
		want []string
	}{
		{"visa compact", "Karte 4111111111111111 ok", []string{"CREDIT_CARD:4111111111111111"}},
		{"visa spaced", "Karte 4111 1111 1111 1111 ok", []string{"CREDIT_CARD:4111 1111 1111 1111"}},
		{"amex", "3782 822463 10005", []string{"CREDIT_CARD:3782 822463 10005"}},
		{"luhn fail no cue", "Bestellnummer 4111111111111112", nil},
		{"luhn fail with cue", "Kreditkarte 4111111111111112", []string{"CREDIT_CARD:4111111111111112"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := spanTexts(t, d, tc.text)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRulesDetector_IP(t *testing.T) {
	d := newTestRules(t, RulesOptions{IPAddresses: true})
	tests := []struct {
		name string
		text string
		want []string
	}{
		{"v4", "server 192.168.10.25 down", []string{"IP_ADDRESS:192.168.10.25"}},
		{"v4 trailing period", "reach 10.1.2.3.", []string{"IP_ADDRESS:10.1.2.3"}},
		{"loopback", "localhost 127.0.0.1", nil},
		{"version five parts", "release 1.2.3.4.5 out", nil},
		{"bad octet", "300.1.1.1", nil},
		{"v6", "addr 2001:db8::ff00:42:8329 end", []string{"IP_ADDRESS:2001:db8::ff00:42:8329"}},
		{"v6 loopback", "::1", nil},
		{"time", "um 12:30:45 Uhr", nil},
		{"mac like", "aa:bb:cc:dd:ee:ff", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := spanTexts(t, d, tc.text)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	off := newTestRules(t, RulesOptions{})
	if got := spanTexts(t, off, "192.168.10.25"); len(got) != 0 {
		t.Errorf("IP detection must be off by default, got %v", got)
	}
}

func TestRulesDetector_German(t *testing.T) {
	d := newTestRules(t, RulesOptions{GermanIDs: true, Checksums: true})
	tests := []struct {
		name string
		text string
		want []string
	}{
		{"tax id valid", "Steuer-ID 86095742719 steht auf dem Bescheid", []string{"TAX_ID:86095742719"}},
		{"tax id invalid no cue", "Referenz 86095742710 offen", nil},
		{"tax id invalid with cue", "Steuer-ID 86095742710", []string{"TAX_ID:86095742710"}},
		{"rvnr valid", "RVNR 15070649C103", []string{"DE_SOCIAL_SECURITY:15070649C103"}},
		{"rvnr invalid", "RVNR 15070649C104", nil},
		{"kfz cue", "Kennzeichen: M XY 999", []string{"DE_KFZ:M XY 999"}},
		{"kfz hyphen", "Das Auto mit dem Kennzeichen HH-AB-1234E steht", []string{"DE_KFZ:HH-AB-1234E"}},
		{"kfz no cue", "Der Dienst ist B AB 1234 geplant", nil},
		{"plz cue", "PLZ: 10115 Berlin", []string{"DE_PLZ:10115"}},
		{"plz street cue", "Hauptstraße 5, 80331 München", []string{"DE_PLZ:80331"}},
		{"plz no cue", "Wir haben 10115 Einheiten verkauft", nil},
		{"hr", "eingetragen unter HRB 123456 beim Amtsgericht", []string{"DE_HANDELSREGISTER:HRB 123456"}},
		{"vat compact", "USt-IdNr DE136695976", []string{"DE_VAT_ID:DE136695976"}},
		{"vat spaced", "VAT DE 136 695 976", []string{"DE_VAT_ID:DE 136 695 976"}},
		{"id card", "Personalausweis L01X00T44", []string{"DE_ID_CARD:L01X00T44"}},
		{"passport", "Reisepass C01X00T41", []string{"DE_PASSPORT:C01X00T41"}},
		{"id card legacy", "Ausweis T22000125", []string{"DE_ID_CARD:T22000125"}},
		{"lanr valid with cue", "LANR 123456601", []string{"DE_LANR:123456601"}},
		{"lanr valid no cue", "Nummer 123456601", nil},
		{"bsnr cue", "Betriebsstättennummer 381789045", []string{"DE_BSNR:381789045"}},
		{"kvnr valid with cue", "Versichertennummer A000500015", []string{"DE_HEALTH_INSURANCE:A000500015"}},
		{"fuehrerschein cue", "Führerschein BO12345678A", []string{"DE_FUEHRERSCHEIN:BO12345678A"}},
		{"fuehrerschein no cue", "Code BO12345678A", nil},
		{"tax number slash", "Steuernummer 123/456/78901", []string{"DE_TAX_NUMBER:123/456/78901"}},
		{"tax number elster cue", "Steuernummer 1218150815012", []string{"DE_TAX_NUMBER:1218150815012"}},
		{"timestamp no cue", "ts 1700000000000", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := spanTexts(t, d, tc.text)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRulesDetector_ChecksumValidators(t *testing.T) {
	if !ibanValid("DE89370400440532013000") {
		t.Error("known good IBAN rejected")
	}
	if ibanValid("DE89370400440532013001") {
		t.Error("bad IBAN accepted")
	}
	if !luhnValid("4111111111111111") || luhnValid("4111111111111112") {
		t.Error("luhn mismatch")
	}
	if taxIDValid("86095742719") != validPass {
		t.Error("tax id example rejected")
	}
	if !containsAll([]string{"a"}, "a") {
		t.Error("containsAll helper")
	}
}
