// Package labels maps model-native entity labels to the label vocabulary of
// the /v1/detect contract and back.
package labels

import (
	"sort"
	"strings"
)

// Contract labels understood by the /v1/detect endpoint.
const (
	Person   = "PERSON"
	Org      = "ORG"
	Location = "LOCATION"
	Address  = "ADDRESS"
	Email    = "EMAIL"
	Phone    = "PHONE"
	Date     = "DATE"
	URL      = "URL"
	Account  = "ACCOUNT"
	Secret   = "SECRET"
)

// native maps token-classification tags (BIO prefix already removed) to
// contract labels.
var native = map[string]string{
	"PER":             Person,
	"PERSON":          Person,
	"ORG":             Org,
	"LOC":             Location,
	"LOCATION":        Location,
	"DATE":            Date,
	"private_person":  Person,
	"private_address": Address,
	"private_email":   Email,
	"private_phone":   Phone,
	"private_date":    Date,
	"private_url":     URL,
	"account_number":  Account,
	"secret":          Secret,
}

// prompts maps contract labels to the natural-language label names given to
// a GLiNER model.
var prompts = map[string]string{
	Person:   "person",
	Org:      "organization",
	Location: "location",
	Address:  "address",
	Email:    "email",
	Phone:    "phone number",
	Date:     "date",
}

// defaults is the label set used when a request names no labels.
var defaults = []string{Person, Org, Location, Address}

// FromNative returns the contract label for a model-native tag such as "PER"
// or "private_person". The BIO or BIOES prefix must already be removed.
func FromNative(tag string) (string, bool) {
	l, ok := native[tag]
	return l, ok
}

// Prompt returns the GLiNER prompt text for a contract label.
func Prompt(contract string) (string, bool) {
	p, ok := prompts[contract]
	return p, ok
}

// FromPrompt returns the contract label for a GLiNER prompt text.
func FromPrompt(prompt string) (string, bool) {
	for l, p := range prompts {
		if p == prompt {
			return l, true
		}
	}
	return "", false
}

// SplitTag splits a token-classification tag such as "B-PER" into its BIO(ES)
// prefix and the entity name. A tag without prefix is treated as inside ("I").
func SplitTag(tag string) (prefix, name string) {
	if len(tag) > 2 && tag[1] == '-' && strings.ContainsRune("BIES", rune(tag[0])) {
		return tag[:1], tag[2:]
	}
	return "I", tag
}

// Set is an immutable set of contract labels.
type Set struct {
	m map[string]struct{}
}

// NewSet builds a Set from the given labels.
func NewSet(ls ...string) Set {
	m := make(map[string]struct{}, len(ls))
	for _, l := range ls {
		m[l] = struct{}{}
	}
	return Set{m: m}
}

// Has reports whether l is in the set.
func (s Set) Has(l string) bool {
	_, ok := s.m[l]
	return ok
}

// Len returns the number of labels in the set.
func (s Set) Len() int { return len(s.m) }

// Sorted returns the labels in ascending order.
func (s Set) Sorted() []string {
	out := make([]string, 0, len(s.m))
	for l := range s.m {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

// Resolve validates the requested labels against the supported set and
// returns the effective request set. An empty request selects the default
// labels (PERSON, ORG, LOCATION, ADDRESS) that the model supports; the set is
// empty when none of them is supported. When a requested label is not
// supported, ok is false and unsupported names the first such label (which can
// be the empty string, so callers must test ok, not unsupported).
func (s Set) Resolve(requested []string) (sel Set, unsupported string, ok bool) {
	if len(requested) == 0 {
		var def []string
		for _, d := range defaults {
			if s.Has(d) {
				def = append(def, d)
			}
		}
		return NewSet(def...), "", true
	}
	for _, l := range requested {
		if !s.Has(l) {
			return Set{}, l, false
		}
	}
	return NewSet(requested...), "", true
}

// PromptLabels returns the contract labels a GLiNER model can be asked for.
func PromptLabels() []string {
	out := make([]string, 0, len(prompts))
	for l := range prompts {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}
