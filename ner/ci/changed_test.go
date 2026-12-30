// Package ci tests the shell logic of the CI path gate.
package ci

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// repo returns a clone whose "origin" holds the base commit, and the base SHA.
func repo(t *testing.T) (work, base string) {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin")
	if err := os.MkdirAll(origin, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, origin, "init", "-q", "-b", "main")
	write(t, origin, "README.md", "x")
	write(t, origin, "ner/old.go", "package x\n")
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-q", "-m", "base")
	base = git(t, origin, "rev-parse", "HEAD")
	work = filepath.Join(t.TempDir(), "work")
	git(t, filepath.Dir(work), "clone", "-q", origin, work)
	return work, base
}

func gate(t *testing.T, work, event, base string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	cmd := exec.Command("bash", "-c", `bash "$SCRIPT"`)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "SCRIPT="+mustAbs(t, "changed.sh"), "EVENT_NAME="+event, "BASE_SHA="+base, "GITHUB_OUTPUT="+out)
	if o, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gate script: %v\n%s", err, o)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func commit(t *testing.T, work string) {
	t.Helper()
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "change")
}

func TestGate(t *testing.T) {
	t.Run("push always runs", func(t *testing.T) {
		work, base := repo(t)
		if got := gate(t, work, "push", base); got != "run=true" {
			t.Fatal(got)
		}
	})
	t.Run("unrelated change skips", func(t *testing.T) {
		work, base := repo(t)
		write(t, work, "docs/other.md", "y")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got != "run=false" {
			t.Fatal(got)
		}
	})
	t.Run("the voidllm side of the integration runs", func(t *testing.T) {
		for _, path := range []string{"internal/pii/ner/client.go", "internal/pii/model.go", "internal/pii/ner_integration_test.go"} {
			work, base := repo(t)
			write(t, work, path, "package x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got != "run=true" {
				t.Fatalf("%s: %s", path, got)
			}
		}
	})
	t.Run("the ner image runs", func(t *testing.T) {
		for _, path := range []string{"Dockerfile.ner", "examples/ner-service/Dockerfile.gpu", "cmd/voidllm/healthcheck.go", "cmd/voidllm/healthcheck_test.go", "cmd/voidllm/main.go", "Dockerfile", "scripts/check-dockerfile-stages.sh", "scripts/check-release-tag.sh", "scripts/release-channel.sh", "scripts/release-scope.sh", "internal/app/pii_ner.go", "internal/app/pii_ner_remote.go", "internal/config/config.go", "internal/config/env.go", ".dockerignore", ".github/workflows/release.yml", "LICENSE", "LICENSE-ENTERPRISE", "NOTICE"} {
			work, base := repo(t)
			write(t, work, path, "x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got != "run=true" {
				t.Fatalf("%s: %s", path, got)
			}
		}
	})
	t.Run("the packages the helper links run", func(t *testing.T) {
		for _, path := range []string{"go.mod", "go.sum", "internal/license/verify.go", "internal/licensetest/licensetest.go", "internal/recovery/recovery.go", "internal/storedtime/storedtime.go", "internal/transporterr/transporterr.go", "internal/pii/ner/modelstore/fetch.go"} {
			work, base := repo(t)
			write(t, work, path, "x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got != "run=true" {
				t.Fatalf("%s: %s", path, got)
			}
		}
	})
	t.Run("other cmd files skip", func(t *testing.T) {
		work, base := repo(t)
		write(t, work, "cmd/voidllm/migrate.go", "package main\n")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got != "run=false" {
			t.Fatal(got)
		}
	})
	t.Run("license files elsewhere skip", func(t *testing.T) {
		work, base := repo(t)
		write(t, work, "chart/voidllm/LICENSE", "x\n")
		write(t, work, "chart/voidllm/NOTICE", "x\n")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got != "run=false" {
			t.Fatal(got)
		}
	})
	t.Run("other pii files skip", func(t *testing.T) {
		work, base := repo(t)
		write(t, work, "internal/pii/rules.go", "package x\n")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got != "run=false" {
			t.Fatal(got)
		}
	})
	t.Run("a huge diff with ner first still runs", func(t *testing.T) {
		// The listing is far larger than a pipe buffer; with pipefail a
		// grep -q that exits early must not turn this into a skip.
		work, base := repo(t)
		write(t, work, "ner/new.go", "package x\n")
		for i := range 4000 {
			write(t, work, fmt.Sprintf("zzz/generated/file-with-a-long-name-%05d.txt", i), "x")
		}
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got != "run=true" {
			t.Fatal(got)
		}
	})
	t.Run("a file moved out of ner counts", func(t *testing.T) {
		work, base := repo(t)
		git(t, work, "mv", "ner/old.go", "moved.go")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got != "run=true" {
			t.Fatal(got)
		}
	})
	t.Run("an unfetchable base runs", func(t *testing.T) {
		work, _ := repo(t)
		write(t, work, "docs/other.md", "y")
		commit(t, work)
		if got := gate(t, work, "pull_request", strings.Repeat("0", 40)); got != "run=true" {
			t.Fatal(got)
		}
	})
}
