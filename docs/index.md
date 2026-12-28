---
title: "Documentation"
description: "VoidLLM documentation home - guides, reference, and API docs"
section: root
order: 0
---
# VoidLLM Documentation

Privacy-first LLM proxy and AI gateway. Self-hosted, single binary, under 2 ms proxy overhead without the PII filter.

## Getting Started

- [Quick Start](getting-started.md) - from `docker run` to first proxied request
- [Configuration Reference](configuration.md) - all YAML settings with examples
- [Versioning and Stability](versioning.md) - what stays stable from 1.0, beta features, fixes

## Deployment

- [Binary](deployment/binary.md) - standalone binary, Linux/macOS/Windows
- [Docker](deployment/docker.md) - Docker and Docker Compose
- [Kubernetes](deployment/kubernetes.md) - Helm chart, Istio, health probes
- [Reverse Proxy](deployment/reverse-proxy.md) - Nginx, Caddy, Traefik
- [Database](deployment/database.md) - SQLite, PostgreSQL, migration, backup and restore
- [Upgrading to 1.0](deployment/upgrading.md) - for every 0.0.x installation
- [Open WebUI](deployment/open-webui.md) - Open WebUI + Ollama behind VoidLLM, per-team keys and budgets

## Guides

- [Coding Agents for Teams](guides/coding-agents.md) - one key per developer, budgets per team, Claude Code and Codex CLI through the proxy
- [Budget Alerts](guides/budget-alerts.md) - notify Slack, Teams or a webhook when a budget reaches 80 or 100 percent
- [Set Up VoidLLM with an AI Agent](guides/agent-setup.md) - let Claude Code, Codex or another agent configure models, prices, teams and keys through the Admin API

## Models

- [Provider Setup](models/providers.md) - OpenAI, Anthropic, Azure, Gemini, Vertex AI, AWS Bedrock, Ollama, vLLM, custom
- [Load Balancing](models/load-balancing.md) - strategies, failover, circuit breakers
- [Aliases](models/aliases.md) - logical names for models (per org/team)
- [Suggested List Prices](models/pricing.md) - official list prices from models.dev, applied by an admin

## MCP Gateway

- [Overview](mcp/overview.md) - what is MCP, why a gateway
- [Server Setup](mcp/servers.md) - register servers, access control, auth
- [Code Mode](mcp/code-mode.md) - WASM-sandboxed multi-tool orchestration
- [IDE Integration](mcp/ide-integration.md) - Claude Code, Cursor, Windsurf

## Security

- [RBAC](security/rbac.md) - roles, permissions, access control hierarchy
- [Privacy](security/privacy.md) - zero-knowledge architecture, GDPR
- [PII Pseudonymization](security/pii.md) - opt-in identifier pseudonymization and name detection (beta)
- [Hardening](security/hardening.md) - security checklist, TLS, network policies
- [Supply Chain](security/supply-chain.md) - image signatures, SBOM, provenance, disclosure
- [Network Egress](security/network-egress.md) - every outbound connection, what is sent, how to disable it
- [Threat Model](security/threat-model.md) - assets, trust boundaries, threats, known limits
- [CRA Readiness](security/cra.md) - EU Cyber Resilience Act readiness and user information

## Enterprise

- [License](enterprise/license.md) - activation, verification, graceful degradation
- [SSO / OIDC](enterprise/sso.md) - Google, Azure AD, any OIDC provider
- [Audit Logs](enterprise/audit.md) - admin action logging
- [OpenTelemetry](enterprise/otel.md) - distributed tracing
- [Pricing](enterprise/pricing.md) - Community, Pro, Enterprise, Enterprise Plus, 30-day trial
- [Security Questionnaire Answers](enterprise/security-questionnaire.md) - pre-written answers for procurement and security reviews

## API

- [Overview](api/overview.md) - authentication, endpoints, error codes
- [OpenAPI Spec](api/swagger.yaml) - full API specification

## Resources

- [Troubleshooting](troubleshooting.md) - common issues and solutions
- [Blog](https://voidllm.ai/blog) - architecture deep-dives, benchmarks, guides
- [FAQ](https://voidllm.ai/faq) - frequently asked questions
- [GitHub](https://github.com/voidmind-io/voidllm) - source code, issues, releases
- [Security Policy](https://github.com/voidmind-io/voidllm/blob/main/SECURITY.md) - vulnerability reporting
