package chart_test

import (
	"os/exec"
	"strings"
	"testing"
)

// The notes never repeat an unknown database driver, which can be a connection
// address with its password, and claim no subchart.
func TestNotesDatabase(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	chart := chartWithNotes(t)

	for name, c := range map[string]struct{ set, want string }{
		"sqlite":             {"config.database.driver=sqlite", "4. Database: sqlite\n"},
		"postgres":           {"config.database.driver=postgres", "4. Database: postgres\n"},
		"empty":              {"config.database.driver=", "4. Database: sqlite (default)\n"},
		"address as driver":  {"config.database.driver=postgres://u:hunter2@db/v", "4. Database: unknown\n"},
		"postgresql enabled": {"postgresql.enabled=true", "PostgreSQL is expected at rel-voidllm-postgresql:5432."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := exec.Command(helm, "template", "rel", chart, "-s", "templates/zz-notes.yaml",
				"--set", "secrets.adminKey=a", "--set", "secrets.encryptionKey=b", "--set", c.set).CombinedOutput()
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, out)
			}
			notes := strings.ReplaceAll(string(out), "\n  ", "\n")
			if !strings.Contains(notes, c.want) {
				t.Errorf("notes lack %q:\n%s", c.want, notes)
			}
			if strings.Contains(notes, "hunter2") || strings.Contains(notes, "subchart") {
				t.Errorf("notes repeat the value or name a subchart:\n%s", notes)
			}
		})
	}
}
