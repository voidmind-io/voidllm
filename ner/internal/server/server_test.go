package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"log/slog"

	"github.com/voidmind-io/voidllm/ner/internal/labels"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

const testToken = "0123456789abcdef-token"

type fakeDetector struct {
	mu       sync.Mutex
	gotLabel []string
	gotMin   float64
	result   []spans.Span
	err      error
	block    chan struct{}
	entered  chan struct{}
	delay    time.Duration
	returned atomic.Bool
	// ignoreCtx makes block ignore context cancellation, like inference that
	// cannot be interrupted.
	ignoreCtx bool
}

func (f *fakeDetector) Detect(ctx context.Context, _ []string, want []string, minScore float64) ([]spans.Span, error) {
	defer f.returned.Store(true)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	f.mu.Lock()
	f.gotLabel, f.gotMin = want, minScore
	f.mu.Unlock()
	if f.entered != nil {
		f.entered <- struct{}{}
	}
	if f.block != nil {
		if f.ignoreCtx {
			<-f.block
		} else {
			select {
			case <-f.block:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return f.result, f.err
}

func (f *fakeDetector) Close() error { return nil }

func newTestServer(t *testing.T, det *fakeDetector, mod func(*Config)) (*Server, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	cfg := Config{
		Detector:      det,
		ModelID:       "test@sha256:abc",
		ModelSHA256:   "abc",
		Labels:        labels.NewSet(labels.Person, labels.Org, labels.Location, labels.Date),
		Token:         []byte(testToken),
		MaxTexts:      3,
		MaxTotalBytes: 100,
		Timeout:       time.Second,
		MaxInflight:   2,
		Logger:        slog.New(slog.NewJSONHandler(logs, nil)),
	}
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, logs
}

func do(t *testing.T, s *Server, method, path, auth, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("error body %q: %v", rec.Body.String(), err)
	}
	return e.Error
}

func TestNewValidation(t *testing.T) {
	good := Config{Detector: &fakeDetector{}, Token: []byte(testToken), MaxTexts: 1, MaxTotalBytes: 1, Timeout: time.Second, MaxInflight: 1}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Config){
		"no detector": func(c *Config) { c.Detector = nil },
		"short token": func(c *Config) { c.Token = []byte("short") },
		"no texts":    func(c *Config) { c.MaxTexts = 0 },
		"no timeout":  func(c *Config) { c.Timeout = 0 },
		"no inflight": func(c *Config) { c.MaxInflight = 0 },
	} {
		c := good
		mod(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestHealthAndReady(t *testing.T) {
	s, _ := newTestServer(t, &fakeDetector{}, nil)
	if rec := do(t, s, "GET", "/healthz", "", ""); rec.Code != 200 {
		t.Fatalf("healthz = %d", rec.Code)
	}
	rec := do(t, s, "GET", "/readyz", "", "")
	var r readyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil || rec.Code != 200 {
		t.Fatalf("readyz = %d %q", rec.Code, rec.Body.String())
	}
	if r.Status != "ready" || r.Model != "test@sha256:abc" || r.SHA256 != "abc" || len(r.Labels) != 4 {
		t.Fatalf("readyz body = %+v", r)
	}
}

func TestAuth(t *testing.T) {
	s, _ := newTestServer(t, &fakeDetector{}, nil)
	body := `{"texts":["a"]}`
	for name, auth := range map[string]string{
		"missing":    "",
		"wrong":      "Bearer " + strings.Repeat("x", len(testToken)),
		"prefix":     "Bearer " + testToken[:len(testToken)-1],
		"longer":     "Bearer " + testToken + "x",
		"wrong type": "Basic " + testToken,
		"bare":       testToken,
		"empty":      "Bearer ",
	} {
		rec := do(t, s, "POST", "/v1/detect", auth, body)
		if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "unauthorized" {
			t.Errorf("%s: status %d body %q", name, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, s, "POST", "/v1/detect", "Bearer "+testToken, body); rec.Code != 200 {
		t.Fatalf("valid token = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, s, "GET", "/v1/detect", "Bearer "+testToken, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET detect = %d", rec.Code)
	}
}

func TestDetectSuccess(t *testing.T) {
	det := &fakeDetector{result: []spans.Span{{Index: 0, Start: 0, End: 5, Type: "PERSON", Score: 0.9}}}
	s, _ := newTestServer(t, det, nil)
	rec := do(t, s, "POST", "/v1/detect", "Bearer "+testToken, `{"texts":["Anna x"],"labels":["PERSON"],"min_score":0.7}`)
	if rec.Code != 200 {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	var resp detectResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Model != "test@sha256:abc" || len(resp.Spans) != 1 || resp.Spans[0].Type != "PERSON" {
		t.Fatalf("resp = %+v", resp)
	}
	if det.gotMin != 0.7 || len(det.gotLabel) != 1 || det.gotLabel[0] != "PERSON" {
		t.Fatalf("detector got %v %v", det.gotLabel, det.gotMin)
	}
	do(t, s, "POST", "/v1/detect", "Bearer "+testToken, `{"texts":["x"]}`)
	if det.gotMin != DefaultMinScore || strings.Join(det.gotLabel, ",") != "LOCATION,ORG,PERSON" {
		t.Fatalf("defaults: %v %v", det.gotLabel, det.gotMin)
	}
	det.result = nil
	rec = do(t, s, "POST", "/v1/detect", "Bearer "+testToken, `{"texts":[]}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"spans":[]`) {
		t.Fatalf("empty = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRequestRejections(t *testing.T) {
	s, _ := newTestServer(t, &fakeDetector{}, nil)
	auth := "Bearer " + testToken
	tests := []struct {
		name, body string
		status     int
		code       string
	}{
		{"not json", `{`, 400, "invalid_json"},
		{"trailing data", `{"texts":["a"]} {}`, 400, "invalid_json"},
		{"wrong type", `{"texts":"a"}`, 400, "invalid_json"},
		{"no texts", `{"labels":["PERSON"]}`, 422, "texts_required"},
		{"too many texts", `{"texts":["a","b","c","d"]}`, 413, "too_many_texts"},
		{"too many bytes", `{"texts":["` + strings.Repeat("a", 101) + `"]}`, 413, "texts_too_large"},
		{"huge body", `{"texts":["` + strings.Repeat("a", 70000) + `"]}`, 413, "body_too_large"},
		{"invalid utf8", "{\"texts\":[\"a\xffb\"]}", 422, "invalid_utf8"},
		{"unknown label", `{"texts":["a"],"labels":["EMAIL"]}`, 422, "unsupported_label"},
		{"empty label", `{"texts":["a"],"labels":[""]}`, 422, "unsupported_label"},
		{"score high", `{"texts":["a"],"min_score":1.5}`, 422, "invalid_min_score"},
		{"score negative", `{"texts":["a"],"min_score":-0.1}`, 422, "invalid_min_score"},
	}
	for _, tt := range tests {
		rec := do(t, s, "POST", "/v1/detect", auth, tt.body)
		if rec.Code != tt.status || errCode(t, rec) != tt.code {
			t.Errorf("%s: %d %q, want %d %s", tt.name, rec.Code, rec.Body.String(), tt.status, tt.code)
		}
	}
	nolabels, _ := newTestServer(t, &fakeDetector{}, func(c *Config) { c.Labels = labels.NewSet(labels.Date) })
	if rec := do(t, nolabels, "POST", "/v1/detect", auth, `{"texts":["a"]}`); rec.Code != 422 || errCode(t, rec) != "no_labels" {
		t.Errorf("no default labels: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDetectorFailures(t *testing.T) {
	auth := "Bearer " + testToken
	body := `{"texts":["Anna"]}`
	tests := []struct {
		name   string
		det    *fakeDetector
		status int
		code   string
	}{
		{"error", &fakeDetector{err: errors.New("secret detail")}, 500, "inference_failed"},
		{"deadline", &fakeDetector{err: context.DeadlineExceeded}, 504, "timeout"},
		{"invalid span", &fakeDetector{result: []spans.Span{{Index: 0, Start: 0, End: 99, Type: "PERSON", Score: 1}}}, 500, "invalid_spans"},
	}
	for _, tt := range tests {
		s, logs := newTestServer(t, tt.det, nil)
		rec := do(t, s, "POST", "/v1/detect", auth, body)
		if rec.Code != tt.status || errCode(t, rec) != tt.code {
			t.Errorf("%s: %d %q", tt.name, rec.Code, rec.Body.String())
		}
		if strings.Contains(logs.String(), "secret detail") || strings.Contains(logs.String(), "Anna") {
			t.Errorf("%s: log leaks details: %s", tt.name, logs.String())
		}
	}
}

func TestTimeoutAndBusy(t *testing.T) {
	det := &fakeDetector{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	s, _ := newTestServer(t, det, func(c *Config) { c.Timeout = 80 * time.Millisecond; c.MaxInflight = 1 })
	auth := "Bearer " + testToken
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- do(t, s, "POST", "/v1/detect", auth, `{"texts":["a"]}`) }()
	<-det.entered
	busy := do(t, s, "POST", "/v1/detect", auth, `{"texts":["a"]}`)
	if busy.Code != http.StatusServiceUnavailable || errCode(t, busy) != "busy" {
		t.Fatalf("second request was not rejected as busy: %d %s", busy.Code, busy.Body.String())
	}
	if rec := <-done; rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("blocked request = %d, want 504", rec.Code)
	}
}

func TestLogsHoldNoContent(t *testing.T) {
	det := &fakeDetector{result: []spans.Span{{Index: 0, Start: 5, End: 18, Type: "PERSON", Score: 0.9}}}
	s, logs := newTestServer(t, det, func(c *Config) { c.MaxTotalBytes = 1000 })
	text := "Hallo, Frau Schwarzkopf, willkommen"
	rec := do(t, s, "POST", "/v1/detect", "Bearer "+testToken, `{"texts":["`+text+`"],"labels":["PERSON"]}`)
	if rec.Code != 200 {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	out := logs.String()
	for _, secret := range []string{"Schwarzkopf", "Hallo", testToken, "Bearer"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log contains %q: %s", secret, out)
		}
	}
	if !strings.Contains(out, `"texts":1`) || !strings.Contains(out, `"spans":1`) {
		t.Fatalf("log lacks counts: %s", out)
	}
}

func TestPanicIsContained(t *testing.T) {
	s, logs := newTestServer(t, &fakeDetector{}, nil)
	h := s.recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("Anna Schmidt") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != 500 || strings.Contains(logs.String(), "Anna") {
		t.Fatalf("status %d logs %s", rec.Code, logs.String())
	}
}

func TestDeadlinePassedIsNever200(t *testing.T) {
	det := &fakeDetector{delay: 120 * time.Millisecond, result: []spans.Span{{Index: 0, Start: 0, End: 1, Type: "PERSON", Score: 1}}}
	s, _ := newTestServer(t, det, func(c *Config) { c.Timeout = 30 * time.Millisecond })
	rec := do(t, s, "POST", "/v1/detect", "Bearer "+testToken, `{"texts":["a"]}`)
	if rec.Code != http.StatusGatewayTimeout || errCode(t, rec) != "timeout" {
		t.Fatalf("late answer = %d %s, want 504", rec.Code, rec.Body.String())
	}
}

func TestEscapedTextWithinLimitIsAccepted(t *testing.T) {
	const textLen = 512 << 10
	s, _ := newTestServer(t, &fakeDetector{}, func(c *Config) { c.MaxTotalBytes = 1 << 20 })
	body := `{"texts":["` + strings.Repeat(`\u0061`, textLen) + `"]}`
	rec := do(t, s, "POST", "/v1/detect", "Bearer "+testToken, body)
	if rec.Code != 200 {
		t.Fatalf("fully escaped text under the limit = %d %s", rec.Code, rec.Body.String())
	}
}

func TestNewZeroesToken(t *testing.T) {
	tok := []byte(testToken)
	if _, err := New(Config{Detector: &fakeDetector{}, Token: tok, MaxTexts: 1, MaxTotalBytes: 1, Timeout: time.Second, MaxInflight: 1}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tok, make([]byte, len(tok))) {
		t.Fatal("the caller's token copy must be zeroed after hashing")
	}
}

func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}}
}

func TestShutdownWaitsForRunningHandlers(t *testing.T) {
	det := &fakeDetector{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	s, _ := newTestServer(t, det, nil)
	path := sockPath(t, "run", "s.sock")
	sock, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(sock) }()
	go func() {
		req, err := http.NewRequest("POST", "http://x/v1/detect", strings.NewReader(`{"texts":["a"]}`))
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := unixClient(path).Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-det.entered
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = s.Shutdown(ctx)
	if !det.returned.Load() {
		t.Fatal("Shutdown returned while a handler was still inside the detector")
	}
	if err == nil {
		t.Fatal("a forced shutdown must report the timeout")
	}
}

func TestSlowBodyHitsTheRequestDeadline(t *testing.T) {
	s, _ := newTestServer(t, &fakeDetector{}, func(c *Config) { c.Timeout = 300 * time.Millisecond })
	path := sockPath(t, "run", "s.sock")
	sock, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(sock) }()
	defer func() { _ = s.Shutdown(context.Background()) }()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("POST /v1/detect HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + testToken + "\r\nContent-Length: 200\r\n\r\n{\"texts\":")); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "504") {
		t.Fatalf("stalled body answer = %q, %v; want 504", line, err)
	}
}

func TestDeadlineIsCheckedAgainJustBeforeWriting(t *testing.T) {
	det := &fakeDetector{result: []spans.Span{{Index: 0, Start: 0, End: 1, Type: "PERSON", Score: 1}}}
	s, _ := newTestServer(t, det, func(c *Config) { c.Timeout = 100 * time.Millisecond })
	s.beforeWrite = func() { time.Sleep(150 * time.Millisecond) }
	rec := do(t, s, "POST", "/v1/detect", "Bearer "+testToken, `{"texts":["a"]}`)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("answer after the deadline = %d, want 504", rec.Code)
	}
}

func TestSecondShutdownDoesNotWaitAgain(t *testing.T) {
	det := &fakeDetector{block: make(chan struct{}), entered: make(chan struct{}, 1), ignoreCtx: true}
	s, _ := newTestServer(t, det, nil)
	s.drainTimeout = 300 * time.Millisecond
	path := sockPath(t, "run", "s.sock")
	sock, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(sock) }()
	go func() {
		req, err := http.NewRequest("POST", "http://x/v1/detect", strings.NewReader(`{"texts":["a"]}`))
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		if resp, err := unixClient(path).Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-det.entered
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	first := s.Shutdown(ctx)
	if !errors.Is(first, ErrHandlersRunning) {
		t.Fatalf("first shutdown = %v, want ErrHandlersRunning", first)
	}
	start := time.Now()
	second := s.Shutdown(context.Background())
	if time.Since(start) > 100*time.Millisecond || !errors.Is(second, ErrHandlersRunning) {
		t.Fatalf("second shutdown took %v and returned %v", time.Since(start), second)
	}
	close(det.block)
}
