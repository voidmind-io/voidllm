package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// fakeHelperBin is the fake NER helper built for these tests.
var fakeHelperBin string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "app-ner-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "tempdir:", err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, "cleanup:", err)
		}
	}()
	fakeHelperBin, err = nertest.BuildFakeHelper(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

func TestNerSocketDir(t *testing.T) {
	t.Parallel()
	abs := func(p string) string {
		a, err := filepath.Abs(p)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	tests := []struct {
		name string
		ner  config.PIINERConfig
		db   config.DatabaseConfig
		want string
	}{
		{"configured", config.PIINERConfig{SocketDir: "/run/ner"}, config.DatabaseConfig{Driver: "sqlite", DSN: "/data/v.db"}, "/run/ner"},
		{"next to the sqlite file", config.PIINERConfig{}, config.DatabaseConfig{Driver: "sqlite", DSN: "/data/voidllm.db"}, "/data/ner"},
		{"sqlite file uri with options", config.PIINERConfig{}, config.DatabaseConfig{Driver: "sqlite", DSN: "file:/data/voidllm.db?_pragma=busy_timeout(5000)"}, "/data/ner"},
		{"relative sqlite path", config.PIINERConfig{}, config.DatabaseConfig{Driver: "sqlite", DSN: "voidllm.db"}, filepath.Join(abs("."), "ner")},
		{"in memory", config.PIINERConfig{}, config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"}, filepath.Join(os.TempDir(), fmt.Sprintf("voidllm-ner-%d", os.Geteuid()))},
		{"postgres", config.PIINERConfig{}, config.DatabaseConfig{Driver: "postgres", DSN: "postgres://x"}, filepath.Join(os.TempDir(), fmt.Sprintf("voidllm-ner-%d", os.Geteuid()))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := nerSocketDir(tc.ner, tc.db); got != tc.want {
				t.Errorf("nerSocketDir = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStartPIINER_EndToEnd(t *testing.T) {
	model := nertest.NewModel(t)
	model.SetNames(t, "PERSON\tFrieda Quast\t0.95")
	short, err := os.MkdirTemp("", "an")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(short); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	boolTrue := true
	cfg := config.PIIConfig{
		Enabled: &boolTrue,
		Action:  "pseudonymize",
		NER: config.PIINERConfig{
			Enabled:   true,
			Binary:    fakeHelperBin,
			ModelDir:  model.Dir,
			ModelKind: "tokcls",
			Labels:    []string{"PERSON", "ORG", "LOCATION", "ADDRESS"},
			MinScore:  0.5,
			Timeout:   2 * time.Second,
			SocketDir: filepath.Join(short, "s"),
			Cache: config.PIINERCacheConfig{
				Enabled:    &boolTrue,
				TTL:        time.Minute,
				MaxEntries: 100,
			},
			CommonWordMinScore: 0.9,
		},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	encKey := bytes.Repeat([]byte{7}, 32)
	engine, err := buildPIIEngine(encKey, cfg, log)
	if err != nil {
		t.Fatalf("buildPIIEngine: %v", err)
	}
	defer engine.Close()

	svc, err := startPIINER(context.Background(), encKey, cfg, config.DatabaseConfig{}, engine, log)
	if err != nil {
		t.Fatalf("startPIINER: %v", err)
	}
	defer stopPIINER(svc, log)
	if !svc.Ready(context.Background()) {
		t.Fatal("service is not ready")
	}

	f := engine.NewFilter("org-1")
	out, err := f.AnonymizeJSONContext(context.Background(), []byte(`{"model":"m","messages":[{"role":"user","content":"Ich bin Frieda Quast."}]}`))
	if err != nil {
		t.Fatalf("AnonymizeJSONContext: %v", err)
	}
	if strings.Contains(string(out), "Frieda") || !strings.Contains(string(out), "PII_NM_") {
		t.Errorf("name not replaced by the model: %s", out)
	}

	a := &Application{nerService: svc}
	if len(a.readinessOptions()) != 1 {
		t.Error("readiness does not depend on the detector")
	}
	if len((&Application{}).readinessOptions()) != 0 {
		t.Error("readiness depends on a detector that does not exist")
	}
}

func TestStartPIINER_HelperMissingIsStartupError(t *testing.T) {
	boolTrue := true
	cfg := config.PIIConfig{
		Enabled: &boolTrue,
		NER: config.PIINERConfig{
			Enabled: true, Binary: filepath.Join(t.TempDir(), "missing"), ModelDir: t.TempDir(), ModelKind: "tokcls",
			Labels: []string{"PERSON"}, MinScore: 0.5, Timeout: time.Second,
			Cache:              config.PIINERCacheConfig{Enabled: &boolTrue, TTL: time.Minute, MaxEntries: 10},
			CommonWordMinScore: 0.9,
		},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	encKey := bytes.Repeat([]byte{7}, 32)
	engine, err := buildPIIEngine(encKey, cfg, log)
	if err != nil {
		t.Fatalf("buildPIIEngine: %v", err)
	}
	defer engine.Close()
	if _, err := startPIINER(context.Background(), encKey, cfg, config.DatabaseConfig{}, engine, log); err == nil {
		t.Fatal("startPIINER succeeded without a helper binary")
	}
}
