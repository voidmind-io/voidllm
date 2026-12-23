// Package transporterr maps the errors of outbound network calls to fixed,
// content-free categories that are safe to log. It is a leaf package that
// depends on the standard library alone.
package transporterr

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"syscall"
)

// Category maps err to a fixed, content-free category, or "" for a nil error.
// The error text is never inspected or returned.
func Category(err error) string {
	cat, _ := Classify(err)
	return cat
}

// Classify returns the category of err like Category, together with the
// context or syscall sentinel behind it. The sentinel is nil for categories
// without one. Typed classification uses errors.Is and errors.As only.
func Classify(err error) (string, error) {
	var dnsErr *net.DNSError
	var netErr net.Error
	var certVerifyErr *tls.CertificateVerificationError
	var unknownAuthErr x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var certInvalidErr x509.CertificateInvalidError
	var recordHeaderErr tls.RecordHeaderError
	var alertErr tls.AlertError
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, context.Canceled):
		return "canceled", context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", context.DeadlineExceeded
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused", syscall.ECONNREFUSED
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset", syscall.ECONNRESET
	case errors.As(err, &dnsErr) && dnsErr.IsTimeout:
		return "timeout", nil
	case errors.As(err, &dnsErr):
		return "dns_failed", nil
	case errors.As(err, &certVerifyErr), errors.As(err, &unknownAuthErr), errors.As(err, &hostnameErr),
		errors.As(err, &certInvalidErr), errors.As(err, &recordHeaderErr), errors.As(err, &alertErr):
		return "tls_failed", nil
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout", nil
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "read_failed", nil
	}
	return "transport_failed", nil
}
