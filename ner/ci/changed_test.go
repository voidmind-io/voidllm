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

// gate runs the script and returns its outputs by key.
func gate(t *testing.T, work, event, base string, env ...string) map[string]string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	cmd := exec.Command("bash", "-c", `bash "$SCRIPT"`)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "SCRIPT="+mustAbs(t, "changed.sh"), "EVENT_NAME="+event, "BASE_SHA="+base, "GITHUB_OUTPUT="+out)
	cmd.Env = append(cmd.Env, env...)
	if o, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gate script: %v\n%s", err, o)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("malformed output line %q", line)
		}
		outputs[key] = value
	}
	return outputs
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
		t.Parallel()
		work, base := repo(t)
		if got := gate(t, work, "push", base); got["run"] != "true" || got["download"] != "true" {
			t.Fatal(got)
		}
	})
	t.Run("unrelated change skips", func(t *testing.T) {
		t.Parallel()
		work, base := repo(t)
		write(t, work, "docs/other.md", "y")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got["run"] != "false" || got["download"] != "false" {
			t.Fatal(got)
		}
	})
	t.Run("the voidllm side of the integration runs", func(t *testing.T) {
		t.Parallel()
		for _, path := range []string{"internal/pii/ner/client.go", "internal/pii/model.go", "internal/pii/ner_integration_test.go"} {
			work, base := repo(t)
			write(t, work, path, "package x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got["run"] != "true" {
				t.Fatalf("%s: %s", path, got)
			}
		}
	})
	t.Run("the ner image runs", func(t *testing.T) {
		t.Parallel()
		for _, path := range []string{"Dockerfile.ner", "examples/ner-service/Dockerfile.gpu", "cmd/voidllm/healthcheck.go", "cmd/voidllm/healthcheck_test.go", "cmd/voidllm/main.go", "cmd/voidllm/ner.go", "Dockerfile", "scripts/check-dockerfile-stages.sh", "scripts/check-release-tag.sh", "scripts/release-channel.sh", "scripts/release-scope.sh", "internal/app/pii_ner.go", "internal/app/pii_ner_remote.go", "internal/config/config.go", "internal/config/env.go", ".dockerignore", ".github/workflows/release.yml", "LICENSE", "LICENSE-ENTERPRISE", "NOTICE"} {
			work, base := repo(t)
			write(t, work, path, "x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got["run"] != "true" {
				t.Fatalf("%s: %s", path, got)
			}
		}
	})
	t.Run("the packages the helper links run", func(t *testing.T) {
		t.Parallel()
		for _, path := range []string{"go.mod", "go.sum", "internal/license/verify.go", "internal/licensetest/licensetest.go", "internal/recovery/recovery.go", "internal/storedtime/storedtime.go", "internal/transporterr/transporterr.go", "internal/pii/ner/modelstore/fetch.go"} {
			work, base := repo(t)
			write(t, work, path, "x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got["run"] != "true" {
				t.Fatalf("%s: %s", path, got)
			}
		}
	})
	t.Run("other cmd files skip", func(t *testing.T) {
		t.Parallel()
		work, base := repo(t)
		write(t, work, "cmd/voidllm/migrate.go", "package main\n")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got["run"] != "false" || got["download"] != "false" {
			t.Fatal(got)
		}
	})
	t.Run("license files elsewhere skip", func(t *testing.T) {
		t.Parallel()
		work, base := repo(t)
		write(t, work, "chart/voidllm/LICENSE", "x\n")
		write(t, work, "chart/voidllm/NOTICE", "x\n")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got["run"] != "false" || got["download"] != "false" {
			t.Fatal(got)
		}
	})
	t.Run("other pii files skip", func(t *testing.T) {
		t.Parallel()
		work, base := repo(t)
		write(t, work, "internal/pii/rules.go", "package x\n")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got["run"] != "false" || got["download"] != "false" {
			t.Fatal(got)
		}
	})
	t.Run("a huge diff with ner first still runs", func(t *testing.T) {
		t.Parallel()
		// The listing is far larger than a pipe buffer; with pipefail a
		// grep -q that exits early must not turn this into a skip.
		work, base := repo(t)
		write(t, work, "ner/new.go", "package x\n")
		for i := range 4000 {
			write(t, work, fmt.Sprintf("zzz/generated/file-with-a-long-name-%05d.txt", i), "x")
		}
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got["run"] != "true" {
			t.Fatal(got)
		}
	})
	t.Run("a file moved out of ner counts", func(t *testing.T) {
		t.Parallel()
		work, base := repo(t)
		git(t, work, "mv", "ner/old.go", "moved.go")
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got["run"] != "true" {
			t.Fatal(got)
		}
	})
	t.Run("changes to the download path download", func(t *testing.T) {
		t.Parallel()
		for _, path := range []string{"internal/pii/ner/modelstore/fetch.go", "internal/pii/ner/modelstore/catalog.json", "cmd/voidllm/ner.go", "cmd/voidllm/main.go", "Dockerfile.ner", "ner/ci/changed.sh", "ner/ci/smoke-image.sh", "ner/ci/fetch-model.sh"} {
			work, base := repo(t)
			write(t, work, path, "x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got["run"] != "true" || got["download"] != "true" {
				t.Fatalf("%s: %s", path, got)
			}
		}
	})
	t.Run("other changes use the cached model", func(t *testing.T) {
		t.Parallel()
		for path, run := range map[string]string{
			"internal/pii/ner/client.go":  "true",
			"ner/cmd/voidllm-ner/main.go": "true",
			"ner/ci/smoke-helper.sh":      "true",
			"Dockerfile":                  "true",
			".github/workflows/ci.yml":    "true",
			"docs/other.md":               "false",
			"docs/ä.md":                   "false",
		} {
			work, base := repo(t)
			write(t, work, path, "x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got["run"] != run || got["download"] != "false" {
				t.Fatalf("%s: %s", path, got)
			}
		}
	})
	t.Run("names git quotes are matched or count as doubt", func(t *testing.T) {
		t.Parallel()
		for _, path := range []string{"internal/pii/ner/modelstore/ä.go", "docs/a\"b.md", "docs/a\tb.md", "docs/a\nb.md"} {
			work, base := repo(t)
			write(t, work, path, "x\n")
			commit(t, work)
			if got := gate(t, work, "pull_request", base); got["run"] != "true" || got["download"] != "true" {
				t.Fatalf("%q: %s", path, got)
			}
		}
	})
	t.Run("a failing grep counts as doubt", func(t *testing.T) {
		t.Parallel()
		work, base := repo(t)
		write(t, work, "docs/other.md", "y")
		commit(t, work)
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "grep"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		got := gate(t, work, "pull_request", base, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		if got["run"] != "true" || got["download"] != "true" {
			t.Fatal(got)
		}
	})
	t.Run("one download path among other changes downloads", func(t *testing.T) {
		t.Parallel()
		work, base := repo(t)
		for _, path := range []string{"docs/other.md", "internal/pii/ner/client.go", "internal/pii/ner/modelstore/fetch.go", "zzz.txt"} {
			write(t, work, path, "x\n")
		}
		commit(t, work)
		if got := gate(t, work, "pull_request", base); got["run"] != "true" || got["download"] != "true" {
			t.Fatal(got)
		}
	})
	t.Run("an unfetchable base runs", func(t *testing.T) {
		t.Parallel()
		work, _ := repo(t)
		write(t, work, "docs/other.md", "y")
		commit(t, work)
		if got := gate(t, work, "pull_request", strings.Repeat("0", 40)); got["run"] != "true" || got["download"] != "true" {
			t.Fatal(got)
		}
	})
}
