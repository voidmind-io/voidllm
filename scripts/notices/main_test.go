package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	mitText    = "MIT License\n\nPermission is hereby granted, free of charge, to any person obtaining a copy of this software.\n"
	apacheText = "Apache License\nVersion 2.0, January 2004\n"
	gplText    = "GNU GENERAL PUBLIC LICENSE\nVersion 3\n"
)

// writeFiles creates the files, given as slash separated path to content,
// below a new directory and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// uiFixture returns a UI directory with one production package made of the
// given lockfile license and files, next to the bundled packages.
func uiFixture(t *testing.T, license string, files map[string]string) string {
	t.Helper()
	all := map[string]string{
		"package-lock.json": `{"packages": {
			"": {},
			"node_modules/thing": {"version": "1.0.0", "license": "` + license + `"},
			"node_modules/rolldown": {"version": "1.0.0", "license": "MIT", "dev": true},
			"node_modules/tailwindcss": {"version": "4.0.0", "license": "MIT", "dev": true},
			"node_modules/vite": {"version": "8.0.0", "license": "MIT", "dev": true},
			"node_modules/unused": {"version": "1.0.0", "license": "GPL-3.0", "dev": true}
		}}`,
		"node_modules/thing/package.json": "{}",
		"node_modules/rolldown/LICENSE":   mitText,
		"node_modules/tailwindcss/LICENSE": strings.ReplaceAll(mitText,
			"\n", "\r\n"),
		"node_modules/vite/LICENSE.md": mitText + viteBundledMarker + "\n" + gplText,
	}
	for name, content := range files {
		all["node_modules/thing/"+name] = content
	}
	return writeFiles(t, all)
}

func TestDetect(t *testing.T) {
	t.Parallel()
	tests := []struct {
		text string
		want []string
	}{
		{mitText, []string{"MIT"}},
		{apacheText, []string{"Apache-2.0"}},
		{gplText, []string{"GPL"}},
		{"Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted, provided that the above copyright notice appears.", []string{"ISC"}},
		{"Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted.", []string{"0BSD"}},
		{"Redistribution and use in source and binary forms are permitted.", []string{"BSD-2-Clause"}},
		{"Redistribution and use in source and binary forms are permitted. Neither the name of X", []string{"BSD-3-Clause"}},
		{"All rights reserved. This is the MIT license.", nil},
	}
	for _, tt := range tests {
		if got := detect(tt.text); !slices.Equal(got, tt.want) {
			t.Errorf("detect(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestClassifyTexts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files []textFile
		want  error
	}{
		{"no file", nil, errNoLicense},
		{"notice only", []textFile{{Name: "NOTICE", Text: "x"}}, errNoLicense},
		{"license only below the root", []textFile{{Name: "sub/LICENSE", Text: mitText}}, errNoLicense},
		{"unknown", []textFile{{Name: "LICENSE", Text: "do what you like"}}, errUnknownLicense},
		{"not allowed", []textFile{{Name: "LICENSE", Text: gplText}}, errNotAllowed},
		{"not allowed below the root", []textFile{{Name: "LICENSE", Text: mitText}, {Name: "sub/COPYING", Text: gplText}}, errNotAllowed},
		{"allowed", []textFile{{Name: "LICENSE", Text: mitText}, {Name: "NOTICE", Text: "x"}}, nil},
	}
	for _, tt := range tests {
		_, err := classifyTexts("example.com/m", tt.files)
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: error = %v, want %v", tt.name, err, tt.want)
		}
		if err != nil && !strings.Contains(err.Error(), "example.com/m") {
			t.Errorf("%s: error %q does not name the module", tt.name, err)
		}
	}
}

func TestCheckDeclared(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, expression string
		want             error
	}{
		{"a", "MIT", nil},
		{"a", "(MPL-2.0 OR Apache-2.0)", nil},
		{"a", "MIT AND ISC", nil},
		{"a", "MIT AND GPL-2.0", errNotAllowed},
		{"a", "(MIT OR GPL-2.0) AND (ISC OR MIT)", errNotAllowed},
		{"a", "", errNotAllowed},
		{"a", "0BSD", errNotAllowed},
		{"tslib", "0BSD", nil},
	}
	for _, tt := range tests {
		if err := checkDeclared(tt.name, tt.expression); !errors.Is(err, tt.want) {
			t.Errorf("checkDeclared(%q, %q) = %v, want %v", tt.name, tt.expression, err, tt.want)
		}
	}
}

func TestUIComponents(t *testing.T) {
	t.Parallel()

	t.Run("missing text", func(t *testing.T) {
		t.Parallel()
		_, err := uiComponents(uiFixture(t, "MIT", nil))
		if !errors.Is(err, errNoLicense) || !strings.Contains(err.Error(), "thing@1.0.0") {
			t.Fatalf("error = %v, want errNoLicense naming the package", err)
		}
	})

	t.Run("license not allowed", func(t *testing.T) {
		t.Parallel()
		_, err := uiComponents(uiFixture(t, "GPL-3.0", map[string]string{"LICENSE": gplText}))
		if !errors.Is(err, errNotAllowed) || !strings.Contains(err.Error(), "thing") {
			t.Fatalf("error = %v, want errNotAllowed naming the package", err)
		}
	})

	t.Run("notice, grouping and stable output", func(t *testing.T) {
		t.Parallel()
		ui := uiFixture(t, "Apache-2.0", map[string]string{"LICENSE": apacheText, "NOTICE": "Thing by its authors", "license.js": "code"})
		components, err := uiComponents(ui)
		if err != nil {
			t.Fatal(err)
		}
		out := render(components, nil, nil)
		if !strings.Contains(out, "Thing by its authors") {
			t.Error("NOTICE of the Apache package is missing")
		}
		// The three bundled packages share one text, although one has CRLF line
		// ends; the list of dependencies of Vite is cut off.
		if got := strings.Count(out, "Permission is hereby granted"); got != 1 {
			t.Errorf("MIT text occurs %d times, want 1", got)
		}
		for _, absent := range []string{"GNU GENERAL", "unused", "license.js", "\r", ui} {
			if strings.Contains(out, absent) {
				t.Errorf("output contains %q", absent)
			}
		}
		slices.Reverse(components)
		if again := render(components, nil, nil); again != out {
			t.Error("output depends on the order of the components")
		}
	})
}

func TestGoComponents(t *testing.T) {
	t.Parallel()
	root := writeFiles(t, map[string]string{
		"app/go.mod":           "module example.com/app\n\ngo 1.26\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ../dep\n",
		"app/main.go":          "package main\n\nimport \"example.com/dep/sub\"\n\nfunc main() { sub.Do() }\n",
		"dep/go.mod":           "module example.com/dep\n\ngo 1.26\n",
		"dep/LICENSE":          apacheText,
		"dep/NOTICE":           "Dep by its authors",
		"dep/sub/sub.go":       "package sub\n\n// Do does nothing.\nfunc Do() {}\n",
		"dep/sub/LICENSE":      mitText,
		"dep/unused/unused.go": "package unused\n",
		"dep/unused/LICENSE":   gplText,
	})
	components, err := goComponents(context.Background(), options{
		dir: filepath.Join(root, "app"), platforms: "linux/amd64,windows/arm64", pkg: ".",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(components) != 2 {
		t.Fatalf("got %d components, want the toolchain and one module", len(components))
	}
	dep := components[1]
	var names []string
	for _, f := range dep.files {
		names = append(names, f.Name)
	}
	if want := []string{"LICENSE", "NOTICE", "sub/LICENSE"}; !slices.Equal(names, want) {
		t.Errorf("files = %v, want %v", names, want)
	}
	if dep.license != "Apache-2.0 AND MIT" {
		t.Errorf("license = %q", dep.license)
	}
	if strings.Contains(render(components, nil, nil), root) {
		t.Error("output contains a local path")
	}
}

func TestFixedComponents(t *testing.T) {
	t.Parallel()
	components, err := fixedComponents(extra, map[string]string{"github.com/fastschema/qjs": "v0.0.6"})
	if err != nil {
		t.Fatal(err)
	}
	if len(components) != len(fixedList) {
		t.Fatalf("got %d components, want %d", len(components), len(fixedList))
	}
	for _, c := range components {
		if len(c.files) == 0 {
			t.Errorf("%s has no text", c.name)
		}
	}
	if _, err := fixedComponents(extra, map[string]string{"github.com/fastschema/qjs": "v0.0.7"}); err == nil {
		t.Error("a new module version must fail")
	}
}

func TestSwaggerComponents(t *testing.T) {
	t.Parallel()
	data, err := extra.ReadFile("extra/swagger-ui.json")
	if err != nil {
		t.Fatal(err)
	}
	var texts swaggerTexts
	if err := json.Unmarshal(data, &texts); err != nil {
		t.Fatal(err)
	}
	components, err := swaggerComponents(data, texts.Version)
	if err != nil {
		t.Fatal(err)
	}
	if len(components) == 0 {
		t.Fatal("no packages")
	}
	if _, err := swaggerComponents(data, "0.0.0"); err == nil || !strings.Contains(err.Error(), "-refresh-swagger") {
		t.Errorf("error = %v, want one that says how to refresh", err)
	}
}

func TestTarballLicenses(t *testing.T) {
	t.Parallel()
	var archive bytes.Buffer
	zipped := gzip.NewWriter(&archive)
	w := tar.NewWriter(zipped)
	for _, name := range []string{"package/LICENSE", "package/LICENSES/MIT.txt", "package/dist/LICENSE", "package/license.js"} {
		if err := w.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(mitText))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(mitText)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), zipped.Close()); err != nil {
		t.Fatal(err)
	}
	files, err := tarballLicenses(archive.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Name != "LICENSE" || files[1].Name != "LICENSES/MIT.txt" {
		t.Errorf("files = %v", files)
	}
}

func TestReadAPK(t *testing.T) {
	t.Parallel()
	root := writeFiles(t, map[string]string{
		"installed": "P:zlib\nV:1.0-r0\nL:Zlib\no:zlib\nc:abc\nF:lib\n\nP:busybox\nV:2.0-r0\nL:GPL-2.0-only\no:busybox\nc:def\n",
		"broken":    "P:zlib\nV:1.0-r0\n",
	})
	packages, err := readAPK(filepath.Join(root, "installed"))
	if err != nil {
		t.Fatal(err)
	}
	out := render(nil, packages, nil)
	want := "busybox 2.0-r0 (GPL-2.0-only)\n  https://gitlab.alpinelinux.org/alpine/aports/-/tree/def/main/busybox\n"
	if !strings.Contains(out, want) || strings.Index(out, "busybox 2.0") > strings.Index(out, "zlib 1.0") {
		t.Errorf("unexpected base image section:\n%s", out)
	}
	if _, err := readAPK(filepath.Join(root, "broken")); err == nil {
		t.Error("an incomplete record must fail")
	}
}

func TestBaseImageTexts(t *testing.T) {
	t.Parallel()
	texts, err := baseImageTexts(extra, []apkPackage{
		{name: "busybox", version: "1", origin: "busybox", license: "GPL-2.0-only"},
		{name: "musl-utils", version: "2", origin: "musl", license: "MIT AND BSD-2-Clause AND GPL-2.0-or-later"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := render(nil, []apkPackage{{name: "busybox"}}, texts)
	for _, want := range []string{"GNU GENERAL PUBLIC LICENSE", "Rich Felker", "NetBSD Foundation", "  busybox 1\n  musl-utils 2\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	// Every file of both tables exists.
	for _, table := range []map[string][]string{alpineLicenses, alpinePackageLicenses} {
		for key, files := range table {
			for _, file := range files {
				if _, err := extra.ReadFile("extra/alpine/" + file); err != nil {
					t.Errorf("%s: %v", key, err)
				}
			}
		}
	}
	for _, p := range []apkPackage{
		{name: "new", origin: "new", license: "MIT"},
		{name: "other", origin: "zlib", license: "Zlib AND LGPL-2.1-only"},
	} {
		if _, err := baseImageTexts(extra, []apkPackage{p}); !errors.Is(err, errNoBaseText) || !strings.Contains(err.Error(), p.name) {
			t.Errorf("%s: error = %v, want errNoBaseText naming the package", p.name, err)
		}
	}
}

func TestEmptyTexts(t *testing.T) {
	t.Parallel()
	const blank = " \r\n\t\n"

	t.Run("module and package files", func(t *testing.T) {
		t.Parallel()
		root := writeFiles(t, map[string]string{"LICENSE": mitText, "NOTICE": blank})
		if _, err := licenseFiles(root, []string{"."}); !errors.Is(err, errEmptyText) {
			t.Errorf("error = %v, want errEmptyText", err)
		}
	})
	t.Run("swagger data", func(t *testing.T) {
		t.Parallel()
		data := `{"swaggerUIDistVersion":"1","packages":[{"name":"a","version":"1","license":"MIT","files":[{"name":"LICENSE","text":` +
			`"Permission is hereby granted, free of charge, to any person obtaining"},{"name":"NOTICE","text":" \n"}]}]}`
		if _, err := swaggerComponents([]byte(data), "1"); !errors.Is(err, errEmptyText) {
			t.Errorf("error = %v, want errEmptyText", err)
		}
	})
	t.Run("fixed component", func(t *testing.T) {
		t.Parallel()
		fsys := copyExtra(t)
		fsys["extra/quickjs-ng/LICENSE"] = &fstest.MapFile{Data: []byte(blank)}
		_, err := fixedComponents(fsys, map[string]string{"github.com/fastschema/qjs": "v0.0.6"})
		if !errors.Is(err, errEmptyText) {
			t.Errorf("error = %v, want errEmptyText", err)
		}
	})
	t.Run("base image", func(t *testing.T) {
		t.Parallel()
		fsys := copyExtra(t)
		fsys["extra/alpine/GPL-2.0.txt"] = &fstest.MapFile{Data: []byte(blank)}
		_, err := baseImageTexts(fsys, []apkPackage{{name: "busybox", origin: "busybox", license: "GPL-2.0-only"}})
		if !errors.Is(err, errEmptyText) {
			t.Errorf("error = %v, want errEmptyText", err)
		}
	})
	t.Run("supplement", func(t *testing.T) {
		t.Parallel()
		dir := writeFiles(t, map[string]string{"format.txt": blank})
		if _, err := withSupplement(swaggerBundled{Name: "format", Version: "0.2.2"}, dir); !errors.Is(err, errEmptyText) {
			t.Errorf("error = %v, want errEmptyText", err)
		}
	})
}

// copyExtra returns the embedded texts as a file system a test may change.
func copyExtra(t *testing.T) fstest.MapFS {
	t.Helper()
	fsys := fstest.MapFS{}
	err := fs.WalkDir(extra, "extra", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := extra.ReadFile(name)
		fsys[name] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return fsys
}

func TestTextMatchesDeclaredLicense(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{"unknown wording": "do what you like", "another license": apacheText} {
		_, err := uiComponents(uiFixture(t, "MIT", map[string]string{"LICENSE": text, "NOTICE": mitText}))
		if !errors.Is(err, errUnknownLicense) || !strings.Contains(err.Error(), "thing") {
			t.Errorf("%s: error = %v, want errUnknownLicense naming the package", name, err)
		}
	}
	// One matching text is enough, and one alternative of the declaration.
	ui := uiFixture(t, "(MPL-2.0 OR Apache-2.0)", map[string]string{"LICENSE": apacheText, "LICENSE-OTHER": "see above"})
	if _, err := uiComponents(ui); err != nil {
		t.Errorf("matching text: %v", err)
	}
}

func TestFixedComponentsMissingFile(t *testing.T) {
	t.Parallel()
	for _, f := range fixedList {
		for _, name := range f.files {
			fsys := copyExtra(t)
			delete(fsys, "extra/"+f.dir+"/"+name)
			_, err := fixedComponents(fsys, map[string]string{f.module: f.moduleVersion})
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("without %s/%s: error = %v, want fs.ErrNotExist", f.dir, name, err)
			}
		}
	}
}

func TestReadAPKRecords(t *testing.T) {
	t.Parallel()
	const good = "P:zlib\nV:1\nL:Zlib\no:zlib\nc:abc\n"
	tests := map[string]string{
		"no name":                        "V:1\nL:MIT\no:x\nc:abc\n\n" + good,
		"no name, last record":           good + "\nV:1\nL:MIT\no:x\nc:abc\n",
		"empty license":                  "P:x\nV:1\nL:\no:x\nc:abc\n\n" + good,
		"operators only":                 "P:x\nV:1\nL:AND OR\no:x\nc:abc\n",
		"nothing from the record before": good + "\nP:next\nV:1\n",
	}
	for name, database := range tests {
		root := writeFiles(t, map[string]string{"installed": database})
		if packages, err := readAPK(filepath.Join(root, "installed")); err == nil {
			t.Errorf("%s: got %v, want an error", name, packages)
		}
	}
	root := writeFiles(t, map[string]string{"installed": "\n" + good + "\n\n"})
	if _, err := readAPK(filepath.Join(root, "installed")); err != nil {
		t.Errorf("extra blank lines: %v", err)
	}
}

func TestSwaggerEmptyAndSupplements(t *testing.T) {
	t.Parallel()
	if _, err := swaggerComponents([]byte(`{"swaggerUIDistVersion":"1","packages":[]}`), "1"); err == nil {
		t.Error("an empty package list must fail")
	}
	for _, report := range []string{"", "<self>: 1 KB (1%)\n", "not a report"} {
		if names, err := bundleNames(report); err == nil {
			t.Errorf("bundleNames(%q) = %v, want an error", report, names)
		}
	}
	dir := writeFiles(t, map[string]string{"format.txt": mitText})
	p, err := withSupplement(swaggerBundled{Name: "format", Version: "0.2.2"}, dir)
	if err != nil || len(p.Files) != 1 {
		t.Errorf("documented version: files = %v, error = %v", p.Files, err)
	}
	for _, other := range []swaggerBundled{{Name: "format", Version: "0.3.0"}, {Name: "@scope/format", Version: "0.2.2"}} {
		if _, err := withSupplement(other, dir); !errors.Is(err, errNoLicense) {
			t.Errorf("%s@%s: error = %v, want errNoLicense", other.Name, other.Version, err)
		}
	}
}

func TestDeclaredSyntax(t *testing.T) {
	t.Parallel()
	for _, expression := range []string{"(MIT", "MIT)", "((MIT))", "()", "MIT OR ", " OR MIT", "MIT OR  OR ISC", "MIT AND ", "MIT OR (ISC)"} {
		if err := checkDeclared("a", expression); !errors.Is(err, errNotAllowed) {
			t.Errorf("checkDeclared(%q) = %v, want errNotAllowed", expression, err)
		}
	}
}
