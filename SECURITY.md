# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in VoidLLM, **please do not open a public issue.**

Report it privately through either channel:

- **GitHub private vulnerability reporting:** [Report a vulnerability](https://github.com/voidmind-io/voidllm/security/advisories/new)
- **Email:** security@voidmind.io, subject `[VoidLLM Security] <brief description>`

Include:
- Description of the vulnerability
- Steps to reproduce
- Potential impact
- Affected version (shown by `GET /healthz`)
- Suggested fix (if any)

## Response Timeline

- **Acknowledgment:** within 48 hours
- **Initial assessment:** within 5 business days
- **Fix timeline:** depends on severity, typically within 14 days for critical issues

## Supported Versions

Security fixes are always delivered in the **latest release**. To receive a fix, upgrade to the newest release. Security fixes are free for everyone, with or without a paid license.

Published releases stay available (container images, binaries, source tags).

See the [changelog](CHANGELOG.md) for what each release contains and [Supply Chain Security](docs/security/supply-chain.md) for how to verify a release.

## Coordinated Disclosure

- Please report privately first and give us the chance to fix the issue before you publish details.
- The embargo is **up to 90 days** from the report. We aim to agree on a disclosure date with the reporter and to publish earlier when a fix is released earlier.
- Valid reports are credited in the published advisory and release notes if the reporter wishes.
- We do not offer a bug bounty or monetary rewards.

## Advisories and CVEs

Confirmed vulnerabilities are published as [GitHub Security Advisories](https://github.com/voidmind-io/voidllm/security/advisories) (GHSA identifiers) with the fixed version. Where a CVE identifier is appropriate, it is requested through GitHub and added to the advisory.

## EU Cyber Resilience Act

VoidLLM has paid plans, so the owner's understanding is that the manufacturer obligations of the EU Cyber Resilience Act (CRA) apply to it. The single point of contact for vulnerability reports and for authorities is **security@voidmind.io**. See [CRA Readiness](docs/security/cra.md) for what VoidLLM does today and what it does not claim.

## Scope

The following are in scope:
- Authentication bypass (API key validation, RBAC enforcement)
- Authorization issues (cross-org/cross-team data access)
- SQL injection
- SSRF via upstream URL manipulation
- Header injection or leakage
- Encryption key handling (AES-256-GCM, HMAC-SHA256)
- Information disclosure (secrets in logs, error messages, responses)
- Rate limit bypass

The following are out of scope:
- Vulnerabilities in upstream LLM providers
- Denial of service via legitimate high traffic
- Social engineering

Limits that are already documented, such as the Code Mode sandbox limits in [Code Mode](docs/mcp/code-mode.md#sandbox-restrictions), are known and listed in the [threat model](docs/security/threat-model.md).

## Support and Exit Statement

- Security fixes ship in the latest release, free for everyone (see Supported Versions).
- Published releases stay available.
- If VoidLLM is discontinued, we will give **at least 6 months' notice**, publish a **final security release**, keep all published releases downloadable, and keep the source available. The core is under the [Apache License 2.0](LICENSE), the files of the [VoidLLM Enterprise License](LICENSE-ENTERPRISE) stay under that license. Releases published under the Business Source License 1.1 keep it, including the change to the Apache License 2.0 four years after each of them.
- Authorities and users will be informed as the CRA requires of manufacturers that cease operations.

There is currently no binding multi-year support period for older versions. If one is introduced, it will be stated here.

## Supply Chain

Release images are signed with cosign (keyless). See [Supply Chain Security](docs/security/supply-chain.md) for verification steps, SBOM and provenance, and the list of published advisories.

## More Security Documentation

- [Network egress](docs/security/network-egress.md) - every outbound connection VoidLLM can make
- [Threat model](docs/security/threat-model.md) - assets, trust boundaries, threats and known limits
- [CRA readiness](docs/security/cra.md)
- [Security questionnaire answers](docs/enterprise/security-questionnaire.md)
- [Privacy architecture](docs/security/privacy.md) and [hardening](docs/security/hardening.md)

## Security Design Principles

VoidLLM follows these security principles by design:

- **Zero-knowledge proxy** - no prompt or response content is ever stored or logged
- **Defense in depth** - RBAC enforced at both route middleware and handler level
- **Allowlist, not blocklist** - header forwarding uses explicit allowlists
- **Keyed hashing for API keys** - keys are hashed with HMAC-SHA256 under a server-side secret and looked up in an in-memory cache, so request-supplied input cannot be used to probe the stored values by timing
- **No redirect following** - prevents SSRF via HTTP redirects
- **Encryption at rest** - upstream API keys encrypted with AES-256-GCM
