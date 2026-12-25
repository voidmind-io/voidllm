package ner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testSHA = "cd01cd01cd01cd01cd01cd01cd01cd01cd01cd01cd01cd01cd01cd01cd01cd01"

// staticBackend serves one fixed client.
type staticBackend struct {
	client *Client
	sha    string
	down   atomic.Bool
}

func (b *staticBackend) current() (*Client, string, bool) {
	if b.down.Load() {
		return nil, "", false
	}
	return b.client, b.sha, true
}

func (b *staticBackend) snapshot() (State, string) {
	if b.down.Load() {
		return StateUnavailable, ""
	}
	return StateReady, ""
}

func (b *staticBackend) reportFailure(*Client, error) {}

func (b *staticBackend) Stop(context.Context) error { return nil }

// helperStub is an in-process stand-in for the helper on a Unix socket.
type helperStub struct {
	token   string
	handler func(w http.ResponseWriter, req detectRequest)
	calls   atomic.Int32
	texts   atomic.Int32
	active  atomic.Int32
	peak    atomic.Int32
	lastReq atomic.Value
}

// startStub starts the stub and returns a backend wired to it.
func startStub(t *testing.T, h *helperStub) *staticBackend {
	t.Helper()
	sock := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	h.token = "stub-token"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/detect", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+h.token {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var req detectRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid_json"}`, http.StatusBadRequest)
			return
		}
		h.calls.Add(1)
		h.texts.Add(int32(len(req.Texts)))
		h.lastReq.Store(req)
		cur := h.active.Add(1)
		for {
			p := h.peak.Load()
			if cur <= p || h.peak.CompareAndSwap(p, cur) {
				break
			}
		}
		defer h.active.Add(-1)
		h.handler(w, req)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(readyResponse{Status: "ready", Model: "stub@sha256:" + testSHA, SHA256: testSHA, Labels: []string{"LOCATION", "ORG", "PERSON"}})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c := newClient(sock, h.token, []string{"PERSON", "ORG"}, 0.5)
	t.Cleanup(c.close)
	return &staticBackend{client: c, sha: testSHA}
}

// personFinder answers with a PERSON span for every occurrence of "Anna".
func personFinder(w http.ResponseWriter, req detectRequest) {
	spans := []wireSpan{}
	for i, t := range req.Texts {
		if at := strings.Index(t, "Anna"); at >= 0 {
			spans = append(spans, wireSpan{Index: i, Start: at, End: at + 4, Type: "PERSON", Score: 0.9})
		}
	}
	_ = json.NewEncoder(w).Encode(detectResponse{Model: "stub@sha256:" + testSHA, Spans: &spans})
}

func newTestService(b backend, cache *Cache) *Service {
	return newService(b, ServiceOptions{Timeout: 3 * time.Second, Cache: cache})
}

func TestService_DetectAndCache(t *testing.T) {
	h := &helperStub{handler: personFinder}
	b := startStub(t, h)
	cache, _ := newTestCache(t, time.Minute, 100)
	svc := newTestService(b, cache)
	ctx := context.Background()

	history := []string{"Anna schreibt", "Antwort ohne Namen"}
	got, err := svc.Detect(ctx, "org-1", history)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(got) != 2 || len(got[0]) != 1 || got[0][0] != (Span{Start: 0, End: 4, Type: "NAME", Score: 0.9}) || len(got[1]) != 0 {
		t.Errorf("spans = %+v", got)
	}
	if h.texts.Load() != 2 {
		t.Fatalf("helper got %d texts, want 2", h.texts.Load())
	}

	// Same history plus one new message: only the new one is checked.
	got, err = svc.Detect(ctx, "org-1", append(history, "Anna meldet sich"))
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if h.texts.Load() != 3 {
		t.Errorf("helper got %d texts in total, want 3 (only the new message)", h.texts.Load())
	}
	if len(got[0]) != 1 || len(got[2]) != 1 {
		t.Errorf("spans from cache and helper wrong: %+v", got)
	}

	// Another organization does not share entries.
	if _, err := svc.Detect(ctx, "org-2", history); err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if h.texts.Load() != 5 {
		t.Errorf("helper got %d texts in total, want 5 (no cross-org cache hit)", h.texts.Load())
	}

	// A fully cached request makes no helper call.
	calls := h.calls.Load()
	if _, err := svc.Detect(ctx, "org-1", history); err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if h.calls.Load() != calls {
		t.Error("a fully cached request called the helper")
	}
}

func TestService_ModelChangeMissesCache(t *testing.T) {
	h := &helperStub{handler: personFinder}
	b := startStub(t, h)
	cache, _ := newTestCache(t, time.Minute, 100)
	svc := newTestService(b, cache)
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err != nil {
		t.Fatal(err)
	}
	// A restarted helper with another model reports another SHA; the stub still
	// answers with the old id, so the call fails, but the cache must not serve.
	b.sha = strings.Repeat("ef", 32)
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err == nil {
		t.Fatal("cache served an entry of another model")
	}
}

func TestService_DuplicatesSentOnce(t *testing.T) {
	h := &helperStub{handler: personFinder}
	svc := newTestService(startStub(t, h), nil)
	got, err := svc.Detect(context.Background(), "org", []string{"Anna", "x", "Anna", "Anna"})
	if err != nil {
		t.Fatal(err)
	}
	if h.texts.Load() != 2 {
		t.Errorf("helper got %d texts, want 2", h.texts.Load())
	}
	for _, i := range []int{0, 2, 3} {
		if len(got[i]) != 1 {
			t.Errorf("text %d has %d spans", i, len(got[i]))
		}
	}
}

func TestService_RequestCarriesLabelsAndScore(t *testing.T) {
	h := &helperStub{handler: personFinder}
	svc := newTestService(startStub(t, h), nil)
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err != nil {
		t.Fatal(err)
	}
	req, _ := h.lastReq.Load().(detectRequest)
	if strings.Join(req.Labels, ",") != "PERSON,ORG" || req.MinScore != 0.5 {
		t.Errorf("request = %+v", req)
	}
}

func TestService_EmptyInput(t *testing.T) {
	h := &helperStub{handler: personFinder}
	svc := newTestService(startStub(t, h), nil)
	got, err := svc.Detect(context.Background(), "org", nil)
	if err != nil || len(got) != 0 || h.calls.Load() != 0 {
		t.Errorf("Detect(nil) = %v, %v, %d calls", got, err, h.calls.Load())
	}
}

func TestService_Failures(t *testing.T) {
	good := func(w http.ResponseWriter, req detectRequest) { personFinder(w, req) }
	tests := []struct {
		name    string
		handler func(w http.ResponseWriter, req detectRequest)
		setup   func(b *staticBackend, h *helperStub)
		wantErr error
	}{
		{"helper down", good, func(b *staticBackend, _ *helperStub) { b.down.Store(true) }, nil},
		{"status 500", func(w http.ResponseWriter, _ detectRequest) { http.Error(w, `{"error":"inference_failed"}`, 500) }, nil, errTransport},
		{"status 503 busy", func(w http.ResponseWriter, _ detectRequest) {
			http.Error(w, `{"error":"busy"}`, http.StatusServiceUnavailable)
		}, nil, errTransport},
		{"status 422", func(w http.ResponseWriter, _ detectRequest) {
			http.Error(w, `{"error":"no_labels"}`, http.StatusUnprocessableEntity)
		}, nil, errHelper},
		{"status 401", good, func(_ *staticBackend, h *helperStub) { h.token = "other" }, errHelper},
		{"not json", func(w http.ResponseWriter, _ detectRequest) { _, _ = w.Write([]byte("<html>")) }, nil, errInvalidResponse},
		{"span out of range", func(w http.ResponseWriter, _ detectRequest) {
			_ = json.NewEncoder(w).Encode(detectResponse{Model: "m@sha256:" + testSHA, Spans: &[]wireSpan{{Index: 0, Start: 0, End: 99, Type: "PERSON", Score: 0.9}}})
		}, nil, errInvalidResponse},
		{"wrong model", func(w http.ResponseWriter, _ detectRequest) {
			_ = json.NewEncoder(w).Encode(detectResponse{Model: "m@sha256:" + strings.Repeat("00", 32), Spans: &[]wireSpan{}})
		}, nil, errInvalidResponse},
		{"timeout", func(w http.ResponseWriter, req detectRequest) { time.Sleep(600 * time.Millisecond); good(w, req) }, nil, errTransport},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := &helperStub{handler: tc.handler}
			b := startStub(t, h)
			svc := newService(b, ServiceOptions{Timeout: 300 * time.Millisecond})
			if tc.setup != nil {
				tc.setup(b, h)
			}
			got, err := svc.Detect(context.Background(), "org", []string{"Anna schreibt"})
			if err == nil {
				t.Fatalf("Detect succeeded: %+v", got)
			}
			if !errors.Is(err, ErrUnavailable) {
				t.Errorf("err = %v does not wrap ErrUnavailable", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "Anna") {
				t.Errorf("error contains text: %v", err)
			}
		})
	}
}

func TestService_FailureIsNotCached(t *testing.T) {
	fail := atomic.Bool{}
	fail.Store(true)
	h := &helperStub{handler: func(w http.ResponseWriter, req detectRequest) {
		if fail.Load() {
			http.Error(w, `{"error":"busy"}`, http.StatusServiceUnavailable)
			return
		}
		personFinder(w, req)
	}}
	cache, _ := newTestCache(t, time.Minute, 10)
	svc := newTestService(startStub(t, h), cache)
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err == nil {
		t.Fatal("Detect succeeded")
	}
	if cache.Len() != 0 {
		t.Error("a failed call left cache entries")
	}
	fail.Store(false)
	got, err := svc.Detect(context.Background(), "org", []string{"Anna"})
	if err != nil || len(got[0]) != 1 {
		t.Errorf("Detect after recovery = %+v, %v", got, err)
	}
}

func TestSplitBatches(t *testing.T) {
	texts := make([]string, 600)
	for i := range texts {
		texts[i] = "x"
	}
	r := splitBatches(texts)
	if len(r) != 3 || r[0] != (batchRange{0, 256}) || r[1] != (batchRange{256, 512}) || r[2] != (batchRange{512, 600}) {
		t.Errorf("ranges = %v", r)
	}
	big := []string{strings.Repeat("a", maxBytesPerCall-10), "bbbbbbbbbbbbbbbb", "c"}
	r = splitBatches(big)
	if len(r) != 2 || r[0] != (batchRange{0, 1}) || r[1] != (batchRange{1, 3}) {
		t.Errorf("ranges by bytes = %v", r)
	}
	one := []string{strings.Repeat("a", 3*maxBytesPerCall)}
	if r = splitBatches(one); len(r) != 1 || r[0] != (batchRange{0, 1}) {
		t.Errorf("oversized single text ranges = %v", r)
	}
}

func TestService_SplitsLargeBatchesConcurrentlyAndInOrder(t *testing.T) {
	h := &helperStub{handler: func(w http.ResponseWriter, req detectRequest) {
		time.Sleep(40 * time.Millisecond)
		personFinder(w, req)
	}}
	svc := newTestService(startStub(t, h), nil)
	texts := make([]string, 256*8)
	for i := range texts {
		texts[i] = fmt.Sprintf("text %d", i)
		if i%100 == 0 {
			texts[i] = "Anna " + texts[i]
		}
	}
	got, err := svc.Detect(context.Background(), "org", texts)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if h.calls.Load() != 8 {
		t.Errorf("calls = %d, want 8", h.calls.Load())
	}
	if p := h.peak.Load(); p > maxConcurrentCalls || p < 2 {
		t.Errorf("peak concurrency = %d, want 2..%d", p, maxConcurrentCalls)
	}
	for i := range texts {
		want := 0
		if i%100 == 0 {
			want = 1
		}
		if len(got[i]) != want {
			t.Fatalf("text %d has %d spans, want %d (order lost)", i, len(got[i]), want)
		}
	}
}

func TestService_FirstFailureCancelsOthers(t *testing.T) {
	var n atomic.Int32
	h := &helperStub{handler: func(w http.ResponseWriter, req detectRequest) {
		if n.Add(1) == 1 {
			http.Error(w, `{"error":"inference_failed"}`, 500)
			return
		}
		time.Sleep(200 * time.Millisecond)
		personFinder(w, req)
	}}
	svc := newTestService(startStub(t, h), nil)
	texts := make([]string, 256*6)
	for i := range texts {
		texts[i] = fmt.Sprintf("t%d", i)
	}
	if _, err := svc.Detect(context.Background(), "org", texts); err == nil {
		t.Fatal("Detect succeeded with a failing call")
	}
}

func TestService_ConcurrentDetect(t *testing.T) {
	h := &helperStub{handler: personFinder}
	cache, _ := newTestCache(t, time.Minute, 1000)
	svc := newTestService(startStub(t, h), cache)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := svc.Detect(context.Background(), "org", []string{"Anna", "Text " + string(rune('a'+i))}); err != nil {
					t.Errorf("Detect: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestService_Ready(t *testing.T) {
	h := &helperStub{handler: personFinder}
	b := startStub(t, h)
	svc := newTestService(b, nil)
	if !svc.Ready(context.Background()) {
		t.Error("Ready = false for a ready backend")
	}
	b.down.Store(true)
	if svc.Ready(context.Background()) {
		t.Error("Ready = true for a down backend")
	}
}

func TestClient_Ready(t *testing.T) {
	h := &helperStub{handler: personFinder}
	b := startStub(t, h)
	info, err := b.client.ready(context.Background())
	if err != nil || info.sha != testSHA || strings.Join(info.labels, ",") != "LOCATION,ORG,PERSON" {
		t.Errorf("ready = %+v, %v", info, err)
	}
	dead := newClient(filepath.Join(shortDir(t), "none.sock"), "t", nil, 0.5)
	defer dead.close()
	if _, err := dead.ready(context.Background()); !errors.Is(err, errTransport) {
		t.Errorf("ready on a missing socket = %v, want errTransport", err)
	}
}

func TestClient_RestrictLabels(t *testing.T) {
	c := newClient("/unused", "t", []string{"PERSON", "ORG", "LOCATION", "ADDRESS"}, 0.5)
	defer c.close()
	dropped, err := c.restrictLabels([]string{"LOCATION", "PERSON", "DATE"})
	if err != nil {
		t.Fatalf("restrictLabels: %v", err)
	}
	if strings.Join(c.labels, ",") != "PERSON,LOCATION" || strings.Join(dropped, ",") != "ORG,ADDRESS" {
		t.Errorf("labels %v, dropped %v", c.labels, dropped)
	}
	if !c.allowed["PERSON"] || !c.allowed["LOCATION"] || c.allowed["ORG"] || c.allowed["ADDRESS"] {
		t.Errorf("allowed = %v", c.allowed)
	}
	// A response with a dropped label is invalid.
	if _, err := validateSpans([]string{"Anna"}, []wireSpan{{Index: 0, Start: 0, End: 4, Type: "ORG", Score: 0.9}}, c.allowed, 0.5); err == nil {
		t.Error("a label that was dropped is still accepted")
	}
	if _, err := c.restrictLabels([]string{"DATE"}); err == nil {
		t.Error("no common label was accepted")
	}
}

func TestService_EmptyInputNeedsAReadyHelper(t *testing.T) {
	h := &helperStub{handler: personFinder}
	b := startStub(t, h)
	svc := newTestService(b, nil)
	if _, err := svc.Detect(context.Background(), "org", nil); err != nil {
		t.Fatalf("Detect(nil) with a ready helper: %v", err)
	}
	if h.calls.Load() != 0 {
		t.Error("an empty request called the helper")
	}
	b.down.Store(true)
	if _, err := svc.Detect(context.Background(), "org", nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Detect(nil) with the helper down = %v, want ErrUnavailable", err)
	}
}

func TestService_WarmCacheDoesNotServeWhileDown(t *testing.T) {
	h := &helperStub{handler: personFinder}
	b := startStub(t, h)
	cache, _ := newTestCache(t, time.Minute, 10)
	svc := newTestService(b, cache)
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err != nil {
		t.Fatal(err)
	}
	b.down.Store(true)
	if got, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err == nil {
		t.Fatalf("a full cache hit was served while the helper is down: %+v", got)
	}
	b.down.Store(false)
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err != nil {
		t.Errorf("Detect after recovery: %v", err)
	}
}

func TestService_SpansFieldIsRequired(t *testing.T) {
	cases := map[string]string{
		"missing": `{"model":"stub@sha256:` + testSHA + `"}`,
		"null":    `{"model":"stub@sha256:` + testSHA + `","spans":null}`,
		"object":  `{"model":"stub@sha256:` + testSHA + `","spans":{}}`,
		"string":  `{"model":"stub@sha256:` + testSHA + `","spans":"none"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			h := &helperStub{handler: func(w http.ResponseWriter, _ detectRequest) { _, _ = w.Write([]byte(body)) }}
			cache, _ := newTestCache(t, time.Minute, 10)
			svc := newTestService(startStub(t, h), cache)
			if _, err := svc.Detect(context.Background(), "org", []string{"Anna"}); !errors.Is(err, errInvalidResponse) {
				t.Fatalf("err = %v, want errInvalidResponse", err)
			}
			if cache.Len() != 0 {
				t.Error("an invalid response was cached")
			}
		})
	}
	h := &helperStub{handler: func(w http.ResponseWriter, _ detectRequest) {
		_, _ = w.Write([]byte(`{"model":"stub@sha256:` + testSHA + `","spans":[]}`))
	}}
	svc := newTestService(startStub(t, h), nil)
	if got, err := svc.Detect(context.Background(), "org", []string{"Anna"}); err != nil || len(got) != 1 || len(got[0]) != 0 {
		t.Errorf("an empty spans array must be valid: %v, %v", got, err)
	}
}
