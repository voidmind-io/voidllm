package model

import (
	"context"
	"os"
	"path/filepath"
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
