package pii

import "unicode/utf8"

// dachSpecs returns the recognizers for Swiss and Austrian identifiers that
// the German recognizers do not cover. They share the rules framework and the
// GermanIDs option.
func dachSpecs() []recSpec {
	return []recSpec{
		{
			// AHV number (Swiss social security number). The EAN-13 check
			// digit is required, so a bare 13 digit run is reported only when
			// it is a valid number.
			typ: "CH_AHV",
			patterns: []specPattern{{
				expr: `756(?:[. \x{A0}\x{202F}]?[0-9]{4}){2}[. \x{A0}\x{202F}]?[0-9]{2}\b`, score: 0.5, scan: scanWhole, guard: noWordAroundLoose,
			}},
			validate: ahvValid,
		},
		{
			// Swiss company identification number (UID) with its mod 11
			// check digit and the optional VAT suffix MWST, TVA or IVA. A
			// UID names a company, not a person, but it identifies the
			// holder of a sole proprietorship.
			typ: "CH_UID",
			patterns: []specPattern{{
				expr:  `CHE[\- \x{A0}\x{202F}]?[0-9]{3}[. \x{A0}\x{202F}]?[0-9]{3}[. \x{A0}\x{202F}]?[0-9]{3}(?:[ \x{A0}\x{202F}]?(?:MWST|TVA|IVA))?\b`,
				score: 0.5, scan: scanWhole, guard: startsOutsideWord,
			}},
			validate: uidValid,
			refine:   uidRefine,
		},
		{
			// Austrian social security number (Versicherungsnummer): ten
			// digits, usually written "1237 010180". A valid check digit
			// scores 0.35, so a cue word is required: ten digit runs are
			// common (timestamps, order numbers).
			typ: "AT_SVNR",
			patterns: []specPattern{
				{scan: scanDigitRun, runMin: 10, runMax: 10, score: 0.3},
				{expr: `\b[1-9][0-9]{3}[ \x{A0}\x{202F}][0-9]{6}\b`, score: 0.3, scan: scanWindows, minDigitRun: 4, guard: noWordAround},
			},
			validate:  svnrValid,
			passScore: 0.35,
			context: []string{
				"svnr", "vsnr", "vnr", "sv-nummer", "sv nummer", "sv-nr", "versicherungsnummer",
				"sozialversicherung", "e-card", "ecard", "social insurance number", "gesundheitskasse",
			},
		},
	}
}

// startsOutsideWord requires that no word rune precedes the match. A hyphen
// before it is allowed ("VAT-CHE-100.155.212").
func startsOutsideWord(text string, start, _ int) bool {
	if start == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:start])
	return !wordRune(r)
}

// uidRefine drops the MWST, TVA or IVA suffix when a letter follows it
// ("CHE-100.155.212 MWSTé" is the UID followed by a word) and requires that no
// word rune follows the number itself.
func uidRefine(text string, start, end int) (int, bool) {
	core := start + len("CHE")
	digits := 0
	for core < end && digits < 9 {
		if text[core] >= '0' && text[core] <= '9' {
			digits++
		}
		core++
	}
	if end > core {
		if r, _ := utf8.DecodeRuneInString(text[end:]); wordRune(r) {
			end = core
		}
	}
	if end < len(text) {
		if r, _ := utf8.DecodeRuneInString(text[end:]); wordRune(r) {
			return 0, false
		}
	}
	return end, true
}
