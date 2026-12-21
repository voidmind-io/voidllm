package ner

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// TestEndToEndRealModel downloads the real DistilBERT files from a local test
// registry, starts the real helper on the verified directory and detects a
// name. It needs the files, the helper built with the ORT tag and ONNX
// Runtime, so it only runs when these are provided:
//
//	NER_E2E_DISTIL_DIR   directory with the pinned DistilBERT files
//	NER_E2E_HELPER       path of the voidllm-ner binary
//	NER_E2E_ORT_DIR      directory with libonnxruntime.so
//	NER_E2E_GLINER_DIR   optional, GLiNER directory, to time the hash check
func TestEndToEndRealModel(t *testing.T) {
	distilDir, helper, ortDir := os.Getenv("NER_E2E_DISTIL_DIR"), os.Getenv("NER_E2E_HELPER"), os.Getenv("NER_E2E_ORT_DIR")
	if distilDir == "" || helper == "" || ortDir == "" {
		t.Skip("set NER_E2E_DISTIL_DIR, NER_E2E_HELPER and NER_E2E_ORT_DIR to run the end to end test")
	}
	m, err := LookupModel(DefaultModelID)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte, len(m.Files))
	for _, f := range m.Files {
		src := filepath.Join(distilDir, f.Name)
		if f.Name == noticeFileName {
			src = filepath.Join(repoModelsDir, m.ID+".NOTICE.txt")
		}
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		files[f.Name] = b
	}
	const repo = "voidmind-io/models/" + DefaultModelID
	reg := nertest.NewRegistry(t, repo, m.ID, m.Kind, files)
	m.Digest = reg.ManifestDigest

	cacheDir := filepath.Join(t.TempDir(), "cache")
	opts := FetchOptions{CacheDir: cacheDir, Registry: reg.Host(), Client: reg.Client(), Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}

	start := time.Now()
	res, err := Resolve(context.Background(), m, opts)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	t.Logf("download and verify of %s: %v", m.ID, time.Since(start))

	start = time.Now()
	res2, err := Resolve(context.Background(), m, opts)
	if err != nil || res2.Downloaded {
		t.Fatalf("second Resolve: downloaded=%v err=%v", res2.Downloaded, err)
	}
	t.Logf("re-verification of the cached model: %v", time.Since(start))

	sockDir := shortDir(t)
	sup := NewSupervisor(SupervisorOptions{
		Binary: helper, ModelDir: res.Dir, ModelFile: res.ONNXFile, ModelKind: res.Kind, ORTDir: ortDir, ExpectModelSHA: res.ModelSHA256,
		SocketDir: filepath.Join(sockDir, "ner"), Labels: []string{"PERSON", "ORG", "LOCATION"}, MinScore: 0.5,
	}, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	// A wrong expected hash must stop the helper before it serves anything.
	bad := NewSupervisor(SupervisorOptions{
		Binary: helper, ModelDir: res.Dir, ModelFile: res.ONNXFile, ModelKind: res.Kind, ORTDir: ortDir,
		ExpectModelSHA: strings.Repeat("0", 64), SocketDir: filepath.Join(shortDir(t), "ner"),
		Labels: []string{"PERSON"}, MinScore: 0.5,
	}, slog.New(slog.DiscardHandler))
	if err := bad.Start(context.Background()); err == nil {
		_ = bad.Stop(context.Background())
		t.Fatal("helper started with a wrong expected model hash")
	}
	svc := NewService(sup, ServiceOptions{})
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })

	text := "Sehr geehrte Frau Schwarzkopf aus München, bitte melden Sie sich bei Angela Merkel."
	spans, err := svc.Detect(context.Background(), "org", []string{text})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	found := map[string]bool{}
	for _, s := range spans[0] {
		found[text[s.Start:s.End]] = true
		t.Logf("span %q %s %.3f", text[s.Start:s.End], s.Type, s.Score)
	}
	if !found["München"] {
		t.Errorf("München not detected: %v", found)
	}

	if glinerDir := os.Getenv("NER_E2E_GLINER_DIR"); glinerDir != "" {
		root, err := os.OpenRoot(glinerDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		g, err := LookupModel("gliner-multi-pii-v1")
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range g.Files {
			if f.Name != g.ONNXFile {
				continue
			}
			start := time.Now()
			if err := verifyFile(root, f, make([]byte, 1<<20)); err != nil {
				t.Fatalf("verify gliner model: %v", err)
			}
			t.Logf("hash check of the GLiNER model file (%d bytes): %v", f.Size, time.Since(start))
		}
	}
}
