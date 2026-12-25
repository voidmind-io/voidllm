# Texts that no package manager delivers

Name, version and source of every text here. Each was copied from that source
unchanged unless a line says otherwise.

| Directory or file | Component | Version | Source |
|---|---|---|---|
| `quickjs-ng/` | QuickJS-ng, inside `qjs.wasm` of github.com/fastschema/qjs v0.0.6 | 0.10.1, commit d01ca449 | https://github.com/quickjs-ng/quickjs/blob/d01ca4491fb24ccfeccb4c7394e28a3b21fd5986/LICENSE |
| `wasi-libc/` | wasi-libc, linked into `qjs.wasm` | submodule of wasi-sdk-21, commit c5264e2b | https://github.com/WebAssembly/wasi-libc/tree/c5264e2bbe532994d06b039005f2af91bedcc1a6 (`NOTICE-dlmalloc` is the header comment of `dlmalloc/src/malloc.c`, shortened to its statement of release; `CC0-1.0.txt`, the dedication that comment names, is from https://creativecommons.org/publicdomain/zero/1.0/legalcode.txt) |
| `compiler-rt/` | LLVM compiler-rt builtins, linked into `qjs.wasm` | 17.0.6 | https://github.com/llvm/llvm-project/blob/6009708b4367171ccdbf4b5905cb6a803753fe18/compiler-rt/LICENSE.TXT |
| `npm/format.txt` | format, inside swagger-ui-dist | 0.2.2 | https://github.com/samsonjs/format/blob/949c2fc3e2c6afe8947ce4b89ba200298b0ab78e/License.md (added upstream after the release) |
| `npm/toggle-selection.txt` | toggle-selection, inside swagger-ui-dist | 1.0.6 | https://github.com/sudodoki/toggle-selection/blob/538dc4e9de40b8aee41f1e9066a4c5de3f4adc0a/LICENSE |
| `npm/short-unique-id.txt` | short-unique-id, inside swagger-ui-dist | 5.3.2 | The package and its repository have no license file. The copyright line is from https://github.com/jeanlescure/short-unique-id/blob/v5.3.2/README.md, the license text from https://www.apache.org/licenses/LICENSE-2.0.txt |
| `swagger-ui.json` | the npm packages inside swagger-ui-dist | see the file | the published npm packages; recreate with `go run ./scripts/notices -refresh-swagger -ui ui` |

## Packages of the Alpine base image (`alpine/`)

The versions are those of the base image when the texts were taken. The table
of which package uses which file is in `../alpine.go`.

| File | Used for | Source |
|---|---|---|
| `GPL-2.0.txt` | alpine-baselayout, apk-tools, busybox, pax-utils, musl-utils | https://www.gnu.org/licenses/old-licenses/gpl-2.0.txt |
| `MPL-2.0.txt` | ca-certificates 20261020 | https://www.mozilla.org/media/MPL/2.0/index.txt |
| `openssl-LICENSE.txt` | openssl 3.5.10 | https://github.com/openssl/openssl/blob/openssl-3.5.10/LICENSE.txt |
| `tzdata-LICENSE.txt` | tzdata 2026f | `LICENSE` in https://www.iana.org/time-zones/repository/releases/tzcode2026f.tar.gz |
| `zlib-LICENSE.txt` | zlib 1.4 | `LICENSE` in https://zlib.net/fossils/zlib-1.4.tar.gz |
| `musl-COPYRIGHT.txt` | musl 1.2.6 | `COPYRIGHT` in https://musl.libc.org/releases/musl-1.2.6.tar.gz, taken from the Alpine mirror of that archive and checked against the checksum of the aports recipe |
| `musl-utils-netbsd.txt` | musl-utils: getconf, getent | header comments of `getconf.c` and `getent.c` in https://gitlab.alpinelinux.org/alpine/aports/-/tree/68e3a21a1aa6cc7d2b493f6dcf2e3489d85bccac/main/musl |
| `musl-utils-iconv.txt` | musl-utils: iconv | header comment of `iconv.c` at the same address |
| `ca-certificates-MIT.txt` | ca-certificates 20261020: c_rehash | copyright line from `c_rehash.c` of https://gitlab.alpinelinux.org/alpine/ca-certificates/-/tree/20261020, which refers to the MIT terms; the terms are from https://github.com/spdx/license-list-data/blob/v3.27.0/text/MIT.txt |
| `alpine-MIT.txt` | alpine-keys 2.6, alpine-base 3.25.1 | the aports recipes declare MIT and carry no copyright line; the terms are from the same SPDX file |

The texts of the Go standard library are read from GOROOT at build time.
