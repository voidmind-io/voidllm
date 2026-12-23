package ner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/voidmind-io/voidllm/internal/transporterr"
)

// maxResponseBytes bounds how much of a helper response is read.
const maxResponseBytes = 32 << 20

// A busy helper answers before it reads the body. Above expectContinueBytes it
// does not take over the rest of the body and closes the connection, and the
// failing write can then hide its answer behind a transport error. Such a
// request therefore sends its body only once the helper asks for it.
const (
	expectContinueBytes = 256 << 10
	// expectContinueTimeout is how long the body is held back from a server
	// that never asks for it.
	expectContinueTimeout = 250 * time.Millisecond
)

// detectRequest is the body of POST /v1/detect.
type detectRequest struct {
	Texts    []string `json:"texts"`
	Labels   []string `json:"labels"`
	MinScore float64  `json:"min_score"`
}

// detectResponse is the body of a successful POST /v1/detect.
type detectResponse struct {
	Model string `json:"model"`
	// Spans is a pointer so that a missing or null field can be told from an
	// empty array: only the latter is a valid answer for "nothing found".
	Spans *[]wireSpan `json:"spans"`
}

// readyResponse is the body of GET /readyz.
type readyResponse struct {
	Status string   `json:"status"`
	Model  string   `json:"model"`
	SHA256 string   `json:"sha256"`
	Labels []string `json:"labels"`
}

// localBaseURL is the request base of a helper reached over a Unix socket; the
// host is not resolved.
const localBaseURL = "http://voidllm-ner"

// instanceHeader carries the VoidLLM instance id to a detection service.
const instanceHeader = "X-VoidLLM-Instance"

// Client talks to one helper over its Unix socket or, for a detection service,
// over HTTPS. It is safe for concurrent use.
type Client struct {
	http  *http.Client
	base  string
	token string
	// instanceID is sent with detection requests when set.
	instanceID string
	// identifyProbes sends the token and the instance id on /readyz too. A
	// detection service learns the installation from it.
	identifyProbes bool
	labels         []string
	allowed        map[string]bool
	minScore       float64
}

// newClient returns a client for the helper listening on socket. Every
// detection request asks for labels and min_score and is authenticated with
// token.
func newClient(socket, token string, labels []string, minScore float64) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       30 * time.Second,
		ExpectContinueTimeout: expectContinueTimeout,
		DisableCompression:    true,
	}
	return newHTTPClient(&http.Client{Transport: tr}, localBaseURL, token, labels, minScore)
}

// newHTTPClient returns a client that sends its requests to base with hc.
func newHTTPClient(hc *http.Client, base, token string, labels []string, minScore float64) *Client {
	allowed := make(map[string]bool, len(labels))
	for _, l := range labels {
		allowed[l] = true
	}
	return &Client{
		http:     hc,
		base:     base,
		token:    token,
		labels:   labels,
		allowed:  allowed,
		minScore: minScore,
	}
}

// close releases idle connections.
func (c *Client) close() {
	c.http.CloseIdleConnections()
}

// detect sends one batch asking for spans from minScore and returns the
// validated spans per text and the model id the helper reported.
func (c *Client) detect(ctx context.Context, minScore float64, texts []string) (string, [][]Span, error) {
	body, err := json.Marshal(detectRequest{Texts: texts, Labels: c.labels, MinScore: minScore})
	if err != nil {
		return "", nil, fmt.Errorf("encode detect request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/detect", bytes.NewReader(body))
	if err != nil {
		return "", nil, fmt.Errorf("build detect request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if len(body) > expectContinueBytes {
		req.Header.Set("Expect", "100-continue")
	}
	c.authorize(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %s", errTransport, transportReason(ctx, err))
	}
	data, err := readLimited(resp)
	if err != nil {
		return "", nil, err
	}
	if resp.StatusCode != http.StatusOK {
		if err := refusal(resp.StatusCode, data); err != nil {
			return "", nil, err
		}
		if resp.StatusCode >= 500 {
			return "", nil, fmt.Errorf("%w: status %d", errTransport, resp.StatusCode)
		}
		return "", nil, fmt.Errorf("%w: status %d", errHelper, resp.StatusCode)
	}
	var dr detectResponse
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&dr); err != nil {
		return "", nil, fmt.Errorf("%w: undecodable response", errInvalidResponse)
	}
	// The model is returned with invalid spans too: another model than the
	// expected one weighs more than what it answered.
	if dr.Spans == nil {
		return dr.Model, nil, fmt.Errorf("%w: spans field missing", errInvalidResponse)
	}
	spans, err := validateSpans(texts, *dr.Spans, c.allowed, minScore)
	if err != nil {
		return dr.Model, nil, err
	}
	return dr.Model, spans, nil
}

// authorize adds the bearer token and the instance id to a detection request.
func (c *Client) authorize(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.instanceID != "" {
		req.Header.Set(instanceHeader, c.instanceID)
	}
}

// statusBody is the body of a helper answer that is not a success.
type statusBody struct {
	Status string `json:"status"`
	Error  string `json:"error"`
}

// licenseRequiredCode is the status and error code of a detection service
// without a valid license.
const licenseRequiredCode = "license_required"

// loadingCode is the status and error code of a detection service that still
// loads its model.
const loadingCode = "loading"

// refusal returns the error of a detection answer that says why the caller is
// not served: a rejected token, a missing license of the service or a model
// that is still loading. It returns nil for any other answer.
func refusal(status int, data []byte) error {
	switch status {
	case http.StatusUnauthorized:
		return errUnauthorized
	case http.StatusForbidden:
		var b statusBody
		if err := json.Unmarshal(data, &b); err == nil && b.Error == licenseRequiredCode {
			return ErrHelperLicenseRequired
		}
		return errUnauthorized
	case http.StatusServiceUnavailable:
		var b statusBody
		if err := json.Unmarshal(data, &b); err == nil {
			switch b.Error {
			case loadingCode:
				return errLoading
			case busyCode:
				return errBusy
			}
		}
	}
	return nil
}

// textsRequiredCode is the error code of a helper for a detection request of
// an accepted caller that has no text list.
const textsRequiredCode = "texts_required"

// busyCode is the error code of a helper that accepted the caller and has no
// room for another request.
const busyCode = "busy"

// errBusy marks a request that a helper answered with busyCode. It refuses
// that request and is no failure of the helper.
var errBusy = fmt.Errorf("%w: helper busy", errTransport)

// checkToken sends a detection request without a text list, which a helper
// rejects after authentication and before inference, to learn whether it
// accepts the token; /readyz does not tell. No text leaves the process. Only
// exactly the answer of a helper to such a request is no error: anything else
// does not show that a helper accepted the token.
func (c *Client) checkToken(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/detect", strings.NewReader("{}"))
	if err != nil {
		return fmt.Errorf("build token check: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return newTransportFailure(ctx, err)
	}
	data, err := readLimited(resp)
	if err != nil {
		return err
	}
	var b statusBody
	decoded := json.Unmarshal(data, &b) == nil
	switch {
	case resp.StatusCode == http.StatusUnprocessableEntity && decoded && b.Error == textsRequiredCode:
		return nil
	}
	if err := refusal(resp.StatusCode, data); err != nil {
		return err
	}
	if resp.StatusCode >= 500 {
		return fmt.Errorf("%w: token check status %d", errTransport, resp.StatusCode)
	}
	return fmt.Errorf("%w: token check status %d", errInvalidResponse, resp.StatusCode)
}

// transportFailure is a failure to reach the helper. It keeps a fixed category
// for logs and never the text of the underlying error.
type transportFailure struct {
	reason   string
	category string
}

func newTransportFailure(ctx context.Context, err error) error {
	return &transportFailure{reason: transportReason(ctx, err), category: transporterr.Category(err)}
}

// Error implements error.
func (e *transportFailure) Error() string { return errTransport.Error() + ": " + e.reason }

// Unwrap makes a transportFailure match errTransport.
func (e *transportFailure) Unwrap() error { return errTransport }

// readyInfo is what a ready helper reports about its model.
type readyInfo struct {
	sha    string
	labels []string
}

// restrictLabels limits the labels the client asks for to those the model
// supports, keeping the configured order. A helper rejects a label its model
// does not know, so asking for more would fail every request. It returns the
// dropped labels and an error when nothing is left.
func (c *Client) restrictLabels(supported []string) ([]string, error) {
	has := make(map[string]bool, len(supported))
	for _, l := range supported {
		has[l] = true
	}
	kept := make([]string, 0, len(c.labels))
	var dropped []string
	allowed := make(map[string]bool, len(c.labels))
	for _, l := range c.labels {
		if has[l] {
			kept = append(kept, l)
			allowed[l] = true
		} else {
			dropped = append(dropped, l)
		}
	}
	if len(kept) == 0 {
		return dropped, errors.New("the model supports none of the configured labels")
	}
	c.labels = kept
	c.allowed = allowed
	return dropped, nil
}

// ready asks the helper for its state. A helper that is not ready or answers
// oddly is an error.
func (c *Client) ready(ctx context.Context) (readyInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/readyz", nil)
	if err != nil {
		return readyInfo{}, fmt.Errorf("build ready request: %w", err)
	}
	if c.identifyProbes {
		c.authorize(req)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return readyInfo{}, newTransportFailure(ctx, err)
	}
	data, err := readLimited(resp)
	if err != nil {
		return readyInfo{}, err
	}
	if resp.StatusCode != http.StatusOK {
		var b statusBody
		if resp.StatusCode == http.StatusServiceUnavailable && json.Unmarshal(data, &b) == nil {
			switch b.Status {
			case licenseRequiredCode:
				return readyInfo{}, ErrHelperLicenseRequired
			case loadingCode:
				return readyInfo{}, errLoading
			}
		}
		return readyInfo{}, fmt.Errorf("%w: ready status %d", errTransport, resp.StatusCode)
	}
	var rr readyResponse
	if err := json.Unmarshal(data, &rr); err != nil || rr.Status != "ready" || rr.SHA256 == "" {
		return readyInfo{}, fmt.Errorf("%w: ready response", errInvalidResponse)
	}
	return readyInfo{sha: rr.SHA256, labels: rr.Labels}, nil
}

// readLimited reads and closes a response body, at most maxResponseBytes.
func readLimited(resp *http.Response) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	closeErr := resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("%w: read response", errTransport)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("%w: close response", errTransport)
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("%w: response too large", errInvalidResponse)
	}
	return data, nil
}

// transportReason returns a short fixed description of a transport error. It
// never repeats the error text, which could name paths.
func transportReason(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case strings.Contains(err.Error(), "connection refused"):
		return "connection refused"
	}
	return "request failed"
}
