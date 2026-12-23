// Package nertest builds and drives the fake NER helper that the tests of the
// integration use. It is test support and holds no production logic.
package nertest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// BuildFakeHelper compiles the fake helper into dir and returns the path of
// the binary. Call it once from TestMain.
func BuildFakeHelper(dir string) (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("locate fake helper source")
	}
	src := filepath.Join(filepath.Dir(file), "..", "testdata", "fakehelper")
	bin := filepath.Join(dir, "fakehelper")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build fake helper: %w\n%s", err, out)
	}
	return bin, nil
}

// Model is a fake model directory steering the fake helper.
type Model struct {
	// Dir is the model directory to hand to the helper.
	Dir string
}

// NewModel creates a model directory for one test.
func NewModel(t testing.TB) *Model {
	t.Helper()
	return &Model{Dir: t.TempDir()}
}

// SetMode writes the mode file: ok, slow:<duration>, slowready:<duration>, crash, invalid:<kind>,
// status500, down, noready or busy.
func (m *Model) SetMode(t testing.TB, mode string) {
	t.Helper()
	m.write(t, "mode", mode)
}

// SetNames sets the values the helper reports, each as "LABEL\tvalue\tscore".
func (m *Model) SetNames(t testing.TB, lines ...string) {
	t.Helper()
	m.write(t, "names", strings.Join(lines, "\n"))
}

// SetSHA sets the model SHA-256 the helper reports.
func (m *Model) SetSHA(t testing.TB, sha string) {
	t.Helper()
	m.write(t, "sha", sha)
}

// Starts returns how often the helper was started.
func (m *Model) Starts(t testing.TB) int {
	t.Helper()
	return m.lines(t, "starts")
}

// Calls returns the number of detect requests the helper received.
func (m *Model) Calls(t testing.TB) int {
	t.Helper()
	return m.lines(t, "calls")
}

// TextsSent returns the summed number of texts of all detect requests.
func (m *Model) TextsSent(t testing.TB) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.Dir, "calls"))
	if err != nil {
		return 0
	}
	total := 0
	for _, l := range strings.Fields(string(b)) {
		var n int
		if _, err := fmt.Sscanf(l, "%d", &n); err != nil {
			t.Fatalf("calls file: %v", err)
		}
		total += n
	}
	return total
}

func (m *Model) write(t testing.TB, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(m.Dir, name), []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func (m *Model) lines(t testing.TB, name string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.Dir, name))
	if err != nil {
		return 0
	}
	return len(strings.Fields(string(b)))
}

// Read returns the content of a file the fake helper wrote into the model
// directory (env, args, dirmode, tokenmode, pgid), or "" when it is missing.
func (m *Model) Read(t testing.TB, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.Dir, name))
	if err != nil {
		return ""
	}
	return string(b)
}

// SetLabels sets the labels the fake model reports as supported, for example
// "PERSON,ORG".
func (m *Model) SetLabels(t testing.TB, labels string) {
	t.Helper()
	m.write(t, "labels", labels)
}
