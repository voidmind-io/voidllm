package pii

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"unicode/utf8"
)

// TestUnchangedBodyIsTheScannedText requires that a body with nothing to
// replace is forwarded as the text the filter read.
func TestUnchangedBodyIsTheScannedText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		shape Shape
		body  string
	}{
		{"chat", ShapeOpenAI, `{"model":"m","messages":[{"role":"user","content":"hello%s"}]}`},
		{"messages", ShapeMessages, `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hello%s"}]}`},
		{"responses", ShapeResponses, `{"model":"m","input":"hello%s"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, tail := range []string{"", " world", "\xff", "\xc3("} {
				body := []byte(fmt.Sprintf(tc.body, tail))
				found, err := Inspect(tc.shape, body)
				if err != nil {
					t.Fatal(err)
				}
				got, err := newTestFilter(t).AnonymizeInspected(context.Background(), found, body)
				if err != nil {
					t.Fatal(err)
				}
				if !utf8.Valid(got) {
					t.Errorf("forwarded body of %q is not valid UTF-8", body)
				}
				if utf8.Valid(body) && !bytes.Equal(got, body) {
					t.Errorf("valid body changed: %q to %q", body, got)
				}
			}
		})
	}
}
