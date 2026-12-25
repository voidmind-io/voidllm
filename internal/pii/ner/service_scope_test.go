package ner

import (
	"context"
	"testing"
	"time"
)

// TestService_DetectWithScopeIsolatesCache checks that spans cached under one
// policy scope are not served to another, and that the per-call minimum score
// reaches the helper.
func TestService_DetectWithScopeIsolatesCache(t *testing.T) {
	h := &helperStub{handler: personFinder}
	b := startStub(t, h)
	cache, _ := newTestCache(t, time.Minute, 100)
	svc := newTestService(b, cache)
	ctx := context.Background()
	texts := []string{"Hallo Anna"}

	if _, err := svc.DetectWith(ctx, "org", DetectOptions{Scope: "policy-a", MinScore: 0.3}, texts); err != nil {
		t.Fatalf("DetectWith a: %v", err)
	}
	if got := h.lastReq.Load().(detectRequest).MinScore; got != 0.3 {
		t.Errorf("helper min_score = %v, want 0.3", got)
	}
	if _, err := svc.DetectWith(ctx, "org", DetectOptions{Scope: "policy-a", MinScore: 0.3}, texts); err != nil {
		t.Fatalf("DetectWith a again: %v", err)
	}
	if h.calls.Load() != 1 {
		t.Errorf("same scope must hit the cache: helper calls = %d", h.calls.Load())
	}
	if _, err := svc.DetectWith(ctx, "org", DetectOptions{Scope: "policy-b", MinScore: 0.3}, texts); err != nil {
		t.Fatalf("DetectWith b: %v", err)
	}
	if h.calls.Load() != 2 {
		t.Errorf("another scope must not share cached spans: helper calls = %d", h.calls.Load())
	}
	if _, err := svc.Detect(ctx, "org", texts); err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if h.calls.Load() != 3 {
		t.Errorf("the unscoped call must not share cached spans: helper calls = %d", h.calls.Load())
	}
	if got := h.lastReq.Load().(detectRequest).MinScore; got != 0.5 {
		t.Errorf("default min_score = %v, want the configured 0.5", got)
	}
}
