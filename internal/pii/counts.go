package pii

import (
	"bytes"
	"strings"
)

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

// RecordForwarded counts the values of this filter in body, the request body
// that is sent upstream, and keeps the result for Counts. Counting the
// forwarded body, not the replacements made while anonymizing, means a field
// that is dropped or rewritten afterwards (drop_params, adapters) does not
// count. Each call replaces the previous result, so the last hop built is the
// one that counts.
func (f *Filter) RecordForwarded(body []byte) {
	f.counts = f.CountIn(body)
}

// CountIn counts the values of this filter in body by category. Every
// occurrence of an issued pseudonym counts, including repeats of the same
// value. It reads the pseudonym map for the type only; no original is kept or
// touched.
func (f *Filter) CountIn(body []byte) TypeCounts {
	var counts TypeCounts
	if len(f.fwd) == 0 {
		return counts
	}
	types := make(map[string]Type, len(f.fwd))
	for key, pseudo := range f.fwd {
		label, _, _ := strings.Cut(key, "\x00")
		types[pseudo] = classifyType(label)
	}
	for pos := 0; pos < len(body); {
		i := bytes.Index(body[pos:], []byte(pseudonymMarker))
		if i < 0 {
			break
		}
		start := pos + i
		end := start + pseudonymLen
		if end <= len(body) {
			if t, ok := types[string(body[start:end])]; ok {
				counts[t]++
				pos = end
				continue
			}
		}
		pos = start + len(pseudonymMarker)
	}
	return counts
}

// Counts returns the per-category counts of the last RecordForwarded call. It
// is kept apart from the replacement maps and holds no original text and no
// pseudonym; Replacements never feeds it. A nil filter has no counts.
func (f *Filter) Counts() TypeCounts {
	if f == nil {
		return TypeCounts{}
	}
	return f.counts
}
