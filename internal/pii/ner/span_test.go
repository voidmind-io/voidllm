package ner

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestValidateSpans(t *testing.T) {
	texts := []string{"Anna Berger schreibt", "Zoë aus Köln"}
	allowed := map[string]bool{"PERSON": true, "LOCATION": true}
	ok := wireSpan{Index: 0, Start: 0, End: 11, Type: "PERSON", Score: 0.9}

	tests := []struct {
		name string
		span wireSpan
		ok   bool
	}{
		{"valid", ok, true},
		{"valid at end of text", wireSpan{Index: 0, Start: 12, End: 20, Type: "PERSON", Score: 0.9}, true},
		{"valid multibyte", wireSpan{Index: 1, Start: 0, End: 4, Type: "PERSON", Score: 0.9}, true},
		{"score equals minimum", wireSpan{Index: 0, Start: 0, End: 4, Type: "PERSON", Score: 0.5}, true},
		{"score one", wireSpan{Index: 0, Start: 0, End: 4, Type: "PERSON", Score: 1}, true},
		{"index negative", wireSpan{Index: -1, Start: 0, End: 4, Type: "PERSON", Score: 0.9}, false},
		{"index too large", wireSpan{Index: 2, Start: 0, End: 4, Type: "PERSON", Score: 0.9}, false},
		{"start negative", wireSpan{Index: 0, Start: -1, End: 4, Type: "PERSON", Score: 0.9}, false},
		{"empty span", wireSpan{Index: 0, Start: 4, End: 4, Type: "PERSON", Score: 0.9}, false},
		{"reversed span", wireSpan{Index: 0, Start: 6, End: 4, Type: "PERSON", Score: 0.9}, false},
		{"end beyond text", wireSpan{Index: 0, Start: 0, End: 21, Type: "PERSON", Score: 0.9}, false},
		{"start at text end", wireSpan{Index: 0, Start: 20, End: 21, Type: "PERSON", Score: 0.9}, false},
		{"start inside character", wireSpan{Index: 1, Start: 3, End: 6, Type: "PERSON", Score: 0.9}, false},
		{"end inside character", wireSpan{Index: 1, Start: 0, End: 3, Type: "PERSON", Score: 0.9}, false},
		{"label not requested", wireSpan{Index: 0, Start: 0, End: 4, Type: "ORG", Score: 0.9}, false},
		{"label unknown", wireSpan{Index: 0, Start: 0, End: 4, Type: "SECRET", Score: 0.9}, false},
		{"label empty", wireSpan{Index: 0, Start: 0, End: 4, Type: "", Score: 0.9}, false},
		{"score below minimum", wireSpan{Index: 0, Start: 0, End: 4, Type: "PERSON", Score: 0.49}, false},
		{"score above one", wireSpan{Index: 0, Start: 0, End: 4, Type: "PERSON", Score: 1.01}, false},
		{"score NaN", wireSpan{Index: 0, Start: 0, End: 4, Type: "PERSON", Score: math.NaN()}, false},
		{"score negative infinity", wireSpan{Index: 0, Start: 0, End: 4, Type: "PERSON", Score: math.Inf(-1)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validateSpans(texts, []wireSpan{tc.span}, allowed, 0.5)
			if tc.ok {
				if err != nil {
					t.Fatalf("validateSpans: %v", err)
				}
				if len(got) != len(texts) {
					t.Fatalf("result has %d entries, want %d", len(got), len(texts))
				}
				return
			}
			if !errors.Is(err, errInvalidResponse) {
				t.Fatalf("err = %v, want errInvalidResponse", err)
			}
			for _, secret := range []string{"Anna", "Berger", "Zoë"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error %q contains text", err)
				}
			}
		})
	}
}

func TestValidateSpans_MapsTypesAndKeepsOrder(t *testing.T) {
	texts := []string{"Anna Berger aus Köln", "Nichts"}
	allowed := map[string]bool{"PERSON": true, "LOCATION": true, "ORG": true, "ADDRESS": true}
	raw := []wireSpan{
		{Index: 0, Start: 0, End: 11, Type: "PERSON", Score: 0.9},
		{Index: 0, Start: 16, End: 21, Type: "LOCATION", Score: 0.8},
	}
	got, err := validateSpans(texts, raw, allowed, 0.5)
	if err != nil {
		t.Fatalf("validateSpans: %v", err)
	}
	if len(got[0]) != 2 || got[0][0].Type != "NAME" || got[0][1].Type != "LOCATION" || got[1] != nil {
		t.Errorf("got %+v", got)
	}
	for label, want := range map[string]string{"PERSON": "NAME", "ORG": "ORG", "LOCATION": "LOCATION", "ADDRESS": "ADDRESS"} {
		if labelTypes[label] != want {
			t.Errorf("label %s maps to %s, want %s", label, labelTypes[label], want)
		}
	}
}

func TestValidateSpans_TooManySpans(t *testing.T) {
	texts := []string{strings.Repeat("a", 10)}
	raw := make([]wireSpan, MaxSpansPerText+1)
	for i := range raw {
		raw[i] = wireSpan{Index: 0, Start: 0, End: 1, Type: "PERSON", Score: 0.9}
	}
	if _, err := validateSpans(texts, raw[:MaxSpansPerText], map[string]bool{"PERSON": true}, 0.5); err != nil {
		t.Fatalf("exactly the maximum was rejected: %v", err)
	}
	if _, err := validateSpans(texts, raw, map[string]bool{"PERSON": true}, 0.5); !errors.Is(err, errInvalidResponse) {
		t.Fatalf("err = %v, want errInvalidResponse", err)
	}
}
