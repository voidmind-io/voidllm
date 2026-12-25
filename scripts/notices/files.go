package main

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	// licenseName matches the names of license and notice files.
	licenseName = regexp.MustCompile(`(?i)^(licen[cs]es?|copying|notice)([._-].*)?$`)
	// sourceExtensions are file types that share a name with license files
	// but hold code, such as license.go.
	sourceExtensions = []string{".go", ".js", ".ts", ".c", ".h", ".s", ".py", ".json"}
)

// isLicenseFile reports whether a file name is that of a license or notice.
func isLicenseFile(name string) bool {
	return licenseName.MatchString(name) && !slices.Contains(sourceExtensions, strings.ToLower(filepath.Ext(name)))
}

// normalize makes equal texts byte equal: it unifies line ends, drops trailing
// blanks and surrounding empty lines.
func normalize(text string) string {
	text = strings.TrimPrefix(text, "\ufeff")
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t\r\f")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

// licenseFiles reads the license and notice files of the given directories
// below root, and of a directory named "licenses" in one of them. Directories
// are slash separated and relative to root; "." is root itself. File names in
// the result are relative to root, so they hold no local path.
func licenseFiles(root string, dirs []string) ([]textFile, error) {
	fsys := os.DirFS(root)
	names := map[string]bool{}
	for _, dir := range dirs {
		entries, err := fs.ReadDir(fsys, dir)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", dir, err)
		}
		for _, e := range entries {
			if !isLicenseFile(e.Name()) {
				continue
			}
			name := path.Join(dir, e.Name())
			if !e.IsDir() {
				names[name] = true
				continue
			}
			inner, err := fs.ReadDir(fsys, name)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", name, err)
			}
			for _, in := range inner {
				if !in.IsDir() && !slices.Contains(sourceExtensions, path.Ext(in.Name())) {
					names[path.Join(name, in.Name())] = true
				}
			}
		}
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	slices.Sort(sorted)
	files := make([]textFile, 0, len(sorted))
	for _, name := range sorted {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		files = append(files, textFile{Name: name, Text: normalize(string(data))})
	}
	return files, nil
}
