package chart_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The chart directory holds copies of these files of the repository root,
// because helm packages only what lies inside it.
var licenseFiles = []string{"LICENSE", "NOTICE"}

func TestChartLicenseCopies(t *testing.T) {
	t.Parallel()
	for _, name := range licenseFiles {
		want := readFile(t, filepath.Join("..", name))
		if got := readFile(t, filepath.Join("voidllm", name)); !bytes.Equal(got, want) {
			t.Errorf("chart/voidllm/%s differs from %s: copy the file of the repository root", name, name)
		}
	}
}

func TestChartPackageHoldsLicenseFiles(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	dir := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), helm, "package", "voidllm", "--destination", dir).CombinedOutput(); err != nil {
		t.Fatalf("helm package: %v\n%s", err, out)
	}
	archives, err := filepath.Glob(filepath.Join(dir, "voidllm-*.tgz"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("packages = %v, err = %v, want one", archives, err)
	}

	zipped, err := gzip.NewReader(bytes.NewReader(readFile(t, archives[0])))
	if err != nil {
		t.Fatalf("read package: %v", err)
	}
	packaged := map[string][]byte{}
	for entries := tar.NewReader(zipped); ; {
		entry, err := entries.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read package: %v", err)
		}
		content, err := io.ReadAll(entries)
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name, err)
		}
		packaged[entry.Name] = content
	}
	for _, name := range licenseFiles {
		if !bytes.Equal(packaged["voidllm/"+name], readFile(t, filepath.Join("..", name))) {
			t.Errorf("the package lacks voidllm/%s or its content differs", name)
		}
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
