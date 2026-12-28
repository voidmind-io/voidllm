# VoidLLM

[![CI](https://github.com/voidmind-io/voidllm/actions/workflows/ci.yml/badge.svg)](https://github.com/voidmind-io/voidllm/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/voidmind-io/voidllm)](https://github.com/voidmind-io/voidllm/releases/latest)
[![License: Apache 2.0 + Enterprise](https://img.shields.io/badge/License-Apache_2.0_%2B_Enterprise-blue.svg)](#license)

**Give your teams access to LLMs without handing out provider keys and without storing a single prompt.**

VoidLLM is a self-hosted LLM proxy and AI gateway between your applications and your providers: OpenAI, Anthropic, Azure, Google Gemini, Vertex AI, AWS Bedrock, Ollama, vLLM or any custom endpoint. Keys, access rights, budgets and usage follow your organizations, teams and users. It is one Go binary, with under 2 ms proxy overhead without the PII filter.

## Why VoidLLM?

| Problem | How VoidLLM solves it |
|---|---|
| Teams share raw API keys in Slack | Virtual keys with org/team/user scoping and RBAC |
| No visibility into who's spending what | Per-key, per-team, per-org usage tracking + cost estimation |
| One runaway script burns the monthly budget | Rate limits + token and cost budgets enforced by the proxy at every level |
| Switching providers means changing every app | Model aliases - clients call `default`, the proxy routes it anywhere |
| Provider goes down, everything breaks | Multi-deployment load balancing with automatic failover |
| Logged prompts become a liability | Zero-knowledge proxy architecture - content never touches disk |
| Names and account numbers go to the provider | [PII filter](#pii-filter-beta) replaces them with pseudonyms (beta) |

![VoidLLM Dashboard](docs/screenshots/VoidLLM-Dashboard.jpg)

<details>
<summary>More screenshots</summary>

![Usage Analytics](docs/screenshots/VoidLLM-Usage.jpg)
![API Keys](docs/screenshots/VoidLLM-Keys.jpg)
![Playground](docs/screenshots/VoidLLM-Playground.jpg)

</details>

> **Privacy-First by Design:** VoidLLM is a zero-knowledge LLM proxy - it never stores, logs, or persists any prompt or response content. Not as a setting you can toggle - by architecture. Only metadata is tracked: who made the request, which model, how many tokens, how long it took. Your data stays yours.

---

## How it works

```mermaid
flowchart LR
    App[Your app / SDK] -->|OpenAI-compatible| Proxy[VoidLLM proxy]
    Proxy --> Gate[API key + RBAC<br/>rate limits + budgets]
    Gate --> Router[Model alias + load balancing]
    Router --> Providers[OpenAI / Anthropic / Azure / Gemini / Vertex AI<br/>Bedrock / Ollama / vLLM / custom]
    Proxy -. metadata only .-> DB[(SQLite / PostgreSQL)]
```

Your apps speak the OpenAI API to VoidLLM. It authenticates the key, applies RBAC, rate limits and budgets, resolves the model alias, and routes to the right provider. Only **metadata** - who called, which model, token counts, latency - is written to the database. Prompt and response content passes through memory and is never persisted.

**Not the right fit** if you want a hosted SaaS gateway (VoidLLM is self-hosted by design) or need prompt and response logging (there is none, by architecture).

## Quick Start

```bash
# Generate required keys
export VOIDLLM_ADMIN_KEY=$(openssl rand -base64 32)
export VOIDLLM_ENCRYPTION_KEY=$(openssl rand -base64 32)

# Start the proxy - no config file needed, VoidLLM boots with sensible defaults
docker run -p 8080:8080 \
  -e VOIDLLM_ADMIN_KEY -e VOIDLLM_ENCRYPTION_KEY \
  -v voidllm_data:/data \
  ghcr.io/voidmind-io/voidllm:latest
```

No config file is required. On first start VoidLLM prints bootstrap credentials to stderr (shown below). Add models in the UI, or mount a `voidllm.yaml` to declare them (see [Configuration](#configuration)).

### Binary (no Docker needed)

Download the archive for your platform from the [releases page](https://github.com/voidmind-io/voidllm/releases/latest), then:

```bash
# Linux
curl -sL https://github.com/voidmind-io/voidllm/releases/latest/download/voidllm-linux-amd64.tar.gz | tar xz voidllm
export VOIDLLM_ADMIN_KEY=$(openssl rand -base64 32)
export VOIDLLM_ENCRYPTION_KEY=$(openssl rand -base64 32)
./voidllm
```

Available for: Linux (amd64, arm64), Windows (amd64, arm64), macOS (amd64, arm64).

On first start, VoidLLM prints your credentials once, to stderr:

```
========================================
 BOOTSTRAP COMPLETE - COPY THESE NOW
========================================
  API Key:    vl_uk_a3f2...
  Email:      admin@voidllm.local
  Password:   <random>
========================================
```

Open `http://localhost:8080`, log in with the email and password above, and start proxying. The API key is used for SDK calls (`Authorization: Bearer vl_uk_...`). These credentials are shown once - save them.

### One-Click Deploy

[![Deploy on Railway](https://railway.com/button.svg)](https://railway.com/deploy/wild-pure?referralCode=fw9l7c)

Keys are auto-generated. Open the URL Railway gives you and start adding models.

```bash
# Your apps just point at the proxy instead of the provider
curl http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer vl_uk_..." \
  -H "Content-Type: application/json" \
  -d '{"model":"default","messages":[{"role":"user","content":"hello"}]}'
```

Any OpenAI-compatible SDK works out of the box - just change the base URL to your VoidLLM proxy.

## Features and Plans

| Community (free, also in production) | |
|---|---|
| OpenAI-compatible proxy | Chat, completions, embeddings, rerank, score, images, audio, streaming |
| Native APIs for coding agents | `/v1/messages` (Anthropic, for Claude Code) and `/v1/responses` (OpenAI, for Codex CLI), forwarded without translation |
| Routing | Model aliases, load balancing (4 strategies), failover, circuit breakers |
| Access control | Org > Team > User > Key hierarchy, 4 roles, 1 organization and 3 teams |
| Limits | Requests per minute and day, tokens per minute, daily and monthly token budgets |
| Usage | Tokens, cost, duration and TTFT per request, CSV / JSON export |
| PII filter (beta) | [Rules for the whole instance, and name detection](docs/security/pii.md) |
| MCP gateway and Code Mode | External and personal MCP servers with access control |
| Operations | Web UI with playground, Prometheus metrics, SQLite or PostgreSQL, Docker, Helm |

| Pro (€99/mo or €990/yr) | Everything in Community, plus |
|---|---|
| Organizations and teams | No limit |
| Cost control | Cost budgets, cost reports, usage across all organizations, [budget alerts](docs/guides/budget-alerts.md) |
| PII (beta) | Rules per organization and team, statistics, data protection report |
| MCP sign-in | Per-user OAuth sign-in on shared MCP servers (personal servers need no license) |
| Support | Priority email (48h) |

| Enterprise (€399/mo or €3,990/yr) | Everything in Pro, plus |
|---|---|
| Single sign-on | OIDC with any provider, per organization, auto-provisioning, group sync |
| Availability | [Cross-model fallback chains](docs/models/load-balancing.md), shared limits across replicas with Redis |
| Audit and tracing | Audit logs, OpenTelemetry (OTLP/gRPC) |
| Name detection service (beta) | [As a service of its own](docs/pii-ner.md#as-a-service-of-its-own), as a sidecar or on another host |
| Support | Dedicated Slack (24h) |

**Enterprise Plus** (from about €1,000/mo, billed annually) adds custom terms for larger deployments - [contact us](mailto:hello@voidmind.io?subject=VoidLLM%20Enterprise%20Plus). Pricing is flat: no per-user fees, no per-request charges.

**30-day trial:** try the paid features free, no payment data needed. Request it in the UI (System -> License) or at [voidllm.ai/trial](https://voidllm.ai/trial). Founding Member licenses are no longer offered; existing ones keep working.

## PII Filter (beta)

Off by default. When you turn it on, VoidLLM replaces personal identifiers with pseudonyms before a request leaves and puts the original values back into the response.

- **Rules** for email addresses, phone numbers, IBANs, payment cards, German, Swiss and Austrian identifiers and person names
- **Name detection** with a model that runs on your own hardware, CPU or NVIDIA GPU, for names, organizations and places. Use the `-ner` image, for example `ghcr.io/voidmind-io/voidllm:ner`
- **Fail closed:** what cannot be checked safely is not sent to a filtered destination

Detection is not complete: a value that neither the rules nor the model find is sent as it is. Read [what it does not protect](docs/security/pii.md#what-it-does-not-protect) before you rely on it.

---

## MCP Gateway

VoidLLM is an [MCP](https://modelcontextprotocol.io) gateway - it exposes built-in management tools and proxies requests to external MCP servers with access control, usage tracking, and automatic session management.

Built-in tools on `/api/v1/mcp/voidllm` list models and their health, show usage and keys, and create temporary keys ([overview](docs/mcp/overview.md)).

### External MCP Servers

Register external MCP servers via the Admin UI or API. VoidLLM proxies tool calls through `/api/v1/mcp/:alias` with scoped access control (global, org, or team level), automatic session management, usage tracking, and Prometheus metrics.

### Code Mode

Code Mode lets LLMs write JavaScript that orchestrates multiple MCP tool calls in a single execution - instead of one tool call per LLM turn. The JS runs in a WASM-sandboxed QuickJS runtime without network or host access and with a time limit; see [what the sandbox does and does not guarantee](docs/mcp/code-mode.md#sandbox-restrictions).

```yaml
mcp:
  code_mode:
    enabled: true
    pool_size: 8          # concurrent WASM runtimes
    memory_limit_mb: 16   # per execution
    timeout: 30s          # per execution
    max_tool_calls: 50    # per execution
```

Code Mode exposes three tools on `/api/v1/mcp`:

| Tool | Description |
|---|---|
| `list_servers` | Discover available MCP servers and tool counts |
| `search_tools` | Find tools by keyword across all servers |
| `execute_code` | Run JS with MCP tools as `await tools.alias.toolName(args)` |

TypeScript type declarations are auto-generated from tool schemas and included in the `execute_code` description, so LLMs see available tools and argument types at `tools/list` time.

Admins can block specific tools from Code Mode via the per-tool blocklist API and UI.

### IDE Setup

```json
{
  "mcpServers": {
    "voidllm": {
      "type": "http",
      "url": "http://your-voidllm-instance:8080/api/v1/mcp",
      "headers": { "Authorization": "Bearer vl_uk_your_key" }
    }
  }
}
```

This is the Claude Code format (it needs `"type": "http"`). Cursor uses the same entry without `type`; see [IDE Integration](docs/mcp/ide-integration.md) for each client. The snippet connects your client to the Code Mode endpoint. Management tools (list_models, get_usage, etc.) are available at `/api/v1/mcp/voidllm`. External MCP servers at `/api/v1/mcp/:alias`.

### Known Limitations

- **SSE transport not supported** - MCP servers using the deprecated SSE protocol (pre 2025-03-26 spec) are auto-detected and deactivated. Use servers that support Streamable HTTP.

---

## Documentation

**[Full documentation](docs/index.md)** | **[Blog](https://voidllm.ai/blog)** | **[FAQ](https://voidllm.ai/faq)**

| Topic | Guide |
|---|---|
| Getting Started | [Quick Start](docs/getting-started.md) |
| Configuration | [All YAML settings](docs/configuration.md) |
| Docker | [Docker deployment](docs/deployment/docker.md) |
| Kubernetes | [Helm chart](docs/deployment/kubernetes.md) |
| Upgrading | [Upgrading to 1.0](docs/deployment/upgrading.md) |
| Versioning | [What stays stable from 1.0](docs/versioning.md) |
| Agent setup | [Let an AI agent set up your instance](docs/guides/agent-setup.md) |
| Open WebUI | [Open WebUI + Ollama recipe](docs/deployment/open-webui.md) |
| Providers | [OpenAI, Anthropic, Azure, Gemini, Vertex AI, AWS Bedrock, Ollama, vLLM](docs/models/providers.md) |
| Load Balancing | [Strategies, failover, circuit breakers](docs/models/load-balancing.md) |
| MCP Gateway | [Overview](docs/mcp/overview.md) - [Servers](docs/mcp/servers.md) - [Code Mode](docs/mcp/code-mode.md) - [IDE Setup](docs/mcp/ide-integration.md) |
| RBAC | [Roles and permissions](docs/security/rbac.md) |
| PII filter | [Pseudonymization](docs/security/pii.md) - [Name detection](docs/pii-ner.md) |
| Privacy | [Zero-knowledge architecture](docs/security/privacy.md) |
| Supply chain | [Image signatures, SBOM, provenance](docs/security/supply-chain.md) |
| API Reference | [Endpoints and error codes](docs/api/overview.md) |
| Enterprise | [License](docs/enterprise/license.md) - [SSO](docs/enterprise/sso.md) - [Audit](docs/enterprise/audit.md) - [OTel](docs/enterprise/otel.md) - [Pricing](docs/enterprise/pricing.md) |
| Troubleshooting | [Common issues](docs/troubleshooting.md) |

## Configuration

```yaml
server:
  proxy:
    port: 8080

models:
  # Single endpoint
  - name: dolphin-mistral
    provider: ollama
    base_url: http://localhost:11434/v1
    timeout: 30s
    aliases: [default]
    pricing:
      input_per_1m: 0.15
      output_per_1m: 0.60

  # Load balanced - multiple deployments with failover
  - name: gpt-4o
    strategy: round-robin
    aliases: [smart]
    deployments:
      - name: azure-east
        provider: azure
        base_url: https://eastus.openai.azure.com
        api_key: ${AZURE_EAST_KEY}
        azure_deployment: gpt-4o
        priority: 1
      - name: openai-fallback
        provider: openai
        base_url: https://api.openai.com/v1
        api_key: ${OPENAI_KEY}
        priority: 2

mcp_servers:
  - name: AWS Knowledge
    alias: aws
    url: https://knowledge-mcp.global.api.aws
    auth_type: none

settings:
  admin_key: ${VOIDLLM_ADMIN_KEY}
  encryption_key: ${VOIDLLM_ENCRYPTION_KEY}
  mcp:
    code_mode:
      enabled: true
```

Supported providers: `openai` · `anthropic` · `azure` · `gemini` · `vertex` · `bedrock` · `vllm` · `ollama` · `custom`

Environment variables are interpolated with `${VAR}` syntax. Secrets never hardcoded.

## Deployment

### Docker Compose

```bash
cp voidllm.yaml.example voidllm.yaml
export VOIDLLM_ADMIN_KEY=$(openssl rand -base64 32)
export VOIDLLM_ENCRYPTION_KEY=$(openssl rand -base64 32)
docker-compose up
```

### Kubernetes (Helm)

```bash
helm repo add voidllm https://voidmind-io.github.io/voidllm
helm repo update
helm install voidllm voidllm/voidllm \
  --set secrets.adminKey=$(openssl rand -base64 32) \
  --set secrets.encryptionKey=$(openssl rand -base64 32)
```

For production deployments, connect the chart to a PostgreSQL and a Redis that you run yourself; it installs neither, see [Kubernetes](docs/deployment/kubernetes.md).

### From Source

```bash
# Prerequisites: Go 1.26.12+, Node 20.19+ (or 22.12+)
cd ui && npm ci && npm run build && cd ..
go run ./cmd/voidllm --config voidllm.yaml
```

## Production Checklist

- Use **PostgreSQL** instead of SQLite
- Put VoidLLM behind **TLS / a reverse proxy**
- **Isolate the admin UI/API** from public proxy traffic (separate `admin.port`, with TLS)
- Use a strong `VOIDLLM_ENCRYPTION_KEY` (32+ bytes) and keep it in a **secrets manager**
- Don't use `VOIDLLM_ADMIN_KEY` as a production API key - it's for bootstrap only
- Set **resource limits** and **network policies** in Kubernetes
- Scrape **`/metrics`** with Prometheus
- Configure **database backups**
- For multiple replicas, use **Redis** so rate limits and budgets are shared (they are per-process without it) - Enterprise

See the [Security Hardening guide](docs/security/hardening.md) for the full list.

## Security & Trust

- Privacy: no request or response body in logs, database or any persistent storage, and no switch to turn that on. Designed to support GDPR compliance
- [Security Policy](SECURITY.md) - private reporting (email or GitHub), response times, supported versions, support and exit statement
- [Network Egress](docs/security/network-egress.md) - every outbound connection, what is sent, and how to turn it off
- [Threat Model](docs/security/threat-model.md) - assets, trust boundaries, threats, and known limits
- [Supply Chain Security](docs/security/supply-chain.md) - signatures, SBOM, provenance
- [CRA Readiness](docs/security/cra.md) - EU Cyber Resilience Act readiness (not a declaration of conformity)
- [Security Questionnaire Answers](docs/enterprise/security-questionnaire.md) - pre-written answers for procurement reviews
- [Privacy Architecture](docs/security/privacy.md) and [Hardening](docs/security/hardening.md)

[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/voidmind-io/voidllm/badge)](https://securityscorecards.dev/viewer/?uri=github.com/voidmind-io/voidllm)
[![Snyk](https://snyk.io/test/github/voidmind-io/voidllm/badge.svg)](https://snyk.io/test/github/voidmind-io/voidllm)

## CLI Tools

```bash
# Bidirectional database migration
voidllm migrate --from sqlite:///data/voidllm.db --to postgres://user:pass@host/db

# License management (for Enterprise)
voidllm license verify < license.jwt
```

## Project

- [Contributing](CONTRIBUTING.md)
- [Changelog](CHANGELOG.md)
- [Security Policy](SECURITY.md) - report vulnerabilities privately to security@voidmind.io
- [Code of Conduct](CODE_OF_CONDUCT.md)

[![codecov](https://codecov.io/gh/voidmind-io/voidllm/graph/badge.svg?token=1OCK31RDMG)](https://codecov.io/gh/voidmind-io/voidllm)
[![Go Report Card](https://goreportcard.com/badge/github.com/voidmind-io/voidllm)](https://goreportcard.com/report/github.com/voidmind-io/voidllm)
[![Go](https://img.shields.io/github/go-mod/go-version/voidmind-io/voidllm)](go.mod)
[![Artifact Hub](https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/voidllm)](https://artifacthub.io/packages/search?repo=voidllm)

## License

VoidLLM is open core:

- The core is licensed under the [Apache License 2.0](LICENSE).
- The files that carry the line `SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise` are under the [VoidLLM Enterprise License](LICENSE-ENTERPRISE). They hold the license check and code of the paid features, and are listed in [scripts/commercial-files.txt](scripts/commercial-files.txt).

You may run VoidLLM, also in production, as published by VoidMind or with changes to files that are not under the Enterprise License, without a license key and with the features VoidMind makes available without one. You may also offer VoidLLM with these features to others as a hosted service. Using the features and limits that need a license key in production requires a Pro or Enterprise subscription, a trial or another written agreement with VoidMind. Production use of those features is also covered while VoidLLM still accepts a license key that was issued to you, see section 3 of the [Enterprise License](LICENSE-ENTERPRISE). Offering those features and limits to others as a hosted or managed service needs the written agreement of VoidMind. Copies of VoidLLM that you pass on must hold the Enterprise files unmodified and must not have those features unlocked. The license texts are what counts.

Versions published under the Business Source License 1.1 stay under that license.

Neither license lets you use the names and logos "VoidLLM" and "VoidMind" for your own product; you may use them to say truthfully where the software comes from.

---

Built by [VoidMind](https://voidmind.io) · [voidllm.ai](https://voidllm.ai)

This project was built with significant assistance from AI (Claude by Anthropic).
