---
title: "Threat Model"
description: "Assets, trust boundaries, main threats and countermeasures, and the known limits of VoidLLM"
section: security
order: 6
---

# Threat Model

This page describes what VoidLLM protects, where the trust boundaries are, which threats the design addresses, and where its limits are. It is written for operators who need to judge whether VoidLLM fits their risk profile. It is not a guarantee, and it does not replace your own assessment of your deployment.

Related: [Privacy Architecture](privacy.md), [Hardening](hardening.md), [RBAC](rbac.md), [Network Egress](network-egress.md), [Code Mode](../mcp/code-mode.md).

## What VoidLLM is

A self-hosted proxy between your applications and LLM providers, with an organization, team, user and key hierarchy, usage tracking, an admin API and UI, and an MCP gateway with an optional JavaScript sandbox (Code Mode). One Go binary, SQLite or PostgreSQL for storage, Redis optional (Enterprise).

## Assets

| Asset | Why it matters | Where it lives |
|---|---|---|
| Upstream provider API keys | Spend money and grant access to your provider accounts | Database, encrypted with AES-256-GCM using a key derived from `VOIDLLM_ENCRYPTION_KEY` |
| VoidLLM API keys (`vl_uk_`, `vl_tk_`, `vl_sa_`, session keys) | Grant proxy and admin access | Database, only as HMAC-SHA256 hashes. The plaintext is shown once at creation |
| `VOIDLLM_ENCRYPTION_KEY` | Decrypts upstream keys and derives the key-hash secret | Environment or secret store of the operator |
| User passwords | Admin UI login | Database, bcrypt hashes |
| Prompts and responses | Possibly confidential or personal data | In process memory while streaming. By design not stored or logged |
| Usage metadata | Who used which model, token counts, cost | Database |
| MCP server credentials and per-user OAuth tokens | Access to external tools and user data | Database, encrypted |
| License key | Enables paid features | Config, environment, database |
| Admin and audit data | Configuration integrity, accountability | Database; audit log is Enterprise |

## Trust boundaries

```
 Clients (apps, SDKs, agents)        Browsers (admin UI)
        |  API key                          |  session / SSO
        v                                   v
 +-----------------------------------------------------+
 |                VoidLLM process                      |
 |  auth + RBAC + limits -> router -> provider adapters|
 |  admin API   MCP gateway   Code Mode sandbox (WASM) |
 +--------+-------------------+-------------+----------+
          |                   |             |
          v                   v             v
   Model providers       MCP servers    Database (and Redis)
   (upstream trust)      (upstream)     (operator-trusted)
```

| Boundary | Who is trusted | What crosses it |
|---|---|---|
| Client to proxy | Nobody until the API key is validated | API key, request body. The proxy reads the `model` field for routing and passes the rest through; provider adapters and optional features such as PII pseudonymization transform the body where configured |
| Browser to admin API | Nobody until login or SSO | Session key, admin requests |
| Proxy to model provider | The provider is trusted with the prompt, by your choice | Prompt, provider credential |
| Proxy to MCP server | The server is trusted with the tool call arguments and its credential | Tool calls and results |
| Code Mode script to host | The script is untrusted code written by the key holder | Tool calls through a host function |
| Proxy to database | The database and its storage are trusted | Metadata, encrypted secrets |
| Operator to host | The operator controls environment, config, network and storage | `VOIDLLM_ENCRYPTION_KEY`, config |
| VoidLLM to VoidMind | Limited, see [Network Egress](network-egress.md) | License heartbeat (with a license), update check |

## Threats and countermeasures

| Threat | Countermeasure | Residual risk |
|---|---|---|
| Stolen or guessed API key | Keys are random, shown once, stored only as HMAC-SHA256 hashes. Rotation with a 24-hour grace period. Per-key limits and budgets bound the damage | A leaked key works until it is revoked or rotated |
| Brute-force login | Per-IP rate limit and per-account lockout (10 attempts per IP per minute, 15-minute lockout after 5 consecutive failures per email), bcrypt hashing. Sessions expire after 24 hours | Login throttling is per process and is not shared through Redis, so it is per instance even with Redis configured |
| Privilege escalation across org or team | RBAC enforced in route middleware and again in handlers, most-restrictive-wins limits. See [RBAC](rbac.md) | Authorization bugs are possible. Several have been found and fixed; see the advisories in [Supply Chain Security](supply-chain.md) |
| Exposure of upstream keys from a database leak | AES-256-GCM encryption at rest | An attacker with the database and the encryption key can decrypt. Protect the key separately |
| Prompt or response leakage through logs or storage | No code path stores content. Logs and usage events carry metadata only | Content is in process memory while streaming. Provider-side retention is outside VoidLLM. A host-level memory dump would expose it |
| SSRF through user-supplied URLs (MCP servers, alert destinations, per-organization SSO issuer check) | Dial-time guard refusing private, loopback, link-local and cloud metadata addresses, redirects not followed. These destinations connect directly and ignore the proxy environment variables unless `settings.network.proxy_guarded_destinations` is enabled, because a proxy resolves the target itself and the connected address could not be verified; with the opt-in, the target is resolved and checked before the request is sent, and DNS rebinding through the proxy remains possible. Internal destinations can be allowed individually with `settings.network.allowed_private_hosts`; the metadata address never. The global SSO issuer discovery at startup uses the standard HTTP client without this guard; that issuer is set by the operator in the config file, not by users | Model provider `base_url` values may point to private addresses on purpose, because self-hosted providers such as vLLM run on private networks. They are set by administrators, so treat the permission to configure models as highly privileged. `settings.mcp.allow_private_urls` weakens the MCP guard on purpose; prefer `allowed_private_hosts` |
| DNS rebinding against MCP endpoints | Origin header validation on MCP endpoints | Clients that send no `Origin` header are not affected by the check |
| Header injection and credential forwarding to the wrong place | Header forwarding by allowlist, `Authorization` rewritten per provider | Custom providers receive what the adapter forwards |
| Tampered release artifacts | Signed container images, SLSA provenance, SBOM. See [Supply Chain Security](supply-chain.md) | Verification is the operator's responsibility |
| Vulnerable dependencies | Dependabot, govulncheck and npm audit in CI, CodeQL, OpenSSF Scorecard | A vulnerability can exist between disclosure and release |
| Abuse through rate limit bypass | Limits per org, team, user and key | Without Redis, counters are per process, see below |
| Malicious or buggy MCP server | Per-server access control, tool blocklists, SSRF guard, response size limits | A server you register is trusted with the data you send to it |
| Malicious Code Mode script | WASM sandbox, no network, time limit, call limit, empty read-only filesystem | See the limits below |
| Misuse of the bootstrap admin key | `VOIDLLM_ADMIN_KEY` only triggers bootstrap. The real key is printed once on first start | The printed credentials must be stored safely by the operator |
| Insider with admin rights | Audit log of admin actions (Enterprise) | Without the license no new entries are recorded. Entries are queued in memory before they are written and can be lost on a full queue, a failed database write or a crash |

## Known limits

These are the limits we know about and state openly.

### Code Mode sandbox

Code Mode runs JavaScript written by the key holder in a WASM runtime. The full list is in [Code Mode](../mcp/code-mode.md#sandbox-restrictions). In short:

- **Memory is not capped as a total.** The configured limit applies to each single allocation. A single execution has been measured in internal testing (December 2026) at up to about 1.7 GB within 200 ms before the time limit ended it. Enable Code Mode only for keys you trust and size the host and the pool accordingly.
- **The block on the engine's host modules is a source filter, not a boundary.** The engine's built-in modules cannot be switched off. VoidLLM refuses code containing a dynamic `import(` call and removes `eval` and the `Function` constructors. This is an additional hurdle.
- **A disconnected client does not stop a running execution.** It ends at the time limit.
- Tool calls in progress stop at the time limit only if the upstream call honors the execution context.

Consequence: treat Code Mode as a convenience for trusted users, not as a boundary against hostile code.

### Single instance without Redis

Rate limits, token budgets and caches are held in memory per process. Running several instances without Redis enforces limits per instance, so the effective limit is multiplied by the number of instances. Redis-backed shared limits require an Enterprise license (VoidLLM logs a warning and runs single-instance without it). Run one instance unless you have Redis and the license. Limit changes made on one instance reach the others only through Redis or the periodic key refresh.

### Other limits

- **Key loss:** changing or losing `VOIDLLM_ENCRYPTION_KEY` invalidates all stored upstream keys and all API key hashes.
- **Storage is not encrypted by VoidLLM as a whole.** Only secrets (upstream keys, MCP credentials) are encrypted at the field level. Use disk or database encryption if you need it at rest for everything else.
- **TLS:** VoidLLM can serve TLS on the admin port. For the proxy port, terminate TLS at a reverse proxy. See [Hardening](hardening.md).
- **Development mode** (`--dev`, `VOIDLLM_DEV`) enables permissive CORS, debug logging and pprof on localhost. It is not for production.
- **PII pseudonymization** is opt-in and beta. It does not protect everything. See [PII Pseudonymization](pii.md).
- **Enterprise features at startup:** audit logs, SSO, OpenTelemetry and Redis are enabled based on the license at startup. After a license expires, they stay active until the next restart.
- **No external penetration test or formal certification** has been performed. See the [questionnaire answers](../enterprise/security-questionnaire.md).

## Out of scope

Security of the host operating system, the container runtime, the network, the database server, your reverse proxy, your identity provider, and the model providers. These are the operator's responsibility.

## Reporting

Report suspected vulnerabilities as described in [SECURITY.md](https://github.com/voidmind-io/voidllm/blob/main/SECURITY.md).
