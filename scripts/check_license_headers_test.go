package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const header = "// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise\n"

// TestCheckLicenseHeaders runs check-license-headers.sh in small repositories.
func TestCheckLicenseHeaders(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the check is a bash script for CI on Linux")
	}
	script, err := filepath.Abs("check-license-headers.sh")
	if err != nil {
		t.Fatalf("resolve script: %v", err)
	}

	paid := header + "\npackage paid\n"
	core := "package core\n"

	tests := []struct {
		name  string
		list  string
		files map[string]string
		// want is part of the output of a failing run; empty means success.
		want string
	}{
		{
			name:  "list and headers agree",
			list:  "# comment\n\npaid/*\n:!paid/free.go\n",
			files: map[string]string{"paid/a.go": paid, "paid/free.go": core, "core/b.go": core},
		},
		{
			name:  "last line without newline",
			list:  "paid/*",
			files: map[string]string{"paid/a.go": paid},
		},
		{
			name:  "listed file without header",
			list:  "paid/*\n",
			files: map[string]string{"paid/a.go": paid, "paid/b.go": core},
			want:  "paid/b.go: listed in",
		},
		{
			name:  "header below line 1",
			list:  "paid/*\n",
			files: map[string]string{"paid/a.go": "\n" + paid},
			want:  "paid/a.go: listed in",
		},
		{
			name:  "header in a file that is not listed",
			list:  "paid/*\n",
			files: map[string]string{"paid/a.go": paid, "core/b.go": paid},
			want:  "core/b.go: carries the Enterprise header",
		},
		{
			name:  "header in another comment style in a file that is not listed",
			list:  "paid/*\n",
			files: map[string]string{"paid/a.go": paid, "core/b.sh": "# SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise\n"},
			want:  "core/b.sh: carries the Enterprise header",
		},
		{
			name:  "header in an excluded file",
			list:  "paid/*\n:!paid/free.go\n",
			files: map[string]string{"paid/a.go": paid, "paid/free.go": paid},
			want:  "paid/free.go: carries the Enterprise header",
		},
		{
			name:  "listed path does not exist",
			list:  "paid/*\ngone/file.go\n",
			files: map[string]string{"paid/a.go": paid},
			want:  "gone/file.go matches no tracked file",
		},
		{
			name:  "excluded path does not exist",
			list:  "paid/*\n:!paid/gone.go\n",
			files: map[string]string{"paid/a.go": paid},
			want:  ":!paid/gone.go matches no tracked file",
		},
		{
			name:  "empty list",
			list:  "# nothing\n",
			files: map[string]string{"core/b.go": core},
			want:  "lists no files",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tc.files["scripts/commercial-files.txt"] = tc.list
			for name, content := range tc.files {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatalf("create directory: %v", err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}
			run := func(name string, args ...string) (string, error) {
				cmd := exec.CommandContext(t.Context(), name, args...)
				cmd.Dir = dir
				// The settings of the machine must not change the result.
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
				if out, err := run("git", args...); err != nil {
					t.Fatalf("git %s: %v: %s", args[0], err, out)
				}
			}

			out, err := run("bash", script)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("check failed: %v: %s", err, out)
			case tc.want != "" && err == nil:
				t.Errorf("check passed, want failure with %q: %s", tc.want, out)
			case !strings.Contains(out, tc.want):
				t.Errorf("output = %q, want %q", out, tc.want)
			}
		})
	}
}
