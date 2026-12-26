---
title: "Network Egress"
description: "Every outbound connection VoidLLM makes: target, trigger, data sent, and how to disable it"
section: security
order: 5
---

# Network Egress

This page lists every outbound network connection the VoidLLM binary can make, taken from the source code. For each one it states the target, what triggers it, what is sent, and how to turn it off. Use it to build a firewall allowlist.

Prompt and response content is never sent anywhere except to the upstream model provider you configured, as part of the request you proxy. See [Privacy Architecture](privacy.md).

## Summary

| # | Connection | Target | Needs a license | On by default | Can be disabled by config |
|---|---|---|---|---|---|
| 1 | Update check | `api.github.com` | No | Yes (release builds) | No, block it at the firewall |
| 2 | License heartbeat | `license.voidllm.ai` | A license key must be present | Yes, when a key is present | No, block it at the firewall |
| 3 | Price catalog refresh | `models.dev` | No | No | Yes, off unless enabled |
| 4 | Model providers (proxied requests) | URLs you configure | No | Yes, this is the product | n/a |
| 5 | Upstream model list fetch | Provider URLs you configure | No | Yes, only with pattern entries | Do not configure pattern entries |
| 6 | Model health probes | Provider URLs you configure | No | No | Yes, off unless enabled |
| 7 | MCP servers (calls, health, tool cache, OAuth) | URLs you register | No | Yes, for registered servers | Partly, see below |
| 8 | OIDC / SSO | Issuer you configure | Enterprise | No | Yes, off unless enabled |
| 9 | OpenTelemetry export | Collector you configure | Enterprise | No | Yes, off unless enabled |
| 10 | Budget alert delivery | Webhook, Slack, Teams URLs you configure | Pro or higher | No | Do not create channels |
| 11 | Redis | Server you configure | Enterprise | No | Yes, off unless enabled |
| 12 | Cloud credential lookups | AWS credential chain | No | No | Use `bedrock_auth` API key mode |
| 13 | NER model download | `ghcr.io` or your mirror | No | No, only once with `settings.pii.ner.enabled` and a catalog model | Use `model_dir`, or `voidllm ner pull` and `model_cache_dir` |
| 14 | NER helper as a service (from VoidLLM) | Socket or URL you configure | Enterprise | No | Yes, `settings.pii.ner.mode: managed` |

The container `voidllm-ner` in `sidecar` and `remote` setups is a program of its own with [its own connections](#connections-of-voidllm-ner-as-a-service).

## Connections to VoidMind or third-party services run by VoidMind

### 1. Update check (phones home without a license)

- **Target:** `https://api.github.com/repos/voidmind-io/voidllm/releases/latest` (GitHub, not a VoidMind server).
- **Trigger:** a background goroutine, first run 5 minutes after start, then every 24 hours. It starts whenever the binary was built with a version other than `dev`, which is every released binary and image. **No license is needed.** Code: `internal/app/app.go` (update checker block), `internal/update/checker.go`.
- **Data sent:** a plain `GET` with `Accept` and `User-Agent: VoidLLM/<version>`. No instance ID, no key, no usage data. GitHub sees the source IP address of your server and the version in the user agent.
- **Data used:** the latest release tag, URL and notes are cached in the database and shown in the admin UI as "update available".
- **How to disable:** set `settings.update_check: false` (or `VOIDLLM_SETTINGS_UPDATE_CHECK=false` when the YAML leaves it unset). The default is `true`. When disabled, VoidLLM makes no request to `api.github.com` and logs `update check disabled` once at startup; the admin UI simply shows no update banner. Alternatively block outbound access to `api.github.com` at your firewall or egress proxy. The check is best effort: failures are logged at debug level as a fixed category (never the raw error, which can name a proxy) and have no other effect. A binary built without a version (a plain `go build`, version `dev`) does not run the check. Development mode (`--dev`) does not switch it off.

### 2. License heartbeat

- **Target:** `POST https://license.voidllm.ai/v1/verify`. Code: `internal/license/heartbeat.go` (`sendVerifyRequest`).
- **Trigger:** only when a license key is present (from `settings.license`, `VOIDLLM_LICENSE`, `settings.license_file`, a key cached in the database from an earlier refresh, or a key activated in the UI). Without a license key, **nothing is sent**: `HeartbeatManager.Ensure` returns without starting the goroutine when the key is empty (`internal/license/heartbeat_manager.go`). With a key, the first request is sent 1 minute after start, then every 24 hours. Activating a key in the UI also triggers an extra request after about 10 seconds. If another instance sharing the same database sent a heartbeat within the last 23 hours, the request is skipped. A failed request is retried after 1, 5 and 15 minutes and then hourly (HTTP 4xx other than 408 and 429 only hourly), each with a little random delay; instances sharing a database also share this schedule.
- **Not sent in development mode** (`--dev` or `VOIDLLM_DEV=true`): the heartbeat is not started (`internal/app/app.go`, `if !a.devMode`).
- **Data sent (JSON body):**
  - `key`: the license key, a signed JWT. Its claims are the plan, the feature list, org and team limits, an opaque customer identifier, the expiry, and a trial flag.
  - `instance_id`: a random UUID generated on first start and stored in the database. It is not derived from hardware or hostnames.
  - Headers: `Content-Type: application/json`, `User-Agent: VoidLLM/<version>`.
  - Nothing else: no prompts, no responses, no usage counts, no user or key data, no hostnames. The license server also sees the source IP address of the request.
- **Response:** a status (`active`, `revoked`, `expired`, `instance_mismatch`, `unknown`, `error`), the plan, expiry, an optional payment warning, and, when the license is within 7 days of expiry, a refreshed key that is stored in the database.
- **If it fails:** the instance keeps running with the last known license state and logs a warning. An air-gapped deployment works; the license is verified offline at startup (Ed25519 signature).
- **How to disable:** run without a license key (Community edition), or block `license.voidllm.ai` at the firewall. There is no separate switch.

### 3. Price catalog refresh

- **Target:** `https://models.dev/experimental/v2.0/index.json` and `/providers/<id>.json`. Code: `internal/pricing/fetch.go`, `internal/pricing/manager.go`.
- **Trigger:** only when `settings.pricing.catalog_refresh: true`. Default is `false`: the catalog embedded in the binary is used and no request is made. When enabled, a refresh runs at start and every 24 hours.
- **Data sent:** a `GET` with `User-Agent: VoidLLM` and an `If-None-Match` header holding the ETag from the previous response. No instance information.
- **How to disable:** leave `catalog_refresh` unset or `false`. See [Suggested List Prices](../models/pricing.md).

## Connections to services you configure

### 4. Model providers

- **Target:** the `base_url` of each model or deployment you configure (OpenAI, Anthropic, Azure, Gemini, Vertex AI, AWS Bedrock, Ollama, vLLM, custom). Code: `internal/proxy/handler.go`.
- **Trigger:** every proxied client request.
- **Data sent:** the request as the client sent it (after the header allowlist and the optional model name rewrite), with the provider credential you stored. This includes the prompt, because that is the purpose of the proxy. Optional [PII pseudonymization](pii.md) can replace identifiers before the request leaves.
- **Also:** when a system administrator uses "test connection" for a model (`POST /api/v1/models/test-connection`, `internal/api/admin/models.go`), VoidLLM sends one test request to the base URL entered, with a 10 second timeout. For a saved model, the request carries the stored API key only if the provider and address entered are the saved ones. Administrators can likewise trigger test requests for MCP servers, SSO issuers and alert channels.
- **Safeguards:** redirects are not followed.
- **How to disable:** remove the model.

### 5. Upstream model list fetch

- **Target:** the model list endpoint of the provider of each pattern (wildcard) model entry: OpenAI-compatible and Anthropic `/models`, and the Gemini `/v1beta/models` list. Code: `internal/upstreammodels/upstreammodels.go`.
- **Trigger:** in the background after start, then hourly, and shortly after the model registry changes. Only for pattern entries.
- **Data sent:** a `GET` with the provider credential configured for that entry. No client data.
- **How to disable:** do not configure pattern entries.

### 6. Model health probes

- **Target:** the base URL of each configured model or deployment. Code: `internal/health/checker.go`, `internal/health/probe_request.go`.
- **Trigger:** only when enabled under `settings.health_check` (`health`, `models`, `functional`). Default is off. Intervals default to 30 s, 60 s and 5 min and are bounded below at 10 s, 10 s and 60 s.
- **Data sent:** `health`: `GET` to the server root, without the API key or any other credential. Any HTTP answer counts as reachable, also `401` or `403`. A gateway that drops requests without a key instead of answering them is shown as unhealthy even if other probes succeed; leave the `health` probe off then (one setting for the whole instance) and rely on the `models` or `functional` probe. `models`: `GET` to the model list endpoint. `functional`: a minimal real inference request (for example a one-token Bedrock Converse call), which **is billable** by the provider. VoidLLM logs a warning when the functional probe is enabled.
- **How to disable:** leave the probes disabled, or turn off `functional_probe` per model.

### 7. MCP servers

- **Target:** the URL of every external MCP server registered by an administrator (or user, for personal servers), and the OAuth endpoints of those servers. Code: `internal/mcp/`, `internal/health/mcp_checker.go`.
- **Trigger:**
  - Tool calls, `tools/list` requests and subscription streams initiated by clients.
  - Health probes: a `tools/list` JSON-RPC request to each active registered server every 60 seconds by default (`settings.mcp.health.enabled`, `settings.mcp.health.interval`).
  - Tool cache refresh: every 24 hours for all registered servers, and on demand.
  - OAuth: for servers configured with OAuth, discovery requests (`/.well-known/oauth-authorization-server` and the protected resource and authorization server metadata of the MCP authorization specification), dynamic client registration, token requests (`client_credentials` for server-wide credentials, authorization code and refresh for per-user authorization), and token revocation.
  - A DNS lookup of the host in the OAuth client metadata URL (the configured metadata URL, or `server.public_url` plus `/oauth/client-metadata.json`) to decide whether it is publicly reachable. This is DNS only; no HTTP request is made to that URL by VoidLLM (the authorization server fetches it).
- **Data sent:** JSON-RPC requests, the credentials configured for that server, and for OAuth the client credentials or the user's tokens. Tool call arguments are sent as the client provided them.
- **Safeguards:** an SSRF guard refuses private, loopback, link-local and cloud metadata addresses unless `settings.mcp.allow_private_urls: true`. Specific internal destinations can be allowed with `settings.network.allowed_private_hosts` (the metadata address can never be allowed). Redirects are not followed.
- **How to disable:** do not register external MCP servers. Set `settings.mcp.health.enabled: false` to stop the periodic probes. The 24 hour tool cache refresh has no switch.

### 8. OIDC / SSO (Enterprise)

- **Target:** the issuer you configure under `settings.sso.issuer` and the endpoints in its discovery document (authorization, token, signing keys). Code: `internal/sso/oidc.go`.
- **Trigger:** discovery at startup when SSO is enabled and licensed, the token exchange and key fetches on each login. When an administrator saves a per-organization SSO issuer, a discovery request to that issuer checks it (`internal/api/admin/org_sso.go`, with an SSRF guard and a 10 second timeout).
- **Data sent:** standard OIDC requests, including the client ID and client secret and the authorization code.
- **How to disable:** `settings.sso.enabled: false` (the default).

### 9. OpenTelemetry (Enterprise)

- **Target:** the OTLP/gRPC collector at `settings.otel.endpoint`. Code: `internal/otel/otel.go`.
- **Trigger:** only when `settings.otel.enabled: true` and the license includes the feature. Spans are exported in batches.
- **Data sent:** trace spans with service name `voidllm` and the version. See [OpenTelemetry](../enterprise/otel.md) for the attributes.
- **How to disable:** `settings.otel.enabled: false` (the default).

### 10. Budget alert delivery

- **Target:** the webhook, Slack or Microsoft Teams URL of each alert channel an administrator creates. Code: `internal/alerts/sender.go`.
- **Trigger:** when a budget reaches a threshold, and when a channel is tested.
- **Data sent:** organization and scope identifiers and names, the metric and window, threshold, used amount and limit, and timestamps. Webhook requests are signed with HMAC-SHA256 (`X-VoidLLM-Signature`). See [Budget Alerts](../guides/budget-alerts.md).
- **Safeguards:** destinations resolving to internal addresses are refused unless `settings.budget_alerts.allow_private_destinations` is set. Redirects are not followed.
- **How to disable:** do not create alert channels.

### 11. Redis (Enterprise)

- **Target:** the Redis server at `redis.url`. Code: `internal/redis/`, `internal/app/app.go` (`connectRedis`).
- **Trigger:** only when `redis.enabled: true` and the license allows multi-instance operation. Without the license VoidLLM logs a warning and does not connect.
- **Data sent:** rate limit and budget counters and cache invalidation messages. No prompts or responses.
- **How to disable:** `redis.enabled: false` (the default).

### 12. Cloud credential lookups

- **Target:** for Bedrock models with `bedrock_auth: iam`, the AWS default credential chain of the AWS SDK, which can contact the instance metadata service, the container credentials endpoint, or AWS STS when a role is assumed. Code: `internal/awsauth/signer.go`.
- **Trigger:** lazily, on the first IAM signed request.
- **How to disable:** use Bedrock API key mode. Vertex AI uses a bearer token you configure; VoidLLM does not look up Google credentials itself.

### 14. NER helper as a service

- **Target:** the helper at `settings.pii.ner.socket` (a Unix socket, no network) or `settings.pii.ner.url` (HTTPS). Code: `internal/pii/ner/remote.go`.
- **Trigger:** only with `settings.pii.ner.enabled` and `mode: sidecar` or `remote`: a readiness probe, a token check without text, and the detection calls.
- **Data sent:** the bearer token, the instance ID of this installation and, for detection, **the texts to be checked**. The helper is part of your trust zone.
- **Safeguards:** proxy variables are not used and redirects are not followed. TLS 1.2 or newer for `url`.

## Connections of `voidllm-ner` as a service

These apply to the helper container (`voidllm-ner serve`), not to the helper that VoidLLM starts in managed mode, which makes none. In a sidecar setup they leave from the same pod as VoidLLM.

- **License heartbeat.** `POST https://license.voidllm.ai/v1/verify`, only when a license key is configured or stored: shortly after start and then daily, after a failure again on the retry schedule of connection 2, and hourly while the stored key does not cover the service. Sent: the license key, the instance ID of the helper, `kind: ner-helper`, the instance ID of the VoidLLM installation it serves (when a request told it one), and `User-Agent: VoidLLM-NER/<version>`. Never a text. Block the host to disable it; the key then stays valid until it expires.
- **Model download.** The same requests as item 13, to `ghcr.io` or `VOIDLLM_NER_REGISTRY`, on the first start with a catalog model and again when the cached copy fails its check. Use `VOIDLLM_NER_MODEL_DIR`, or a data directory that already holds the model, to avoid it.

Both honor `HTTPS_PROXY` and `NO_PROXY`. The helper opens no other outbound connection.

## Connections that do not exist

- **No telemetry, analytics or crash reporting.** VoidLLM's own code contains no analytics endpoint. The ONNX Runtime library of the name detection helper (`voidllm-ner`) does contain Microsoft's telemetry, switched on by default; the helper switches it off with `ORT_DISABLE_TELEMETRY=1` before the library is loaded (see [NER detection helper](../pii-ner.md#security-boundary), also for the affected pre-releases). The only VoidMind-operated endpoint contacted by the binaries (`voidllm` and `voidllm-ner`) is `license.voidllm.ai`, and only as described above.
- **No content logging or upload.** Prompts and responses are not stored or sent anywhere except to the provider of the request.
- **Managed model based PII detection makes no outbound connection except the one-time model download (item 13).** With `settings.pii.ner.enabled` in the default mode `managed`, VoidLLM starts the `voidllm-ner` helper as a child process and talks to it over a Unix socket in a private directory. There is no TCP listener and no license heartbeat; once the model is in the cache or in `model_dir`, nothing is downloaded. The helper opens no internet socket, and its start environment holds `PATH` and `ORT_DISABLE_TELEMETRY=1` only (with `device: cuda` also the variables that locate the GPU and its libraries). See [PII Pseudonymization](pii.md#model-detection-ner-beta) and [NER detection helper](../pii-ner.md).
- **The web UI loads no external scripts, styles or fonts.**

## HTTP proxy environment variables

### 13. NER model download

- **Target:** `ghcr.io` (the artifact `ghcr.io/voidmind-io/models/<id>`), or the host in `settings.pii.ner.registry`. Anonymous pull; the redirect target of blob downloads (GitHub's package storage) is contacted too. Code: `internal/pii/ner/modelstore/fetch.go`.
- **Trigger:** once, when `settings.pii.ner.enabled` is on with a catalog model (`settings.pii.ner.model`) and no verified copy is in `model_cache_dir` yet, and again only when the cached copy fails its hash check. `voidllm ner pull` makes the same requests.
- **Data sent:** anonymous HTTPS requests for a token, a manifest and blobs by digest. No identifiers of your installation, no content.
- **Safeguards:** HTTPS only, also across redirects; the token endpoint must be on the registry host; the manifest is fetched by a digest built into the binary; every blob is verified before it is used.
- **How to disable:** use `settings.pii.ner.model_dir` with a local model directory, or copy a verified cache from another host (`voidllm ner pull`) and point `model_cache_dir` at it. Then nothing is downloaded.

`HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` apply to model providers, health probes, upstream model lists, the license heartbeat, the update check, the NER model download, the price catalog refresh, and the startup OIDC discovery and login token exchange. `NO_PROXY` accepts host names, domains with a leading dot, IP addresses and bare CIDR ranges; ports work for host names and IP addresses only. Failures of the update check and the license heartbeat are logged as a fixed category, never with the raw error, which can name the proxy host and port. See [Configuration](../configuration.md#outbound-proxy).

MCP servers (including OAuth discovery and token requests), budget alert destinations and the per-organization SSO check take URLs that users can enter. They are protected against requests to internal addresses, and that protection verifies the address VoidLLM actually connects to. A proxy resolves the target itself, so these destinations connect directly by default and ignore the proxy variables. When a proxy variable is set, VoidLLM logs one warning at startup saying so. If these destinations can only be reached through the proxy, set `settings.network.proxy_guarded_destinations: true` (or `VOIDLLM_SETTINGS_NETWORK_PROXY_GUARDED_DESTINATIONS=true`). The target is then resolved and checked before the request is sent, and the connection to the proxy is allowed for that request only. The proxy resolves the target again, so DNS rebinding through the proxy cannot be fully excluded; list internal servers in `NO_PROXY`. Internal destinations that should be reachable are listed in `settings.network.allowed_private_hosts` (IP, CIDR, host name or `.domain`). Redirects are never followed.

## Firewall allowlist for a typical deployment

| Purpose | Host | Port | Required |
|---|---|---|---|
| Your model providers | as configured | 443 (or your own) | Yes |
| License heartbeat | `license.voidllm.ai` | 443 | Only with a paid or trial license, optional (offline works) |
| Update check | `api.github.com` | 443 | No, informational |
| Price catalog | `models.dev` | 443 | Only if `catalog_refresh` is on |
| PostgreSQL (remote DSN) | as configured | 5432 (or your own) | Only if `database.driver` is `postgres` with a remote server |
| NER model download | `ghcr.io` or your mirror, and GitHub package storage for blobs | 443 | Only once, with a catalog NER model and no local copy. In sidecar and remote setups the helper makes it |
| NER helper (remote mode) | as configured | 443 or your own | Only with `settings.pii.ner.mode: remote` |
| OIDC issuer, collector, Redis, MCP servers, alert URLs | as configured | as configured | Only if used |

Inbound traffic is only what you expose: port 8080 (proxy and UI) and optionally 8443 (admin). See [Hardening](hardening.md).

Last verified against the source at commit 1e6d15d (`origin/main`).
