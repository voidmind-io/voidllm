// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package ner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A result only changes the state it belongs to.
func TestRemoteBackend_Generations(t *testing.T) {
	t.Parallel()
	b, err := newRemoteBackend(RemoteOptions{Socket: "/does/not/exist", ModelSHA256: testSHA}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	older, newer := *b.client, *b.client
	b.publish(ctx, 0, &instance{client: &older, sha: testSHA}, "", "")
	b.publish(ctx, 0, &instance{client: &newer, sha: testSHA}, "", "")

	b.reportFailure(&older, errUnauthorized)
	b.reportFailure(&older, errTransport)
	if state, _ := b.snapshot(); state != StateReady || b.suspected.Load() {
		t.Fatalf("a failure of an older instance changed the state: %s", state)
	}
	b.reportFailure(&newer, errUnauthorized)
	if state, reason := b.snapshot(); state != StateUnavailable || reason != reasonUnauthorized {
		t.Fatalf("snapshot = %s, %q", state, reason)
	}
	// A probe that started before the refusal.
	b.publish(ctx, 0, &instance{client: &older, sha: testSHA}, "", "")
	if state, _ := b.snapshot(); state == StateReady {
		t.Fatal("an older probe published ready")
	}
	b.publish(ctx, 1, &instance{client: &older, sha: testSHA}, "", "")
	if state, _ := b.snapshot(); state != StateReady {
		t.Fatal("a later probe did not publish ready")
	}
	// A suspicion about one instance does not carry over to the next.
	b.reportFailure(&older, errTransport)
	if !b.suspected.Load() {
		t.Fatal("a transport failure of the current instance was ignored")
	}
	b.publish(ctx, 1, &instance{client: &newer, sha: testSHA}, "", "")
	if b.suspected.Load() {
		t.Error("the suspicion carried over to a newer instance")
	}
}

// A busy answer is no failure of the helper, for a detection service and for a
// managed one; a broken connection still is.
func TestBusyIsNoFailure(t *testing.T) {
	t.Parallel()
	busy := refusal(http.StatusServiceUnavailable, []byte(`{"error":"busy"}`))
	if !errors.Is(busy, errBusy) || !errors.Is(busy, errTransport) {
		t.Fatalf("refusal = %v", busy)
	}
	b, err := newRemoteBackend(RemoteOptions{Socket: "/does/not/exist", ModelSHA256: testSHA}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	b.publish(context.Background(), 0, &instance{client: b.client, sha: testSHA}, "", "")
	b.reportFailure(b.client, busy)
	if b.suspected.Load() || len(b.wake) != 0 {
		t.Error("a busy answer woke the probe of a service")
	}
	b.reportFailure(b.client, errTransport)
	if !b.suspected.Load() || len(b.wake) != 1 {
		t.Error("a transport failure did not wake the probe")
	}

	s := &Supervisor{}
	managed := &instance{client: b.client, sha: testSHA, suspect: make(chan struct{}, 1)}
	s.cur.Store(managed)
	s.reportFailure(b.client, busy)
	if len(managed.suspect) != 0 {
		t.Error("a busy answer woke the probe of a managed helper")
	}
	s.reportFailure(b.client, errTransport)
	if len(managed.suspect) != 1 {
		t.Error("a transport failure did not wake the probe of a managed helper")
	}
}

// A new category of a failure is logged even though the reason stays the same:
// a first probe that timed out must not hide what is wrong afterwards.
func TestRemoteBackend_LogsNewCategory(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	b, err := newRemoteBackend(RemoteOptions{Socket: "/does/not/exist", ModelSHA256: testSHA},
		slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, category := range []string{"timeout", "timeout", "tls_failed", "tls_failed"} {
		b.publish(ctx, 0, nil, reasonUnreachable, category)
	}
	for _, category := range []string{"timeout", "tls_failed"} {
		if n := strings.Count(logs.String(), "category="+category); n != 1 {
			t.Errorf("%s logged %d times", category, n)
		}
	}
}

// After Stop nothing is published and no connection is opened, and a closed
// cache stores nothing.
func TestRemoteBackend_Stopped(t *testing.T) {
	t.Parallel()
	b, err := newRemoteBackend(RemoteOptions{Socket: "/does/not/exist", ModelSHA256: testSHA}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b.cancel = func() {}
	close(b.done)
	if err := b.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	b.publish(ctx, 0, &instance{client: b.client, sha: testSHA}, "", "")
	if _, _, ok := b.current(); ok {
		t.Error("ready after Stop")
	}
	if err := b.client.checkToken(ctx); !errors.Is(err, errTransport) {
		t.Errorf("checkToken = %v", err)
	}
	tr, ok := b.client.http.Transport.(*http.Transport)
	if !ok {
		t.Fatal("unexpected transport")
	}
	if _, err := tr.DialContext(ctx, "tcp", "unused"); !errors.Is(err, errClosed) {
		t.Errorf("dial after Stop = %v", err)
	}

	cache := NewCache([]byte("01234567890123456789012345678901"), CacheOptions{TTL: time.Minute, MaxEntries: 4})
	cache.Close()
	key := sha256.Sum256([]byte("k"))
	cache.Put(key, []Span{})
	if _, ok := cache.Get(key); ok {
		t.Error("a closed cache stored an entry")
	}
}

func TestRemoteTransport(t *testing.T) {
	t.Parallel()
	b, err := newRemoteBackend(RemoteOptions{URL: "https://ner.example:8443", ModelSHA256: testSHA}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Client{b.client, b.probes} {
		tr, ok := c.http.Transport.(*http.Transport)
		if !ok {
			t.Fatal("unexpected transport")
		}
		if tr.Proxy != nil || tr.DisableKeepAlives || tr.MaxConnsPerHost <= 0 ||
			tr.TLSClientConfig.MinVersion != tls.VersionTLS12 || tr.TLSClientConfig.InsecureSkipVerify {
			t.Errorf("transport = proxy %v, conns %d, tls %+v", tr.Proxy != nil, tr.MaxConnsPerHost, tr.TLSClientConfig)
		}
		if c.http.CheckRedirect == nil {
			t.Error("redirects are followed")
		}
	}
	if b.opts.Entitled() {
		t.Error("a missing license check must refuse")
	}
}
