package pii

// Type is one of a fixed, small set of PII categories used for statistics.
// Detector labels are open ended (gazetteer packs and policy terms can carry
// any label), so statistics group them into this bounded set. That bounds the
// cardinality of the stored counts and of the Prometheus label.
type Type uint8

// The statistics categories. TypeOther collects every detector label that has
// no category of its own.
const (
	// TypeName is a person name.
	TypeName Type = iota
	// TypeOrg is an organization name.
	TypeOrg
	// TypeLocation is a place name.
	TypeLocation
	// TypeEmail is an email address.
	TypeEmail
	// TypePhone is a phone number.
	TypePhone
	// TypeIBAN is a bank account number.
	TypeIBAN
	// TypeCreditCard is a payment card number.
	TypeCreditCard
	// TypeTaxID is a tax or VAT identifier.
	TypeTaxID
	// TypeIPAddress is an IP address.
	TypeIPAddress
	// TypeNationalID is a personal identity document or social security number.
	TypeNationalID
	// TypeCustom is a term from an always-mask list.
	TypeCustom
	// TypeOther is any other detector label.
	TypeOther

	// NumTypes is the number of statistics categories.
	NumTypes
)

var typeNames = [NumTypes]string{
	TypeName:       "NAME",
	TypeOrg:        "ORG",
	TypeLocation:   "LOCATION",
	TypeEmail:      "EMAIL",
	TypePhone:      "PHONE",
	TypeIBAN:       "IBAN",
	TypeCreditCard: "CREDIT_CARD",
	TypeTaxID:      "TAX_ID",
	TypeIPAddress:  "IP_ADDRESS",
	TypeNationalID: "NATIONAL_ID",
	TypeCustom:     "CUSTOM",
	TypeOther:      "OTHER",
}

// String returns the stable label of the category, as stored in statistics and
// used as the metric label.
func (t Type) String() string {
	if t >= NumTypes {
		return typeNames[TypeOther]
	}
	return typeNames[t]
}

// ParseType maps a label to its category, reporting false for a label that is
// not the label of a category.
func ParseType(label string) (Type, bool) {
	for t := Type(0); t < NumTypes; t++ {
		if typeNames[t] == label {
			return t, true
		}
	}
	return TypeOther, false
}

// classifyType maps a detector label to its statistics category.
func classifyType(label string) Type {
	switch label {
	case "NAME", "PERSON":
		return TypeName
	case "ORG":
		return TypeOrg
	case "LOCATION", "CITY":
		return TypeLocation
	case "EMAIL":
		return TypeEmail
	case "PHONE":
		return TypePhone
	case "IBAN":
		return TypeIBAN
	case "CREDIT_CARD":
		return TypeCreditCard
	case "TAX_ID", "DE_TAX_NUMBER", "DE_VAT_ID":
		return TypeTaxID
	case "IP_ADDRESS":
		return TypeIPAddress
	case "DE_ID_CARD", "DE_PASSPORT", "DE_SOCIAL_SECURITY", "CH_AHV", "AT_SVNR":
		return TypeNationalID
	case "CUSTOM":
		return TypeCustom
	}
	return TypeOther
}

// TypeCounts holds a number of detections per category. It carries counts
// only, never values.
type TypeCounts [NumTypes]int

// Total returns the sum over all categories.
func (c TypeCounts) Total() int {
	n := 0
	for _, v := range c {
		n += v
	}
	return n
}

// Counts returns how many values this filter has replaced so far, per
// category. Every replaced span counts, including repeats of the same value.
// It is kept apart from the replacement maps, so it holds no original text and
// no pseudonym; Replacements never feeds it.
//
// A filter anonymizes the request once and the proxy reuses that result for
// every hop, so the counts describe the one body that was forwarded. Callers
// read them only after a successful anonymization. A nil filter has no counts.
func (f *Filter) Counts() TypeCounts {
	if f == nil {
		return TypeCounts{}
	}
	return f.counts
}
