# Changelog

All notable changes to VoidLLM are documented in this file.

## [1.0.0] - 2027-01-01

### Features
- Open core: the core is licensed under Apache 2.0, the license check and code of the paid features under the VoidLLM Enterprise License (#529)
- From 1.0 VoidLLM follows semantic versioning, with a written stability promise and a complete upgrade guide (#507, #530)
- PII name detection (beta) with a model that runs on your own hardware: the `voidllm-ner` helper, models loaded as signed OCI artifacts and the `-ner` image; free in every edition (#427, #428, #429, #430, #431)
- Name detection on an NVIDIA GPU (#465)
- Name detection as a service of its own, as a sidecar or on another host (Enterprise, beta), with image and Helm chart support (#462, #463, #464)
- Calls wait for a busy name detection helper instead of being refused; new metric `voidllm_pii_ner_wait_total` (#468)
- PII policies per organization and team, statistics with counts only, Privacy tabs in the UI (from Pro on) (#446, #447, #449)
- PII data protection report with CSV export, in English and German (from Pro on) (#450, #454)
- Audit entries and trace spans for the PII filter (Enterprise) (#456)
- Playground preview of what the provider receives (#433)
- The PII rules need about a third less time than in 0.0.39 (benchmark with 2 KB and 20 KB texts) and half the memory on text with many findings, use less memory for large bodies and recognize more email addresses (#455, #509)
- Own pages for models, MCP servers and API keys, with a question before unsaved changes are left (#474, #476, #477, #479)
- Dashboard usable on phones and tablets (#457)
- Complete MCP server list with scope and team; members see the servers they can use (#480, #481)
- Team members connect their own account to team MCP servers with sign-in per user (#484)
- New user keys belong to the chosen team (#482)
- License page shows every feature with its plan and state; `GET /api/v1/license` returns `feature_catalog` and `trial_used` (#483, #487)
- Pre-release channels alpha, beta and rc (#432)
- All amounts are US dollars; `settings.currency` and the Helm value `config.settings.currency` are removed (#524)
- Helm chart with a `values.schema.json`: Helm reports obvious mistakes in the values (#522)

### Fixes
- Saved models are tested with their stored API key, and the Playground sends no token limit unless one is typed (#519)
- Databases created by 0.0.6 are repaired on upgrade and start again (#523)
- A deployment that recovered after a streamed error is used again when the circuit breaker and a fallback model are on (#525)
- The connection test no longer reports a redirect as success, and works for saved Vertex AI models and Gemini wildcard entries (#526)
- Thinking tokens of Gemini and Vertex AI count as output tokens, so costs and budgets include them (#526)
- Price suggestions check the deployments that serve a wildcard entry, and no list price is offered where there is none (#526)
- Empty or blank model and deployment names are refused (#526)
- Dashboard, cost and usage pages show a load error instead of $0.00 when statistics cannot be loaded (#526)
- SQLite keeps its settings, such as foreign keys and the busy timeout, when a database connection is replaced (#527)
- SSO: the new setting `settings.sso.allow_missing_email_verified` accepts providers that send no `email_verified` claim, and the Helm value `config.settings.sso.defaultOrg` takes effect (#528)
- License changes apply at once to fallback, Redis budgets and the trial offer; fallbacks from `voidllm.yaml` take effect (#487)
- All instances follow the current license, failed heartbeats are retried, a clock error no longer loses a license, and a paid key from the configuration replaces a stored trial (#466, #515)
- A stored provider key stays with its provider and whole address (#485, #488, #514)
- Deleted, renamed and deactivated models disappear on all instances without a restart; deactivated YAML models stay off (#514)
- Requests and tokens are counted correctly when a rate limit window starts and after clock corrections (#486, #489)
- MCP servers and stored secrets are removed with their organization, team or user, and deployment changes appear in the audit log (#461, #470)
- Team admin rights come from the team membership (#448)
- The proxy stays ready when a central name detection service is down, and a hung helper is restarted (#508)
- UI: license plan, hourly 24h charts, copying and notifications over plain HTTP, the new key after rotation, focus, complete lists (#434, #435, #469, #475, #478, #500, #515)
- Trace spans carry known endpoint names (#458)
- Background work, such as the license check, alerts and Redis, continues after an error (#537)
- Admin TLS startup reworked, documentation of streaming time limits corrected (#505)
- Input and cache tokens of Anthropic streams are counted completely; costs of such requests can be higher than before (#521)

### Security
- Security hardening (#452, #459, #467, #499, #501, #502, #513, #514, #534, #537)

### Dependencies
- Go 1.27.5 (#537), OpenTelemetry 1.48.0 (#534)
- aws-sdk-go-v2 1.51.1 (config 1.34.2, credentials 1.22.2, sts 1.57.2), go-oidc 3.22.0, go-redis 9.24.1, golang.org/x/crypto 0.62.0, golang.org/x/net 0.65.0, golang.org/x/oauth2 0.38.0, golang.org/x/text 0.45.0 (#436, #437, #490)
- react-query 5.108.9, react-router-dom 7.18.8, es-toolkit, Node 26 build image (#438, #440, #453, #490)
- Development and CI tools (#439, #441, #491, #493, #494, #496, #497, #498, #536)

### License
- The core is licensed under the Apache License 2.0, files marked `LicenseRef-VoidLLM-Enterprise` under the VoidLLM Enterprise License. Releases published under the Business Source License 1.1 stay under it; license keys keep working (#529)
- Long-term license keys for installations without internet access (Enterprise Plus) are documented (#518)
- Images and release archives ship LICENSE, NOTICE and the license texts of third-party code (#510, #517)

### Upgrade notes
Read [Upgrading to 1.0](docs/deployment/upgrading.md) before you upgrade.

- **Back up first.** Migration `0038_deletion_cleanup` removes for good what earlier versions left behind after deletions, including stored credentials (#470).
- **New database migrations** run at start. Downgrades are not supported.
- **Docker volumes from 0.0.33 or older** need `chown -R 101:102` (#507).
- **Currency:** if you had set another one than `USD`, check prices and cost limits. Recorded usage is not converted and counts as dollars; Helm drops the old value without a warning (#524).
- **Changing the address or provider of a model** needs `api_key` in the same request. A `voidllm.yaml` entry without `api_key` loses the stored key when its address differs (#485, #488, #514).
- **Organization role `team_admin` is gone**, and existing team admin entries on team memberships take effect (#448).
- **Team keys and team service accounts** can no longer delete, activate, deactivate or move MCP servers (#513).
- **Licensed installations** with a `fallback` in `voidllm.yaml` and `fallback_max_depth` above 0 start to fall back (#487).
- **Deactivated YAML models** stay off after a restart (#514).
- **Health probes** send no API key (#514).
- **Costs** of Anthropic streams can be higher than before, because input and cache tokens are counted completely (#521).
- **Costs** of Gemini and Vertex AI thinking models are higher, because thinking tokens count as output tokens (#526).
- **Helm switches given as the string `"false"`** are off now; `persistence.enabled` and `postgresql.enabled` stop the rendering instead (#526).
- **Helm with `config.settings.sso.defaultOrg`:** the value was ignored before. It must be the slug of an existing organization, or the first sign-in of new users fails (#528).
- **Helm:** check your values file with `helm template` before the upgrade. The schema reports obvious mistakes, and unknown keys only under `pii` and `networkPolicy.egress.ner` (#522).
- **Invites** of people who can no longer issue them have to be sent again (#502).
- **Last system admin:** demoting or deleting the last one who can sign in, or removing their only membership, is refused with `409` (#502).
- **Passwords:** when an admin sets a user's password, that user's sessions end; API keys keep working (#502).
- **Audit log:** an entry carries the `org_id` of the organization that was changed; older entries are not rewritten (#502).
- **License API:** `plan` is `pro` for Pro keys, and `custom_roles`, which was never a feature, is no longer listed (#435, #483).
- **Several instances:** an old instance running next to new ones can write an older license key back; check System -> License afterwards (#466).
- **PII filter:** more values are replaced and more requests refused, and the startup log line is now `pii filter enabled` (#499, #509).

---

## [0.0.39] - 2026-12-20

### Features
- PII pseudonymization for the native endpoints `/v1/messages` (incl. `count_tokens`) and `/v1/responses`, including streaming, tool calls and signed thinking/reasoning blocks, so clients such as Claude Code can be used with PII enabled (#418)
- Structured PII recognizers with check digits (IBAN for 88 countries, credit cards with Luhn and IIN prefix), German identifiers (tax number, social security, ID card, passport, license plate, postal code, commercial register, VAT ID, health insurance and others), name rules (salutation plus name, first name plus family name) and large embedded word lists, configurable under `settings.pii.rules` (#417, #421)
- Swiss AHV number and UID, Austrian social security number (with cue word), and international phone numbers with any country code, parenthesised area codes and extensions (#422)
- PII system hint: a fixed note explains the placeholders and their type codes to the model, so it keeps them intact instead of asking or reformatting; `settings.pii.system_hint` (default on) (#419, #424)
- Outbound proxy support: all admin-configured outbound clients honor `HTTPS_PROXY`/`HTTP_PROXY`/`NO_PROXY`; SSRF-guarded destinations (MCP, alerts, per-org SSO) connect directly unless `settings.network.proxy_guarded_destinations` is set (#415)
- `settings.network.allowed_private_hosts` allows specific internal hosts, CIDRs or domains for MCP, OAuth, alerts and SSO without opening all private addresses; the cloud metadata address can never be allowed (#415)
- `settings.update_check` switches the daily release check off (#415)
- Trial requests open the website form with the instance ID filled in (#416)
- Helm chart: Pod Security "restricted" security context, `existingSecret`, Redis password via Secret, optional NetworkPolicy, replica guard without Redis (#414)
- Signed release checksums (`SHA256SUMS` with Cosign), build provenance attestations, CycloneDX SBOMs for the Go binary and the UI, and the Helm chart as a signed OCI artifact (#413)
- Security documentation: security policy, network egress, threat model, security questionnaire and CRA readiness (#413)

### Fixes
- PII: the German preposition "ab" and similar words are no longer masked as company forms; fewer phone false positives on zero runs and decimal numbers (#420)
- PII: the family name after a frequent German given name ("Peter Müller braucht ...") is masked together with the given name (#421)
- The Gemini adapter maps `developer` messages to the system instruction (#419)
- Flaky key dialog and MCP tool pagination tests stabilized (#398)

### Security
- Security hardening (#415, #418)

### Dependencies
- fasthttp 1.83.0, aws-sdk-go-v2 (credentials 1.22.1, config 1.34.1), modernc.org/sqlite 1.64.0, react and react-dom 19.3.1, recharts 3.11.3, tailwind-merge 3.7.3, swagger-ui-dist 5.36.0, codeql-action 4.39.7, setup-node 7.2.0, Alpine 3.25 runtime image (#423)
- vite 8.4.4 (dev only) (#416)

### License
- LICENSE now contains the official Business Source License 1.1 text with the licensor named; terms unchanged (#413)

### Upgrade notes
- **No new database migrations** in this release.
- **Outbound proxy:** if `HTTPS_PROXY` or `HTTP_PROXY` is set in the environment, provider calls, the license heartbeat, health probes and the update check now go through it. MCP servers, alert webhooks and per-org SSO keep connecting directly unless `settings.network.proxy_guarded_destinations: true` (#415).
- **Internal MCP servers:** instead of `allow_private_urls: true` you can now list just the hosts you need in `settings.network.allowed_private_hosts` (#415).
- **Trial endpoint removed:** `POST /api/v1/license/trial` no longer exists; the UI links to the website form (#416).
- **PII users (`settings.pii.enabled: true`):**
  - Requests to `/v1/messages` and `/v1/responses` on filtered deployments are now pseudonymized instead of being routed only to unfiltered deployments; request shapes the filter cannot inspect safely (for example prompt templates or compaction) are rejected with 422 (#418).
  - The new recognizers and name rules are on by default; detection changes compared with 0.0.38 (#417, #420, #421, #422).
  - The system hint is on by default and adds about 270 input tokens per request with Claude's tokenizer. Turning it on invalidates an existing cached prompt prefix once; set `settings.pii.system_hint: false` to opt out (#419, #424).
- **Helm chart:** pod and container now set a `RuntimeDefault` seccomp profile to meet Pod Security "restricted". Check custom sidecars and init containers before upgrading. The NetworkPolicy is off by default (#414).

---

## [0.0.38] - 2026-12-13

### Features
- Personal MCP servers: every member can add MCP servers only they can see and use; org admins can switch this off per organization and remove personal servers when offboarding a user (#380, #382)
- Per-user OAuth sign-in for MCP servers: new auth type "Sign in with OAuth (each user)" with OAuth 2.1 + PKCE, protected resource and authorization server discovery, client ID metadata documents, dynamic client registration or a manually registered client; requires `server.public_url`. Personal servers: Community; shared servers with per-user sign-in: Pro (#381, #382)
- Per-server client registration setting (Automatic, Client metadata document, Dynamic registration); Automatic falls back to dynamic registration when the metadata document is not publicly reachable, so internal-only instances can sign in to public MCP servers. Optional `server.oauth_client_metadata_url` for an externally hosted metadata document (#389)
- `VOIDLLM_SERVER_PUBLIC_URL` and `VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL` environment variables (#389)
- Functional health probe per model and deployment: `functional_probe` (default / on / off), so self-hosted models can be probed while paid providers are skipped (#385)
- Code Mode: scripts can `return` at the top level, tool results arrive as plain values (structured content preferred), tool errors reject with a real `Error`, results are encoded reliably at any size, and `tools.call(alias, name, args)` reaches tools whose names collide with JavaScript built-ins (#391)
- The UI shows when Code Mode is off on the instance and disables the related switches; the built-in VoidLLM MCP server supports Test, tool list and Refresh tools (#390)
- The License page shows the Redis state (`redis_status`, `entitled_features` in `GET /api/v1/license`) (#395)
- MCP protocol versions are served by the API, so the UI offers exactly what the server accepts (#387)

### Fixes
- Code Mode executions are bounded by an enforced time limit, runtimes are released reliably, the runtime has no filesystem access, and console output is capped (#392)
- Code Mode reports a deep recursion as a stack overflow error (#396)
- Failed Code Mode runs return the tool calls that already ran together with the error (#391)
- Usage events and hourly rollups are written in one transaction; a rollup failure no longer loses usage events (#387)
- Code Mode loads access rules, blocklists and output schemas in one query per kind; retention deletes use indexes (#387)
- Request bodies that cannot be parsed return the same client error on every platform; admin connection tests show specific error messages (#386, #388)
- The org SSO connection test shows the actual result (#393)
- Outdated documentation updated: per-user MCP OAuth, audit log retention, Helm migration hook, retention examples (#393)

### Security
- Security hardening (#388, #392, #394)

### Dependencies
- Go 1.26.12, golang.org/x/net 0.64.0, golang.org/x/crypto 0.60.0 (GO-2026-7052, GO-2026-7051, GO-2026-7049, GO-2026-7039) (#383)
- UI lockfile: cross-spawn 7.1.2, minimatch 11.0.12 (dev only) (#384)

### CI
- arm64 test job; smoke tests with real assertions (#386)

### Upgrade notes
- **Back up your database before upgrading.** Migrations up to 0035 are added; older versions do not understand the new schema.
- **Redis (multi-instance) now requires an Enterprise or trial license.** Without one, a configured Redis is not used: VoidLLM logs a warning and runs single-instance, so rate limits and budgets apply per instance. Existing Enterprise licenses keep Redis. An invalid Redis URL is reported as `config_error` (#395).
- MCP tool calls that return an error (JSON-RPC error or `isError` result) are now counted as errors in usage and metrics, so MCP success rates may drop after upgrading (#391).
- Stored MCP output schemas are cleared once by migration 0035 and refetched on the next tool refresh (#391).
- Users who sign in through SSO can no longer sign in with a local password. Below org_admin, a key's expiry can be shortened but no longer extended or removed (#394).
- Code Mode limits are documented in docs: the memory limit applies per allocation, and a client disconnect does not stop a running execution. Enable Code Mode only for trusted keys (#392).

---

## [0.0.37] - 2026-12-09

### Features
- Trusted proxies: `server.trusted_proxies` and `server.proxy_header` let VoidLLM use the real client IP behind a reverse proxy or ingress for the login throttle and audit logs; off by default (#372)
- MCP server responses report whether credentials are stored (`has_auth_token`, `has_oauth_client_secret`)

### Fixes
- `voidllm migrate` copies every table (previously 15 of 29), checks the source schema version, refuses when source and target are the same database, and clears the target only after all checks passed (#373)
- Client IPs taken from forwarded headers are stored safely in audit events (#372)
- MCP OAuth token requests and discovery no longer follow redirects; a token endpoint on another host needs an explicit `oauth_token_url`

### Security
- Security hardening

### CI
- Dependency vulnerability checks (govulncheck, npm audit) and Go linting on every pull request; unused code removed; PII fail-closed tests that can fail (#374)

### Upgrade notes
- Behind a reverse proxy, set `server.trusted_proxies` to the proxy addresses (exact IPs or narrow CIDRs) so logins are throttled per client; see docs/deployment/reverse-proxy.md (#372).
- Updating an MCP server's `auth_token` through the API now requires `url` in the same request, and updating `oauth_client_secret` requires `url` and `oauth_token_url`. Changing `url` or `oauth_token_url` removes stored credentials unless new ones are sent.
- `voidllm migrate` refuses a source with a different schema version; start the source once with this version first. It needs the same encryption key on the new instance (#373).

---

## [0.0.36] - 2026-12-09

### Features
- `GET /v1/models` lists concrete model ids for wildcard entries such as `claude-*`, taken from the provider's own model list with the configured key (refreshed hourly, Anthropic and Gemini pages followed, built-in catalog as fallback), filtered by access lists and scoped aliases; non-chat models are left out of chat entries (#369)
- Catalog search `GET /api/v1/pricing/catalog/models?provider=&q=&type=`; the model dialog gets a model id search, the Playground suggests concrete ids for wildcard entries (#369)
- `POST /api/v1/models/test-connection` returns the provider's model ids (`models`, `total`, `truncated`); the model dialog shows them (#369)
- Budget status lists wildcard entries priced per request from the catalog under `catalog_priced_models` instead of `unpriced_models` (#369)
- `POST /api/v1/users` returns the new member's `org_id` and `org_role` (#369)
- Guide: set up VoidLLM with an AI agent (Claude Code, Codex or any LLM with a shell) through the Admin API; the docs are also published as markdown and `llms.txt` on voidllm.ai (#367)

### Fixes
- Creating org or team model aliases through the Admin API and UI failed with HTTP 500; keys without a user now get a clear 403 for aliases and invites, and replacing an invite no longer loses the existing one on failure (#368)
- Admin timestamps are RFC 3339 UTC on SQLite and PostgreSQL; the UI showed SQLite times shifted by the browser's UTC offset (#369)
- Clear startup error when the SQLite data directory is not writable, naming the directory, its owner and the process user (#369)
- OpenAPI spec regenerated and checked in CI; bootstrap credentials documented as printed to stderr (#367)
- Test stability for the budget alerts UI (#370)

### Dependencies
- modernc.org/sqlite 1.63.0, fasthttp 1.80.0, sonic 1.15.5, AWS SDK credentials 1.21.3; UI: react-router 7.18.7, recharts 3.11.1, typescript-eslint 8.74.0, globals 17.14.0; CI actions (CodeQL, Scorecard, Cosign installer, Codecov) (#366)

### Upgrade notes
- `GET /v1/models` no longer lists wildcard names like `claude-*`; it lists the concrete ids behind them. A wildcard on a self-hosted provider lists its ids after the first successful fetch (#369).
- Admin API timestamps (`created_at`, `updated_at`, `expires_at`, ...) are now RFC 3339 UTC (`2026-12-09T10:11:12Z`) instead of the database's native format (#369).
- `budgets/status`: catalog-priced wildcard entries moved from `unpriced_models` to the new `catalog_priced_models` (#369).
- The Docker image user is pinned to uid 101 / gid 102 (unchanged from earlier images). Bind mounts must be writable by that user; named volumes need nothing (#369).

---

## [0.0.35] - 2026-12-04

### Features
- Images and PDFs in chat completions for Claude, Gemini, Vertex and Bedrock (OpenAI-compatible providers already passed them through); attachments are rejected on hops that anonymize PII (#355)
- Playground: attach images and PDFs (button, drag and drop, paste), downscaled in the browser, kept in memory only (#354)
- Budget alerts: notify a webhook (HMAC-signed), Slack or Microsoft Teams when token or cost budgets cross thresholds per org, team, user or key; delivered exactly once per threshold and window, also across instances and restarts (#356)
- Tokens-per-minute limits on orgs, teams, members and keys, counted without prompt-cache reads, shared through Redis across instances (#357)
- List price suggestions for models from the open model database models.dev: shown in the model dialogs and a review dialog, applied only when an admin confirms; optional daily refresh (#358)
- Wildcard model entries such as `claude-*`: one entry serves every matching model id of a provider, with per-model usage, costs and access control (#361)

### Fixes
- Redis rate limiting degrades to local counters during an outage instead of slowing every request; one log line per outage (#357)
- Gemini streaming usage uses the reported total and no longer resets to zero on a final chunk without usage (#357)
- Oversized requests get a JSON `413 request_too_large` on all routes (#355)
- Test stability for Redis outage and minute-boundary tests (#359, #360)

### Security
- Security hardening of the Admin API

### Upgrade notes
- Migrations `0025_budget_alerts`, `0026_tokens_per_minute` and `0027_model_probe_model` run automatically.
- In dual-port mode the admin port accepts request bodies up to `server.admin.max_request_body` (default 8 MiB); raise it for larger Playground attachments. Single-port mode uses the proxy limit as before (#355).
- Budget alerts and list price refresh are configured with `settings.budget_alerts.allow_private_destinations` and `settings.pricing.catalog_refresh` (both off by default) (#356, #358).
- Wildcard entries need an explicit flag (`match: prefix` / `match_prefix: true`); existing model names are unchanged. With a cost limit, requests to a model without a price through a wildcard entry are rejected with `400 model_unpriced` (#361).

---

## [0.0.34] - 2026-12-02

### Features
- Per-model `drop_params` (YAML, Admin API, UI): listed request parameters are removed before forwarding, for chat completions, `/v1/messages` and `/v1/responses`, including fallback hops. Claude 5.5 models reject `temperature`, `top_p` and `top_k`; set `drop_params: [temperature, top_p, top_k]` on them so OpenAI-compatible clients keep working (#332)
- Rotated API keys keep their daily and monthly token and cost budget; the old key in its grace period counts toward the same budget, and budget limit changes apply to every key of the rotation chain. Request rate limits stay per key (#349)
- Playground: temperature is optional and off by default ("Model default temperature") (#330)

### Fixes
- Cost budgets are counted at nano-USD precision; requests cheaper than 0.5 µUSD (e.g. small embeddings) now count, and small requests are no longer booked a few percent low (#348)
- Editing a load-balanced model through the Admin API or UI no longer removes its deployments from routing until a restart; deployments whose stored key cannot be decrypted are excluded instead of routed without a key; renames swap atomically (#332)
- Deleting a user removes their org and team memberships and revokes their user and session keys on all instances (#350)
- `X-Request-Id` on responses is always VoidLLM's id; a well-formed upstream id is exposed as `X-Upstream-Request-Id` (#350)
- Anthropic, Gemini, Vertex and Bedrock models return a clean 400 for endpoints they cannot serve (`/v1/embeddings`, `/v1/completions`, images, audio, rerank, score) instead of a broken upstream call; deployments and fallback models that can serve the endpoint are still used (#350)
- Malformed JSON returns "invalid JSON body", wrong field types "invalid request body"; wrong HTTP methods on POST-only `/v1` routes return 405 with `Allow` (#350)
- Translated chat completions (Anthropic, Gemini, Bedrock) carry one stable `chatcmpl-` id per request plus `created` and `model` on every response and stream chunk (#350)
- License tests no longer depend on the current date (#331)

### Security
- Security hardening of the admin UI and user deletion (#350)
- react-router 7.18.6 (#351)

### Upgrade notes
- Database migrations `0023_model_drop_params` and `0024_api_key_budget_lineage` run automatically (#332, #349)
- While old and new versions run side by side during the upgrade, cost budgets may be exceeded for up to about one DB refresh interval, because the two versions keep separate shared cost counters. Token budgets are unaffected (#348)
- Requests to Anthropic, Gemini, Vertex and Bedrock models on endpoints other than chat completions now get 400 locally (#350)
- Wrong HTTP methods on POST-only `/v1` routes (incl. HEAD and OPTIONS) return 405 instead of 400 (#350)
- `X-Request-Id` is no longer replaced by the upstream provider's id (#350)

### Dependencies
- react-router-dom 7.18.6, actions/setup-go 7.1.0 (#351)

---

## [0.0.33] - 2026-11-30

### Features
- Cost budgets (Pro): daily and monthly cost limits for orgs, teams, users and keys, enforced alongside token budgets. Requests over budget get `429 cost_limit_exceeded` with `Retry-After` and `x-should-retry: false`; on `/v1/responses` the error type is `insufficient_quota`, so Claude Code and Codex CLI stop instead of retrying. Amounts are decimal strings in `settings.currency` (default USD); models without pricing count as 0 (#319, #321)
- `GET /api/v1/budgets/status`: role-scoped token and cost budget usage per org, team, user and key with UTC reset times, warnings at 80% and a list of unpriced models (#324)
- UI: cost limit fields next to the token limits (locked without a Pro license), budget bars and warnings on the dashboard from the same counters that enforce budgets (#324)
- Token and cost budgets are shared across instances through Redis; without Redis each instance enforces its own view as before (#302)
- Limit and API key changes apply on all instances immediately (#301, #326)
- UI: correct totals on list pages, live usage windows, role-aware views, running version in the sidebar (#299)
- UI: error boundary, request timeouts, accessibility fixes, return to the previous page after login, session expiry notice (#300)
- Helm: `config.settings.currency` (#325)

### Fixes
- Hourly usage rollups were not written on PostgreSQL; missing hours are backfilled once on startup (#303)
- Redis client messages go through the application log, deduplicated, with credentials redacted (#326)
- Budget status percentages are rounded; `key_prefix` example in the config reference is quoted so it parses (#326)
- MCP tests no longer hang in CI (#327)

### Security
- Security hardening of API key scope and API docs assets. Thanks @arhuman ([KwalitAI](https://kwalitai.com)) for the review (#328)

### Upgrade notes
- Database migration `0022_cost_limits` adds the cost limit fields (#319)
- Cost limits require a Pro license; without it they can be stored but are not enforced (#319, #321)
- Team-bound user keys whose owner is no longer a member of that team stop working. Keys the caller cannot see return 404 instead of 403 (#328)
- Only org admins and above change team limits (#301)
- With Redis, budgets are counted across all instances; a single Redis endpoint is required, Redis Cluster is not supported (#302)

### Dependencies
- gofiber/fiber/v3 3.7.0, jackc/pgx/v5 5.12.0, modernc.org/sqlite 1.62.0, grpc 1.85.0, prometheus/client_golang 1.25.0, golang.org/x/net 0.62.0, golang.org/x/crypto 0.59.0; UI dev tooling and GitHub Actions updates (#318, #320)

### Docs
- Cost budgets, shared budget counters and the budget status endpoint (#325)
- SECURITY.md: no bug bounty program (#322)

---

## [0.0.32] - 2026-11-22

### Features
- Native `POST /v1/messages`, `/v1/messages/count_tokens` (provider `anthropic`) and `POST /v1/responses` (providers `openai`, `custom`, `vllm`, `ollama`), so Claude Code and Codex CLI run through VoidLLM with the same keys, model access, limits, budgets and usage tracking. `x-api-key` is accepted on `/v1/*` when no `Authorization` header is sent; `anthropic-version`, `anthropic-beta` and `OpenAI-Beta` are forwarded after validation; `/v1/responses` is stateless (#297)
- Limit rejections send `Retry-After`; token-budget rejections also send `x-should-retry: false` and, on `/v1/responses`, `error.type: insufficient_quota`, so clients stop instead of retrying until the reset (#297)
- Bedrock IAM auth (`bedrock_auth: iam`) via the AWS default credential chain (environment, profiles and SSO, IRSA and EKS Pod Identity, ECS and EC2 roles) with optional `bedrock_role_arn`; signed requests only go to Bedrock Runtime endpoints of the configured region (#288)
- 30-day Enterprise trial requested from the License page; expired licenses fall back to Community without a restart (#290)
- `POST /api/v1/auth/logout` ends the UI session on the server; the UI signs out when the session expires (#293)
- MCP server page offers config snippets for Claude Code and Cursor (#293)

### Fixes
- API keys keep working after a password change; only the revoked session keys are evicted from the key cache. Thanks @arhuman (#291)
- Graceful shutdown waits for running streams to finish instead of releasing them when the handler returns (#297)
- A load-balanced model whose deployment fails to save is rolled back in the UI, and the dialog keeps its values for a retry; Bedrock region and endpoint validation in the UI matches the server (#289)
- Org and team limit fields accept only whole numbers of 0 or more, in the UI and the API (#293)
- With a config file, `VOIDLLM_ADMIN_KEY`, `VOIDLLM_ENCRYPTION_KEY` and `VOIDLLM_LICENSE` are used when the file leaves them empty (#293)
- License dedup test waits for the marker instead of reading it once (#292)

### Security
- Revoked sessions are removed from the key cache on all instances (#293)

### Upgrade notes
- Database migration `0021_bedrock_auth` adds the Bedrock auth fields (#288)
- Sending `"api_key": ""` in a model or deployment update now clears the stored key (any provider). Creating a Bedrock model in `api_key` mode via the Admin API requires a key; a Bedrock `base_url` must not contain a query string or fragment (#288)
- Pricing: Pro 99 EUR/month, Enterprise 399 EUR/month, Enterprise Plus from about 1,000 EUR/month billed annually. Founding Member is no longer offered; existing licenses keep working (#290)

### Dependencies
- aws-sdk-go-v2 (`aws`, `config`, `credentials/stscreds`, `service/sts`) for Bedrock IAM auth (#288)

### Docs
- Coding agents guide (Claude Code, Codex CLI, MCP clients), API routes, Gemini and Vertex (#295, #297)
- Supply chain page; release images carry SBOM attestations (#294)
- Open WebUI with Ollama recipe (#296)

---

## [0.0.31] - 2026-11-18

### Features
- Native AWS Bedrock provider (`provider: bedrock`) via the Converse API with Bedrock API keys: chat and streaming, tools, prompt caching (`cache_control` to `cachePoint`) and cache token usage, region-derived endpoints with an override for FIPS and PrivateLink. Also usable as a deployment next to another provider (#265)
- `/v1/rerank` and `/v1/score` are served through the proxy for reranking models; rerank usage reported only as `total_tokens` is counted as prompt tokens. Thanks @martinsotirov (#266)
- Usage and cost reports show cached read and cache write tokens, the cache hit rate and estimated cache savings; model dialogs expose cached input and cache write prices (#264)

### Fixes
- Anthropic streams that skip `message_start`, send non-JSON data or an `error` event are aborted and recorded as incomplete instead of as complete requests with zero prompt tokens (#284)
- Translating adapters (Anthropic, Gemini, Vertex) answer rerank and score requests with `400 endpoint not supported for this model` instead of an empty completion (#266)
- MCP shutdown no longer reports an empty subscription registry as not drained under load (#267)

### Security
- Security hardening of user, membership and API key management permissions
- Security hardening of API key rotation and of team scope for service-account keys
- Security hardening of outbound request validation for MCP servers and the SSO connection test

### Upgrade notes
- Database migration `0020_bedrock_fields` adds the Bedrock model fields (#265)
- Organization admins can no longer change the password or email of, issue or rotate keys for, update or delete keys of, or change or remove the membership of system admins or other organization admins; a system admin is required. Password and email changes and key issuance for users who also belong to another organization are limited to the user and system admins. Organization admins cannot add a system admin to an organization.
- Keys of a service account that belongs to a team now carry that team's model access, MCP access, limits and budgets. Team keys and keys of team-bound service accounts stop working when the team is deleted.
- Rotating a key keeps its key-level model and MCP allowlists. Below org admin, only your own keys (and, for team admins, team keys of your team) can be rotated.
- The SSO connection test in the organization settings requires an `https` issuer that resolves to a public address and does not follow redirects.
- Release binaries and images are built with Go 1.26.11 (#285)

### Dependencies
- Go 1.26.11; go-jose 4.1.6, OpenTelemetry 1.47.0, golang.org/x/crypto 0.58.0, golang.org/x/sync 0.24.0, modernc.org/sqlite 1.60.1, sonic 1.15.4, brotli 1.2.7, klauspost/compress 1.20.2; UI dev dependencies and GitHub Actions (#285)
- Go, UI and Actions dependency updates (#263)

---

## [0.0.30] - 2026-09-30

### Features
- MCP protocol revision 2026-07-28 alongside the legacy era on the same endpoints, as MCP server, MCP client and transparent intermediary; the protocol version is negotiated per request and can be pinned per MCP server (#219)
- MCP `tools/list` against upstreams follows `nextCursor` pagination (#219)
- With Code Mode enabled, VoidLLM listens to modern upstreams via `subscriptions/listen` and refreshes a server's tools when it announces a change; the built-in Code Mode server offers `subscriptions/listen` with `toolsListChanged` to its own clients (#219)
- Streaming pass-through for MCP responses with an idle timeout and a byte cap (#219)

### Upgrade notes
- **Breaking:** MCP endpoints validate a browser `Origin` header only against `settings.mcp.allowed_origins`; with no list configured, only localhost origins are accepted. Serving MCP to a browser under a real domain requires listing that domain. Requests without an `Origin` header (SDKs, CLI clients) are unaffected. VoidLLM warns at startup when the list is empty (#219)
- Database migration `0019_mcp_protocol_version` adds the per-server protocol version (#219)
- `server.proxy.write_timeout: 0` is not supported (it falls back to 120s); raise it to an explicit duration such as `1h` for long-lived MCP streams. In dual-port mode MCP streams are capped at 120s and end gracefully so clients reconnect (#219)

---

## [0.0.29] - 2026-09-30

### Security
- Security hardening of MCP access scoping (#257)

---

## [0.0.28] - 2026-09-28

### Security
- Security hardening of the PII filter: request fields beyond the standard chat, completion and embedding fields are now covered, and function names are validated (#240)

### Upgrade notes
- With the PII filter enabled, every request field except `model` is scanned and pseudonymized where PII is detected (restored in responses as before). This includes provider-specific fields such as `chat_template_kwargs` or `metadata` and the inputs of rerank and score requests.
- Function and tool names must be identifiers (`A-Z a-z 0-9 _ . + -`, up to 128 characters) and must not look like PII; a name that looks like an email address or contains a phone, tax or card number is rejected with 422. `logit_bias` must map token IDs of up to seven digits to numbers.

### Dependencies
- gRPC 1.83.2 with the fix for an upstream security advisory, plus golang.org/x patch updates (#235)

---

## [0.0.27] - 2026-09-27

### Fixes
- Daily token budgets are enforced across restarts. Usage events were stored with a timestamp format that range queries compared as text, so the startup seed missed all of today's usage and daily budgets started from zero after every restart or deploy. The same mismatch dropped the whole start date from usage reports and included events after the end time (#226, #237)
- Usage and MCP usage events are stored in one canonical UTC format and hourly rollups use the event time; `group_by=hour` works on PostgreSQL (#237)
- Common OpenAI request fields work with Anthropic upstreams: `stop`, `parallel_tool_calls`, `user`, the `developer` role and `temperature` above 1 are translated instead of causing a 400. A system message with array content is no longer dropped, and per-part `cache_control` is kept (#238)
- Anthropic streams send a usage chunk, including cached tokens, when the client requests `stream_options.include_usage` (#238)

### Security
- Security hardening for request handling and key expiry validation (#237, #238)

### Upgrade notes
- The first start after upgrading rewrites historical usage timestamps once; progress is logged. On PostgreSQL with multiple replicas, upgrade all instances promptly.
- `expires_at` on API key create and update must be an RFC3339 timestamp; other values are rejected with 400.
- Requests to Anthropic models that send a top-level `system` or `stop_sequences` field are rejected with a 400 asking for a system message or `stop` instead. Malformed values for translated fields are rejected by the proxy with a specific message.

---

## [0.0.26] - 2026-09-26

### Features
- Per-user limits. Organization admins can set token budgets and request rate limits on a user's organization membership. They apply across every API key the user owns in that organization, alongside the existing organization, team and key limits, with the most restrictive limit winning. Manage them on the Users page or via `PATCH /api/v1/orgs/{org_id}/members/{membership_id}`

### Security
- Security hardening for API key authorization and the key lifecycle. See the upgrade notes below for behavior changes

### Upgrade notes
- API key limits can only be set or changed by organization admins, and by organization-level service accounts for keys other than their own. Members and team admins can no longer change them
- Service account keys follow their service account's team scope: keys of a team-bound service account act with team admin rights, not organization-wide admin rights. Automation that needs organization-wide access should use an organization-level service account
- Deleting a user, removing a user from an organization, or deleting a service account revokes the affected API keys immediately

### Documentation
- `server.proxy.max_stream_duration` is documented, and the troubleshooting entry for cut-off streams now names the actual cause and how `write_timeout` and per-model `timeout` interact with it (#224)

### Dependencies
- Updated gRPC, OpenTelemetry, golang.org/x/crypto, fasthttp, sonic, go-redis, go-oidc, React, React Router, Vitest and GitHub Actions, including fixes for security advisories in gRPC and the frontend router (#234)

### Internal
- Two timing-dependent tests are deterministic now (#234)

---

## [0.0.25] - 2026-07-26

### Features
- Cached prompt tokens are tracked and priced. Every major provider bills tokens served from a prompt cache differently from fresh input, and cache writes differently again, so a single input rate drifted from the real bill the better a customer's cache hit rate was. Models gain optional cached-input and cache-write prices; when they are unset the cost is calculated exactly as before (#188)

### Fixes
- A `429` from an upstream deployment now fails over to the next one instead of being returned to the client. It is also no longer recorded as a circuit-breaker success, which previously reset the accumulated failure count for that deployment. The deployment enters a short cooldown derived from `Retry-After`, and model-level fallback treats a rate limit as a reason to fall back (#185)
- Anthropic prompt and total token counts were under-reported whenever prompt caching was used, because the separate cache-read and cache-write counters were discarded. That also under-consumed token budgets, since those read the total (#188)
- Health probes are built the way each provider expects. They were OpenAI-shaped for every upstream, so probes against Anthropic, Gemini, Azure and Vertex failed permanently, showing a wrong "degraded" status and spending a billable request on every interval. The same applied to the admin connection test, where an operator adding a correctly configured model was told it was broken (#190)
- Probes with no equivalent for a provider, such as a model list on Azure, now report as not applicable rather than as a failure. Skipped model types previously reported success for a probe that never ran (#190)
- Dropdowns opened from a table are no longer clipped by the table's scroll container, and they follow the trigger on scroll and resize (#192)
- Dropdowns can be operated by keyboard. Arrow keys, Home, End and Enter did nothing unless the dropdown had a search box, which affects nearly every dropdown in the UI (#193)

### Security
- Dependency update addressing an advisory in the frontend build toolchain

### Internal
- The Helm chart is now published by the release workflow after the container image is built, so it can never reference an image that does not exist yet (#194)
- CI caches Go and npm dependencies (#186)

---

## [0.0.24] - 2026-07-24

### Fixes
- Deleting a model, user, organization, team, or deployment frees its name, email, or slug for immediate re-use. Previously the soft-deleted row kept the unique value, so re-creating a model with a previously used name failed with 409 - and re-inviting a deleted user's email or re-provisioning a deleted SSO identity failed the same way. The migration also unblocks values held by rows deleted before the fix, so existing installations need no manual cleanup (#173)

### Security
- Dependency updates addressing security advisories in the Go standard library extensions, the gRPC client, and the frontend router (#174, #175, #176)

### Documentation
- The logging configuration (level and format) is now documented, including how to enable debug logs and what the debug level adds. The no-content-logging guarantee is stated precisely: LLM prompts, responses, and detected PII values never appear in logs at any level (#177)

---

## [0.0.23] - 2026-07-21

### Fixes
- The Playground keeps the model you picked when you switch to another tab and back, instead of resetting it to the first model of that tab (#170)

### Security
- Fixed a dependency advisory affecting the frontend build toolchain (#163)
- Fixed a further build-toolchain advisory that required moving to Vite 8 (#165)
- Workflow tokens are scoped more tightly: two redundant top-level `permissions` grants were removed, so every job now runs with only the permissions it declares for itself (#168)

### Dependencies
- Go: fiber 3.2.0 -> 3.3.0, grpc 1.81.0 -> 1.81.1, modernc.org/sqlite 1.50.1 -> 1.52.0, pgx 5.9.2 -> 5.10.0, otel 1.43.0 -> 1.44.0, x/net 0.53.0 -> 0.55.0, x/crypto 0.50.0 -> 0.52.0 (#161)
- Base images: alpine 3.21 -> 3.24, node 20 -> 24 LTS. The CI toolchain moves to node 24 alongside the release image so both build on the same runtime (#164)
- GitHub Actions: checkout v7, codecov-action v7, setup-go v7, setup-qemu-action v4.1.0, and codeql-action v4 across init, analyze and upload-sarif (#162, #167)
- UI: react 19.2.7, @tanstack/react-query 5.101.4, vite 8.1.5, @vitejs/plugin-react 6.0.3, eslint 10.7.0 (#163, #165, #170)

---

## [0.0.22] - 2026-07-21

### Features
- PII anonymization (opt-in, early/beta): structured PII (IBAN, email, phone, credit card, tax ID) in outbound prompts is replaced with deterministic per-organization pseudonyms before the request leaves to an external provider, and restored in the response, including token-by-token while streaming (message content and tool-call arguments). No prompt or response content, PII, or pseudonyms are ever persisted or logged. Structured detection is regex-based; unstructured PII (names, places, operator terms) is covered by the opt-in gazetteer below; transformer-based NER is planned. Off by default (#134, #135, #137)
- Gazetteer-based detection (opt-in): an in-process, language-neutral matcher catches unstructured PII the regex misses - names, places, company forms, and operator-supplied terms (customer/project/employee names). Curated German first-name and city packs are bundled; operators can load their own term lists for any language. No model/NER required. Off by default (#143, #145)
- Native tool-call support for the Anthropic and Gemini providers: OpenAI-style tool calls are translated to and from the Anthropic Messages and Gemini generateContent APIs across requests, responses, and streaming, including alongside the PII firewall (#138, #139)

### Fixes
- The PII firewall no longer rejects messages with `null` content (e.g. assistant messages carrying only `tool_calls`), so multi-turn tool conversations work with anonymization enabled (#136)
- Streaming tool calls are delivered more reliably: provider adapters can emit multiple events per upstream chunk and fail closed on a malformed tool stream instead of silently dropping a tool call (#144)
- The dashboard Playground works in dual-port mode. It previously issued a same-origin request to the proxy API, which is not served on the admin port, so every request failed with 405 - in the topology the hardening guide recommends. Requests now go through an authenticated same-origin route that hands off to the proxy internally, so nothing needs configuring and access control, limits and anonymization apply unchanged (#153)
- Streaming responses that end without their terminal are no longer recorded as successful. The proxy now tracks how a stream ended and reports a truncated one as incomplete, while a client that simply hangs up is no longer counted as an upstream failure. Clients also receive an explicit error event when a stream is cut short instead of the connection merely stopping (#153)
- The Playground error banner shows the server's message for non-JSON errors instead of a bare status code, which was empty over HTTP/2 (#154)

### Documentation
- PII anonymization is now documented, including what it does *not* protect: it removes the link between a statement and a named person, but the statement itself still reaches the provider (#155)

---

## [0.0.21] - 2026-06-19

### Features
- Usage analytics (LLM and MCP) and the audit log now resolve user, key, team, organization, and service-account IDs to human-readable names instead of showing raw UUIDs. Audit actor names are resolved org-scoped so cross-org identities are never exposed (#125)
- The in-app "update available" dialog now renders release notes as formatted markdown instead of raw text (#132)

### Fixes
- Documentation: the README and pricing pages now show prices in EUR (matching billing) and list usage export as a Community feature, and the README gained an architecture overview, a "who it's for" section, and a production checklist (#131)

### Security
- Rebuilt the published container image on patched Alpine (3.21.7) and Go (1.26.4) to clear base-image and toolchain advisories. No application code changed (#126)

### Dependencies
- Go toolchain 1.26.1 → 1.26.4 and Alpine base image 3.21.6 → 3.21.7 (#126)

---

## [0.0.20] - 2026-06-16

### Features
- Brute-force protection on the login endpoint: per-IP rate limiting plus per-account lockout after repeated failed attempts. In-memory, per-process (single-instance; distributed throttling will follow with Redis) (#104)

### Fixes
- Rate limiter now enforces each scope against its own limit. Previously the most-restrictive limit across key/team/org was applied to every counter, so an org or team was incorrectly capped at the smallest key limit and requests were rejected with 429 too early (#102)
- Users created via the admin UI now receive an organization membership and can sign in. User creation now requires an organization and creates the user and membership atomically; a guard turns the previous login crash for org-less users into a clean error (#100, #105)
- Profile password change now actually changes the password and verifies the current password first. The previous flow silently dropped the new password and reported success without changing anything (#99, #106)

### Security
- Audit log descriptions now redact sensitive fields (passwords, API keys, auth tokens, OAuth/client secrets) instead of persisting request bodies verbatim. A migration clears historical `audit_logs` rows that may contain such values. Operators upgrading from an earlier version should rotate any secrets that were entered through the admin API before this release (#103)
- Closed upstream dependency advisories in `react-router` (#111) and `vite` (#112)

### Dependencies
- github.com/valyala/fasthttp 1.70.0 → 1.71.0 (#111)
- react-router-dom 7.14.2 → 7.17.0 (#111)
- vite 7.3.2 → 7.3.5 (#112)
- github.com/redis/go-redis/v9 9.18.0 → 9.19.0 (#80)
- google.golang.org/grpc 1.80.0 → 1.81.0 (#82)
- github.com/bytedance/sonic 1.15.0 → 1.15.1 (#84)
- modernc.org/sqlite 1.50.0 → 1.50.1 (#88)
- js-yaml 4.1.1 → 4.2.0 (#109)
- tailwindcss 4.2.2 → 4.2.4 (#81)
- typescript-eslint 8.58.0 → 8.59.2 (#85)
- CI actions: docker/setup-buildx-action 4.1.0 (#97), docker/login-action 4.2.0 (#96), docker/build-push-action 7.2.0 (#95), codecov/codecov-action 6.0.1 (#93), sigstore/cosign-installer 4.1.2 (#89)

---

## [0.0.19] - 2026-05-14

### Fixes
- Admin TLS configuration (`server.admin.tls`) is now actually applied in dual-port mode. Previously `tls.enabled: true` was a silent no-op - the schema and validation existed but no listener consumed the cert/key. In single-port mode (admin sharing the proxy port) configuring TLS now emits a WARN since external termination is expected there. Thanks to @martinsotirov for the fix (#92)

---

## [0.0.18] - 2026-05-13

### Fixes
- Startup panic when Code Mode is disabled - default config caused a nil pointer dereference of `SchemaTTL` in `app.go`. Thanks to @kernelb00t for the report (#87) and @SAY-5 for the fix (#90)

---

## [0.0.17] - 2026-04-30

### Features
- Code Mode response unwrapping — MCP ToolResult wrapper is stripped before results reach JS, so scripts work with plain values not protocol envelopes (#73)
- Code Mode output schema inference — return types are learned from the first successful tool call and persisted, surfacing as TypeScript via `search_tools` (#73)
- Code Mode tool descriptions rewritten with STRONG PREFERENCE / WORKFLOW / PATTERNS guidance to push LLMs toward chained calls and reduce sequential round-trips (#73)

### Security
- pgx 5.9.1 → 5.9.2 — SQL injection via dollar-quoted placeholder (low) (#75)
- vite 7.3.1 → 7.3.2 — arbitrary file read via dev-server WebSocket (high), path traversal in optimized-deps `.map` (medium), `server.fs.deny` bypass with queries (high) (#53)
- fiber 3.1.0 → 3.2.0 — cache middleware default key generator ignores query string (medium) (#77)
- postcss 8.5.x → 8.5.12 — XSS via unescaped `</style>` (medium) (#78)

### Dependencies
- go-oidc 3.17.0 → 3.18.0 (#67)
- fasthttp 1.69.0 → 1.70.0 (#70)
- golang.org/x/crypto 0.49.0 → 0.50.0 (#71)
- modernc.org/sqlite 1.48.0 → 1.50.0 (#76)
- react-router-dom 7.13.2 → 7.14.2 (#68)
- docker/build-push-action 7.0.0 → 7.1.0 (#66)
- actions/setup-node 6.3.0 → 6.4.0 (#74)

---

## [0.0.16] - 2026-04-12

### Features
- Model fallback chains - cross-model failover when all deployments of the primary are unavailable (Enterprise) (#45)
  - Configurable chain depth via `settings.fallback_max_depth`
  - Per-hop access control enforcement
  - Cycle detection at config, API, and runtime
  - Usage events track both requested and served model name
  - UI: Fallback Model dropdown in model create and edit dialogs
  - UI: depth-0 warning when fallback is configured but disabled

### Fixes
- Flaky MCP usage day-grouping test near midnight UTC

---

## [0.0.15] - 2026-04-07

### Features
- Configurable data retention for usage events and audit logs (#46)
  - Opt-in background cleanup job with per-table retention durations
  - Dialect-aware SQL predicate for correct SQLite and PostgreSQL behavior
  - Batched deletes with single-column timestamp indexes for efficient cleanup on large tables
- Admin UI update notification via GitHub release check
- PostgreSQL migration locking via advisory lock prevents concurrent-migration races (#48)

### Improvements
- Batch dependency updates: grpc 1.80.0, OpenTelemetry 1.43.0, go-jose 4.1.4, vitest 4.1.2 (#63)
- GitHub Actions workflow bumps: cosign-installer 4.1.1, docker/login-action 4.1.0, setup-node 6.3.0

### Fixes
- ESLint setState-in-useEffect violation in update notification component

---

## [0.0.14] - 2026-04-05

### Features
- MCP OAuth Client Credentials auth type with auto-discovery (#49)
- Google Gemini and Vertex AI provider adapter (8 providers total)
- MCP usage dashboard with tabbed layout - Overview, LLM, MCP (#44)
- Binary deployment documentation for Linux, macOS, Windows

### Improvements
- MCP usage queries with chronological ordering for time-based grouping
- Cross-org data handling in usage dashboard
- Shared credentials warning banner in MCP server dialogs
- Windows binary pauses on error exit to show error message
- 42 new tests for MCP usage queries, handlers, and health checker

---

## [0.0.13] - 2026-04-04

### Features
- MCP server health indicators in UI with auto-refresh (#43)
- Standalone binary support for Windows, Linux, macOS (#50)
- Cross-platform binaries in GitHub Release pipeline
- License instance identification via heartbeat
- Bench metrics sampler with realistic streaming scenario

### Improvements
- Comprehensive logging review: audit coverage for MCP, SSO, license, settings
- Key cache log noise reduced (INFO to DEBUG)
- Rate limit and token budget violations now logged
- Migration execution logged at INFO
- Failed login attempts audited
- Default DB path: ./voidllm.db for standalone, /data/voidllm.db for Docker
- SSRF-safe dialer for MCP health probes
- Heartbeat dedup via timestamp (replaces lock mechanism)
- Bounded concurrency for MCP health probes
- Stale MCP health entries cleaned up automatically

---

## [0.0.12] - 2026-04-03

### Fixes
- Usage dashboard: handle NULL team_id/key_id/user_id in aggregation queries (#51)
- License set via UI now persists to database across restarts
- License startup log shows source (database, config, or none)
- Heartbeat User-Agent includes VoidLLM version
- Updated embedded license public key

### Documentation
- README feature list as two-column table, removed em dashes
- Corrected GDPR compliance language

---

## [0.0.11] - 2026-04-02

### Documentation
- Restructured docs into 24 files with subdirectories (deployment/, models/, mcp/, security/, enterprise/, api/)
- Added getting-started guide, troubleshooting, and docs index
- All doc files include Astro frontmatter for website rendering
- Docs now live at [voidllm.ai/docs](https://voidllm.ai/docs)

### Helm Chart
- Fixed Artifact Hub indexing (removed empty signKey annotation)

### CI
- Pinned all GitHub Actions to commit hashes
- Added Cosign image signing and SLSA provenance
- Removed unused @astrojs/tailwind dependency conflict

---

## [0.0.10] - 2026-04-01

### Helm Chart
- Published to [Artifact Hub](https://artifacthub.io/packages/helm/voidllm/voidllm)
- Chart README with quick start and configuration examples
- Added icon, keywords, license annotation, documentation links

### Documentation
- Bootstrap credentials clarified in README Quick Start
- Artifact Hub badge added to README
- New pricing: Pro $49/mo, Enterprise $149/mo, Founding Member $999 lifetime

### Fixes
- OTel service version now uses build-time version instead of hardcoded value

---

## [0.0.9] - 2026-03-30

### Docker, Helm & Configuration

- **Fixed image registry** — Docker Compose now uses `ghcr.io/voidmind-io/voidllm`
- **Helm chart updated** — correct registry, MCP, Code Mode, and health check settings in values + configmap
- **Istio support** — optional Gateway + VirtualService templates (`istio.enabled: true`)
- **MCP servers in Helm** — static MCP server definitions via `config.mcpServers`
- **Example config expanded** — MCP, Code Mode, logging, health check, and enterprise sections

---

## [0.0.8] — 2026-03-30

### Performance

- **sonic JSON engine** — faster JSON serialization across all hot paths
- **In-memory caches** — MCP server lookups, access checks, and transport pooling moved out of the DB hot path
- **MCP Proxy overhead reduced 36%** — 670µs → 427µs P50 at 1000 RPS

### MCP Access Management

- **Closed-by-default for global servers** — organizations must explicitly grant access to global MCP servers (org-scoped and team-scoped servers are unaffected)
- **MCP Access API** — `GET/PUT /orgs/:org_id/mcp-access` (and team/key variants) for managing server allowlists
- **Org MCP Access tab** — new tab in Organization settings to toggle global server access
- **Team MCP Access tab** — restrict MCP access within org allowlist per team

### Benchmark

- **Go benchmark CLI** — 6 scenarios (quick, sustained, burst, large-payload, mixed, endurance) using Vegeta load testing library
- **Benchmark results** — LLM Proxy 442µs P50, MCP Proxy 427µs P50, Code Mode 3.35ms pure JS / 32µs warm eval

### Breaking Changes

- MCP access at org level is now closed-by-default. Existing installations with global MCP servers must grant org-level access via the new UI or API after upgrading.
- ToolCache is keyed by server ID instead of alias.

---

## [0.0.7] — 2026-03-29

### Code Mode

- **WASM-sandboxed JS execution** — LLMs write JavaScript to orchestrate multiple MCP tool calls in one execution (QuickJS via Wazero, pure Go, no CGO)
- **3 Code Mode tools** — `list_servers`, `search_tools`, `execute_code` on dedicated `/api/v1/mcp` endpoint
- **ES6 Proxy dispatch** — dynamic tool routing, any tool name characters supported
- **TypeScript type declarations** — auto-generated from tool schemas, injected at `tools/list` time
- **Console capture** — `console.log/warn/error` output returned in execution results
- **Per-tool blocklist** — admins block specific tools from Code Mode via API and UI
- **Persistent tool cache** — tool schemas stored in DB, zero HTTP calls on startup, 24h background refresh
- **Execution history** — UUIDv7 per execution groups tool calls for tracing
- **SSE transport detection** — deprecated SSE servers auto-detected and deactivated
- **MCP server split** — Code Mode at `/api/v1/mcp`, management tools at `/api/v1/mcp/voidllm`
- **Tools list UI** — expanded row shows all tools per server with block/unblock buttons
- **Code Mode toggle** — per-server enable/disable in UI and API
- **Refresh tools endpoint** — force re-fetch tool schemas with 60s cooldown

---

## [0.0.6] — 2026-03-28

### MCP Gateway

- **Built-in MCP server** — 6 management tools (list_models, get_model_health, get_usage, list_keys, create_key, list_deployments)
- **MCP Gateway proxy** — register external MCP servers, proxy tool calls with auth and access control
- **Scoped access control** — global, org, and team-level MCP server registration
- **MCP access tables** — org/team/key allowlists (most-restrictive-wins)
- **Session management** — auto-initialize, Mcp-Session-Id forwarding, session re-init on expiry
- **YAML config sync** — MCP servers from `voidllm.yaml` synced to DB at startup
- **Async tool call logging** — fire-and-forget batch writes to `mcp_tool_calls`
- **MCP Servers UI** — CRUD, scope selector, auth type tabs, test connection, source badges
- **Prometheus metrics** — tool call counts, duration, transport errors

---

## [0.0.5] — 2026-03-26

### Multi-Deployment Load Balancing

- **Load balancing** — multi-deployment models with round-robin, least-latency, weighted, and priority routing strategies
- **Automatic failover** — retry on 5xx/timeout/connection error, per-deployment circuit breakers
- **Health-aware routing** — unhealthy deployments skipped, all-unhealthy fallback
- **Deployment CRUD** — Admin API + UI for managing deployments per model
- **Create Model dialog** — mode switch (Single Endpoint / Load Balanced)
- **Expandable deployment rows** — Models page shows per-deployment health, provider, base URL
- **Table component** — generic `renderExpandedRow` support
- **ARM64 Docker images** — multi-arch builds (linux/amd64 + linux/arm64)
- **Cross-compile Dockerfile** — builds in ~2.5 min instead of ~20 min
- **Flexible encryption key** — accepts base64 or any string >= 16 characters (SHA-256 derived)
- **Default config fallback** — start with just `VOIDLLM_ENCRYPTION_KEY` env var, no config file needed
- **Bootstrap log ordering** — credentials shown after server start, cleared from memory after print
- **Codecov integration** — coverage reporting in CI with badge
- **Admin API tests** — models, invites, model aliases, model access (3700+ lines)
- **Router tests** — 23 tests, 98.9% coverage
- **Deployment tests** — 11 DB + 14 API tests with IDOR checks

---

## [0.0.4] — 2026-03-24

### Model Types & Health Monitoring

- **Model types** — `model_type` field across full stack (chat, embedding, reranking, completion, image, audio, tts)
- **Playground tabs** — type-based tabs (Chat / Embedding / Completion), shown dynamically
- **Embedding interface** — text → vector display + cosine similarity comparison
- **Type badge** — color-coded type indicator on Models page
- **Type selector** — in Create and Edit Model dialogs
- **Health checker** — type-aware functional probe (skips non-chat types)
- **Upstream health monitoring** — 3-level probes (health, models, functional) with configurable intervals
- **Dashboard health section** — healthy/degraded/unhealthy model counts
- **Model performance table** — latency + throughput per model
- **Recharts integration** — AreaChart, DonutChart, HorizontalBar, MiniTable
- **Glassmorphism dialogs** — backdrop-blur, semi-transparent, purple border-top
- **Segmented pill tabs** — replaced underline tab styling
- **README badges** — Go Report Card, Release version, Go version

---

## [0.0.3] — 2026-03-23

### UI Redesign

- **Complete UI redesign** — premium dark theme across all pages
- **Dashboard** — stat cards with icons, usage charts, model performance, budget warnings
- **Playground** — split panel layout, advanced parameters, code blocks
- **Keys page** — stat cards, icon actions, key counts
- **GitHub Actions** — CI (Go + UI), Release (Docker to GHCR), CodeQL, OpenSSF Scorecard

---

## [0.0.2] — 2026-03-23

### Distributed Rate Limiting

- **Redis rate limiting** — Lua scripting for distributed rate limit enforcement
- **Checker interface** — pluggable rate limit backends (in-memory + Redis)

---

## [0.0.1] — 2026-03-23

### Initial Release

First tagged release. Includes all features developed during the pre-release phase:

#### Proxy
- OpenAI-compatible passthrough proxy (`/v1/*`)
- Streaming / SSE support with per-chunk usage extraction
- Provider adapters: Anthropic (full translation), Azure (URL mapping), vLLM, OpenAI, Ollama, custom
- Header sanitization, hop-by-hop stripping

#### Access Control
- Bearer token auth with HMAC-SHA256 hashing (O(1) lookup)
- Key types: user (`vl_uk_`), team (`vl_tk_`), service account (`vl_sa_`)
- RBAC: system_admin > org_admin > team_admin > member
- Org → Team → User → Key hierarchy
- Model access control (explicit-allow, most-restrictive-wins)
- Model aliases (org/team scoped)

#### Usage & Limits
- Async usage logging (buffered channel → batch DB write)
- Token counting from upstream responses (streaming included)
- Rate limits (requests per minute/day) at org, team, key level
- Token budgets (daily/monthly) with real-time enforcement
- Cost estimation per request (configurable per-model pricing)
- TTFT + TPS metrics per request

#### Web UI
- Dashboard, Playground, Keys, Teams, Users, Service Accounts, Models, Usage, Settings, License pages
- Login + session auth, invite token system, role-aware sidebar
- Cost reports, usage export (CSV/JSON)

#### Enterprise
- Audit logs — async middleware, filterable API + UI
- SSO / OIDC — Google, Azure AD, Okta, Keycloak, auto-provisioning, group sync
- License verification — Ed25519 JWT, offline-verifiable, feature gating
- OpenTelemetry tracing — OTLP/gRPC export

#### Infrastructure
- Graceful shutdown with phased drain
- Per-model timeouts and circuit breakers
- 14 Prometheus metrics
- Request ID correlation (UUIDv7)
- SQLite (default) + PostgreSQL support
- Redis (optional) for distributed rate limiting
- Bidirectional database migration tool
- Helm chart with PG/Redis subcharts
- 3-stage Dockerfile (Node → Go → Alpine)
- Key rotation with 24h grace period
