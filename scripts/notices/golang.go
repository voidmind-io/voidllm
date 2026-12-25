package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// ownModule is the path prefix of the modules of this repository. Their
// licenses are shipped as LICENSE, LICENSE-ENTERPRISE and NOTICE, not listed
// here.
const ownModule = "github.com/voidmind-io/voidllm"

// goModule is the part of the module record of "go list" that is used.
type goModule struct {
	Path    string
	Version string
	Dir     string
	Main    bool
	Replace *goModule
}

// goPackage is the part of the package record of "go list" that is used.
type goPackage struct {
	Dir        string
	Module     *goModule
	EmbedFiles []string
}

// goCommand runs the go command in dir and returns its standard output.
func goCommand(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// compiledModules returns, per module path, the module and the directories of
// its packages that are compiled into pkg on any of the platforms.
func compiledModules(ctx context.Context, o options) (map[string]*goModule, map[string]map[string]bool, error) {
	modules := map[string]*goModule{}
	dirs := map[string]map[string]bool{}
	cgo := "CGO_ENABLED=0"
	if o.cgo {
		cgo = "CGO_ENABLED=1"
	}
	for platform := range strings.SplitSeq(o.platforms, ",") {
		goos, goarch, ok := strings.Cut(platform, "/")
		if !ok {
			return nil, nil, fmt.Errorf("platform %q is not GOOS/GOARCH", platform)
		}
		out, err := goCommand(ctx, o.dir, []string{"GOOS=" + goos, "GOARCH=" + goarch, cgo},
			"list", "-deps", "-tags="+o.tags, "-json=Dir,Module,EmbedFiles", o.pkg)
		if err != nil {
			return nil, nil, fmt.Errorf("list packages for %s: %w", platform, err)
		}
		decoder := json.NewDecoder(bytes.NewReader(out))
		for {
			var p goPackage
			if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return nil, nil, fmt.Errorf("decode go list output: %w", err)
			}
			m := p.Module
			if m == nil || m.Main || m.Path == ownModule || strings.HasPrefix(m.Path, ownModule+"/") {
				continue
			}
			if m.Replace != nil {
				m = &goModule{Path: m.Path, Version: m.Replace.Version, Dir: m.Replace.Dir}
			}
			modules[m.Path] = m
			if dirs[m.Path] == nil {
				dirs[m.Path] = map[string]bool{".": true}
			}
			packageDirs := []string{p.Dir}
			for _, f := range p.EmbedFiles {
				packageDirs = append(packageDirs, filepath.Join(p.Dir, filepath.Dir(f)))
			}
			for _, d := range packageDirs {
				rel, err := filepath.Rel(m.Dir, d)
				if err != nil || !filepath.IsLocal(rel) {
					return nil, nil, fmt.Errorf("%s: a package lies outside the module directory", m.Path)
				}
				// Every directory between the package and the module root.
				for rel = filepath.ToSlash(rel); rel != "."; rel = path.Dir(rel) {
					dirs[m.Path][rel] = true
				}
			}
		}
	}
	return modules, dirs, nil
}

// goComponents returns the Go toolchain, the compiled modules and the fixed
// components those modules bring with them.
func goComponents(ctx context.Context, o options) ([]component, error) {
	modules, dirs, err := compiledModules(ctx, o)
	if err != nil {
		return nil, err
	}
	toolchain, err := goToolchain(ctx, o.dir)
	if err != nil {
		return nil, err
	}
	components := []component{toolchain}
	versions := map[string]string{}
	for name, m := range modules {
		versions[name] = m.Version
		moduleDirs := make([]string, 0, len(dirs[name]))
		for d := range dirs[name] {
			moduleDirs = append(moduleDirs, d)
		}
		files, err := licenseFiles(m.Dir, moduleDirs)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		files = slices.DeleteFunc(files, func(f textFile) bool { return slices.Contains(exceptions[name].skip, f.Name) })
		license, err := classifyTexts(name, files)
		if err != nil {
			return nil, err
		}
		components = append(components, component{section: sectionGo, name: name, version: m.Version, license: license, files: files})
	}
	fixed, err := fixedComponents(extra, versions)
	if err != nil {
		return nil, err
	}
	return append(components, fixed...), nil
}

// goToolchain returns the Go standard library and runtime of the toolchain
// that builds the module in dir.
func goToolchain(ctx context.Context, dir string) (component, error) {
	out, err := goCommand(ctx, dir, nil, "env", "GOROOT", "GOVERSION")
	if err != nil {
		return component{}, err
	}
	root, version, ok := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if !ok {
		return component{}, errors.New("go env gave no GOROOT and GOVERSION")
	}
	data, err := os.ReadFile(filepath.Join(root, "LICENSE"))
	if err != nil {
		return component{}, fmt.Errorf("go standard library: %w: GOROOT has no LICENSE file", errNoLicense)
	}
	license, err := readText("LICENSE", data)
	if err != nil {
		return component{}, fmt.Errorf("go standard library: %w", err)
	}
	return component{
		section: sectionGo,
		name:    "Go standard library and runtime",
		version: version,
		license: "BSD-3-Clause",
		note:    "https://go.dev",
		files:   []textFile{license},
	}, nil
}
