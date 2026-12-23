package mcp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/url"
	"syscall"

	"github.com/voidmind-io/voidllm/pkg/sanitize"
)

// TransportError is a content-free classification of a failed MCP transport
// call. Underlying transport errors can carry upstream response text, remote
// addresses or decoder output that quotes payload bytes, so only the fixed
// category is ever retained.
type TransportError struct {
	category string
	cause    error
}

// Error returns the fixed category text.
func (e *TransportError) Error() string {
	return "mcp transport error: " + e.category
}

// Category returns the fixed category, safe to log or return to a client.
func (e *TransportError) Category() string {
	return e.category
}

// Is reports whether target is the context or syscall sentinel behind the
// category, so callers that test for cancellation, deadline expiry or a
// refused or reset connection keep working.
func (e *TransportError) Is(target error) bool {
	return e.cause != nil && target == e.cause
}

// preservedSentinels are typed errors callers branch on and whose text is a
// fixed string; SanitizeTransportError returns them unchanged.
var preservedSentinels = []error{
	ErrDialMetadataBlocked,
	ErrDialInternalBlocked,
	ErrUserAuthRequired,
	ErrToolsPerUser,
	ErrSSENotSupported,
	ErrUnsupportedProtocolVersion,
	ErrToolListingInvalidated,
}

// TransportErrCategory maps err to a fixed, content-free category. Typed
// classification uses errors.Is and errors.As only; the error text is never
// inspected or returned.
func TransportErrCategory(err error) string {
	cat, _ := classifyTransportErr(err)
	return cat
}

func classifyTransportErr(err error) (string, error) {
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
	case errors.Is(err, ErrDialMetadataBlocked):
		return "dial_blocked_metadata", nil
	case errors.Is(err, ErrDialInternalBlocked):
		return "dial_blocked_internal", nil
	case errors.Is(err, ErrUserAuthRequired):
		return "auth_required", nil
	case errors.Is(err, context.Canceled):
		return "canceled", context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", context.DeadlineExceeded
	case errors.Is(err, errToolsListDuplicateTool):
		return "duplicate_tool", nil
	case errors.Is(err, errToolsListTooManyPages), errors.Is(err, errToolsListTooManyTools),
		errors.Is(err, errToolsListCursorTooLong), errors.Is(err, errToolsListTooManyBytes),
		errors.Is(err, errToolsListRepeatedCursor):
		return "tools_list_limit", nil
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

// SanitizeTransportError returns err unchanged when it is one of the fixed
// typed sentinels callers branch on, and otherwise a *TransportError carrying
// only a fixed category. context.Canceled and context.DeadlineExceeded remain
// detectable with errors.Is.
func SanitizeTransportError(err error) error {
	if err == nil {
		return nil
	}
	for _, s := range preservedSentinels {
		if errors.Is(err, s) {
			return s
		}
	}
	cat, cause := classifyTransportErr(err)
	return &TransportError{category: cat, cause: cause}
}

// requestError is a failed outbound MCP or OAuth request. Its text names only
// the origin of the target and a fixed error class: the errors of net/http and
// net/url quote the whole URL, and some also quote upstream response text such
// as a Location header. The cause stays reachable through errors.Is and
// errors.As.
type requestError struct {
	origin string
	cause  error
}

// redactRequestError wraps a non-nil err of a request to target so that no
// caller can write the URL or upstream text to a log, store or response.
func redactRequestError(target string, err error) error {
	return &requestError{origin: sanitize.URL(target), cause: err}
}

// Error implements error.
func (e *requestError) Error() string {
	if e.origin == "" {
		return "request failed: " + requestErrorClass(e.cause)
	}
	return "request to " + e.origin + " failed: " + requestErrorClass(e.cause)
}

// Unwrap returns the original error for errors.Is and errors.As. Its text
// contains the URL, so it must never be formatted into a log line, a stored
// value or a response.
func (e *requestError) Unwrap() error { return e.cause }

// requestErrorClass describes err with a fixed phrase. The phrases for refused,
// reset, timed out, unresolved and TLS failures are the ones the health checker
// recognizes.
func requestErrorClass(err error) string {
	var urlErr *url.Error
	var dnsErr *net.DNSError
	if errors.As(err, &urlErr) && urlErr.Op == "parse" {
		return "invalid url"
	}
	switch TransportErrCategory(err) {
	case "connection_refused":
		return "connection refused"
	case "connection_reset":
		return "connection reset"
	case "timeout":
		return "timeout"
	case "canceled":
		return "canceled"
	case "tls_failed":
		return "tls error"
	case "read_failed":
		return "read failed"
	case "dns_failed":
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return "no such host"
		}
		return "dns lookup failed"
	case "dial_blocked_metadata":
		return ErrDialMetadataBlocked.Error()
	case "dial_blocked_internal":
		return ErrDialInternalBlocked.Error()
	case "auth_required":
		return ErrUserAuthRequired.Error()
	}
	return "transport failed"
}
