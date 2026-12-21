package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadToken(t *testing.T) {
	const env = "VOIDLLM_NER_TEST_TOKEN"
	t.Setenv(env, "")
	if _, err := LoadToken(env, ""); err == nil {
		t.Fatal("no token must fail")
	}
	t.Setenv(env, " 0123456789abcdef-env \n")
	tok, err := LoadToken(env, "")
	if err != nil || string(tok) != "0123456789abcdef-env" {
		t.Fatalf("env token = %q, %v", tok, err)
	}
	if os.Getenv(env) != "" {
		t.Fatal("env token must be removed after reading")
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte("0123456789abcdef-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, err = LoadToken(env, file)
	if err != nil || string(tok) != "0123456789abcdef-file" {
		t.Fatalf("file token = %q, %v", tok, err)
	}
	t.Setenv(env, "0123456789abcdef-env")
	if _, err := LoadToken(env, file); err == nil {
		t.Fatal("env and file together must fail")
	}
	t.Setenv(env, "")
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadToken(env, file); err == nil {
		t.Fatal("readable token file must fail")
	}
	link := filepath.Join(dir, "link")
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadToken(env, link); err == nil {
		t.Fatal("a symlinked token file must fail")
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("a", MaxTokenFileSize+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadToken(env, big); err == nil {
		t.Fatal("an oversized token file must fail")
	}
	short := filepath.Join(dir, "short")
	if err := os.WriteFile(short, []byte("tiny"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadToken(env, short); err == nil {
		t.Fatal("short token must fail")
	}
}
