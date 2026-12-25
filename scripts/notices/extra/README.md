# Texts that no package manager delivers

Name, version and source of every text here. Each was copied from that source
unchanged unless a line says otherwise.

| Directory or file | Component | Version | Source |
|---|---|---|---|
| `quickjs-ng/` | QuickJS-ng, inside `qjs.wasm` of github.com/fastschema/qjs v0.0.6 | 0.10.1, commit d01ca449 | https://github.com/quickjs-ng/quickjs/blob/d01ca4491fb24ccfeccb4c7394e28a3b21fd5986/LICENSE |
| `wasi-libc/` | wasi-libc, linked into `qjs.wasm` | submodule of wasi-sdk-21, commit c5264e2b | https://github.com/WebAssembly/wasi-libc/tree/c5264e2bbe532994d06b039005f2af91bedcc1a6 (`NOTICE-dlmalloc` is the header comment of `dlmalloc/src/malloc.c`, shortened to its statement of release) |
| `compiler-rt/` | LLVM compiler-rt builtins, linked into `qjs.wasm` | 17.0.6 | https://github.com/llvm/llvm-project/blob/6009708b4367171ccdbf4b5905cb6a803753fe18/compiler-rt/LICENSE.TXT |
| `npm/format.txt` | format, inside swagger-ui-dist | 0.2.2 | https://github.com/samsonjs/format/blob/949c2fc3e2c6afe8947ce4b89ba200298b0ab78e/License.md (added upstream after the release) |
| `npm/toggle-selection.txt` | toggle-selection, inside swagger-ui-dist | 1.0.6 | https://github.com/sudodoki/toggle-selection/blob/538dc4e9de40b8aee41f1e9066a4c5de3f4adc0a/LICENSE |
| `npm/short-unique-id.txt` | short-unique-id, inside swagger-ui-dist | 5.3.2 | The package and its repository have no license file. The copyright line is from https://github.com/jeanlescure/short-unique-id/blob/v5.3.2/README.md, the license text from https://www.apache.org/licenses/LICENSE-2.0.txt |
| `swagger-ui.json` | the npm packages inside swagger-ui-dist | see the file | the published npm packages; recreate with `go run ./scripts/notices -refresh-swagger -ui ui` |

The texts of the Go standard library are read from GOROOT at build time.
