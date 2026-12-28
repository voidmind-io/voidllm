# Contributing to VoidLLM

Thank you for your interest in contributing to VoidLLM! This guide will help you get started.

## Getting Started

### Prerequisites

- Go 1.26.12+
- Node.js 20.19+ or 22.12+ (for UI development)
- Docker (optional, for Postgres/Redis)

### Setup

```bash
git clone https://github.com/voidmind-io/voidllm
cd voidllm

# Copy and edit config
cp voidllm.yaml.example voidllm.yaml

# Generate required keys
export VOIDLLM_ADMIN_KEY=$(openssl rand -base64 32)
export VOIDLLM_ENCRYPTION_KEY=$(openssl rand -base64 32)

# Run
go run ./cmd/voidllm --config voidllm.yaml

# Run tests
go test -race ./...
```

### Hot Reload (optional)

```bash
go install github.com/air-verse/air@latest
air
```

## Development Workflow

1. **Fork** the repository
2. **Create a branch** from `main`: `git checkout -b feat/my-feature`
3. **Write code** — follow the conventions below
4. **Write tests** — table-driven, parallel, real SQLite (no mocks)
5. **Run checks**: `go test -race ./... && go vet ./...`
6. **Commit** with a descriptive message (see Commit Messages below)
7. **Open a Pull Request** against `main`

## Licensing of Contributions

VoidLLM has two licenses. The files that carry the line `SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise` are under the [VoidLLM Enterprise License](LICENSE-ENTERPRISE); they are listed in [scripts/commercial-files.txt](scripts/commercial-files.txt). All other files are under the [Apache License 2.0](LICENSE).

- **Apache 2.0 files:** contributions are accepted under the Apache License 2.0. Sign off every commit (`git commit -s`). With the `Signed-off-by` line you certify the [Developer Certificate of Origin 1.1](https://developercertificate.org): that you wrote the change or otherwise have the right to submit it under that license.
- **Enterprise files:** we do not accept outside changes to these files for now, because there is no contributor license agreement yet. Please open an issue instead.

CI runs `scripts/check-license-headers.sh`, which fails when the headers and the list do not match, and when a file loses its header or is renamed to one without it. Removing a header on purpose needs an `unmarked:` line in the list.

## Refreshing the Price Catalog

The suggested list prices are compiled into the binary from `internal/pricing/catalog.json`, generated from [models.dev](https://models.dev) (MIT license). Refresh the snapshot before a release:

```bash
go run ./internal/pricing/gen -out internal/pricing/catalog.json
go test ./internal/pricing/...
```

The generator downloads the v2 provider files for the supported providers, keeps text token prices only and writes the file with sorted keys. Review the diff and commit it.

## Third-Party License Texts

Every image and archive ships `THIRD_PARTY_NOTICES`, written by `scripts/notices` during the build. CI fails when a Go module or npm package of a build has no license text or a license that is not allowed (`scripts/notices/licenses.go`), and when an Alpine package of the default image names a license without a stored text (`scripts/notices/alpine.go`). The helper module is checked when the `ner` job runs. The distroless base of the `-ner` and helper images ships its own texts under `/usr/share/doc` and is not checked. The texts of the packages inside the prebuilt swagger-ui bundle are committed; after an update of `swagger-ui-dist`, recreate them and commit the result:

```bash
cd ui && npm ci && cd ..
go run ./scripts/notices -refresh-swagger -ui ui
```

## Code Conventions

### Go

- **No `// TODO` comments** — if it's not implemented, it's not in the code
- **No stubs or placeholder functions** — every function does what its signature promises
- **No `panic()`** — return errors
- **No `fmt.Println`** — use `slog` for logging
- **No `any` / `interface{}`** without explicit justification
- **Every exported symbol** has a godoc comment
- **Every error path** is handled — no `_ = someFunc()` on fallible operations
- **Error strings**: lowercase, no trailing punctuation
- **Error wrapping**: `fmt.Errorf("operation context: %w", err)`
- **Context**: `context.Context` is always the first parameter
- **Tests**: table-driven with `t.Parallel()`, real SQLite in-memory DB (no mocks for storage)

### SQL

- Parameterized queries only — **never** concatenate user input into SQL
- Use `dialect.Placeholder(n)` for cross-database compatibility
- `defer rows.Close()` after every `QueryContext`
- Check `rows.Err()` after every scan loop

### Security

- **API keys**: HMAC-SHA256 hashed, never stored in plaintext
- **Upstream API keys**: AES-256-GCM encrypted in the database
- **Headers**: allowlist approach (not blocklist) for forwarding
- **Secrets**: never in logs — use `slog.LogValuer` for redaction
- **Privacy**: no prompt or response content is ever stored or logged

## Commit Messages

Follow [Conventional Commits](https://www.conventionalcommits.org/):

```
feat: add team membership CRUD
fix: close cross-org IDOR in membership deletion
refactor: extract requireOrgAccess helper
docs: add deployment constraints to README
test: add concurrent CAS correctness test for rate limiter
```

## Project Structure

```
cmd/voidllm/          - Binary entrypoint (wiring only, no business logic)
internal/
  config/             - YAML config loading, validation
  logger/             - Structured logging setup
  db/                 - Database layer (SQLite, migrations, CRUD)
  cache/              - Generic in-memory cache (sync.Map)
  auth/               - Auth middleware, RBAC, bootstrap, key cache loader
  proxy/              - LLM proxy handler, model registry, provider adapters
  usage/              - Async usage event logger
  ratelimit/          - Rate limiting + token budget enforcement
  api/
    admin/            - Admin API handlers (CRUD for all entities)
    health/           - Health, readiness, and metrics endpoints
pkg/
  crypto/             - AES-256-GCM encryption utilities
  keygen/             - API key generation + HMAC hashing
ui/                   - Frontend SPA (React, TypeScript, Vite)
```

## What NOT to Contribute

- Changes to files under the VoidLLM Enterprise License (see [Licensing of Contributions](#licensing-of-contributions))
- Per-model rate limits (premium feature)
- Prompt caching or storage
- Any code that stores or logs prompt/response content

## Questions?

Open an issue on [GitHub](https://github.com/voidmind-io/voidllm/issues).
