package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type timeoutNetErr struct{}

func (timeoutNetErr) Error() string   { return "i/o timeout PRIVACY-MARKER" }
func (timeoutNetErr) Timeout() bool   { return true }
func (timeoutNetErr) Temporary() bool { return false }

func TestIOErrCategory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"canceled", fmt.Errorf("x PRIVACY-MARKER: %w", context.Canceled), "canceled"},
		{"deadline", fmt.Errorf("x PRIVACY-MARKER: %w", context.DeadlineExceeded), "timeout"},
		{"too long", fmt.Errorf("x PRIVACY-MARKER: %w", bufio.ErrTooLong), "size_limit"},
		{"net timeout", timeoutNetErr{}, "timeout"},
		{"other", errors.New("boom PRIVACY-MARKER"), "read_failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ioErrCategory(tc.err)
			if got != tc.want {
				t.Errorf("ioErrCategory = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "PRIVACY-MARKER") {
				t.Errorf("category leaks error text: %q", got)
			}
		})
	}
}

func TestTransformErrCategory(t *testing.T) {
	t.Parallel()

	if got := transformErrCategory(fmt.Errorf("wrap: %w", newClientRequestError("fixed message"))); got != "fixed message" {
		t.Errorf("client error category = %q, want its fixed message", got)
	}
	got := transformErrCategory(errors.New("decode error near PRIVACY-MARKER"))
	if got != "transform_failed" {
		t.Errorf("other error category = %q, want transform_failed", got)
	}
}
