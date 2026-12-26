---
title: "Security Questionnaire Answers"
description: "Pre-written answers for procurement and security questionnaires, limited to what the code and release process support"
section: enterprise
order: 6
---

# Security Questionnaire Answers

These answers cover the questions that procurement and security reviews usually ask about VoidLLM. Every answer is limited to what the code, the CI configuration and the release process support. Where VoidLLM does not do something, the answer says so. Links lead to the detailed pages.

VoidLLM is self-hosted software. You run it on your own infrastructure, so many controls (physical security, backups, host hardening, network segmentation) are yours. This page covers what the software and its publisher provide.

## Company and product

| Question | Answer |
|---|---|
| Who publishes the product? | VoidMind. The copyright holder named in the [NOTICE](https://github.com/voidmind-io/voidllm/blob/main/NOTICE) file is Christian Romeni (VoidMind) |
| Deployment model | Self-hosted: Docker, Kubernetes (Helm chart) or a single binary. There is no VoidMind-hosted service for VoidLLM itself |
| License | Open core. The core is under the [Apache License 2.0](https://github.com/voidmind-io/voidllm/blob/main/LICENSE); the license check and code of the paid features are under the [VoidLLM Enterprise License](https://github.com/voidmind-io/voidllm/blob/main/LICENSE-ENTERPRISE), and using the features and limits that need a license key in production requires a subscription, a trial or another written agreement, and is also covered while VoidLLM still accepts a license key that was issued to you (section 3 of that license). Hosting VoidLLM for others with the features available without a key is allowed; offering those that need a key as a hosted or managed service needs the written agreement of VoidMind. Versions published under the Business Source License 1.1 stay under it |
| Source code | Available at [github.com/voidmind-io/voidllm](https://github.com/voidmind-io/voidllm) |
| Security contact | security@voidmind.io or GitHub private vulnerability reporting. See [SECURITY.md](https://github.com/voidmind-io/voidllm/blob/main/SECURITY.md) |

## Data processing and privacy

| Question | Answer |
|---|---|
| Does the vendor have access to our data? | No. The software runs in your environment. VoidMind receives only what is listed in [Network Egress](../security/network-egress.md): with a license, the license key and a random instance ID once per day; the product itself sends nothing for a trial request (the License page only links to the trial form on voidllm.ai, with the instance ID in the link); from every release build, a version check goes to `api.github.com` (not to VoidMind) 5 minutes after start and every 24 hours, with no license data. It has no config switch yet; block it at the firewall if needed |
| Are prompts and responses stored or logged? | No. There is no code path that stores them, and it is not configurable. They pass through process memory while streaming. See [Privacy Architecture](../security/privacy.md) |
| What is stored? | API key hashes, encrypted upstream credentials, user accounts (email, display name, password hash), usage events (who, when, model, token counts, cost, duration), MCP tool call logs (server, tool name, duration, status), and audit logs with an Enterprise license |
| Where is data stored? | In the database you operate (SQLite or PostgreSQL) in the region you choose |
| Does data go to model providers? | Yes, the prompt goes to the provider you configure, because that is the purpose of the proxy. Your agreement with the provider governs that. Optional [PII pseudonymization](../security/pii.md) can replace identifiers first (opt-in, beta) |
| Retention and deletion | Usage events, audit logs and budget alert history can be deleted automatically after a configured age (`settings.retention`). Usage can be exported as CSV or JSON. Most records are soft-deleted |
| GDPR | VoidLLM is designed to support GDPR compliance by data minimization. You, the deployer, are the controller of the usage metadata. Whether your deployment is compliant depends on how you operate it. We do not claim compliance on your behalf |
| Is the update check optional? | Yes. `settings.update_check: false` (or `VOIDLLM_SETTINGS_UPDATE_CHECK=false`) stops it; no request to api.github.com is made then. Enabled by default |
| Can it run behind an outbound proxy? | Yes. `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` apply to provider, health, license, update and price-catalog traffic. MCP, alert and SSO destinations connect directly by default so the SSRF check sees the real destination; routing them through the proxy is an opt-in (`settings.network.proxy_guarded_destinations`) with a documented residual DNS-rebinding risk |
| SSRF protection | Outbound requests to MCP servers, alert destinations and per-organization SSO are blocked from reaching loopback, private, link-local and cloud metadata addresses, checked at connection time. Specific internal destinations can be allowed with `settings.network.allowed_private_hosts`; the metadata address cannot be allowed. Redirects are not followed |
| Does it send telemetry or analytics? | No analytics or crash reporting. The ONNX Runtime library of the optional name detection helper contains Microsoft's telemetry, which the helper switches off before loading it (pre-releases 1.0.0-alpha.1 to alpha.7 did not, see [NER detection helper](../pii-ner.md#security-boundary)). See [Network Egress](../security/network-egress.md) for the complete list of outbound connections |

## Encryption

| Question | Answer |
|---|---|
| Encryption at rest | Upstream provider API keys, MCP server credentials and stored OAuth tokens are encrypted with AES-256-GCM. API keys are stored only as HMAC-SHA256 hashes, passwords as bcrypt hashes. The database as a whole is not encrypted by VoidLLM; use storage or database encryption for that |
| Key management | `VOIDLLM_ENCRYPTION_KEY` is provided by you through the environment or your secret store. The HMAC secret is derived from it (HKDF). Changing it invalidates stored upstream keys and key hashes |
| Encryption in transit | TLS can be enabled on the admin port. The proxy port is expected to be behind your TLS terminating reverse proxy or ingress. Outbound connections to providers use the scheme of the configured URL. See [Hardening](../security/hardening.md) |

## Authentication and SSO

| Question | Answer |
|---|---|
| How do API clients authenticate? | Bearer API keys (`vl_uk_`, `vl_tk_`, `vl_sa_` prefixes). Plaintext keys are shown once |
| How do users log in? | Local email and password (bcrypt), or SSO/OIDC with an Enterprise license. Sessions expire after 24 hours |
| Brute-force protection | Per-IP request limit and per-account lockout on login (see [Threat Model](../security/threat-model.md)) |
| Multi-factor authentication | VoidLLM does not implement MFA for local accounts. Use SSO with your identity provider's MFA |
| SSO | OIDC (Google, Azure AD, Okta, Keycloak, any compliant provider), per-organization identity providers, auto-provisioning by email domain, group sync. Enterprise license. See [SSO / OIDC](sso.md). SAML and SCIM are not provided |
| Default credentials | None. The first start generates a random admin password and API key and prints them once |

## Authorization (RBAC)

| Question | Answer |
|---|---|
| Access model | Organization, team, user, key hierarchy with four roles: `system_admin`, `org_admin`, `team_admin`, `member`. Enforced in route middleware and again in handlers. See [RBAC](../security/rbac.md) |
| Model and tool access | Model allowlists at org, team and key level, most restrictive wins. An empty allowlist at a level means all models are allowed at that level. MCP server access is closed by default at organization level |
| Limits | Rate limits, token budgets and cost budgets at org, team, user and key level, most restrictive wins. Single-instance limits apply without Redis, see [Threat Model](../security/threat-model.md) |

## Logging, audit and monitoring

| Question | Answer |
|---|---|
| Application logs | Structured JSON logs (slog). Known secret fields are redacted by design. The logging code does not write prompt or response content. Network errors of the update check and the license heartbeat are logged as a fixed category, without addresses |
| Audit log | Successful state-changing administrative actions (POST, PUT, PATCH, DELETE with a 2xx result) with actor, resource, action and time. Reads and rejected or failed attempts are not recorded. Enterprise license. See [Audit Logs](audit.md) |
| Usage records | Per request metadata: who, which model, tokens, cost, duration, time to first token |
| Metrics | Prometheus metrics at `/metrics` |
| Tracing | OpenTelemetry (OTLP/gRPC) export with an Enterprise license. See [OpenTelemetry](otel.md) |

## Vulnerability and patch management

| Question | Answer |
|---|---|
| Disclosure policy | [SECURITY.md](https://github.com/voidmind-io/voidllm/blob/main/SECURITY.md): private reporting, acknowledgment within 48 hours, initial assessment within 5 business days, typically 14 days for critical fixes, embargo up to 90 days |
| How are fixes delivered? | In the latest release, free for everyone. Published releases remain available. Older versions are not patched; upgrade to the latest release. What stays stable from 1.0 is described in [Versioning and Stability](../versioning.md) |
| Advisories | GitHub Security Advisories, listed in [Supply Chain Security](../security/supply-chain.md) |
| Dependency scanning | Dependabot (Go, npm, GitHub Actions, Docker base image), `govulncheck`, `npm audit` for production dependencies, CodeQL, OpenSSF Scorecard |
| Penetration test | No external penetration test has been performed. Security-sensitive changes receive an internal security review |
| Certifications | None. VoidMind does not hold SOC 2, ISO 27001 or similar certifications for VoidLLM |
| Bug bounty | None. Reporters are credited if they wish |

## Secure development and release

| Question | Answer |
|---|---|
| Source control and review | Changes land through pull requests on the `main` branch. Branch protection requires the CI checks `test`, `ui`, `go-vulns`, `npm-audit` and `lint` to pass. A second human approval is not enforced by branch protection. Changes are reviewed before merge; security-sensitive areas (authentication, proxy, keys, encryption) get a dedicated security review |
| CI gates | `go build`, `go vet`, `go test -race`, linting, UI type check, lint and tests, `govulncheck`, `npm audit` |
| Static analysis | CodeQL for Go and JavaScript/TypeScript, golangci-lint |
| Pinned dependencies | GitHub Actions pinned to commit SHAs (the SLSA generator is pinned by tag), base images pinned by digest, lock files for Go and npm |
| Release integrity | Container images signed with cosign (keyless), SLSA provenance, BuildKit SBOM. See [Supply Chain Security](../security/supply-chain.md) for the artifacts of each release and how to verify them |
| SBOM | Included in every container image since 0.0.32. See [Supply Chain Security](../security/supply-chain.md) |
| CRA | See [CRA Readiness](../security/cra.md). It is a readiness statement, not a declaration of conformity |

## Sub-processors

| Question | Answer |
|---|---|
| Sub-processors for the self-hosted software | None. VoidMind does not process your data when you self-host. Your chosen model providers, MCP servers, identity provider and infrastructure providers are your processors |
| Sub-processors for the license portal (voidllm.ai, license server, billing) | Cloudflare (hosting and edge), Stripe (payments), Resend (transactional email), and Telegram for internal operational notices, which contain only a domain name |
| What does the license server receive? | The license key and a random instance ID with the daily heartbeat, and, for a trial requested through the website form, the email, optional company name, consent choices and instance ID. See [Network Egress](../security/network-egress.md) |

## Availability and resilience

| Question | Answer |
|---|---|
| High availability | One instance per database without Redis. Multi-instance operation with shared limits requires an Enterprise license and Redis. See [Kubernetes](../deployment/kubernetes.md) |
| Behavior when the license server is unreachable | VoidLLM continues with the last known license state. It does not stop working because of a license problem. See [License Activation](license.md) |
| Backups | The operator's responsibility. SQLite file backup or `pg_dump`. See [Database](../deployment/database.md) |
| Graceful shutdown | Yes, in-flight requests are drained |
| Support SLA | Pro: priority email, 48 hours. Enterprise: dedicated Slack channel, 24 hours. See [Pricing](pricing.md). Security fixes are not restricted to paying customers |

## Incident response

| Question | Answer |
|---|---|
| How do we report an incident to you? | security@voidmind.io |
| How will you notify us? | Fixed vulnerabilities are published as GitHub Security Advisories and in the release notes. VoidMind does not operate your instance and cannot see your incidents |
| Regulatory reporting | VoidMind prepares to meet the CRA reporting duties for actively exploited vulnerabilities and severe incidents in its products. See [CRA Readiness](../security/cra.md) |

## Known limits you should weigh

- Code Mode runs untrusted code with documented limits, including no total memory cap. See [Code Mode](../mcp/code-mode.md#sandbox-restrictions).
- Without Redis (Enterprise), rate limits and budgets are per process.
- Release builds check `api.github.com` for updates (5 minutes after start, then every 24 hours; no license data is sent). It can be disabled with `settings.update_check: false`; the default is enabled.
- No external penetration test, no SOC 2, no ISO 27001.

See the [Threat Model](../security/threat-model.md) for the full list.
