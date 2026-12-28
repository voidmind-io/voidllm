---
title: "CRA Readiness"
description: "EU Cyber Resilience Act readiness for VoidLLM: what is in place, what is not, and the user information required by Annex II"
section: security
order: 7
---

# CRA Readiness

This page describes how VoidLLM relates to the EU Cyber Resilience Act (Regulation (EU) 2024/2847, "CRA"). It states what VoidLLM does today against the CRA's essential cybersecurity requirements and where gaps remain.

**This is a readiness statement, not a declaration of conformity.** VoidMind has not issued an EU declaration of conformity or applied a CE marking for VoidLLM, and nothing here claims conformity. The assessment below is the owner's understanding of the regulation. It is not legal advice, and we recommend a legal review for your own situation.

## Why the CRA is relevant

VoidLLM is software with a commercial offering (paid plans, with part of the source under a commercial license), so the owner's understanding is that VoidMind is a manufacturer under the CRA. Key dates as we understand them:

| Date | What applies |
|---|---|
| 11 September 2026 | Reporting obligations for manufacturers: actively exploited vulnerabilities and severe incidents |
| 11 December 2027 | Full application of the CRA, including the essential requirements and conformity assessment |

Reporting timeline we follow for an actively exploited vulnerability or a severe incident with impact on product security: an early warning within 24 hours of becoming aware, a notification within 72 hours, and a final report 14 days after a corrective measure is available (for vulnerabilities) or within one month (for incidents). Reports go through the single reporting platform operated by ENISA to the CSIRT designated as coordinator, which in Germany is the BSI. An internal reporting procedure is prepared for this.

## Manufacturer and contact (Annex II)

Manufacturer: VoidMind, Christian Romeni, Holzwasen 11, 73087 Bad Boll, Germany

Contact: hello@voidmind.io (general), security@voidmind.io (vulnerabilities)

| | |
|---|---|
| Product | VoidLLM (the `voidllm` binary, container image and Helm chart) |
| Single point of contact for vulnerabilities | security@voidmind.io, or [GitHub private vulnerability reporting](https://github.com/voidmind-io/voidllm/security/advisories/new) |
| Licensing and commercial contact | licensing@voidmind.io |
| Disclosure policy | [SECURITY.md](https://github.com/voidmind-io/voidllm/blob/main/SECURITY.md) |
| Where to find the product | [voidllm.ai](https://voidllm.ai), [github.com/voidmind-io/voidllm](https://github.com/voidmind-io/voidllm) |

## Intended purpose (Annex II)

VoidLLM is a self-hosted proxy between applications and LLM providers. It authenticates API keys, enforces organization, team, user and key access control, rate limits and budgets, routes requests to the configured model providers, records usage metadata, and offers an MCP gateway. It is operated by the customer on their own infrastructure, on a network they control, behind their own TLS termination and identity provider if required.

Reasonably foreseeable conditions and known limits that affect security are in the [Threat Model](threat-model.md) and [Hardening](hardening.md). Operators should read both before exposing VoidLLM to untrusted networks.

It does not store or log prompt or response content ([Privacy Architecture](privacy.md)). What it sends to the outside is listed in [Network Egress](network-egress.md).

## Support statement (Annex II)

- Security fixes are delivered in the **latest release**, free for everyone, with or without a paid license.
- Published releases stay available.
- Updates are installed by the operator. VoidLLM checks GitHub once a day for a newer release and shows it in the admin UI. It never updates itself.
- There is **no binding multi-year support period** for older versions yet. This is an open point; see "Open points" below.
- **If VoidLLM is discontinued:** at least 6 months' notice, a final security release, published releases stay downloadable, and the source stays available. The core is under the [Apache License 2.0](https://github.com/voidmind-io/voidllm/blob/main/LICENSE), the files of the [VoidLLM Enterprise License](https://github.com/voidmind-io/voidllm/blob/main/LICENSE-ENTERPRISE) stay under that license. Releases published under the Business Source License 1.1 keep it, including the change to the Apache License 2.0 four years after each of them. Manufacturers that cease operations must inform the competent authorities and users; we will do so.

## How to install updates (Annex II)

| Deployment | Update procedure |
|---|---|
| Docker | Pull the new image tag (`ghcr.io/voidmind-io/voidllm`), verify its signature as in [Supply Chain Security](supply-chain.md), restart the container. See [Docker](../deployment/docker.md) |
| Kubernetes | Upgrade the Helm release to the new chart version. See [Kubernetes](../deployment/kubernetes.md) |
| Binary | Download the new archive from the GitHub release, replace the binary, restart. See [Binary](../deployment/binary.md) |

Database migrations are embedded in the binary and run at startup. Take a database backup before updating. Release contents, including security fixes, are listed in the [changelog](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md), and fixed vulnerabilities are published as [security advisories](https://github.com/voidmind-io/voidllm/security/advisories).

## Software bill of materials

Each container image carries a BuildKit SBOM and provenance attestation inside the image index, signed together with the image. See [Supply Chain Security](supply-chain.md) for what each release publishes, the formats, and how to verify and inspect them.

## Mapping to Annex I, part I (product requirements)

Status values: **in place** means implemented and verifiable in the code or release process; **partly** means implemented with limits that we state; **not done** means not provided.

| Requirement | Status | What VoidLLM does |
|---|---|---|
| Designed, developed and produced to ensure an appropriate level of cybersecurity based on risks | Partly | A [threat model](threat-model.md) exists and security-sensitive code (auth, proxy, keys, encryption) gets a dedicated security review before release. No external audit |
| Placed on the market without known exploitable vulnerabilities | Partly | `govulncheck`, `npm audit` for production dependencies, CodeQL and Dependabot run in CI or on a schedule; the required checks must pass before merge. A vulnerability can still be present between disclosure and release |
| Secure by default configuration, with the option to reset to the original state | Partly | No default credentials: the first start generates a random admin password and key and prints them once. The encryption key is mandatory. Container runs as non-root with a read-only root filesystem and dropped capabilities in the Helm chart. Some protections depend on operator choices such as TLS termination. See [Hardening](hardening.md) |
| Security updates, including automatic updates as default with an opt-out where applicable | Partly | Security updates are delivered as new releases. There is no automatic installation. The update check only notifies. Because VoidLLM is operated by the customer on their infrastructure, the operator decides when to update |
| Protection from unauthorized access (authentication, identity and access management) | In place | API keys stored as HMAC-SHA256 hashes, bcrypt passwords, login throttling, 24-hour sessions, role-based access control at four levels, SSO/OIDC (Enterprise). See [RBAC](rbac.md) |
| Confidentiality of data (encryption of stored and transmitted data) | Partly | Upstream and MCP credentials are encrypted with AES-256-GCM. TLS is supported on the admin port and expected at a reverse proxy for the proxy port. The database as a whole is not encrypted by VoidLLM |
| Integrity of data and commands | In place | Parameterized SQL, header allowlists, signed releases, signed alert webhooks, signed license keys (Ed25519) |
| Data minimization | In place | By design, prompts and responses are not stored or logged. Usage events hold metadata only. See [Privacy Architecture](privacy.md) |
| Availability and resilience, including against denial of service | Partly | Rate limits and budgets, request and response body limits, circuit breakers, health checks, graceful shutdown. Without Redis, limits are per process |
| Minimize negative impact on other devices or networks | In place | Dial-time SSRF guards on MCP, alert and per-organization SSO URLs, no redirect following on outbound clients, bounded timeouts |
| Limit attack surfaces, including external interfaces | Partly | Admin port can be separated from the proxy port. Network egress is documented and limited. The attack surface of Code Mode is documented as a known limit |
| Reduce the impact of an incident (exploitation mitigation) | Partly | Non-root, capabilities dropped, per-key limits, key revocation and rotation. Code Mode memory use is not capped in total |
| Security logging and monitoring of internal activity, with opt-out | Partly | Structured logs and Prometheus metrics. An audit log of administrative actions is available with an Enterprise license |
| Secure removal of data and transfer to another system | Partly | Retention settings delete old usage and audit rows. Usage export as CSV or JSON. Deletion is soft-delete for most records |

## Mapping to Annex I, part II (vulnerability handling)

| Requirement | Status | What VoidLLM does |
|---|---|---|
| Identify and document vulnerabilities and components, including a software bill of materials | Partly | Go module and npm lock files, BuildKit SBOM in each image since 0.0.32, Dependabot. See [Supply Chain Security](supply-chain.md) for current SBOM artifacts |
| Address and remediate vulnerabilities without delay, with security updates | In place | Fixes ship in a new release; see the response timeline in SECURITY.md |
| Apply effective and regular tests and reviews | Partly | Unit and integration tests with the race detector, linting, static analysis, dependency scanning in CI. No external penetration test |
| Publicly disclose fixed vulnerabilities once a security update is available | In place | GitHub security advisories, listed in [Supply Chain Security](supply-chain.md) |
| Enforce a coordinated vulnerability disclosure policy | In place | [SECURITY.md](https://github.com/voidmind-io/voidllm/blob/main/SECURITY.md) |
| Facilitate sharing of vulnerability information, with a contact address | In place | security@voidmind.io and GitHub private vulnerability reporting |
| Mechanisms for secure distribution of updates | In place | Container images signed with cosign (keyless), SLSA provenance. Other artifacts are covered as described in [Supply Chain Security](supply-chain.md) |
| Security updates free of charge, with advisory messages | In place | Free for everyone. Release notes and advisories describe the fix. The admin UI shows when a newer release exists |

## Technical documentation and risk assessment

The CRA requires technical documentation (Annex VII) and a cybersecurity risk assessment. VoidMind keeps these internally, built on the [Threat Model](threat-model.md), the [Supply Chain Security](supply-chain.md) page, the repository and the CI configuration. They are not published, and can be provided to market surveillance authorities on request as the regulation provides.

## Open points

We list these openly instead of claiming more than we have:

- **Support period.** The CRA expects a support period that reflects the expected use time of the product, with a minimum of five years unless the product is expected to be used for less. VoidMind has not yet committed to a binding multi-year support period for older versions. It is to be decided before the full application date of 11 December 2027.
- **Product classification.** Whether VoidLLM falls into the default category or an Annex III class is being assessed and should be checked with legal advice. We make no claim either way.
- **Conformity assessment and declaration of conformity.** Not yet performed.
- **External testing.** No external penetration test or certification has been performed.

## Related documents

- [SECURITY.md](https://github.com/voidmind-io/voidllm/blob/main/SECURITY.md) - reporting and support policy
- [Threat Model](threat-model.md)
- [Network Egress](network-egress.md)
- [Supply Chain Security](supply-chain.md)
- [Security questionnaire answers](../enterprise/security-questionnaire.md)
