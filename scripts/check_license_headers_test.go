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
			name:  "SQL file with its header",
			list:  "paid/*\n",
			files: map[string]string{"paid/a.sql": "-- SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise\n\nSELECT 1;\n"},
		},
		{
			name:  "listed SQL file without header",
			list:  "paid/*\n",
			files: map[string]string{"paid/a.sql": "SELECT 1;\n"},
			want:  "paid/a.sql: listed in",
		},
		{
			name:  "header in an SQL file that is not listed",
			list:  "paid/*\n",
			files: map[string]string{"paid/a.go": paid, "core/b.sql": "-- SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise\n"},
			want:  "core/b.sql: carries the Enterprise header",
		},
		{
			name:  "unmarked line for a file that has the header",
			list:  "paid/*\nunmarked: paid/a.go\n",
			files: map[string]string{"paid/a.go": paid},
			want:  "remove that line",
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
			writeFiles(t, dir, tc.files)
			run := runIn(t, dir)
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

// runIn returns a function that runs a command in dir.
func runIn(t *testing.T, dir string) func(name string, args ...string) (string, error) {
	return func(name string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = dir
		// The settings of the machine must not change the result.
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create directory: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

// TestCheckLicenseHeadersAgainstBase changes a repository and compares it with
// its first commit.
func TestCheckLicenseHeadersAgainstBase(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the check is a bash script for CI on Linux")
	}
	script, err := filepath.Abs("check-license-headers.sh")
	if err != nil {
		t.Fatalf("resolve script: %v", err)
	}

	// Long enough that git still sees a rename when the header is gone.
	code := "package paid\n\n" + strings.Repeat("// A line of the code that moves with the file.\n", 20)
	paid := header + "\n" + code
	const other = header + "\npackage paid\n\nconst other = 1\n"
	const list = "paid/*.go\n"

	tests := []struct {
		name   string
		list   string
		write  map[string]string
		remove []string
		// base is what the script gets; "HEAD" stands for the first commit.
		base string
		// wantErr says that the run fails.
		wantErr bool
		want    string
	}{
		{
			name: "nothing changed",
			base: "HEAD",
			want: "license headers match",
		},
		{
			name:    "header removed in place and the list narrowed",
			list:    "paid/other.go\n",
			write:   map[string]string{"paid/a.go": code},
			base:    "HEAD",
			wantErr: true,
			want:    "paid/a.go: lost the Enterprise header",
		},
		{
			name:    "renamed out of the pattern and header dropped",
			write:   map[string]string{"core/renamed.go": code},
			remove:  []string{"paid/a.go"},
			base:    "HEAD",
			wantErr: true,
			want:    "paid/a.go: was renamed to core/renamed.go, which has no Enterprise header",
		},
		{
			name:    "renamed inside the directory and header dropped",
			list:    "paid/other.go\n",
			write:   map[string]string{"paid/renamed.go": code},
			remove:  []string{"paid/a.go"},
			base:    "HEAD",
			wantErr: true,
			want:    "paid/a.go: was renamed to paid/renamed.go",
		},
		{
			name:   "rename that keeps the header",
			write:  map[string]string{"paid/renamed.go": paid},
			remove: []string{"paid/a.go"},
			base:   "HEAD",
			want:   "license headers match",
		},
		{
			name:   "marked file deleted",
			remove: []string{"paid/a.go"},
			base:   "HEAD",
			want:   "license headers match",
		},
		{
			name:  "mark removed on purpose",
			list:  "paid/other.go\nunmarked: paid/a.go\n",
			write: map[string]string{"paid/a.go": code},
			base:  "HEAD",
			want:  "license headers match",
		},
		{
			name:   "mark removed on purpose with a rename",
			list:   list + "unmarked: paid/a.go\n",
			write:  map[string]string{"core/renamed.go": code},
			remove: []string{"paid/a.go"},
			base:   "HEAD",
			want:   "license headers match",
		},
		{
			name:    "unmarked line for another file",
			list:    "paid/other.go\nunmarked: paid/b.go\n",
			write:   map[string]string{"paid/a.go": code},
			base:    "HEAD",
			wantErr: true,
			want:    "paid/a.go: lost the Enterprise header",
		},
		{
			name:  "no base given",
			list:  "paid/other.go\n",
			write: map[string]string{"paid/a.go": code},
			want:  "no base revision given",
		},
		{
			name:  "base that is not in the clone",
			list:  "paid/other.go\n",
			write: map[string]string{"paid/a.go": code},
			base:  strings.Repeat("0", 40),
			want:  "is not in this clone",
		},
		{
			name:    "no base still compares list and headers",
			write:   map[string]string{"paid/a.go": code},
			wantErr: true,
			want:    "paid/a.go: listed in",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			run := runIn(t, dir)
			git := func(args ...string) string {
				t.Helper()
				out, err := run("git", args...)
				if err != nil {
					t.Fatalf("git %s: %v: %s", args[0], err, out)
				}
				return strings.TrimSpace(out)
			}
			writeFiles(t, dir, map[string]string{
				"scripts/commercial-files.txt": list,
				"paid/a.go":                    paid,
				"paid/other.go":                other,
			})
			git("init", "-q")
			git("add", "-A")
			git("commit", "-q", "-m", "base")
			base := tc.base
			if base == "HEAD" {
				base = git("rev-parse", "HEAD")
			}

			for _, name := range tc.remove {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					t.Fatalf("remove %s: %v", name, err)
				}
			}
			writeFiles(t, dir, tc.write)
			if tc.list != "" {
				writeFiles(t, dir, map[string]string{"scripts/commercial-files.txt": tc.list})
			}
			git("add", "-A")

			// Committed, as in CI, where the working tree is the checkout.
			git("commit", "-q", "--allow-empty", "-m", "change")
			out, err := run("bash", script, base)
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, want failure %v: %s", err, tc.wantErr, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output = %q, want %q", out, tc.want)
			}
		})
	}
}
