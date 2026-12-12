package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSanitizeTransportError_DropsPayloadText(t *testing.T) {
	t.Parallel()

	const marker = "PRIVACY-MARKER-77"
	tests := []struct {
		name     string
		err      error
		wantIs   error
		wantText string
	}{
		{"unknown", errors.New("decode: invalid character near " + marker), nil, "mcp transport error: transport_failed"},
		{"deadline", fmt.Errorf("%s: %w", marker, context.DeadlineExceeded), context.DeadlineExceeded, "mcp transport error: timeout"},
		{"canceled", fmt.Errorf("%s: %w", marker, context.Canceled), context.Canceled, "mcp transport error: canceled"},
		{"blocked", fmt.Errorf("dial %s: %w", marker, ErrDialInternalBlocked), ErrDialInternalBlocked, ErrDialInternalBlocked.Error()},
		{"auth", fmt.Errorf("%s: %w", marker, ErrUserAuthRequired), ErrUserAuthRequired, ErrUserAuthRequired.Error()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SanitizeTransportError(tc.err)
			if got.Error() != tc.wantText {
				t.Errorf("text = %q, want %q", got.Error(), tc.wantText)
			}
			if strings.Contains(got.Error(), marker) {
				t.Errorf("sanitized error leaks marker: %q", got.Error())
			}
			if tc.wantIs != nil && !errors.Is(got, tc.wantIs) {
				t.Errorf("errors.Is(%v, %v) = false", got, tc.wantIs)
			}
			if c := TransportErrCategory(tc.err); strings.Contains(c, marker) {
				t.Errorf("category leaks marker: %q", c)
			}
		})
	}
}

func TestToolHeaderParams_ErrorOmitsAnnotationName(t *testing.T) {
	t.Parallel()

	const marker = "PRIVACY-MARKER-88"
	schema := JSONSchema(`{"type":"object","properties":{"p":{"type":"number","x-mcp-header":"` + marker + `"}}}`)
	_, err := ToolHeaderParams(schema)
	if err == nil {
		t.Fatal("expected a constraint error")
	}
	if !errors.Is(err, ErrHeaderParamConstraint) {
		t.Errorf("error does not wrap ErrHeaderParamConstraint: %v", err)
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("error leaks annotation name: %v", err)
	}
}
