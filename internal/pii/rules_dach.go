package pii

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
				expr: `756(?:[. ]?[0-9]{4}){2}[. ]?[0-9]{2}\b`, score: 0.5, scan: scanWhole, guard: noWordAround,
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
				expr:  `CHE[\- ]?[0-9]{3}[. ]?[0-9]{3}[. ]?[0-9]{3}(?:[ ]?(?:MWST|TVA|IVA))?\b`,
				score: 0.5, scan: scanWhole, guard: noWordAround,
			}},
			validate: uidValid,
		},
	}
}
