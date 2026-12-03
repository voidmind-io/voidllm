package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

const (
	// sendTimeout bounds one delivery attempt end to end.
	sendTimeout = 10 * time.Second
	// maxResponseDrain caps how much of a response body is read before the
	// connection is closed. The body is never stored or logged.
	maxResponseDrain = 64 << 10
	// signatureHeader carries the HMAC-SHA256 of the request body.
	signatureHeader = "X-VoidLLM-Signature"
	// timestampHeader carries the Unix time the request was sent.
	timestampHeader = "X-VoidLLM-Timestamp"
)

// Static error codes recorded for failed deliveries. They never contain
// upstream text.
const (
	// CodeTimeout means the destination did not answer in time.
	CodeTimeout = "timeout"
	// CodeNetwork means the connection failed.
	CodeNetwork = "network"
	// CodeBlocked means the destination resolved to an internal address.
	CodeBlocked = "blocked_destination"
	// CodeHTTP3xx means the destination answered with a redirect, which is
	// not followed.
	CodeHTTP3xx = "http_3xx"
	// CodeHTTP4xx means the destination rejected the request.
	CodeHTTP4xx = "http_4xx"
	// CodeHTTP5xx means the destination failed.
	CodeHTTP5xx = "http_5xx"
	// CodeInvalidURL means the stored destination cannot be requested.
	CodeInvalidURL = "invalid_url"
	// CodeDecrypt means the stored destination could not be decrypted.
	CodeDecrypt = "decrypt"
	// CodeQueueFull means the delivery queue was full.
	CodeQueueFull = "queue_full"
	// CodeShutdown means the process stopped before delivery finished.
	CodeShutdown = "shutdown"
)

// Result is the outcome of one delivery attempt.
type Result struct {
	// OK reports a 2xx answer.
	OK bool
	// StatusCode is the HTTP status, zero when no response was received.
	StatusCode int
	// ErrorCode is a static code, empty when OK.
	ErrorCode string
	// Retryable reports whether another attempt may succeed.
	Retryable bool
}

// Sender posts alert bodies to channel URLs through an SSRF-guarded client.
type Sender struct {
	client *http.Client
}

// NewSender returns a Sender. Destinations resolving to internal addresses are
// refused at dial time unless allowPrivate is set; redirects are not followed
// and connections are not reused.
func NewSender(allowPrivate bool) *Sender {
	transport := mcp.NewSSRFSafeTransport(allowPrivate)
	transport.DisableKeepAlives = true
	return NewSenderWithClient(&http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: sendTimeout,
	})
}

// NewSenderWithClient returns a Sender that uses client. It exists so tests
// can inject a transport; production code uses NewSender.
func NewSenderWithClient(client *http.Client) *Sender {
	return &Sender{client: client}
}

// Close releases idle connections.
func (s *Sender) Close() {
	s.client.CloseIdleConnections()
}

// Sign returns the X-VoidLLM-Signature value for body: "sha256=" followed by
// the hex HMAC-SHA256 of body keyed with secret.
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// NewSigningSecret returns a random signing secret for a webhook channel.
func NewSigningSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate signing secret: %w", err)
	}
	return "whsec_" + hex.EncodeToString(b), nil
}

// URLAAD returns the additional authenticated data the channel URL is
// encrypted with.
func URLAAD(orgID, channelID string) []byte {
	return []byte("budget_alert:" + orgID + ":" + channelID)
}

// SecretAAD returns the additional authenticated data the signing secret is
// encrypted with.
func SecretAAD(orgID, channelID string) []byte {
	return []byte("budget_alert_secret:" + orgID + ":" + channelID)
}

// Send posts body to rawURL once. For KindWebhook with a non-empty secret the
// request carries the signature headers. The response body is discarded.
func (s *Sender) Send(ctx context.Context, kind, rawURL, secret string, body []byte) Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return Result{ErrorCode: CodeInvalidURL}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "VoidLLM-BudgetAlerts/1")
	if kind == KindWebhook && secret != "" {
		req.Header.Set(signatureHeader, Sign(secret, body))
		req.Header.Set(timestampHeader, strconv.FormatInt(time.Now().Unix(), 10))
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return Result{ErrorCode: classifyError(err), Retryable: !errors.Is(err, mcp.ErrDialInternalBlocked) && !errors.Is(err, mcp.ErrDialMetadataBlocked)}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseDrain))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return Result{OK: true, StatusCode: resp.StatusCode}
	case resp.StatusCode >= 500:
		return Result{StatusCode: resp.StatusCode, ErrorCode: CodeHTTP5xx, Retryable: true}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout:
		return Result{StatusCode: resp.StatusCode, ErrorCode: CodeHTTP4xx, Retryable: true}
	case resp.StatusCode >= 400:
		return Result{StatusCode: resp.StatusCode, ErrorCode: CodeHTTP4xx}
	default:
		return Result{StatusCode: resp.StatusCode, ErrorCode: CodeHTTP3xx}
	}
}

// classifyError maps a transport error to a static error code.
func classifyError(err error) string {
	if errors.Is(err, mcp.ErrDialInternalBlocked) || errors.Is(err, mcp.ErrDialMetadataBlocked) {
		return CodeBlocked
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return CodeTimeout
	}
	return CodeNetwork
}
