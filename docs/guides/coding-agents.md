---
title: "Coding Agents for Teams"
description: "Give every developer their own VoidLLM key, put budgets and rate limits on the team, and connect Claude Code, Codex CLI and other coding tools through the proxy."
section: guides
order: 1
---
# Coding Agents for Teams

How to run AI coding tools for a team through VoidLLM: one key per developer, one budget per team, a service account for CI, and an honest list of which tools can use the proxy today.

## What works today

VoidLLM serves three API formats on `/v1`:

- the OpenAI-compatible API (`/v1/chat/completions` and the other endpoints listed in the [API reference](../api/overview.md)), for every provider,
- the Anthropic Messages API (`POST /v1/messages`, `POST /v1/messages/count_tokens`), forwarded natively to models with `provider: anthropic`,
- the OpenAI Responses API (`POST /v1/responses`), forwarded natively to models with `provider: openai`, `custom`, `vllm` or `ollama`.

The native endpoints are what Claude Code and Codex CLI use. A request to a native endpoint for a model whose provider does not support it is rejected with `400 endpoint not supported for this model`. Details are in the [API reference](../api/overview.md#native-endpoints).

This table only lists what was run on 2026-11-22 against a local VoidLLM build, not what should work in theory:

| Client | Version | Result |
|---|---|---|
| `curl`, OpenAI model (`/v1/chat/completions`) | - | Works |
| `curl`, Anthropic model (`/v1/chat/completions`, translated to the Messages API) | - | Works |
| `curl`, Anthropic model, `POST /v1/messages` with streaming | - | Works |
| Claude Code, `ANTHROPIC_BASE_URL` pointed at VoidLLM | 2.1.330 | Works |
| Claude Code, key with exhausted token budget | 2.1.330 | Stops at once: `API Error: Request rejected (429) · token budget exceeded` |
| Claude Code, VoidLLM as MCP server (`claude mcp list`) | 2.1.330 | Connected |
| Codex CLI, custom provider pointed at VoidLLM | 0.169.1 | Works |
| Codex CLI, key with exhausted token budget | 0.169.1 | Stops at once: `ERROR: Quota exceeded. Check your plan and billing details.` |
| Cursor | - | Not tested |
| Windsurf | - | Not tested |

### Claude Code

Claude Code sends its requests to `/v1/messages` under `ANTHROPIC_BASE_URL` (see Anthropic's [gateway compatibility guide](https://code.claude.com/docs/en/llm-gateway-protocol.md)). Set the base URL to the VoidLLM root, without `/v1`, and the credential to a VoidLLM key:

```bash
export ANTHROPIC_BASE_URL=https://voidllm.example.com
export ANTHROPIC_AUTH_TOKEN=vl_uk_...   # sent as Authorization: Bearer
# or
export ANTHROPIC_API_KEY=vl_uk_...      # sent as x-api-key
```

Claude Code sends Anthropic model IDs, so the models it asks for must exist in VoidLLM with `provider: anthropic`, either under that exact name or as an alias. That is the main model and, for background tasks, possibly the default Haiku model: Anthropic's guide says that behind `ANTHROPIC_BASE_URL` background tasks use the main model, or the default Haiku model when `ANTHROPIC_API_KEY` is set and `ANTHROPIC_AUTH_TOKEN` is not. To pin the models to names you have configured, set `ANTHROPIC_MODEL` (or use `--model`) and `ANTHROPIC_DEFAULT_HAIKU_MODEL`, see the [Claude Code model configuration](https://code.claude.com/docs/en/model-config.md).

Instead of listing each Claude model, one pattern entry is enough: a model named `claude-*` with `match: prefix` and `provider: anthropic` serves every id that starts with `claude-` and sends the id Claude Code asks for upstream, so new Claude releases work without a config change. Exact entries and aliases still take precedence. If the entry has no price, set one or rely on the list price catalog, otherwise requests are rejected with `model_unpriced` while a cost limit applies. See [Pattern entries](../configuration.md#pattern-entries).

`/v1/messages/count_tokens` is served too, so `/context` shows exact counts. It creates no usage record.

Anthropic's guide asks gateways to forward `anthropic-beta` verbatim. VoidLLM forwards it only when it is a comma-separated list of lowercase letters, digits and hyphens, without spaces and at most 512 bytes; otherwise the header is dropped. See [Which headers reach the provider](#which-headers-reach-the-provider).

### Codex CLI

Codex CLI uses the Responses API for a custom provider (`wire_api = "responses"`, see the [Codex configuration reference](https://developers.openai.com/codex/config-reference)). In `~/.codex/config.toml`:

```toml
model = "your-model"          # a VoidLLM model name or alias
model_provider = "voidllm"

[model_providers.voidllm]
name = "VoidLLM"
base_url = "https://voidllm.example.com/v1"
env_key = "VOIDLLM_API_KEY"
wire_api = "responses"
```

Then `export VOIDLLM_API_KEY=vl_uk_...`. The model must be a VoidLLM model (or alias) with `provider: openai`, `custom`, `vllm` or `ollama`, and the upstream must implement `/responses`. VoidLLM proxies the Responses API statelessly: it sets `store: false` when the request does not set `store`, and rejects `previous_response_id`, `conversation` and `background: true`.

### When a budget runs out

When a key's daily or monthly token or cost budget (or one inherited from its team, membership or org) is used up, VoidLLM answers `429` with `x-should-retry: false` and `Retry-After` set to the seconds until the budget resets (next midnight UTC for a daily budget, the 1st of the next month UTC for a monthly one). On `/v1/responses` the error also carries `type: insufficient_quota`. Both CLIs then stop with the error instead of retrying, as in the table above.

A used-up cost budget is answered the same way, with code `cost_limit_exceeded` and message `cost budget exceeded` instead of the token ones. Status, headers and error type are identical, so Claude Code and Codex CLI stop at once there as well (the table above was run with a token budget). A request rate limit (`requests_per_minute`, `requests_per_day`) also sets `Retry-After`, but not `x-should-retry`.

A tokens-per-minute limit (`tokens_per_minute`) behaves like a request rate limit: `429` with code `tpm_limit_exceeded`, message `token rate limit exceeded`, `Retry-After` set to the exact seconds to the next full minute and no `x-should-retry: false`, so agents back off and retry on their own. Tokens read from the upstream prompt cache are not counted, which keeps agents with heavy caching well below the limit. Because tokens are counted when a response completes, a single large request, or several parallel requests in flight together, can exceed the limit before requests are rejected.

Cursor documents that requests made with your own API key are routed through Cursor's servers ([bring your own API key](https://cursor.com/help/models-and-usage/api-keys.md)). The current Cursor docs list OpenAI, Anthropic, Google, Azure and AWS Bedrock keys and do not describe a custom base URL. We did not test Cursor against VoidLLM, so check that your Cursor version has the setting before you plan around it.

Anything that speaks OpenAI Chat Completions and lets you set a base URL can use the setup below. If you try one, tell us what happened in a [GitHub issue](https://github.com/voidmind-io/voidllm/issues).

## The hierarchy

Access is organized as organization, team, user and key:

- Each developer is a user in your org and gets their own `vl_uk_` key. Their usage is attributed to them.
- Each team has its own limits.
- CI jobs use a service account with a `vl_sa_` key, so no pipeline runs on a person's key.

Limits (tokens per day and month, tokens per minute, cost per day and month, requests per minute and per day) can be set on the org, the team, the user's org membership and the key. Every level is checked on each request, once the request has passed authentication and body validation, and the most restrictive one wins. `0` means unlimited at that level. See [RBAC](../security/rbac.md) for the details.

## Setup

You can also have an agent do this setup for you, see [Set Up VoidLLM with an AI Agent](agent-setup.md). The examples use `$VOIDLLM` for your base URL and `$ADMIN_KEY` for a `vl_uk_` key with the org admin role. IDs come from the responses of the previous call.

### 1. Add models

```yaml
models:
  - name: gpt-4o-mini
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: ${OPENAI_API_KEY}
    aliases: [fast]
  - name: claude-haiku-4-5
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: ${ANTHROPIC_API_KEY}
    aliases: [claude-fast]
```

Aliases mean the tools only need to know a stable name. See [Provider Setup](../models/providers.md) and [Aliases](../models/aliases.md).

### 2. Create the team with limits

```bash
curl -X POST $VOIDLLM/api/v1/orgs/$ORG_ID/teams \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "Platform",
    "slug": "platform",
    "daily_token_limit": 2000000,
    "monthly_token_limit": 40000000,
    "requests_per_minute": 120
  }'
```

### 3. Create a user and a key per developer

```bash
# the user
curl -X POST $VOIDLLM/api/v1/users \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "email": "dev@example.com",
    "display_name": "Dev One",
    "password": "a-long-initial-password",
    "org_id": "'$ORG_ID'",
    "role": "member"
  }'

# add them to the team
curl -X POST $VOIDLLM/api/v1/orgs/$ORG_ID/teams/$TEAM_ID/members \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"user_id": "'$USER_ID'", "role": "member"}'

# a key for them, counted against the team
curl -X POST $VOIDLLM/api/v1/orgs/$ORG_ID/keys \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "dev-laptop",
    "key_type": "user_key",
    "user_id": "'$USER_ID'",
    "team_id": "'$TEAM_ID'",
    "daily_token_limit": 500000,
    "requests_per_minute": 30
  }'
```

The key is only returned once, in the `key` field of that response. If you prefer not to set passwords yourself, use [invite links](../security/rbac.md#user-onboarding) instead.

A per-developer cap that covers all of a person's keys is set on the org membership: `PATCH /api/v1/orgs/$ORG_ID/members/$MEMBERSHIP_ID` with the same limit fields.

#### Cost budgets (Pro)

Token budgets treat a cheap and an expensive model the same. To cap spend instead, set cost limits in the currency of your model prices (`settings.currency`, default USD). The models need `pricing` in their config, see [Cost budgets](../configuration.md#cost-budgets). Setting non-zero cost limits needs a Pro license.

```bash
# team: 500 per month
curl -X PATCH $VOIDLLM/api/v1/orgs/$ORG_ID/teams/$TEAM_ID \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"monthly_cost_limit": "500.00"}'

# one developer key: 10 per day, 150 per month
curl -X PATCH $VOIDLLM/api/v1/orgs/$ORG_ID/keys/$KEY_ID \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"daily_cost_limit": "10.00", "monthly_cost_limit": "150.00"}'
```

Amounts are decimal strings, `"0"` means unlimited. Cost and token budgets can be combined; the first one used up stops the key. Requests that are running when a budget runs out still finish, so parallel agent sessions can take a budget past its limit by the cost of the requests they have in flight. `GET /api/v1/budgets/status` shows how much of each budget is used (see [Budget status](../api/overview.md#budget-status)).

### 4. A service account for CI

```bash
curl -X POST $VOIDLLM/api/v1/orgs/$ORG_ID/service-accounts \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"name": "ci-bot", "team_id": "'$TEAM_ID'"}'

curl -X POST $VOIDLLM/api/v1/orgs/$ORG_ID/keys \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "ci-key",
    "key_type": "sa_key",
    "service_account_id": "'$SA_ID'",
    "monthly_token_limit": 5000000
  }'
```

For a team service account the team comes from the service account. Passing `team_id` on the key is rejected with `team_id must not be set for sa_key`.

### 5. Restrict models

```bash
curl -X PUT $VOIDLLM/api/v1/orgs/$ORG_ID/teams/$TEAM_ID/model-access \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"models": ["gpt-4o-mini"]}'
```

A list may contain a pattern entry such as `claude-*`, which allows every model it matches, including ones released later. The same call exists for the org (`/orgs/$ORG_ID/model-access`) and for a single key (`/orgs/$ORG_ID/keys/$KEY_ID/model-access`). An empty list means no restriction at that level.

A key restricted to `gpt-4o-mini` that asks for another model gets:

```json
{"error":{"code":"model_access_denied","message":"model access denied", ...}}
```

with status 403, and `GET /v1/models` lists only the models that key may use.

### 6. Point a tool at VoidLLM

For an OpenAI-compatible client:

```bash
export OPENAI_BASE_URL=https://voidllm.example.com/v1
export OPENAI_API_KEY=vl_uk_...
```

Many tools read these two variables, others have the same two fields in their settings. Use an alias or model name from `GET /v1/models` as the model. For Claude Code and Codex CLI, see [Claude Code](#claude-code) and [Codex CLI](#codex-cli) above.

## What the limits look like in practice

These are the responses seen in the local test (commit `a8a93d9`, 2026-11-22). The numbers were small on purpose.

- A key with `requests_per_minute` exhausted: `429` with `rate_limit_exceeded`.
- A key whose `tokens_per_minute` is reached: `429` with `tpm_limit_exceeded`, message `token rate limit exceeded`, until the next full minute.
- A key whose `daily_token_limit` is used up: `429` with `token_limit_exceeded`, message `token budget exceeded`.
- A key with no limit of its own, in a team whose `daily_token_limit` is used up: the same `429 token_limit_exceeded`.

Limit changes apply on the next request on the instance that handled them, and with Redis on all instances; see the [configuration reference](../configuration.md#cache).

Budgets can be set in tokens, in cost, or both. Cost is an estimate from the model prices you configure, the same figure the usage views show. A model without prices adds no cost, so it does not use up a cost budget.

## Which headers reach the provider

VoidLLM does not pass client headers through. For the requests it forwards, it copies only four allowlisted headers from the client: `Content-Type`, `Accept`, `Accept-Language` and `X-Request-ID`, plus the version and beta headers of the native endpoints described below. The client's `Authorization` and `x-api-key` headers are not forwarded. The provider's own authentication is set from the model config, and `User-Agent` is set to `VoidLLM/0.1`. The request body is held in memory and may be rewritten (model alias to model name), translated for providers such as Anthropic, or pseudonymized if you enable [PII pseudonymization](../security/pii.md). It is never written to disk.

On the native endpoints the body is forwarded as sent, apart from the model name, on `/v1/responses` the `store: false` default, and the pseudonyms when [PII pseudonymization](../security/pii.md) applies to the deployment (see [PII filtering](../api/overview.md#pii-filtering-on-native-endpoints)). It is not translated.

- **`/v1/messages` and `/v1/messages/count_tokens`:** the upstream key goes in `x-api-key`. The client's `anthropic-version` is forwarded when it has the form `YYYY-MM-DD`, otherwise `2023-06-01` is sent. The client's `anthropic-beta` is forwarded when it is a comma-separated list of lowercase letters, digits and hyphens, without spaces and at most 512 bytes; otherwise it is dropped.
- **`/v1/responses`:** the upstream key goes in `Authorization: Bearer`. The client's `OpenAI-Beta` is forwarded when it is a comma-separated list of lowercase letters, digits and `-`, `_`, `.`, `=`, at most 512 bytes; otherwise it is dropped.

For `/v1/chat/completions` on a model with `provider: anthropic`, the request is translated and sent to `/v1/messages` with the upstream key in `x-api-key` and `anthropic-version: 2023-06-01`. A client-supplied `anthropic-version` or `anthropic-beta` header is not forwarded on that path. We checked this against a local test upstream at commit `a8a93d9`: the upstream saw `anthropic-version: 2023-06-01`, the copied `X-Request-ID`, and no `anthropic-beta` or custom headers.

## Usage per developer

Org admins see usage in the UI under **Usage**, grouped by Model, Team, User, Key, Day or Hour. The same data is available from the API:

```bash
curl "$VOIDLLM/api/v1/orgs/$ORG_ID/usage?from=2026-11-01T00:00:00Z&to=2026-12-01T00:00:00Z&group_by=user" \
  -H "Authorization: Bearer $ADMIN_KEY"
```

Each row has the group label (the developer's display name), request count, prompt, completion and total tokens, an estimated cost and the average duration. Usage from a service-account key is listed in the same call, in a row without a user label.

## Claude Code as MCP client

Claude Code can use VoidLLM as an [MCP server](../mcp/ide-integration.md), which gives it the management tools and any MCP servers you register. This is independent of routing its LLM requests through VoidLLM (see [Claude Code](#claude-code) above); you can use either or both.

Current Claude Code requires a `type` on remote servers, a `url` entry without it is skipped. Share this `.mcp.json` in a repository:

```json
{
  "mcpServers": {
    "voidllm": {
      "type": "http",
      "url": "${VOIDLLM_URL:-http://localhost:8080}/api/v1/mcp/voidllm",
      "headers": {
        "Authorization": "Bearer ${VOIDLLM_API_KEY}"
      }
    }
  }
}
```

Each developer sets `VOIDLLM_API_KEY` to their own key, so the key never goes into the repository. Claude Code asks the developer to approve a project-scoped server the first time. The format and `${VAR}` expansion are described in the [Claude Code MCP docs](https://code.claude.com/docs/en/mcp.md). With Claude Code 2.1.330, `claude mcp list` reported the server as connected against a local build at commit `a8a93d9`.

If you manage Claude Code machines centrally, [managed settings](https://code.claude.com/docs/en/managed-settings.md) and `managed-mcp.json` are the documented way to distribute configuration. We have not tested a managed rollout with VoidLLM.

## Privacy

VoidLLM does not store prompts or responses. It reads the `model` field to route the request and streams the rest through memory, applying only the in-memory rewriting described above. What it keeps is usage metadata: who, when, which model, token counts, duration. That metadata can be personal data when it is tied to a named developer, so tell your team what is recorded. The architecture is designed to support GDPR compliance, see [Privacy](../security/privacy.md).

Note that the provider still sees the prompts. Your agreement with OpenAI, Anthropic or whoever you route to applies to that content.

## Related

- [Set Up VoidLLM with an AI Agent](agent-setup.md) - let an agent do the setup in this guide through the Admin API
- [RBAC](../security/rbac.md) - roles, limits inheritance, model access
- [IDE Integration](../mcp/ide-integration.md) - Cursor, Windsurf, Claude Code
- [Provider Setup](../models/providers.md) - OpenAI, Anthropic and others
- [Configuration Reference](../configuration.md) - cache and usage settings
