package model

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveAndHashONNX(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "onnx"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveONNX(dir, ""); err == nil {
		t.Fatal("empty dir must fail")
	}
	p := filepath.Join(dir, "onnx", "model.onnx")
	if err := os.WriteFile(p, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveONNX(dir, "")
	if err != nil || got != p {
		t.Fatalf("auto = %q, %v", got, err)
	}
	if got, err := ResolveONNX(dir, "model.onnx"); err != nil || got != p {
		t.Fatalf("named = %q, %v", got, err)
	}
	for _, bad := range []string{"../x.onnx", "/etc/passwd"} {
		if _, err := ResolveONNX(dir, bad); err == nil {
			t.Fatalf("%q must be rejected", bad)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "onnx", "other.onnx"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveONNX(dir, ""); err == nil {
		t.Fatal("two files must be ambiguous")
	}
	sum, err := HashONNX(p)
	if err != nil || sum != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("hash = %q, %v", sum, err)
	}
	if err := os.WriteFile(p+"_data", []byte("def"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum2, err := HashONNX(p)
	if err != nil || sum2 == sum {
		t.Fatalf("external data must change the hash: %q, %v", sum2, err)
	}
}

func TestOpenValidatesConfig(t *testing.T) {
	ctx := context.Background()
	for name, cfg := range map[string]Config{
		"no dir":     {Kind: KindTokCls, Workers: 1, Threads: 1, ChunkTokens: 400, OverlapTokens: 64},
		"bad kind":   {Dir: "x", Kind: "other", Workers: 1, Threads: 1},
		"no workers": {Dir: "x", Kind: KindTokCls, Threads: 1, ChunkTokens: 400, OverlapTokens: 64},
		"bad chunk":  {Dir: "x", Kind: KindTokCls, Workers: 1, Threads: 1, ChunkTokens: 10, OverlapTokens: 10},
		"overlap 1":  {Dir: "x", Kind: KindTokCls, Workers: 1, Threads: 1, ChunkTokens: 400, OverlapTokens: 1},
	} {
		if _, err := Open(ctx, cfg); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "m.onnx"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Dir: dir, Kind: KindTokCls, Workers: 1, Threads: 1, ChunkTokens: 400, OverlapTokens: 64}
	if _, err := Open(ctx, cfg); err == nil {
		t.Fatal("an invalid model file must not open")
	}
}

func TestValidateChunking(t *testing.T) {
	for _, ok := range [][2]int{{400, 64}, {400, 0}, {400, 2}, {8, 7}} {
		if err := ValidateChunking(ok[0], ok[1]); err != nil {
			t.Errorf("ValidateChunking(%d,%d) = %v", ok[0], ok[1], err)
		}
	}
	for _, bad := range [][2]int{{400, 1}, {400, -1}, {400, 400}, {7, 0}} {
		if err := ValidateChunking(bad[0], bad[1]); err == nil {
			t.Errorf("ValidateChunking(%d,%d) must fail", bad[0], bad[1])
		}
	}
}

func TestHashModelCoversEveryInferenceAsset(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("model.onnx", "weights")
	write("config.json", `{"id2label":{"0":"O"}}`)
	write("tokenizer.json", "tok")
	cfg := Config{Dir: dir, Kind: KindTokCls, ChunkTokens: 400, OverlapTokens: 64}
	onnx := filepath.Join(dir, "model.onnx")
	base, err := HashModel(cfg, onnx)
	if err != nil || len(base) != 64 {
		t.Fatalf("HashModel = %q, %v", base, err)
	}
	again, err := HashModel(cfg, onnx)
	if err != nil || again != base {
		t.Fatalf("hash is not deterministic: %q vs %q (%v)", again, base, err)
	}
	changed := func(name string, mutate func()) {
		t.Helper()
		mutate()
		got, err := HashModel(cfg, onnx)
		if err != nil || got == base {
			t.Errorf("%s does not change the model hash (%v)", name, err)
		}
	}
	write("tokenizer.json", "tok2")
	got, _ := HashModel(cfg, onnx)
	if got == base {
		t.Error("the tokenizer does not change the model hash")
	}
	write("tokenizer.json", "tok")
	write("config.json", `{"id2label":{"0":"PER"}}`)
	if got, _ = HashModel(cfg, onnx); got == base {
		t.Error("config.json does not change the model hash")
	}
	write("config.json", `{"id2label":{"0":"O"}}`)
	if got, _ = HashModel(cfg, onnx); got != base {
		t.Fatal("restoring the files does not restore the hash")
	}
	write("tokenizer_config.json", "x")
	if got, _ = HashModel(cfg, onnx); got == base {
		t.Error("tokenizer_config.json does not change the model hash")
	}
	if err := os.Remove(filepath.Join(dir, "tokenizer_config.json")); err != nil {
		t.Fatal(err)
	}
	changed("a different chunk size", func() { cfg.ChunkTokens = 300 })
	cfg.ChunkTokens = 400
	changed("a different overlap", func() { cfg.OverlapTokens = 32 })
	cfg.OverlapTokens = 64
	// File boundaries are part of the encoding: moving bytes between two files
	// must not give the same hash.
	write("config.json", "ab")
	write("tokenizer.json", "c")
	h1, _ := HashModel(cfg, onnx)
	write("config.json", "a")
	write("tokenizer.json", "bc")
	h2, _ := HashModel(cfg, onnx)
	if h1 == h2 {
		t.Error("the encoding is not length prefixed")
	}
}

func TestOpenRefusesUnexpectedModelHash(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{"model.onnx": "weights", "config.json": "{}"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{Dir: dir, Kind: KindTokCls, Workers: 1, Threads: 1, ChunkTokens: 400, OverlapTokens: 64}
	want, err := HashModel(cfg, filepath.Join(dir, "model.onnx"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ExpectSHA256 = want[:63] + "0"
	if want[63] == '0' {
		cfg.ExpectSHA256 = want[:63] + "1"
	}
	_, err = Open(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "model hash does not match") {
		t.Fatalf("Open with a wrong expected hash = %v, want a hash mismatch error", err)
	}
	cfg.ExpectSHA256 = "not-hex"
	if _, err = Open(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "expected model hash") {
		t.Fatalf("Open with a malformed expected hash = %v", err)
	}
}

func TestOpenStopsWhenCanceled(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cfg := Config{Dir: dir, Kind: KindTokCls, Workers: 1, Threads: 1, ChunkTokens: 400, OverlapTokens: 64, ORTDir: dir}
	cfg.StopWhenCanceled = true
	if _, err := Open(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	// Without it, as in managed mode, the context does not end the load.
	cfg.StopWhenCanceled = false
	if _, err := Open(ctx, cfg); errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}
