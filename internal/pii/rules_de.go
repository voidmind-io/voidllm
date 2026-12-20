package pii

// This file is derived from the German recognizers of Presidio
// (presidio-analyzer, predefined_recognizers/country_specific/germany),
// Copyright (c) Presidio Contributors, MIT License. See the NOTICE file at the
// repository root. Patterns, base scores, validation logic and cue words are
// ported from the Python sources; look-around assertions are replaced by guard
// functions because RE2 has none. Deviations from the originals are marked
// "deviation" below.

import "strings"

// germanSpecs returns the German identifier recognizers.
func germanSpecs() []recSpec {
	return []recSpec{
		{
			// Steueridentifikationsnummer. Keeps the existing TAX_ID type. A
			// number that fails the check digit is reported only with a cue
			// word (deviation: the original discards it).
			typ:       "TAX_ID",
			patterns:  []specPattern{{scan: scanDigitRun, runMin: 11, runMax: 11, score: 0.5, guard: leadingDigitNonZero}},
			validate:  taxIDValid,
			failScore: 0.1,
			context: []string{
				"steueridentifikationsnummer", "steuer-id", "steuerid", "steuerliche identifikationsnummer",
				"steuerliche identifikation", "persönliche identifikationsnummer", "steuer identifikation",
				"idnr", "steuer-idnr", "steuernummer", "bzst",
			},
		},
		{
			// Steuernummer. Deviation: the 13 digit ELSTER form has base score
			// 0.35 instead of 0.5, so it needs a cue word. Without one it
			// matches every millisecond timestamp.
			typ: "DE_TAX_NUMBER",
			patterns: []specPattern{
				{scan: scanDigitRun, runMin: 13, runMax: 13, score: 0.35, guard: elsterPrefix},
				{expr: `\d{3}/\d{3}/\d{5}`, score: 0.4, guard: noWordAroundLoose, scan: scanWindows, minDigitRun: 4, requiredByte: '/'},
				{expr: `\d{2,3}/\d{3,4}/\d{4,5}`, score: 0.2, guard: noWordAroundLoose, scan: scanWindows, minDigitRun: 4, requiredByte: '/'},
			},
			context: []string{
				"steuernummer", "steuer-nr", "steuer nr", "st.-nr", "st-nr", "finanzamt", "umsatzsteuer",
				"einkommensteuer", "körperschaftsteuer", "gewerbesteuer", "steuerveranlagung", "steuerbescheid",
			},
		},
		{
			typ: "DE_SOCIAL_SECURITY",
			patterns: []specPattern{
				{scan: scanToken, runMin: 12, runMax: 12, shapeKey: "rvnr", shape: shapeRVNR, score: 0.3},
			},
			validate: rvnrValid,
			context: []string{
				"rentenversicherungsnummer", "sozialversicherungsnummer", "versicherungsnummer", "rvnr", "svnr",
				"sv-nummer", "rente", "rentenversicherung", "deutsche rentenversicherung", "drv",
				"sozialversicherung", "sozialversicherungsausweis", "rentenausweis",
			},
		},
		{
			typ: "DE_KFZ",
			patterns: []specPattern{
				{expr: `[A-ZÄÖÜ]{1,3}(?:[ \t][A-Z]{1,2}[ \t]|-[A-Z]{1,2}[ \t-])\d{1,4}[EH]?`, score: 0.3, guard: noWordAround, scan: scanWindows, minDigitRun: 1},
			},
			context: []string{
				"kennzeichen", "kfz-kennzeichen", "kraftfahrzeugkennzeichen", "nummernschild", "fahrzeugkennzeichen",
				"zulassung", "kfz", "fahrzeug", "auto", "pkw", "lkw", "fahrzeugschein", "fahrzeugbrief",
				"zulassungsbescheinigung", "amtliches kennzeichen",
			},
		},
		{
			// Deviation: the ICAO check digit follows the nine character
			// number (ten characters, as in the machine readable zone). The
			// nine character number printed on the document has no check
			// digit and needs a cue word.
			typ: "DE_ID_CARD",
			patterns: []specPattern{
				{scan: scanToken, runMin: 9, runMax: 9, shapeKey: "icao9", shape: shapeICAO9, score: 0.3, guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 10, runMax: 10, shapeKey: "icao10", shape: shapeICAO10, score: 0.3, guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 9, runMax: 9, shapeKey: "tid", shape: shapeLegacyID, score: 0.5, guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 11, runMax: 11, shapeKey: "mrz", shape: shapeMRZField, score: 0.3, prefixLen: 10, afterByte: '<', guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 12, runMax: 12, shapeKey: "mrz", shape: shapeMRZField, score: 0.3, prefixLen: 10, afterByte: '<', guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 13, runMax: 13, shapeKey: "mrz", shape: shapeMRZField, score: 0.3, prefixLen: 10, afterByte: '<', guard: docLowerNeedsLabel},
			},
			validate: documentNumberValid,
			context: []string{
				"personalausweis", "ausweis", "personalausweisnummer", "ausweisnummer", "ausweisdokument",
				"dokumentennummer", "seriennummer", "npa", "neuer personalausweis", "personalausweisgesetz",
				"pauwsg", "bundespersonalausweis", "identity card", "national id",
			},
		},
		{
			typ: "DE_PASSPORT",
			patterns: []specPattern{
				{scan: scanToken, runMin: 9, runMax: 9, shapeKey: "icao9", shape: shapeICAO9, score: 0.3, guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 10, runMax: 10, shapeKey: "icao10", shape: shapeICAO10, score: 0.3, guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 11, runMax: 11, shapeKey: "mrz", shape: shapeMRZField, score: 0.3, prefixLen: 10, afterByte: '<', guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 12, runMax: 12, shapeKey: "mrz", shape: shapeMRZField, score: 0.3, prefixLen: 10, afterByte: '<', guard: docLowerNeedsLabel},
				{scan: scanToken, runMin: 13, runMax: 13, shapeKey: "mrz", shape: shapeMRZField, score: 0.3, prefixLen: 10, afterByte: '<', guard: docLowerNeedsLabel},
			},
			validate: documentNumberValid,
			context: []string{
				"reisepass", "pass", "passnummer", "reisepassnummer", "passport", "passport number", "pass-nr",
				"dokumentennummer", "bundesrepublik deutschland", "ausweisdokument", "mrz",
			},
		},
		{
			// Postleitzahl. Base score 0.05: only reported with a cue word.
			typ:      "DE_PLZ",
			patterns: []specPattern{{scan: scanDigitRun, runMin: 5, runMax: 5, score: 0.05}},
			validate: plzValid,
			context: []string{
				"plz", "postleitzahl", "postanschrift", "adresse", "wohnort", "ort", "wohnanschrift",
				"lieferadresse", "rechnungsadresse", "straße", "strasse", "hausnummer", "postfach", "bundesland",
				"gemeinde", "stadt", "dorf", "str", "allee", "gasse",
			},
		},
		{
			typ:      "DE_HANDELSREGISTER",
			patterns: []specPattern{{expr: `HR[AB]\s*\d{1,6}\b`, score: 0.5, scan: scanWhole, guard: startsWord}},
			context: []string{
				"handelsregister", "handelsregisternummer", "amtsgericht", "registergericht", "hra", "hrb",
				"hr-nummer", "registerauszug", "handelsregistereintrag", "firma", "gesellschaft", "gmbh", "ag",
				"ug", "kg", "ohg", "einzelkaufmann", "einzelkauffrau", "handelsregisterblattnummer",
			},
		},
		{
			// USt-IdNr. A failed check digit keeps the pattern score, because
			// the check digit algorithm is not normative.
			typ: "DE_VAT_ID",
			patterns: []specPattern{
				{expr: `DE\d{9}\b`, score: 0.5, scan: scanWhole, guard: startsWord},
				{expr: `DE[\s.\-]?\d{3}[\s.\-]?\d{3}[\s.\-]?\d{3}\b`, score: 0.4, scan: scanWhole, guard: startsWord},
			},
			validate: vatIDValid,
			context: []string{
				"umsatzsteuer-identifikationsnummer", "umsatzsteueridentifikationsnummer", "ust-idnr", "ust-id",
				"ustidnr", "umsatzsteuer-id", "mehrwertsteuer", "vat", "vat-id", "vat id", "steueridentifikation",
				"bzst", "bundeszentralamt für steuern", "finanzamt", "invoice", "rechnung",
			},
		},
		{
			// Lebenslange Arztnummer. Deviation: a valid check digit scores
			// 0.35, not 1.0, so a cue word is required. One in ten arbitrary
			// nine digit numbers passes the check.
			typ:       "DE_LANR",
			patterns:  []specPattern{{scan: scanDigitRun, runMin: 9, runMax: 9, score: 0.3}},
			validate:  lanrValid,
			passScore: 0.35,
			context: []string{
				"arztnummer", "lanr", "lebenslange arztnummer", "arzt-nr", "arzt nr", "arzt-nummer", "vertragsarzt",
				"kassenarzt", "niedergelassener arzt", "kbv", "kassenärztliche vereinigung", "kv-nummer", "rezept",
				"verschreibung", "behandelnder arzt", "hausarzt", "facharzt",
			},
		},
		{
			typ:      "DE_BSNR",
			patterns: []specPattern{{scan: scanDigitRun, runMin: 9, runMax: 9, score: 0.2}},
			validate: bsnrValid,
			context: []string{
				"betriebsstättennummer", "betriebsstätten-nummer", "bsnr", "betriebsstätte", "praxisnummer",
				"arztpraxis", "praxis", "kassenärztliche vereinigung", "kv-nummer", "kv nummer", "praxisadresse",
				"praxisstandort", "nebenbetriebsstätte", "hauptbetriebsstätte", "behandlungsort",
				"vertragsarztpraxis",
			},
		},
		{
			// Krankenversichertennummer. Deviation: a valid check digit scores
			// 0.35, so a cue word is required, as for the LANR.
			typ:       "DE_HEALTH_INSURANCE",
			patterns:  []specPattern{{scan: scanToken, runMin: 10, runMax: 10, shapeKey: "kvnr", shape: shapeKVNR, score: 0.3}},
			validate:  kvnrValid,
			passScore: 0.35,
			context: []string{
				"krankenversicherungsnummer", "krankenversichertennummer", "versichertennummer", "kvnr",
				"krankenkasse", "krankenversicherung", "gesundheitskarte", "egk", "elektronische gesundheitskarte",
				"gkv", "gesetzliche krankenversicherung", "krankenversicherungsausweis", "versichertenausweis",
				"versichertenkarte", "aok", "tkk", "barmer", "dak",
			},
		},
		{
			typ:      "DE_FUEHRERSCHEIN",
			patterns: []specPattern{{scan: scanToken, runMin: 11, runMax: 11, shapeKey: "fs", shape: shapeFuehrerschein, score: 0.35}},
			context: []string{
				"führerscheinnummer", "führerschein", "fahrerlaubnis", "fahrerlaubnisnummer", "fahrerlaubnisklasse",
				"führerscheininhaber", "fev", "kba", "kraftfahrt-bundesamt", "driving licence", "driving license",
				"driver's license", "licence number", "license number", "dokument nr", "dokument-nr", "feld 5",
			},
		},
	}
}

// icaoLetters are the letters German ID card and passport numbers use.
const icaoLetters = "CFGHJKLMNPRTVWXYZ"

// shapeICAO9 matches a nine character document number: a letter from the
// ICAO set followed by eight letters of the set or digits. The number may end
// in a letter.
func shapeICAO9(tok string) bool {
	if len(tok) != 9 || !strings.ContainsRune(icaoLetters, rune(upperASCII(tok[0]))) {
		return false
	}
	for i := 1; i < 9; i++ {
		c := tok[i]
		if (c < '0' || c > '9') && !strings.ContainsRune(icaoLetters, rune(upperASCII(c))) {
			return false
		}
	}
	return true
}

// shapeMRZField matches the start of a machine readable zone field: a ten
// character number with check digit followed by the one to three upper case
// letters of the nationality code.
func shapeMRZField(tok string) bool {
	if len(tok) < 11 || len(tok) > 13 || !shapeICAO10(tok[:10]) {
		return false
	}
	for i := 10; i < len(tok); i++ {
		if !upperLetter(tok[i]) {
			return false
		}
	}
	return true
}

// shapeICAO10 matches the nine character number followed by its check digit.
func shapeICAO10(tok string) bool {
	return len(tok) == 10 && tok[9] >= '0' && tok[9] <= '9' && shapeICAO9(tok[:9])
}

// shapeLegacyID matches the old Personalausweis shape T followed by eight
// digits.
func shapeLegacyID(tok string) bool {
	return len(tok) == 9 && tok[0] == 'T' && allDigits(tok[1:])
}

// shapeRVNR matches the relaxed Rentenversicherungsnummer shape: eight digits,
// a letter and three digits.
func shapeRVNR(tok string) bool {
	return len(tok) == 12 && allDigits(tok[:8]) && tok[8] >= 'A' && tok[8] <= 'Z' && allDigits(tok[9:])
}

// shapeKVNR matches one upper case letter followed by nine digits.
func shapeKVNR(tok string) bool {
	return len(tok) == 10 && tok[0] >= 'A' && tok[0] <= 'Z' && allDigits(tok[1:])
}

// shapeFuehrerschein matches two upper case letters, eight digits and one
// upper case letter or digit.
func shapeFuehrerschein(tok string) bool {
	if len(tok) != 11 || !allDigits(tok[2:10]) {
		return false
	}
	last := tok[10]
	return upperLetter(tok[0]) && upperLetter(tok[1]) && (upperLetter(last) || (last >= '0' && last <= '9'))
}

func upperLetter(c byte) bool { return c >= 'A' && c <= 'Z' }

func upperASCII(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - 'a' + 'A'
	}
	return c
}

// docLabelCues are the labels after which a lower case document number is
// accepted.
var docLabelCues = []string{
	"personalausweis", "ausweis", "ausweisnummer", "dokumentennummer", "seriennummer", "reisepass",
	"passnummer", "passport", "pass-nr", "identity card", "national id", "mrz",
}

// docLowerNeedsLabel is a guard: a document number with a lower case letter
// counts only when an explicit label stands before it. Capitals alone are
// the normal way to write these numbers; lower case is rare enough to ask for
// a label.
func docLowerNeedsLabel(text string, start, end int) bool {
	for i := start; i < end; i++ {
		if text[i] >= 'a' && text[i] <= 'z' {
			return hasContext(text, start, docLabelCues)
		}
	}
	return true
}
