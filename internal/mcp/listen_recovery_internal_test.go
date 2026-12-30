package mcp

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

// brokenStream answers with a body that panics on reading and records what
// happens to the request and the body.
type brokenStream struct {
	contentType string
	request     context.Context
	closed      atomic.Bool
}

func (s *brokenStream) RoundTrip(req *http.Request) (*http.Response, error) {
	s.request = req.Context()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {s.contentType}},
		Body:       s,
	}, nil
}

func (s *brokenStream) Read([]byte) (int, error) { panic(recoverytest.Marker) }

func (s *brokenStream) Close() error {
	s.closed.Store(true)
	return nil
}

func TestListenReleasesAfterFailure(t *testing.T) {
	t.Parallel()
	for _, contentType := range []string{"application/json", "text/event-stream"} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()
			transport := NewHTTPTransport("http://upstream.invalid/mcp", "none", "", "", time.Second,
				SSRFPolicy{}, "a", nil, nil, ClientInfo{}, V20260728, time.Minute)
			upstream := &brokenStream{contentType: contentType}
			transport.streamClient = &http.Client{Transport: upstream}

			func() {
				defer func() {
					if recover() == nil {
						t.Error("Listen did not fail")
					}
				}()
				_ = transport.Listen(context.Background(), func() {}, func() {})
			}()

			if upstream.request == nil || upstream.request.Err() == nil {
				t.Error("the request of the attempt is not cancelled")
			}
			if !upstream.closed.Load() {
				t.Error("the body is not closed")
			}
		})
	}
}
