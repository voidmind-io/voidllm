package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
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
	private := t.TempDir()
	if err := os.Chmod(private, 0o700); err != nil {
		t.Fatal(err)
	}
	open := t.TempDir()
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	env := func(xdg string) func(string) string {
		return func(k string) string {
			if k == "XDG_RUNTIME_DIR" {
				return xdg
			}
			return ""
		}
	}
	sqlite := func(dsn string) config.DatabaseConfig { return config.DatabaseConfig{Driver: "sqlite", DSN: dsn} }
	tests := []struct {
		name string
		ner  config.PIINERConfig
		db   config.DatabaseConfig
		xdg  string
		want string
	}{
		{"configured wins", config.PIINERConfig{SocketDir: "/run/ner"}, sqlite("/data/v.db"), private, "/run/ner"},
		{"runtime dir that is private", config.PIINERConfig{}, sqlite("/data/v.db"), private, filepath.Join(private, "voidllm-ner")},
		{"runtime dir open to others is skipped", config.PIINERConfig{}, sqlite("/data/voidllm.db"), open, "/data/ner"},
		{"runtime dir that does not exist is skipped", config.PIINERConfig{}, sqlite("/data/voidllm.db"), filepath.Join(private, "nope"), "/data/ner"},
		{"relative runtime dir is skipped", config.PIINERConfig{}, sqlite("/data/voidllm.db"), "relative/dir", "/data/ner"},
		{"next to the sqlite file", config.PIINERConfig{}, sqlite("/data/voidllm.db"), "", "/data/ner"},
		{"sqlite file uri with options", config.PIINERConfig{}, sqlite("file:/data/voidllm.db?_pragma=busy_timeout(5000)"), "", "/data/ner"},
		{"relative sqlite path", config.PIINERConfig{}, sqlite("voidllm.db"), "", filepath.Join(abs("."), "ner")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := nerSocketDir(tc.ner, tc.db, env(tc.xdg))
			if err != nil || got != tc.want {
				t.Errorf("nerSocketDir = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestNerSocketDir_TooLongCandidatesFallThrough(t *testing.T) {
	t.Parallel()
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 70))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		if k == "XDG_RUNTIME_DIR" {
			return long
		}
		return ""
	}
	// A runtime directory whose socket path would be too long is skipped, not an error.
	got, err := nerSocketDir(config.PIINERConfig{}, config.DatabaseConfig{Driver: "sqlite", DSN: "/data/voidllm.db"}, env)
	if err != nil || got != "/data/ner" {
		t.Errorf("long runtime dir: %q, %v, want the sqlite directory", got, err)
	}
	// So is a sqlite directory that is too long: the random temp directory is next.
	longDSN := "/" + strings.Repeat("x", 70) + "/voidllm.db"
	got, err = nerSocketDir(config.PIINERConfig{}, config.DatabaseConfig{Driver: "sqlite", DSN: longDSN}, env)
	if err != nil {
		t.Fatalf("long runtime and sqlite dir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(got); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	if filepath.Dir(got) != filepath.Clean(os.TempDir()) {
		t.Errorf("long runtime and sqlite dir: %q, want a directory below the temp directory", got)
	}
	// An explicitly configured directory is used as written; the supervisor
	// rejects it when it is too long.
	got, err = nerSocketDir(config.PIINERConfig{SocketDir: long}, config.DatabaseConfig{}, env)
	if err != nil || got != long {
		t.Errorf("configured dir: %q, %v", got, err)
	}
}

func TestNerSocketDir_FallbackIsRandomAndPrivate(t *testing.T) {
	t.Parallel()
	for _, db := range []config.DatabaseConfig{
		{Driver: "sqlite", DSN: ":memory:"},
		{Driver: "postgres", DSN: "postgres://x"},
	} {
		a, err := nerSocketDir(config.PIINERConfig{}, db, func(string) string { return "" })
		if err != nil {
			t.Fatalf("nerSocketDir: %v", err)
		}
		b, err := nerSocketDir(config.PIINERConfig{}, db, func(string) string { return "" })
		if err != nil {
			t.Fatalf("nerSocketDir: %v", err)
		}
		t.Cleanup(func() {
			for _, d := range []string{a, b} {
				if err := os.RemoveAll(d); err != nil {
					t.Errorf("cleanup: %v", err)
				}
			}
		})
		if a == b {
			t.Errorf("the fallback directory is predictable: %q twice", a)
		}
		if a == filepath.Join(os.TempDir(), fmt.Sprintf("voidllm-ner-%d", os.Geteuid())) {
			t.Errorf("the fallback directory name is the predictable uid form: %q", a)
		}
		info, err := os.Stat(a)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || filepath.Dir(a) != filepath.Clean(os.TempDir()) {
			t.Errorf("fallback dir %q: %v, %v", a, info, err)
		}
	}
}

func TestStopReason(t *testing.T) {
	t.Parallel()
	if got := stopReason(fmt.Errorf("stop ner helper: %w", context.DeadlineExceeded)); got != "timeout" {
		t.Errorf("deadline reason = %q", got)
	}
	if got := stopReason(fmt.Errorf("stop: %w", context.Canceled)); got != "canceled" {
		t.Errorf("cancel reason = %q", got)
	}
	if got := stopReason(errors.New("path /secret/model-dir said Anna Berger")); got != "failed" {
		t.Errorf("other reason = %q, want a fixed category", got)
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

func TestStartPIINER_NeverMaskAndContextRule(t *testing.T) {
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
	boolTrue, boolFalse := true, false
	cfg := config.PIIConfig{
		Enabled: &boolTrue,
		Action:  "pseudonymize",
		NER: config.PIINERConfig{
			Enabled: true, Binary: fakeHelperBin, ModelDir: model.Dir, ModelKind: "tokcls",
			Labels: []string{"PERSON"}, MinScore: 0.5, Timeout: 2 * time.Second,
			SocketDir:          filepath.Join(short, "s"),
			Cache:              config.PIINERCacheConfig{Enabled: &boolFalse},
			CommonWordMinScore: 0.9,
			NeverMask:          []string{"frieda quast"},
			ContextRule:        &boolFalse,
		},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	encKey := bytes.Repeat([]byte{7}, 32)
	engine, err := buildPIIEngine(encKey, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	svc, err := startPIINER(context.Background(), encKey, cfg, config.DatabaseConfig{}, engine, log)
	if err != nil {
		t.Fatalf("startPIINER: %v", err)
	}
	defer stopPIINER(svc, log)
	out, err := engine.NewFilter("org").AnonymizeJSONContext(context.Background(), []byte(`{"model":"m","messages":[{"role":"user","content":"Ich bin Frieda Quast."}]}`))
	if err != nil || !strings.Contains(string(out), "Frieda Quast") {
		t.Errorf("a never_mask entry was masked: %s, %v", out, err)
	}
	bad := cfg
	bad.NER.NeverMask = []string{" "}
	if _, err := startPIINER(context.Background(), encKey, bad, config.DatabaseConfig{}, engine, log); err == nil {
		t.Error("an empty never_mask entry was accepted")
	}
}

// TestStartPIINER_CatalogModel verifies the start with a catalog model: the
// download runs in the background with the configured cache directory and
// registry, and the service is not ready while it cannot succeed.
func TestStartPIINER_CatalogModel(t *testing.T) {
	boolTrue := true
	cacheDir := filepath.Join(t.TempDir(), "cache")
	cfg := config.PIIConfig{
		Enabled: &boolTrue,
		NER: config.PIINERConfig{
			Enabled: true, Binary: fakeHelperBin, Model: modelstore.DefaultModelID,
			// Nothing listens on port 1, so no request leaves the machine.
			Registry: "127.0.0.1:1", ModelCacheDir: cacheDir,
			SocketDir: filepath.Join(t.TempDir(), "s"),
			Labels:    []string{"PERSON"}, MinScore: 0.5, Timeout: time.Second,
			CommonWordMinScore: 0.9,
		},
	}
	log := slog.New(slog.DiscardHandler)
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

	// The lock file of the model shows that the download began in cacheDir.
	deadline := time.Now().Add(3 * time.Second)
	for {
		locks, err := filepath.Glob(filepath.Join(cacheDir, ".lock-"+modelstore.DefaultModelID+"@*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(locks) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the model resolution did not start in the configured cache directory")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if svc.Ready(context.Background()) {
		t.Error("service is ready without a model")
	}
}

func TestNerModelCacheDir(t *testing.T) {
	t.Run("configured dir wins over the environment", func(t *testing.T) {
		t.Setenv(nerModelCacheDirEnv, "/data/ner-models")
		got, err := nerModelCacheDir(config.PIINERConfig{ModelCacheDir: "/cfg"}, config.DatabaseConfig{Driver: "sqlite", DSN: "/x/v.db"})
		if err != nil || got != "/cfg" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("postgres without a cache dir uses the environment", func(t *testing.T) {
		t.Setenv(nerModelCacheDirEnv, "/data/ner-models")
		got, err := nerModelCacheDir(config.PIINERConfig{}, config.DatabaseConfig{Driver: "postgres", DSN: "postgres://u@h/db"})
		if err != nil || got != "/data/ner-models" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("sqlite without a cache dir uses the environment", func(t *testing.T) {
		t.Setenv(nerModelCacheDirEnv, "/data/ner-models")
		got, err := nerModelCacheDir(config.PIINERConfig{}, config.DatabaseConfig{Driver: "sqlite", DSN: "/other/v.db"})
		if err != nil || got != "/data/ner-models" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("sqlite without the environment keeps the default", func(t *testing.T) {
		t.Setenv(nerModelCacheDirEnv, "")
		got, err := nerModelCacheDir(config.PIINERConfig{}, config.DatabaseConfig{Driver: "sqlite", DSN: "/x/v.db"})
		if err != nil || got != "/x/ner-models" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("without a configured, environment or sqlite dir the user cache is used", func(t *testing.T) {
		t.Setenv(nerModelCacheDirEnv, "")
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_CACHE_HOME", t.TempDir())
		base, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		got, err := nerModelCacheDir(config.PIINERConfig{}, config.DatabaseConfig{Driver: "postgres", DSN: "postgres://u@h/db"})
		if want := filepath.Join(base, "voidllm", "ner-models"); err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	})
	t.Run("a relative environment value is refused", func(t *testing.T) {
		t.Setenv(nerModelCacheDirEnv, "rel/dir")
		if _, err := nerModelCacheDir(config.PIINERConfig{}, config.DatabaseConfig{Driver: "postgres"}); err == nil {
			t.Fatal("want error")
		}
	})
}
