package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pricing"
)

func TestRun_GeneratesDeterministicCatalogFromFixtures(t *testing.T) {
	fixed := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = time.Now })
	fixtures := filepath.Join("..", "testdata")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.json" {
			var b strings.Builder
			b.WriteString(`{"providers":{`)
			first := true
			for _, src := range pricing.SourceProviders() {
				if !first {
					b.WriteString(",")
				}
				first = false
				b.WriteString(`"` + src + `":{"hash":"h-` + src + `"}`)
			}
			b.WriteString("}}")
			_, _ = w.Write([]byte(b.String()))
			return
		}
		name := filepath.Base(r.URL.Path)
		data, err := os.ReadFile(filepath.Join(fixtures, name))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	dir := t.TempDir()
	out1 := filepath.Join(dir, "a.json")
	out2 := filepath.Join(dir, "b.json")
	var stdout bytes.Buffer
	for _, out := range []string{out1, out2} {
		if err := run([]string{"-out", out, "-base-url", srv.URL}, &stdout); err != nil {
			t.Fatalf("run: %v", err)
		}
	}
	a, err := os.ReadFile(out1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Error("two runs produced different output")
	}
	cat, err := pricing.Parse(a)
	if err != nil {
		t.Fatalf("generated catalog invalid: %v", err)
	}
	if m, ok := cat.Lookup("anthropic", "claude-opus-4-7", ""); !ok || m.Entry.Input != 5 || m.Entry.CacheWrite == nil || *m.Entry.CacheWrite != 6.25 {
		t.Errorf("anthropic lookup = %+v, %v", m, ok)
	}
	if !strings.Contains(stdout.String(), "entries") {
		t.Errorf("no summary printed: %q", stdout.String())
	}
}

func TestRun_FailsWhenSourceUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "x.json")
	if err := run([]string{"-out", out, "-base-url", srv.URL}, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error")
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("output written despite failure")
	}
}
