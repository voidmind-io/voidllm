---
title: "API Reference"
description: "Authentication, endpoints, error codes, and Swagger UI"
section: api
order: 1
---
# API Reference

VoidLLM exposes two API surfaces: the **Proxy API** (OpenAI-compatible, for LLM requests) and the **Admin API** (for management).

## Authentication

All requests require an API key in the `Authorization` header:

```
Authorization: Bearer vl_uk_...
```

On the proxy routes (`/v1/*`) the key can instead be sent in an `x-api-key` header, which is what Anthropic SDKs send by default. `x-api-key` is only read when the request has no `Authorization` header at all; an `Authorization` header, even an empty one, always takes precedence. The Admin API accepts only `Authorization: Bearer`.

Key types: `vl_uk_` (user), `vl_tk_` (team), `vl_sa_` (service account), `vl_sk_` (session).

## Proxy API (`/v1/*`)

The proxy forwards requests to upstream LLM providers. Any OpenAI-compatible endpoint works:

| Endpoint | Description |
|---|---|
| `POST /v1/chat/completions` | Chat completions (streaming supported) |
| `POST /v1/completions` | Text completions |
| `POST /v1/embeddings` | Text embeddings |
| `POST /v1/rerank` | Document reranking (OpenAI-compatible backends such as vLLM; not available for Anthropic, Gemini, Vertex or Bedrock models) |
| `POST /v1/score` | Text pair scoring (OpenAI-compatible backends such as vLLM; not available for Anthropic, Gemini, Vertex or Bedrock models) |
| `POST /v1/images/generations` | Image generation |
| `POST /v1/audio/transcriptions` | Audio transcription |
| `POST /v1/audio/speech` | Text to speech |
| `GET /v1/models` | List available models. A wildcard entry such as `claude-*` is listed as the concrete model ids that the entry's provider reports for the configured key (refreshed hourly in the background, the price catalog is the fallback until the first list arrives), limited to the ids the key may use, see [Pattern entries](../configuration.md#pattern-entries) |
| `POST /v1/messages` | Anthropic Messages API, native passthrough (streaming supported). `provider: anthropic` only, see [Native endpoints](#native-endpoints) |
| `POST /v1/messages/count_tokens` | Anthropic token counting, native passthrough. `provider: anthropic` only |
| `POST /v1/responses` | OpenAI Responses API, native passthrough (streaming supported). `provider: openai`, `custom`, `vllm` or `ollama` only |

Before forwarding, VoidLLM checks that the request body is within the size limit (`server.proxy.max_request_body`, default 20 MB) and parses it to read the `model` field, which is required. It then applies rate limits and token and cost budgets and resolves the model. It does not validate the rest of the body. The upstream provider handles that, except where an adapter translates the request for the provider. Paths other than those listed above are rejected with `400 unsupported API endpoint`.

### Native endpoints

`/v1/messages`, `/v1/messages/count_tokens` and `/v1/responses` are forwarded in their own wire format, without translation. They are meant for clients that speak these APIs natively, such as Claude Code and Codex CLI (see [Coding Agents for Teams](../guides/coding-agents.md)).

| Endpoint | Supported providers | Upstream URL |
|---|---|---|
| `POST /v1/messages`, `POST /v1/messages/count_tokens` | `anthropic` | `{base_url}/v1/messages`, `{base_url}/v1/messages/count_tokens` |
| `POST /v1/responses` | `openai`, `custom`, `vllm`, `ollama` | `{base_url}/responses` |

- **Other providers:** a request for a model whose provider does not support the endpoint is rejected with `400 endpoint not supported for this model`. For a model with several deployments, only deployments with a supporting provider are used, and fallback models without one are skipped.
- **Methods and sub-resources:** only `POST` is accepted. Other methods and sub-resources such as `GET` or `DELETE /v1/responses/{id}` are rejected with `400 unsupported API endpoint` before any limit is charged.
- **Request body:** forwarded as sent, except that the `model` field is rewritten when an alias was used, `/v1/responses` gets a `store: false` default (see below), and the body is pseudonymized when [PII pseudonymization](#pii-filtering-on-native-endpoints) applies to the deployment.
- **Headers:** `anthropic-version` (form `YYYY-MM-DD`, otherwise `2023-06-01` is sent) and `anthropic-beta` are forwarded on the Messages endpoints, `OpenAI-Beta` on `/v1/responses`. Beta headers are forwarded only when they are a comma-separated list of lowercase tokens without spaces, at most 512 bytes, and dropped otherwise. The upstream key from the model config is sent as `x-api-key` (Messages) or `Authorization: Bearer` (Responses). Upstream `Request-Id` and `anthropic-ratelimit-*` response headers are passed back to the client.
- **Limits:** rate limits, token and cost budgets and model access apply exactly as on `/v1/chat/completions`.

#### `/v1/responses` is stateless

VoidLLM does not proxy the server-side state of the Responses API:

- When the request has no `store` field, VoidLLM sets `store: false`, so the upstream does not persist the response. A `store` value sent by the client is kept.
- A request with a non-null `previous_response_id` or `conversation`, or with `background: true`, is rejected with `400 unsupported_parameter`. Send the full context in `input` instead.
- `GET /v1/responses/{id}` and `DELETE /v1/responses/{id}` are not supported (`400 unsupported API endpoint`).

#### Usage and cost

Usage is recorded the same way as for chat completions: prompt and completion tokens, cache read and cache write tokens (Messages) or cached input tokens (Responses), the estimated cost from the model's pricing, duration and, for streams, TTFT. If a client disconnects during a stream, VoidLLM keeps reading the upstream stream for up to 30 seconds without forwarding it, so the final token counts are still recorded and charged.

`/v1/messages/count_tokens` creates no usage record. It has no cost and does not use up token or cost budget, but it counts against request rate limits, and a key whose budget is exhausted is rejected there too.

No prompt or response content is stored, logged or persisted on these endpoints, the same as on all others.

#### PII filtering on native endpoints

When [PII pseudonymization](../security/pii.md) is enabled, native requests are pseudonymized like chat completions: the same per-model and per-deployment `pii_filter` rules decide, per hop, whether the upstream receives pseudonyms (public destination by default) or the original (private destination by default, or `pii_filter: false`). The response is restored for the client, including streams, and a pseudonym split across stream events is never emitted in pieces.

- **Request fields that are scanned:** on `/v1/messages` and `/v1/messages/count_tokens` the `system` prompt (string or blocks), message content (string or `text`, `tool_use` (all string values of `input`), `tool_result` and `search_result` blocks), `tools[].description` and `input_schema`, `stop_sequences`, `metadata` and every other field. On `/v1/responses` `instructions`, `input` (string, message items with `input_text`, `output_text` and `refusal` parts, `function_call` arguments, `function_call_output`, `custom_tool_call` and its output), `tools[].description` and `parameters`, `metadata` and every other field. Tool and function names are validated identifiers and never rewritten, as on chat completions.
- **Restored in the response:** text, tool call input (`tool_use.input`, `partial_json`, function call `arguments`, custom tool call `input`), citations, stop sequences and error messages, in complete bodies and in stream events.
- **Reasoning is not restored.** Anthropic `thinking` blocks and OpenAI `reasoning` items are signed or encrypted by the provider and sent back unchanged by the client. They are forwarded verbatim in both directions, so reasoning text can show pseudonyms to the client. Because they cannot be rewritten, a request is rejected with `422` when such a block has no signature or extra fields, repeats an original value found elsewhere in the request (case-insensitive), or contains a structured identifier that a non-name detector finds (email, IBAN, phone, card, tax ID and so on; IP addresses are ignored there). Name and word-list detectors are not applied to reasoning, because a genuine echoed block holds only pseudonyms and the lists would reject legitimate reasoning. Trade-off: a name that appears only in a replayed reasoning block, and nowhere else in the request, is not detected.
- **Serialized JSON in strings:** tool call `arguments`, custom tool `input` and tool results that hold JSON are decoded, their string values are scanned (so escaped spellings such as `\u0061lice@example.com` are seen) and rewritten in place; key order and formatting are kept. Nested JSON documents inside strings are decoded as well. Number literals and keys cannot be replaced by a string pseudonym, so a structured identifier (not a name) in a key, or a payment card number or a key-cued identifier in a number, is rejected with `422` (see [limits](../security/pii.md#what-it-does-not-protect)). This applies to tool inputs and every other JSON field too, and to text parts of tool outputs. Strings that are not JSON, including quoted text with a raw line break, are scanned as text. Restoration of tool arguments works the same way on complete bodies, and a response text that is a complete JSON object or array is restored as that document. In streams, `\u00XX` escapes of letters, digits and underscore in argument fragments (and in custom tool input that starts like JSON) are normalized to the plain character and held back until complete, so a pseudonym spelled with escapes is restored.
- **Context compaction is not supported while PII applies.** A request that enables it (`context_management` with a `compact_*` edit, a `compaction` block or item, `context_management` with a `compaction` entry on `/v1/responses`) is rejected with `422 context compaction is not supported while the PII filter is active for this model`, because the compacted state is opaque and cannot be pseudonymized.
- **`count_tokens`** is pseudonymized too, so the count is the one for the body that would be sent. Pseudonyms are not the same length as the originals, so the count can differ slightly from the count for the original text.
- **Attachments:** `image` and `document` blocks (also inside tool results) and `input_image`, `input_file` and `input_audio` parts are not sent to a deployment the PII filter applies to, exactly as on chat completions: `400 attachments_not_anonymizable`, unless a deployment or fallback without the filter can serve the request.
- **Rejected with `422` (fail-closed):** content the walkers cannot inspect safely, such as unknown block, item or tool types, server-executed and hosted tools (web search, code execution, MCP connector, file search), `item_reference` items, a `thinking` block without a signature or with extra fields, and malformed shapes. Nothing is forwarded to a deployment the PII filter applies to.
- **Not supported while PII applies:** a stored prompt template (`prompt` on `/v1/responses`, like `previous_response_id` and `conversation`) is rejected with `422`, because it is resolved server-side and its variables can carry files and images that cannot be inspected.
- **`logprobs` are not returned.** Token texts can hold fragments of pseudonyms and cannot be restored. Text delta and done events carry `logprobs: []`, and any other `logprobs` value in a response is emptied. Hex digits of a pseudonym that a model writes in uppercase are restored like the lowercase form.
- **Which hop restores:** only a response from a deployment that received pseudonyms is restored. If a fallback without the PII filter answers, the response is passed on as is.
- **Unknown pseudonyms:** a string shaped like a pseudonym that VoidLLM did not issue for the request is passed on unchanged.
- **Responses withheld:** if a response cannot be restored reliably (for example repeated keys, a body that cannot be read or a stream that breaks the expected protocol), a non-streaming response is replaced by `502 pii_restore_aborted` and a stream ends with an `error` event (`response withheld by PII policy`). The usage of such a stream is still recorded. A stream event of the upstream that is not JSON ends the stream the same way and counts as an upstream failure; the other cases do not count against the upstream.

#### Errors on native endpoints

- **`/v1/messages` and `/v1/messages/count_tokens`:** errors created by VoidLLM (authentication, limits, unknown model, unsupported endpoint and so on) use the Anthropic error envelope, so Anthropic SDKs can parse them: `{"type":"error","error":{"type":"rate_limit_error","message":"token budget exceeded"}}` (`"cost budget exceeded"` for a cost budget). The `error.type` follows the status code: `authentication_error` (401), `permission_error` (403), `not_found_error` (404), `request_too_large` (413), `rate_limit_error` (429), `overloaded_error` (503), `invalid_request_error` (other 4xx), `api_error` (5xx).
- **`/v1/responses`:** VoidLLM errors use the standard envelope described under [Error Responses](#error-responses).
- **Upstream errors** are passed to the client unchanged, with the upstream status code.
- **Streams:** if a stream breaks off, VoidLLM ends it with an `error` event in the format of the endpoint (Anthropic or Responses).

## Admin API (`/api/v1/*`)

Management endpoints for organizations, teams, users, keys, models, and MCP servers. Roles are described in [RBAC](../security/rbac.md). Routes below are grouped as registered in `internal/api/admin/routes.go`.

Timestamps of stored records in Admin API responses (`created_at`, `updated_at`, `expires_at`, `last_used_at` and so on) and the `last_check` of model and MCP server health are RFC 3339 in UTC with second precision, for example `2026-12-01T09:30:00Z`, on SQLite and PostgreSQL alike. Values the server only passes through, such as `checked_at` of the update status, keep their own format.

### Current user
| Method | Endpoint |
|---|---|
| `GET` | `/api/v1/me` |
| `POST` | `/api/v1/me/password` |
| `GET` | `/api/v1/me/available-models` |
| `GET` | `/api/v1/usage/me` |
| `GET` | `/api/v1/dashboard/stats` |
| `GET` | `/api/v1/budgets/status` |

### Organizations
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/orgs` |
| `GET` | `/api/v1/orgs` |
| `GET` | `/api/v1/orgs/:org_id` |
| `PATCH` | `/api/v1/orgs/:org_id` |
| `DELETE` | `/api/v1/orgs/:org_id` |

`DELETE` answers `409` while a system admin belongs to no other organization. So does removing the only membership of a system admin.

### Users
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/users` |
| `GET` | `/api/v1/users` |
| `GET` | `/api/v1/users/:user_id` |
| `PATCH` | `/api/v1/users/:user_id` |
| `DELETE` | `/api/v1/users/:user_id` |

The last system admin who can sign in cannot be demoted or deleted, and a user without an organization cannot be made system admin (`409`). A request that concurrent changes of system admins or memberships keep interfering with also answers `409`; send it again. Changing `is_system_admin` applies at once. Setting a password ends the sessions of that user; a user setting their own keeps the current one. See [RBAC](../security/rbac.md#system-administrators).

### Org memberships
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/orgs/:org_id/members` |
| `GET` | `/api/v1/orgs/:org_id/members` |
| `PATCH` | `/api/v1/orgs/:org_id/members/:membership_id` |
| `DELETE` | `/api/v1/orgs/:org_id/members/:membership_id` |

### Teams
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/orgs/:org_id/teams` |
| `GET` | `/api/v1/orgs/:org_id/teams` |
| `GET` | `/api/v1/orgs/:org_id/teams/:team_id` |
| `PATCH` | `/api/v1/orgs/:org_id/teams/:team_id` |
| `DELETE` | `/api/v1/orgs/:org_id/teams/:team_id` |

### Team memberships
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/orgs/:org_id/teams/:team_id/members` |
| `GET` | `/api/v1/orgs/:org_id/teams/:team_id/members` |
| `PATCH` | `/api/v1/orgs/:org_id/teams/:team_id/members/:membership_id` |
| `DELETE` | `/api/v1/orgs/:org_id/teams/:team_id/members/:membership_id` |

### Service accounts
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/orgs/:org_id/service-accounts` |
| `GET` | `/api/v1/orgs/:org_id/service-accounts` |
| `GET` | `/api/v1/orgs/:org_id/service-accounts/:sa_id` |
| `PATCH` | `/api/v1/orgs/:org_id/service-accounts/:sa_id` |
| `DELETE` | `/api/v1/orgs/:org_id/service-accounts/:sa_id` |

### Invites
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/orgs/:org_id/invites` |
| `GET` | `/api/v1/orgs/:org_id/invites` |
| `DELETE` | `/api/v1/orgs/:org_id/invites/:invite_id` |

An invite is refused like an expired one once its organization is deleted, or its creator is deleted or could no longer create it.

### API keys
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/orgs/:org_id/keys` |
| `GET` | `/api/v1/orgs/:org_id/keys` |
| `GET` | `/api/v1/orgs/:org_id/keys/:key_id` |
| `PATCH` | `/api/v1/orgs/:org_id/keys/:key_id` |
| `DELETE` | `/api/v1/orgs/:org_id/keys/:key_id` |
| `POST` | `/api/v1/orgs/:org_id/keys/:key_id/rotate` |

Rotating a key carries its daily and monthly token and cost budget over to the new key; the old key's usage during its grace period counts toward the same budget. Changing a daily or monthly token or cost limit on either key applies it to every non-deleted key of the lineage. Request rate limits stay per key.

### Models

`GET /api/v1/models/health` is open to any authenticated member. The other model routes require a system admin.

| Method | Endpoint |
|---|---|
| `GET` | `/api/v1/models/health` |
| `POST` | `/api/v1/models/test-connection` |
| `POST` | `/api/v1/models` |
| `GET` | `/api/v1/models` |
| `GET` | `/api/v1/models/:model_id` |
| `PATCH` | `/api/v1/models/:model_id` |
| `DELETE` | `/api/v1/models/:model_id` |
| `PATCH` | `/api/v1/models/:model_id/activate` |
| `PATCH` | `/api/v1/models/:model_id/deactivate` |
| `POST` | `/api/v1/models/:model_id/deployments` |
| `GET` | `/api/v1/models/:model_id/deployments` |
| `PATCH` | `/api/v1/models/:model_id/deployments/:deployment_id` |
| `DELETE` | `/api/v1/models/:model_id/deployments/:deployment_id` |

`POST /api/v1/models/test-connection` probes the provider with its models list, or for `azure`, `vertex`, `gemini` and `bedrock` with a minimal chat request. `model_name` is required for `gemini` and `vertex`, `azure_deployment` for `azure` and `bedrock_model_id` for `bedrock`. It answers with HTTP 200 whenever the probe could be run, and `success` tells whether the upstream accepted it. When the provider returned a model list, `models` holds its valid ids (sorted, at most 500), `total` the number of distinct valid ids and `truncated` whether `models` was cut off, so you can pick the exact upstream id. `GET /api/v1/pricing/catalog/models` searches the built-in price catalog for the same purpose, see [Model pricing](../models/pricing.md).

To test a saved model, send its `model_id` and leave `api_key` out (or empty): the stored key is then used, so it does not have to be entered again. This only happens when the provider and the address in the request, including its path (for Bedrock without `base_url` also the region), are the saved ones. If a key is stored and they differ, nothing is sent and `success` is false with a message asking for the key. A model without a stored key is tested without one. A typed `api_key` always takes precedence. A test never changes the model or its stored key; only saving does. When no `api_key` is sent, an unknown or deleted `model_id` answers 404; with an `api_key` the `model_id` is ignored. Redirects are not followed.

#### Stored upstream API keys

Upstream API keys are never returned. Every model and deployment object in these responses, including the deployments nested in a model, has a boolean `has_api_key` that says whether a key is stored. A model or deployment created with an `api_key` is stored together with it: if the request fails, nothing is created and it can be repeated.

A stored upstream API key belongs to the provider and address it was entered for. The API key has to be entered again when the provider or the address changes.

This applies to `PATCH` on a model and on a deployment. The address is the whole of `base_url`: scheme, host, port, path, query and fragment. For Bedrock with an empty `base_url` the `region` selects the address. Two values are the same address when they differ only in:

- trailing slashes of the path (not when the URL has a query or fragment),
- the case of the scheme or host (the zone of an IPv6 address is case sensitive),
- a default port 80 or 443 written out or left away, or leading zeros of a port,
- a user name and password in the URL.

Everything else is a change, also the letter case of the path: `%2F` is not the same as `/`, `%41` is not the same as `A`, and `..` or double slashes are not resolved. A change of the Azure deployment name or API version, or of the Vertex project or location, keeps the key. `azure_deployment`, `gcp_project` and `gcp_location` must not contain `/`, `\`, `?`, `#`, `%`, `..` or control characters, and must not be `.`; a create, update or connection test that sends such a value is rejected with `400`. Values already stored or set in `voidllm.yaml` are not checked.

If the provider or address changes on an entry with a stored key and the request has no `api_key` field, it is rejected with `400 api_key_required` and nothing is changed. Send the new key as `api_key`, or send `"api_key": ""` to remove the stored one. The rule also applies to the model's own key while the model is load balanced. A `409` means another request changed the address in the meantime; reload and retry.

Models and deployments defined in `voidllm.yaml` are handled differently: the file is applied at every start. If an entry without `api_key` changes the provider or address of an entry with a stored key, the change from the file is applied, the stored key is removed and a warning is logged, see [API keys of YAML models](../configuration.md#api-keys-of-yaml-models).

`POST /api/v1/users` returns the created user together with `org_id` and `org_role`, the organization membership that was created with it.

### Model access
| Method | Endpoint |
|---|---|
| `GET` | `/api/v1/orgs/:org_id/model-access` |
| `PUT` | `/api/v1/orgs/:org_id/model-access` |
| `GET` | `/api/v1/orgs/:org_id/model-access/options` |
| `GET` | `/api/v1/orgs/:org_id/teams/:team_id/model-access` |
| `PUT` | `/api/v1/orgs/:org_id/teams/:team_id/model-access` |
| `GET` | `/api/v1/orgs/:org_id/teams/:team_id/model-access/options` |
| `GET` | `/api/v1/orgs/:org_id/keys/:key_id/model-access` |
| `PUT` | `/api/v1/orgs/:org_id/keys/:key_id/model-access` |

### Model aliases
| Method | Endpoint |
|---|---|
| `POST` | `/api/v1/orgs/:org_id/model-aliases` |
| `GET` | `/api/v1/orgs/:org_id/model-aliases` |
| `DELETE` | `/api/v1/orgs/:org_id/model-aliases/:alias_id` |
| `POST` | `/api/v1/orgs/:org_id/teams/:team_id/model-aliases` |
| `GET` | `/api/v1/orgs/:org_id/teams/:team_id/model-aliases` |
| `DELETE` | `/api/v1/orgs/:org_id/teams/:team_id/model-aliases/:alias_id` |

### Usage
| Method | Endpoint |
|---|---|
| `GET` | `/api/v1/usage` |
| `GET` | `/api/v1/orgs/:org_id/usage` |
| `GET` | `/api/v1/mcp-usage` |
| `GET` | `/api/v1/orgs/:org_id/mcp-usage` |

### Audit logs
| Method | Endpoint |
|---|---|
| `GET` | `/api/v1/audit-logs` |

An entry's `org_id` is the organization that was changed; entries without one are visible to system admins only, see [Audit Logging](../enterprise/audit.md#which-organization-an-entry-belongs-to). Recording needs the `audit_logs` license feature. Reading does not, so entries stay available after a license ends. The response field `recording` says whether the instance records now; recording starts and stops only at a restart. PII policy writes appear with `resource_type=pii_policy`, see [Audit Logging](../enterprise/audit.md#pii-policy-changes).

### Other routes

These are registered in `internal/api/admin/routes.go`. Most of them are in the [OpenAPI spec](swagger.yaml) too, which is generated from the handler annotations. A few are not annotated yet and appear only here and in `routes.go`: `GET /api/v1/orgs/:org_id/available-mcp-servers`, `GET /api/v1/system/update-check` and the MCP transport routes. The spec is otherwise the complete reference:

- MCP server management: `/api/v1/mcp-servers`, `/api/v1/orgs/:org_id/mcp-servers`, `/api/v1/orgs/:org_id/teams/:team_id/mcp-servers`, and per-server routes under `/api/v1/mcp-servers/:server_id` (activate, test, blocklist, tools, refresh).
- MCP access control: `mcp-access` under the org, team and key paths, and `/api/v1/orgs/:org_id/available-mcp-servers`.
- Org SSO: `/api/v1/orgs/:org_id/sso` and `/sso/test`, plus `GET /api/v1/settings/sso` for the global configuration.
- Budget alerts (Pro): `GET` and `POST /api/v1/orgs/:org_id/budget-alerts`, `PATCH` and `DELETE /api/v1/orgs/:org_id/budget-alerts/:id`, `POST .../:id/test` and `GET /api/v1/orgs/:org_id/budget-alerts/events`. See the [Budget Alerts guide](../guides/budget-alerts.md).
- PII policies (Pro): `GET`, `PUT` and `DELETE` on `/api/v1/orgs/:org_id/pii-policy` and `/api/v1/teams/:team_id/pii-policy`, and `GET` on `.../pii-policy/effective`. `PUT` and `DELETE` accept `If-Match` with the `revision` of a previous read and answer `409 pii_policy_conflict` when the policy changed; without it the last write wins. Responses also carry `model_detection`. See [Per-organization and per-team policies](../security/pii.md#per-organization-and-per-team-policies-pro).
- PII statistics (Pro): `GET /api/v1/orgs/:org_id/pii/stats` (org admin) and `GET /api/v1/teams/:team_id/pii/stats` (team admin), with `from`, `to` and `group_by`. Counts only. See [Statistics](../security/pii.md#statistics).
- PII data protection report (Pro): `GET /api/v1/orgs/:org_id/pii/report` and `.../report.csv` (org admin), with `from` and `to`. See [Data protection report](#data-protection-report).
- License: `GET /api/v1/license` and `PUT /api/v1/settings/license`. Audit logs, OpenTelemetry tracing, SSO and Redis are started only at startup. `restart_required_for` lists those that are configured and now licensed but not running until a restart (`audit_logs`, `otel_tracing`, `sso_oidc`, `multi_instance`, or an empty list). `PUT` always returns it; `GET` returns it to system admins only. `GET` also returns `expires_in_seconds` for a license with an expiry: the time left by the server clock, 0 or less once it has ended. The answer is sent with `Cache-Control: no-store`. A license that has ended reports `expired` at once, also before the hourly check has switched the instance to Community. `GET` also returns `trial_used`: `true` when a trial has ended on this installation. Unlike `expired_trial` it stays `true` after a restart and after another license was activated. `GET` also returns `feature_catalog`, one entry per product feature with `id`, `name`, `plan` (`community`, `pro` or `enterprise`), `included` and `state` (`active`, `not_configured`, `restart_required`, `not_included` or `stops_on_restart`). `stops_on_restart` means that the license no longer includes the feature (`included` is `false`) but it keeps running until VoidLLM is restarted; it applies to audit logs, SSO, OpenTelemetry tracing and Redis, and only system admins receive it, others get `not_included`. `state` is absent when it is not known, for example when a configured feature failed to start, and for budget alerts. For other roles than system admin it is also absent for included features whose state depends on configuration that only system admins see.
- `GET /api/v1/system/update-check` for the cached update status, open to any authenticated key.

### Playground PII preview

`POST /api/v1/playground/pii-preview` shows what the provider would receive for a chat request, without calling it. The body is the chat completion body the Playground would send (`model`, `messages`). It needs the same authentication (session or API key) and model access as the Playground, has its own rate limit (below) and is not available on `/v1/*`. See [Playground preview](../security/pii.md#playground-preview).

Response `200`:

```json
{
  "applies": true,
  "reason": "ok",
  "coverage": "partial",
  "unfiltered_targets": 1,
  "messages": [{"role": "user", "text": "Mail PII_EM_0123456789abcdef01234567"}],
  "replacements": [{"pseudonym": "PII_EM_0123456789abcdef01234567", "type": "EMAIL", "original": "jane@example.com"}]
}
```

- `coverage` says how many of the possible targets the PII filter applies to: `all`, `partial` or `none`. The targets are every deployment of the model and of the models in its fallback chain, resolved with the key's model access. `applies` is true when the filter applies to at least one target. `unfiltered_targets` is only present for `partial` and counts the targets that receive the text unchanged (no names).
- `reason` follows `coverage`: `ok` for `all`, `partial` for `partial`, and for `none` the reason the targets share (`pii_disabled`, `model_private` or `pii_filter_off`) or `mixed_off` when they differ. When `applies` is false, `messages` and `replacements` are empty.
- `messages` has one entry per request message. `tool_calls` arguments (and custom tool inputs) follow the content, one per line; the legacy `function_call` field is not shown. `truncated: true` appears when more than 1000 replacements were found.
- Previews have their own limit of 60 per minute and key (in-memory, per process, over clock-aligned minutes, with a bound on the number of keys counted per minute), answered with `429` `preview_rate_limited` and a `Retry-After` header. They do not use up the request, token or budget limits.

Other errors use the proxy's codes, for example `model_access_denied`, `pii_detector_unavailable` (503) and `pii_policy` (422). Responses are sent with `Cache-Control: no-store`.

### Data protection report

`GET /api/v1/orgs/:org_id/pii/report?from=&to=` (org admin of that organization, or system admin; license feature `pii_governance`) returns one JSON document for a period. `GET /api/v1/orgs/:org_id/pii/report.csv` exports the counts of the same period as `day,team_id,team,team_deleted,model,type,count`. `from` and `to` follow the [statistics](../security/pii.md#statistics) rules: RFC3339, default the last 30 days, at most 400 days, half-open on hour buckets. Unlike the statistics, both report formats end at the latest with the start of the current UTC hour, round an end inside an hour up, and `period` returns what was covered. Both answers carry `Cache-Control: no-store`. Errors: `400 bad_request` (range), `403 forbidden` or `feature_unavailable`, `404 not_found`, and for the CSV `400 report_too_large` when the period holds more than 100000 rows.

The document has the fields `org`, `period`, `generated_at`, `version`, `stored_policies_match`, `policy`, `detectors`, `teams`, `models`, `detections`, `name_recognition`, `counting` and `limits`. It describes the policies the answering instance enforces. Term lists appear only as counts, for every caller. An organization may set the name recognition thresholds (`ner.min_score`, `ner.common_word_min_score`) less sensitive than the global configuration: the global floor covers PII on/off and the rule families, not these thresholds. See [Data protection report](../security/pii.md#data-protection-report-pro).

### Public routes

These need no API key:

| Method | Endpoint | Description |
|---|---|---|
| `POST` | `/api/v1/auth/login` | Log in with email and password |
| `GET` | `/api/v1/auth/providers` | Discover available login providers |
| `GET` | `/api/v1/invites/peek` | Look up an invite |
| `POST` | `/api/v1/invites/redeem` | Redeem an invite |
| `GET` | `/api/v1/auth/oidc/login` | Start OIDC login, only registered when an SSO provider is configured |
| `GET` | `/api/v1/auth/oidc/callback` | OIDC callback, only registered when an SSO provider is configured |

### MCP
| Method | Endpoint | Description |
|---|---|---|
| `POST` | `/api/v1/mcp/voidllm` | Built-in MCP tools |
| `POST` | `/api/v1/mcp/:alias` | Proxy to external MCP server |
| `GET` | `/api/v1/mcp/:alias` | Server-sent event stream for the same endpoint |
| `POST` | `/api/v1/mcp` | Code Mode tools, only registered when Code Mode is enabled |
| `GET` | `/api/v1/mcp` | Server-sent event stream for Code Mode, only registered when Code Mode is enabled |

MCP requests are subject to an Origin check.

### Limit fields

Orgs, teams and API keys accept the same limit fields on create (`POST`) and update (`PATCH`); org memberships (per-user limits) accept them on update:

| Field | Type | Meaning |
|---|---|---|
| `requests_per_minute`, `requests_per_day` | integer | Request rate limits |
| `tokens_per_minute` | integer | Tokens per clock minute, cached prompt-cache reads not counted |
| `daily_token_limit`, `monthly_token_limit` | integer | Token budgets |
| `daily_cost_limit`, `monthly_cost_limit` | decimal string | Cost budgets in US dollars |

`0` means unlimited for every field. Who may set which level is described in [RBAC](../security/rbac.md#who-may-set-limits).

Cost limits are sent as decimal strings such as `"25"` or `"12.50"`, with at most 6 decimal places and at most `"1000000000"`. A JSON number is accepted too and read from its literal text, never through a float. Signs, exponents and thousands separators are rejected with `400`. Responses always return a string with at least two decimal places, for example `"25.00"` or `"0.00"`. On `PATCH`, an omitted field (or `null`) leaves the stored value unchanged.

Setting a non-zero cost limit needs a Pro license; without one the request is rejected with `403 feature_unavailable` (`cost limits require a Pro license`). `"0"` is always accepted, and so is re-sending the value that is already stored on an update.

```bash
curl -X PATCH $VOIDLLM/api/v1/orgs/$ORG_ID/keys/$KEY_ID \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"daily_cost_limit": "5.00", "monthly_cost_limit": "80.00"}'
```

### Budget status

`GET /api/v1/budgets/status` returns the current usage of every token and cost budget the caller may see, read from the same counters that enforce them. Any authenticated key may call it; what it returns depends on the role:

- `org_admin` and above: the org and all of its teams, users (org memberships) and keys that have a budget set.
- `team_admin`: their team and its team keys, plus their own per-user budget and keys.
- `member`: their own per-user budget and keys.

```json
{
  "currency": "USD",
  "cost_enforced": true,
  "unpriced_models": ["llama-local"],
  "catalog_priced_models": ["claude-*"],
  "budgets": [
    {
      "scope": "team",
      "scope_id": "019d...",
      "name": "Platform",
      "metric": "cost",
      "window": "monthly",
      "limit": "500.00",
      "used": "412.37",
      "percent": 82.474,
      "resets_at": "2026-12-01T00:00:00Z"
    }
  ],
  "warnings": [ ... ]
}
```

| Field | Meaning |
|---|---|
| `currency` | Currency of all cost values, always `USD` |
| `cost_enforced` | Whether the current license enforces cost budgets. When `false`, cost budgets are listed but not enforced |
| `unpriced_models` | Models the caller may use that have no price configured and none from the catalog. Their requests count as zero cost, except that a request served by a pattern entry without a price is refused with `400 model_unpriced` while a cost limit applies |
| `catalog_priced_models` | Pattern entries (for example `claude-*`) the caller may use that have no price of their own but are priced per request from the official list price catalog where the concrete model is listed there (otherwise the request is rejected under cost limits, or counted as 0). Every deployment that serves the entry must be covered by the catalog. Always present, empty when no such entry exists |
| `budgets` | One entry per budget (scope, metric and window), highest `percent` first |
| `budgets[].scope` | `org`, `team`, `user` or `key` |
| `budgets[].metric` | `tokens` or `cost` |
| `budgets[].window` | `daily` (UTC day) or `monthly` (UTC calendar month) |
| `budgets[].limit`, `budgets[].used` | Strings: an integer for tokens, a decimal amount for cost |
| `budgets[].percent` | `used / limit * 100`; can exceed 100 |
| `budgets[].resets_at` | End of the current window (RFC 3339, UTC) |
| `warnings` | The entries of `budgets` at or above 80 percent |

The response lists at most 50 budgets. Usage is read for at most 500 scopes (newest first per kind), so in a very large org the list covers the most used budgets of those scopes. If the usage cannot be read, the endpoint returns `503 unavailable`.

## Health Endpoints

| Endpoint | Auth | Description |
|---|---|---|
| `GET /healthz` | No | Liveness probe (always 200) |
| `GET /readyz` | No | Readiness probe, pings the database. Returns 503 while draining or when the database is unavailable |
| `GET /metrics` | No | Prometheus metrics |

## Swagger UI

When VoidLLM is running, the full OpenAPI spec is available at:

- **Swagger UI:** `http://localhost:8080/api/docs`
- **OpenAPI JSON:** `http://localhost:8080/api/docs/swagger.json`

A static copy of the spec is also available in the repository: [swagger.yaml](https://github.com/voidmind-io/voidllm/blob/main/docs/api/swagger.yaml)

## Error Responses

All errors follow a consistent format, except VoidLLM errors on `/v1/messages` and `/v1/messages/count_tokens`, which use the Anthropic envelope (see [Errors on native endpoints](#errors-on-native-endpoints)):

```json
{
  "error": {
    "code": "not_found",
    "message": "model not found",
    "request_id": "019d3ba2-8130-7d96-b60e-2e0da53e2650"
  }
}
```

| Status | Code | Meaning |
|---|---|---|
| 400 | `bad_request` | Invalid request body or parameters |
| 400 | `api_key_required` | The provider or address of a model or deployment changes and the stored API key has to be entered again (or removed with an empty `api_key`) |
| 400 | `unsupported_parameter` | `previous_response_id`, `conversation` or `background: true` on `/v1/responses` |
| 401 | `unauthorized` | Missing or invalid API key |
| 403 | `forbidden` | Insufficient permissions |
| 404 | `not_found` | Resource not found |
| 409 | `conflict` | Resource already exists, or the change is not allowed in the current state |
| 403 | `model_access_denied` | The key may not use this model |
| 404 | `model_not_found` | The requested model does not exist (proxy API) |
| 413 | `request_too_large` | Request body exceeds the size limit (proxy API) |
| 429 | `rate_limit_exceeded` | Request rate limit exceeded |
| 429 | `tpm_limit_exceeded` | Tokens-per-minute limit reached |
| 429 | `token_limit_exceeded` | Daily or monthly token budget exceeded |
| 429 | `cost_limit_exceeded` | Daily or monthly cost budget exceeded |
| 502 | `upstream_unavailable` | LLM provider unreachable |

### Limit rejections

A `429` caused by a VoidLLM limit carries a `Retry-After` header with the number of seconds until the limit resets (with Redis-backed request rate limits, the window length as an upper bound). For `tpm_limit_exceeded` it is the exact number of seconds to the next full minute, with and without Redis, and the response has no `x-should-retry: false`: clients should wait that long and retry. Its message is `token rate limit exceeded`. For a token or cost budget that is the next midnight UTC (daily) or the 1st of the next month UTC (monthly). A budget rejection also sets `x-should-retry: false`, because retrying before the reset cannot succeed. On `/v1/responses` its error additionally has `"type": "insufficient_quota"`, which OpenAI clients such as Codex CLI treat as final:

```json
{"error":{"type":"insufficient_quota","code":"token_limit_exceeded","message":"token budget exceeded","request_id":"..."}}
{"error":{"type":"insufficient_quota","code":"cost_limit_exceeded","message":"cost budget exceeded","request_id":"..."}}
```

On `/v1/messages` the same rejection uses the Anthropic envelope with `rate_limit_error` (see [Errors on native endpoints](#errors-on-native-endpoints)), which has no field for the code; the message tells the two apart.

When token and cost budgets are used up at the same time, the error is `token_limit_exceeded`. `Retry-After` is then the time until the last of the exceeded budgets resets, because the request stays blocked until all of them have. Cost budgets are only enforced with a Pro license, see [RBAC](../security/rbac.md#cost-budgets).
