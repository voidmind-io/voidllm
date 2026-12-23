package transporterr

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
)

// timeoutError is a net.Error that reports a timeout.
type timeoutError struct{}

func (timeoutError) Error() string   { return "timed out" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return false }

func TestClassify(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		err   error
		want  string
		cause error
	}{
		{"nil", nil, "", nil},
		{"canceled", context.Canceled, "canceled", context.Canceled},
		{"deadline", context.DeadlineExceeded, "timeout", context.DeadlineExceeded},
		{"refused", syscall.ECONNREFUSED, "connection_refused", syscall.ECONNREFUSED},
		{"wrapped refused", fmt.Errorf("send: %w", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}), "connection_refused", syscall.ECONNREFUSED},
		{"reset", syscall.ECONNRESET, "connection_reset", syscall.ECONNRESET},
		{"dns timeout", &net.DNSError{IsTimeout: true}, "timeout", nil},
		{"dns failure", &net.DNSError{IsNotFound: true}, "dns_failed", nil},
		{"certificate verification", &tls.CertificateVerificationError{Err: errors.New("x")}, "tls_failed", nil},
		{"unknown authority", x509.UnknownAuthorityError{}, "tls_failed", nil},
		{"hostname", x509.HostnameError{}, "tls_failed", nil},
		{"invalid certificate", x509.CertificateInvalidError{}, "tls_failed", nil},
		{"record header", tls.RecordHeaderError{}, "tls_failed", nil},
		{"alert", tls.AlertError(40), "tls_failed", nil},
		{"net timeout", timeoutError{}, "timeout", nil},
		{"eof", io.EOF, "read_failed", nil},
		{"wrapped unexpected eof", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), "read_failed", nil},
		{"other", errors.New("anything"), "transport_failed", nil},
		// Where two classes match, the earlier one wins.
		{"canceled before refused", errors.Join(syscall.ECONNREFUSED, context.Canceled), "canceled", context.Canceled},
		{"canceled before deadline", errors.Join(context.DeadlineExceeded, context.Canceled), "canceled", context.Canceled},
		{"deadline before reset", errors.Join(syscall.ECONNRESET, context.DeadlineExceeded), "timeout", context.DeadlineExceeded},
		{"refused before reset", errors.Join(syscall.ECONNRESET, syscall.ECONNREFUSED), "connection_refused", syscall.ECONNREFUSED},
		{"reset before dns", errors.Join(&net.DNSError{}, syscall.ECONNRESET), "connection_reset", syscall.ECONNRESET},
		{"dns before eof", errors.Join(io.EOF, &net.DNSError{}), "dns_failed", nil},
		{"tls before net timeout", errors.Join(timeoutError{}, x509.UnknownAuthorityError{}), "tls_failed", nil},
		{"net timeout before eof", errors.Join(io.EOF, timeoutError{}), "timeout", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cat, cause := Classify(tt.err)
			if cat != tt.want || cause != tt.cause {
				t.Errorf("Classify = %q, %v; want %q, %v", cat, cause, tt.want, tt.cause)
			}
			if got := Category(tt.err); got != tt.want {
				t.Errorf("Category = %q, want %q", got, tt.want)
			}
		})
	}
}
