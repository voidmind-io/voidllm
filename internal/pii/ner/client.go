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
)

// maxResponseBytes bounds how much of a helper response is read.
const maxResponseBytes = 32 << 20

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

// Client talks to one helper over its Unix socket. It is safe for concurrent
// use.
type Client struct {
	http     *http.Client
	token    string
	labels   []string
	allowed  map[string]bool
	minScore float64
}

// newClient returns a client for the helper listening on socket. Every
// detection request asks for labels and min_score and is authenticated with
// token.
func newClient(socket, token string, labels []string, minScore float64) *Client {
	allowed := make(map[string]bool, len(labels))
	for _, l := range labels {
		allowed[l] = true
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:        8,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true,
	}
	return &Client{
		http:     &http.Client{Transport: tr},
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://voidllm-ner/v1/detect", bytes.NewReader(body))
	if err != nil {
		return "", nil, fmt.Errorf("build detect request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %s", errTransport, transportReason(ctx, err))
	}
	data, err := readLimited(resp)
	if err != nil {
		return "", nil, err
	}
	if resp.StatusCode != http.StatusOK {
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
	if dr.Spans == nil {
		return "", nil, fmt.Errorf("%w: spans field missing", errInvalidResponse)
	}
	spans, err := validateSpans(texts, *dr.Spans, c.allowed, minScore)
	if err != nil {
		return "", nil, err
	}
	return dr.Model, spans, nil
}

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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://voidllm-ner/readyz", nil)
	if err != nil {
		return readyInfo{}, fmt.Errorf("build ready request: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return readyInfo{}, fmt.Errorf("%w: %s", errTransport, transportReason(ctx, err))
	}
	data, err := readLimited(resp)
	if err != nil {
		return readyInfo{}, err
	}
	if resp.StatusCode != http.StatusOK {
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
