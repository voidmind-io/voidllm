//go:build unix

package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
)

// logWatch collects log lines and hands each one to a channel.
type logWatch struct{ lines chan string }

func (w logWatch) Write(p []byte) (int, error) {
	w.lines <- string(bytes.Clone(p))
	return len(p), nil
}

// TestStartPIINER_GPU checks that a GPU that cannot be used is found before a
// catalog model is downloaded, and stops the start with a local model.
func TestStartPIINER_GPU(t *testing.T) {
	const unusable = `echo '{"msg":"voidllm-ner failed","error":"start onnx runtime with cuda: no card"}' >&2; exit 1`
	dir := t.TempDir()
	script := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	boolTrue := true
	base := config.PIIConfig{
		Enabled: &boolTrue,
		NER: config.PIINERConfig{
			Enabled: true, Device: config.NERDeviceCUDA, Model: modelstore.GPUModelID,
			Registry: "127.0.0.1:1", Labels: []string{"PERSON"}, MinScore: 0.5, Timeout: time.Second,
			Cache:              config.PIINERCacheConfig{Enabled: &boolTrue, TTL: time.Minute, MaxEntries: 10},
			CommonWordMinScore: 0.9,
		},
	}
	encKey := bytes.Repeat([]byte{7}, 32)

	for name, c := range map[string]struct {
		helper, want string
		downloads    bool
	}{
		"unusable gpu": {script("bad", unusable), "gpu_unavailable", false},
		"usable gpu":   {script("good", "exit 0"), "ner model download failed", true},
	} {
		watch := logWatch{lines: make(chan string, 64)}
		log := slog.New(slog.NewTextHandler(watch, nil))
		cfg := base
		cfg.NER.Binary = c.helper
		cfg.NER.ModelCacheDir = filepath.Join(t.TempDir(), "cache")
		cfg.NER.SocketDir = filepath.Join(dir, "s")
		engine, err := buildPIIEngine(encKey, cfg, log)
		if err != nil {
			t.Fatal(err)
		}
		svc, err := startPIINER(context.Background(), encKey, cfg, config.DatabaseConfig{}, engine, log)
		if err != nil {
			t.Fatalf("%s: a catalog model must start in the background: %v", name, err)
		}
		deadline := time.After(4 * time.Second)
		for found := false; !found; {
			select {
			case line := <-watch.lines:
				found = strings.Contains(line, c.want)
			case <-deadline:
				t.Fatalf("%s: no log line with %q", name, c.want)
			}
		}
		if svc.Ready(context.Background()) {
			t.Errorf("%s: ready", name)
		}
		stopPIINER(svc, log)
		engine.Close()
		if _, err := os.Stat(cfg.NER.ModelCacheDir); (err == nil) != c.downloads {
			t.Errorf("%s: model cache directory exists: %v, want %v", name, err == nil, c.downloads)
		}
	}

	log := slog.New(slog.DiscardHandler)
	cfg := base
	cfg.NER.Binary = script("bad-local", unusable)
	cfg.NER.Model, cfg.NER.Registry = "", ""
	cfg.NER.ModelDir, cfg.NER.ModelKind = t.TempDir(), "gliner"
	cfg.NER.SocketDir = filepath.Join(dir, "s")
	engine, err := buildPIIEngine(encKey, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if _, err := startPIINER(context.Background(), encKey, cfg, config.DatabaseConfig{}, engine, log); !errors.Is(err, ner.ErrDeviceUnavailable) {
		t.Errorf("local model: %v", err)
	}
}
