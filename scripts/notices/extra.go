package main

import (
	"embed"
	"fmt"
	"path"
)

// extra holds the texts no package manager delivers, taken from the upstream
// sources named next to them.
//
//go:embed extra
var extra embed.FS

// fixed is a component that is compiled into a Go module in another language.
type fixed struct {
	// module and moduleVersion name the Go module that carries the code. A
	// different module version fails the run, so the texts are checked again.
	module        string
	moduleVersion string
	name          string
	version       string
	license       string
	source        string
	// dir is the directory below extra/ with the texts.
	dir string
}

// qjs.wasm in github.com/fastschema/qjs is QuickJS-ng built with wasi-sdk 21,
// which links the C library and the compiler runtime of that SDK into it. The
// commit is the quickjs submodule of the module version, the others are the
// submodules of the wasi-sdk-21 tag.
var fixedList = []fixed{
	{
		module: "github.com/fastschema/qjs", moduleVersion: "v0.0.6",
		name: "QuickJS-ng", version: "0.10.1", license: "MIT", dir: "quickjs-ng",
		source: "https://github.com/quickjs-ng/quickjs/tree/d01ca4491fb24ccfeccb4c7394e28a3b21fd5986",
	},
	{
		module: "github.com/fastschema/qjs", moduleVersion: "v0.0.6",
		name: "wasi-libc", version: "wasi-sdk 21", license: "MIT AND BSD-2-Clause AND CC0-1.0", dir: "wasi-libc",
		source: "https://github.com/WebAssembly/wasi-libc/tree/c5264e2bbe532994d06b039005f2af91bedcc1a6",
	},
	{
		module: "github.com/fastschema/qjs", moduleVersion: "v0.0.6",
		name: "LLVM compiler-rt builtins", version: "17.0.6", license: "Apache-2.0 WITH LLVM-exception", dir: "compiler-rt",
		source: "https://github.com/llvm/llvm-project/tree/6009708b4367171ccdbf4b5905cb6a803753fe18/compiler-rt",
	},
}

// fixedComponents returns the fixed components of the compiled modules, given
// as module path to version.
func fixedComponents(versions map[string]string) ([]component, error) {
	var components []component
	for _, f := range fixedList {
		version, ok := versions[f.module]
		if !ok {
			continue
		}
		if version != f.moduleVersion {
			return nil, fmt.Errorf("%s is %s, but the texts in scripts/notices/extra/%s belong to %s: check them against the new version and update extra.go",
				f.module, version, f.dir, f.moduleVersion)
		}
		dir := path.Join("extra", f.dir)
		entries, err := extra.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.name, err)
		}
		c := component{section: sectionOther, name: f.name, version: f.version, license: f.license, note: f.source}
		for _, e := range entries {
			data, err := extra.ReadFile(path.Join(dir, e.Name()))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", f.name, err)
			}
			c.files = append(c.files, textFile{Name: e.Name(), Text: normalize(string(data))})
		}
		components = append(components, c)
	}
	return components, nil
}
