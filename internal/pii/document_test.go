package pii

import (
	"strings"
	"testing"
)

func TestParseDocument(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		body      string
		duplicate bool
		fails     bool
	}{
		{name: "plain", body: `{"a":[1,{"b":"c"}],"d":null}`},
		{name: "duplicate", body: `{"a":1,"a":2}`, duplicate: true},
		{name: "escaped duplicate", body: `{"a":1,"\u0061":2}`, duplicate: true},
		{name: "nested duplicate", body: `{"a":[{"b":1,"b":2}]}`, duplicate: true},
		{name: "duplicate among many", body: `{"a":1,"b":1,"c":1,"d":1,"e":1,"f":1,"g":1,"h":1,"i":1,"j":1,"k":1,"l":1,"m":1,"a":2}`, duplicate: true},
		// A decoder replaces each invalid byte, so the two names are one.
		{name: "invalid bytes", body: "{\"a\xff\":1,\"a\xfe\":2}", duplicate: true},
		{name: "lone surrogates", body: `{"a\ud800":1,"a\udc00":2}`, duplicate: true},
		{name: "truncated", body: `{"a":`, fails: true},
		{name: "too deep", body: strings.Repeat("[", 100000), fails: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc, err := ParseDocument([]byte(tc.body))
			if tc.fails {
				if err == nil {
					t.Error("no error")
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseDocument: %v", err)
			}
			if doc.DuplicateKeys != tc.duplicate {
				t.Errorf("DuplicateKeys = %v, want %v", doc.DuplicateKeys, tc.duplicate)
			}
		})
	}
}
