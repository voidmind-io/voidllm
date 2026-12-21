package ci

import (
	"os/exec"
	"path/filepath"
	"testing"
)

const stages = "FROM --platform=$BUILDPLATFORM node:24 AS ui-builder\nRUN x\nFROM golang:1.26 AS go-builder\nRUN y\nFROM alpine AS runtime\n"

func runStages(t *testing.T, a, b string) error {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "a", a)
	write(t, dir, "b", b)
	cmd := exec.Command("bash", mustAbs(t, "../../scripts/check-dockerfile-stages.sh"), filepath.Join(dir, "a"), filepath.Join(dir, "b"))
	return cmd.Run()
}

func TestDockerfileStages(t *testing.T) {
	if err := runStages(t, stages, stages+"RUN more\n"); err != nil {
		t.Errorf("identical stages: %v", err)
	}
	lower := "from --platform=$BUILDPLATFORM node:24 as ui-builder\nfrom golang:1.26 as go-builder\n"
	if err := runStages(t, stages, lower); err != nil {
		t.Errorf("lower case keywords: %v", err)
	}
	drift := "FROM --platform=$BUILDPLATFORM node:24 AS ui-builder\nFROM golang:1.27 AS go-builder\n"
	if err := runStages(t, stages, drift); err == nil {
		t.Error("a different go-builder pin must fail")
	}
	if err := runStages(t, stages, "FROM alpine AS runtime\n"); err == nil {
		t.Error("a missing stage must fail")
	}
}

func TestRepoDockerfilesShareStages(t *testing.T) {
	cmd := exec.Command("bash", mustAbs(t, "../../scripts/check-dockerfile-stages.sh"), mustAbs(t, "../../Dockerfile"), mustAbs(t, "../../Dockerfile.ner"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
