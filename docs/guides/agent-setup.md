---
title: "Set Up VoidLLM with an AI Agent"
description: "Let Claude Code, Codex or any LLM agent with shell access configure a running VoidLLM instance through the Admin API: models, prices, teams, keys and budgets, with safety rules for keys and costs."
section: guides
order: 3
---
# Set Up VoidLLM with an AI Agent

You can tell a coding agent "set up VoidLLM for me" and have it configure a running instance through the Admin API: provider models, prices, teams, users, keys with budgets, and the client settings for Claude Code, Codex and others. This page has two parts. Part A is for you. Part B is a runbook written for the agent; the agent reads it and follows it step by step.

## Part A: For humans

### What the agent does

The agent calls the [Admin API](../api/overview.md) with `curl`. It asks you for what it cannot know (which providers, which budgets, who needs access), creates the models, looks up list prices and applies them after you confirm, creates teams and keys with limits, and writes client configuration. The keys stay in files on your machine and are read by the shell commands, so they do not have to appear in the chat.

### Prerequisites

1. A running VoidLLM instance that you can reach from the machine where the agent runs. See [Quick Start](../getting-started.md).
2. The admin API key. On the first start, when `VOIDLLM_ADMIN_KEY` is set, VoidLLM creates the first organization and a system admin user and prints a `vl_uk_...` API key, an email and a password **once, to stderr**. Save the `vl_uk_...` key. The value of the `VOIDLLM_ADMIN_KEY` variable itself is only the trigger for this bootstrap and is not accepted as an API key.
3. An env file with mode 600 that holds the URL, the admin key and the provider keys, so none of them ever appears in the chat:

   ```bash
   install -m 600 /dev/null voidllm.env
   cat >> voidllm.env <<'EOF'
   VOIDLLM_URL=https://voidllm.example.com
   VOIDLLM_ADMIN_API_KEY=vl_uk_...
   OPENAI_API_KEY=sk-...
   ANTHROPIC_API_KEY=sk-ant-...
   EOF
   ```

   Only add the providers you use. Do not commit this file.
4. `curl` and `jq` on the machine. The agent needs permission to run shell commands.

### The prompt

Copy this, adjust the URL and the file name:

```text
Read https://voidllm.ai/docs/guides/agent-setup.md and set up my VoidLLM instance at https://voidllm.example.com. The admin key is in ./voidllm.env as VOIDLLM_ADMIN_API_KEY, the provider keys are in the same file. Follow the guide's safety rules.
```

If your agent cannot open URLs, save the page as a Markdown file in the project and point the agent at it.

### Agent notes

- **Claude Code.** Run it in the directory that holds `voidllm.env`. Allow the Bash tool for `curl` and `jq`. Claude Code will ask before each command unless you have allowed them, which is a good way to see what it does.
- **Codex.** Use it with shell access enabled in the directory that holds `voidllm.env`. The guide tells it how to write the Codex provider entry for VoidLLM.
- **Any other agent.** It needs a shell, `curl`, `jq` and the ability to read a local file. Anything that can fetch a web page or read a local Markdown file can follow the runbook.

The agent will ask before anything that costs money beyond a few test tokens, and it will ask you to confirm prices before it applies them. Read the final summary: it lists what was created and where the key files are, without the keys.

---

## Part B: Runbook for agents

This part is addressed to you, the agent. Follow the steps in order. Replace `<...>` placeholders with values from earlier responses. Every command block starts with a line that loads `voidllm.env` and, after step 1, reads the setup key from its file. Each shell call is a fresh shell, so keep that line in every call.

### 1. Safety rules and setup key

Rules. They are not optional.

1. Never print, echo, log or summarise a key, password, webhook URL or signing secret. This covers `cat` on key files and `env`, `set` or `printenv` output. Do not run commands whose output could contain them, and use `jq` filters that select only non-secret fields.
2. Never paste a key into the chat, into a file other than a mode-600 file, into a command-line argument that others can see in the process list (use `-d @-` and `jq --arg` as shown), or into a repository.
3. Create a short-lived setup key and use it for everything else (below). Revoke it at the end.
4. Never send, store or log prompt content. Test requests use a fixed neutral text such as `Reply with the single word ok`.
5. Ask the user before anything that costs money beyond a few test tokens (large test requests, loops over many models, load tests).
6. Ask the user before deleting or changing anything that already exists. This guide only adds things.
7. If a response contains a secret you did not expect, do not repeat it. Tell the user that it was returned.

Preamble. The blocks load the env file with `set -a; . ./voidllm.env; set +a`, which exports `VOIDLLM_URL`, `VOIDLLM_ADMIN_API_KEY` and the provider keys into that shell only.

Create the setup key. It is a user key owned by the admin user, so it has the admin's role. First read your own identity with the admin key:

```bash
set -a; . ./voidllm.env; set +a
curl -sS "$VOIDLLM_URL/api/v1/me" -H "Authorization: Bearer $VOIDLLM_ADMIN_API_KEY" | jq .
```

Expected: HTTP 200 with `id` (the user id), `email`, `display_name`, `role` (`system_admin`), `org_id`, `is_system_admin` and `currency` (the ISO 4217 label that prices and cost limits are in). Remember `id`, `org_id` and `currency`. If `role` is not `system_admin`, stop and tell the user: models and prices cannot be managed with this key.

Then create the setup key with an expiry of 24 hours (RFC 3339, UTC). On macOS replace `date -u -d '+24 hours'` with `date -u -v+24H`:

```bash
set -a; . ./voidllm.env; set +a; umask 077; mkdir -p "$HOME/.config/voidllm"
RESP=$(jq -n --arg uid "<user id>" --arg exp "$(date -u -d '+24 hours' +%Y-%m-%dT%H:%M:%SZ)" \
  '{name:"agent-setup (temporary)", key_type:"user_key", user_id:$uid, expires_at:$exp}' \
  | curl -sS -X POST "$VOIDLLM_URL/api/v1/orgs/<org id>/keys" \
      -H "Authorization: Bearer $VOIDLLM_ADMIN_API_KEY" -H "Content-Type: application/json" -d @-)
echo "$RESP" | jq -er .key > "$HOME/.config/voidllm/setup.key" \
  && echo "$RESP" | jq '{id, key_hint, key_type, expires_at}' \
  || echo "$RESP" | jq .
```

Expected: HTTP 201. The plaintext key is in the `key` field of the response and only there, once. The block writes it into the mode-600 file and prints only `id`, `key_hint`, `key_type` and `expires_at`. Remember the `id` as `SETUP_KEY_ID`. If the write failed, the block prints the error body instead (an error body holds no key).

Verify that the setup key works and has the role you need:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS "$VOIDLLM_URL/api/v1/me" -H "Authorization: Bearer $KEY" | jq '{role, org_id, currency}'
```

From here on, use `$KEY` (the setup key) and never `VOIDLLM_ADMIN_API_KEY`.

### 2. Discover

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS "$VOIDLLM_URL/healthz"
curl -sS "$VOIDLLM_URL/api/v1/models?include_inactive=true&limit=100" -H "Authorization: Bearer $KEY" \
  | jq '{has_more, models: [.data[] | {id, name, provider, is_active, is_pattern, source, input_price_per_1m, output_price_per_1m}]}'
curl -sS "$VOIDLLM_URL/api/v1/pricing/catalog/info" -H "Authorization: Bearer $KEY" | jq .
curl -sS "$VOIDLLM_URL/api/v1/orgs/<org id>/teams" -H "Authorization: Bearer $KEY" | jq '.data[] | {id, name, slug}'
```

Expected:

- `/healthz`: `{"status":"ok","version":"...","uptime_seconds":N}`. Note the version.
- `GET /api/v1/models` (system admin): `{"data":[...],"has_more":false}`. If `has_more` is true, repeat with `&cursor=<next_cursor>`. Models with `source: "yaml"` come from the config file. Do not change them through the API; tell the user.
- `GET /api/v1/pricing/catalog/info`: `source`, `license`, `snapshot_date`, `refresh_enabled`, `last_refresh_at`, `entries`. It tells you how recent the list prices are.
- Existing teams, so you do not create duplicates.

Note what already exists and build on it.

### 3. Ask the user for what is missing

Ask once, in one message, only what you do not know yet:

- Which providers (OpenAI, Anthropic, Azure, Bedrock, Vertex, Gemini, a self-hosted vLLM or Ollama, other OpenAI-compatible) and which env file variable holds each provider key.
- Which models are needed. If the user does not care, propose one wildcard entry per provider (step 4).
- The monthly budget per person or per team, in the instance currency (`currency` from `/me`). Say whether a hard cost cap, a token cap or both are wanted. Cost caps need a Pro license (step 6).
- Who gets keys: yourself, named people (emails), teams, a CI service account.
- Which clients will use VoidLLM: Claude Code, Codex, Open WebUI, an SDK.

### 4. Models

Prefer one wildcard (pattern) entry per provider, for example `claude-*`, so that new model versions work without reconfiguration. Create exact entries when a provider cannot use a pattern or when you need an exact model-specific setting such as a price.

A pattern entry has `match_prefix: true` and a name that ends with a single `*`. It serves every requested id that starts with the text before the `*`, and sends the requested id upstream. It cannot have aliases. Allowed providers for patterns are `openai`, `anthropic`, `gemini`, `vertex`, `vllm`, `ollama` and `custom`.

Provider quirks:

| Provider | Fields | Notes |
|---|---|---|
| `anthropic` | `base_url: https://api.anthropic.com`, `api_key` | Claude 5.5 models reject `temperature`, `top_p` and `top_k`. Set `drop_params: ["temperature","top_p","top_k"]`. On a `claude-*` wildcard this applies to every Claude model served by that entry. Claude Code needs `provider: anthropic` models. |
| `openai` | `base_url: https://api.openai.com/v1`, `api_key` | Needed by Codex (Responses API). |
| `azure` | `azure_deployment` (your deployment name), `azure_api_version` (for example `2024-10-21`), `base_url` (your resource URL), `api_key` | No wildcard. One entry per deployment. |
| `bedrock` | `region`, `bedrock_model_id`, optional `bedrock_auth` (`api_key` or `iam`) | No wildcard. `base_url` may be left empty. Only chat models. |
| `vertex` | `gcp_project`, `gcp_location`, `base_url`, `api_key` | Wildcard is possible. |
| `gemini` | `base_url`, `api_key` | Wildcard is possible. |
| `vllm`, `ollama`, `custom` | `base_url` (for example `http://gpu-host:8000/v1`), `api_key` only if the server needs one | Usually no price (self-hosted). |

Other fields: `type` (`chat`, `embedding`, `reranking`, `completion`, `image`, `audio_transcription` or `tts`; empty means chat), `max_context_tokens`, `aliases` (exact entries only), `timeout` (a Go duration such as `2m`), and `probe_model` (a concrete id matching a pattern, used for health probes). The full list is in [Provider Setup](../models/providers.md) and in the [OpenAPI spec](../api/overview.md).

Test the connection before you create the model. This call does not store anything. It is a system admin call; the response is HTTP 200 with `{"success":true|false,"message":"..."}` for nearly all outcomes, so read `success`, not the HTTP status. Give `model_name` as a concrete model id (a pattern name is not a model id), because Anthropic, Gemini and Vertex probes need one:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
jq -n --arg k "$ANTHROPIC_API_KEY" '{provider:"anthropic", base_url:"https://api.anthropic.com", api_key:$k, model_name:"claude-haiku-4-5"}' \
  | curl -sS -X POST "$VOIDLLM_URL/api/v1/models/test-connection" \
      -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" -d @-
```

If `success` is false, the message says why (`authentication failed (HTTP 401)`, `Unable to reach the provided URL`, a missing field). Fix the cause or ask the user. Do not create the model.

Create the model. The `api_key` is encrypted at rest and never returned:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
jq -n --arg k "$ANTHROPIC_API_KEY" '{name:"claude-*", match_prefix:true, provider:"anthropic", base_url:"https://api.anthropic.com", api_key:$k, drop_params:["temperature","top_p","top_k"]}' \
  | curl -sS -X POST "$VOIDLLM_URL/api/v1/models" \
      -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" -d @- \
  | jq '{id, name, provider, is_pattern, match_prefix, is_active, drop_params}'
```

Expected: HTTP 201 with the model object, `is_active: true` and, for a wildcard, `is_pattern: true`. Errors: 400 `bad_request` with the field in the message (for example `provider must be one of: ...`, `name: match_prefix needs a name ending with a single "*"`), 409 `conflict` when a model with this name exists.

Examples for the other providers (same call, different body):

```bash
# OpenAI wildcard
jq -n --arg k "$OPENAI_API_KEY" '{name:"gpt-*", match_prefix:true, provider:"openai", base_url:"https://api.openai.com/v1", api_key:$k}'
# Azure, one deployment
jq -n --arg k "$AZURE_API_KEY" '{name:"gpt-4o", provider:"azure", base_url:"https://<resource>.openai.azure.com", azure_deployment:"<deployment>", azure_api_version:"2024-10-21", api_key:$k}'
# Bedrock, one model
jq -n --arg k "$BEDROCK_API_KEY" '{name:"claude-sonnet-bedrock", provider:"bedrock", region:"eu-central-1", bedrock_model_id:"<bedrock model id>", api_key:$k}'
# Self-hosted vLLM
jq -n '{name:"llama-local", provider:"vllm", base_url:"http://gpu-host:8000/v1"}'
```

Verify:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS "$VOIDLLM_URL/v1/models" -H "Authorization: Bearer $KEY" | jq -r '.data[].id'
```

The model names must appear. For a wildcard, the proxy request in step 9 is the real test. Optionally `GET /api/v1/models/health` shows probe results.

### 5. Prices

A model without a price counts as zero cost. This silently weakens cost budgets and cost reports. Never invent a price. The only sources are the built-in list price catalog (models.dev data, USD per 1M tokens) and prices the user gives you.

Look up the list price of each concrete model. For a wildcard, look up the concrete ids the user will use:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS -G "$VOIDLLM_URL/api/v1/pricing/catalog/lookup" -H "Authorization: Bearer $KEY" \
  --data-urlencode "provider=anthropic" --data-urlencode "name=claude-sonnet-4-6" | jq .
```

Expected: HTTP 200 with `match` (`model_id`, `canonical_id`, `input_price_per_1m`, `output_price_per_1m`, `cached_input_price_per_1m`, `cache_write_price_per_1m`, `approximate`), `source` and `snapshot_date`. A price that the source does not list is `null`. 404 `not_found` means no list price exists. For Bedrock pass `bedrock_model_id` instead of `name`.

Show the user the prices, the `snapshot_date` and whether `approximate` is true. Apply a price to an **exact** model only after the user confirms. Catalog prices are USD. If `currency` is not `USD`, ask the user for the amount in their currency instead of converting yourself.

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS -X PATCH "$VOIDLLM_URL/api/v1/models/<model id>" -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"input_price_per_1m": 3.0, "output_price_per_1m": 15.0}' \
  | jq '{name, input_price_per_1m, output_price_per_1m, cached_input_price_per_1m, cache_write_price_per_1m}'
```

Expected: HTTP 200 with the updated model. Omit fields that the catalog lists as `null`, and set `cached_input_price_per_1m` and `cache_write_price_per_1m` only when the catalog lists them.

Wildcard entries: do not set one price on the entry, because the models it serves cost different amounts. A request served by an unpriced wildcard is priced at admission from the catalog by its concrete model id (USD instances only). If the concrete model is not in the catalog, or the instance currency is not USD, and a cost limit applies to the caller, the request is rejected with `400 model_unpriced` ("this model has no price; ask an admin to set one"). Without a cost limit it is served and records no cost. Fix: create an exact entry for that model with a price, or set a price on the entry if every model it serves costs the same.

Confirm that nothing important is unpriced:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS "$VOIDLLM_URL/api/v1/pricing/suggestions" -H "Authorization: Bearer $KEY" \
  | jq '{unpriced_count, differs_count, currency, data: [.data[] | {model_name, provider, reason, pattern, read_only}]}'
```

Expected: HTTP 200. Only models that need attention are listed (`unpriced`, or `differs` from the list price); a model that is missing from the list is priced or not in the catalog. Entries with `reason: "unpriced"` and `pattern: true` are wildcards, which are priced per request as described above. Any exact model that is `unpriced` and not self-hosted needs a price. `read_only: true` means the model comes from the config file; tell the user to edit it there. Self-hosted models (`vllm`, `ollama`, `custom`) have no list price and cost zero unless the user supplies one.

### 6. Teams, users and keys

Limits on keys, teams and memberships:

- Token limits are integers: `daily_token_limit`, `monthly_token_limit`, `tokens_per_minute`.
- Request limits are integers: `requests_per_minute`, `requests_per_day`.
- Cost limits are decimal strings in the instance currency: `daily_cost_limit`, `monthly_cost_limit`, for example `"150.00"`. `"0"` or omitted means unlimited.
- `0` means unlimited for every limit. The most restrictive level wins (org, team, membership, key).
- Licence: cost limits need a Pro license. Without it, a non-zero cost limit returns `403 feature_unavailable` ("cost limits require a Pro license"). Token and request limits work in every edition. If you get this, tell the user and offer token limits instead of silently dropping the limit. The Community edition also limits the number of teams (`403 limit_reached`, "team limit reached for your plan").

Create a team:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS -X POST "$VOIDLLM_URL/api/v1/orgs/<org id>/teams" -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"name":"Platform","slug":"platform","monthly_cost_limit":"500.00","tokens_per_minute":400000}' \
  | jq '{id, name, slug, monthly_cost_limit, tokens_per_minute}'
```

Expected: HTTP 201. The slug is lowercase letters, digits and hyphens, 2 to 63 characters (409 `conflict` if it exists).

Create a user. The password is required (8 to 72 bytes); generate it, save it to a mode-600 file and tell the user the path. Roles are `member`, `team_admin` or `org_admin`:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key"); umask 077; mkdir -p "$HOME/.config/voidllm/passwords"
PW=$(openssl rand -base64 18); printf '%s\n' "$PW" > "$HOME/.config/voidllm/passwords/dev@example.com.txt"
jq -n --arg pw "$PW" --arg org "<org id>" '{email:"dev@example.com", display_name:"Dev One", password:$pw, org_id:$org, role:"member"}' \
  | curl -sS -X POST "$VOIDLLM_URL/api/v1/users" -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" -d @- \
  | jq '{id, email, display_name}'
```

Expected: HTTP 201 (409 `conflict` if the email exists). To avoid handling passwords, use [invite links](../security/rbac.md#user-onboarding) instead. Add the user to the team (HTTP 201; role is `team_admin` or `member`):

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS -X POST "$VOIDLLM_URL/api/v1/orgs/<org id>/teams/<team id>/members" -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"user_id":"<user id>","role":"member"}' | jq .
```

Create a key for the user, counted against the team. A user key with a `team_id` requires that the user is a member of that team (else 400 `user is not a member of the specified team`). Key types: `user_key` (needs `user_id`), `team_key` (needs `team_id`), `sa_key` (needs `service_account_id`; create the service account first with `POST /api/v1/orgs/<org id>/service-accounts` and body `{"name":"ci-bot","team_id":"<team id>"}`). The plaintext key is shown once, so write it to a file immediately and never print it:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key"); umask 077; mkdir -p "$HOME/.config/voidllm/keys"
RESP=$(curl -sS -X POST "$VOIDLLM_URL/api/v1/orgs/<org id>/keys" -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"name":"dev-laptop","key_type":"user_key","user_id":"<user id>","team_id":"<team id>","monthly_cost_limit":"150.00","daily_token_limit":2000000,"tokens_per_minute":200000,"requests_per_minute":60,"expires_at":"2027-06-30T00:00:00Z"}')
echo "$RESP" | jq -er .key > "$HOME/.config/voidllm/keys/dev-laptop.key" \
  && echo "$RESP" | jq '{id, key_hint, key_type, name, monthly_cost_limit, daily_token_limit, tokens_per_minute, expires_at}' \
  || echo "$RESP" | jq .
```

Expected: HTTP 201 and the key file at `~/.config/voidllm/keys/dev-laptop.key`. Tell the user the path, never the value. A key for another person must reach them through a secure channel chosen by the user; do not paste it anywhere. Only org admins and system admins can set key limits. `expires_at` is optional and RFC 3339.

Verify: `GET /api/v1/orgs/<org id>/keys` lists the keys (hint only):

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS "$VOIDLLM_URL/api/v1/orgs/<org id>/keys" -H "Authorization: Bearer $KEY" | jq '.data[] | {id, name, key_type, key_hint, monthly_cost_limit, expires_at}'
```

### 7. Optional: model access and budget alerts

Model access lists restrict which models a level may use. An empty list means no restriction. A list may contain a wildcard such as `claude-*`. Names must exist (400 `unknown model: <name>`), and a team or key list must be allowed by the levels above it. Set one at the org (`/orgs/<org id>/model-access`), team (`/orgs/<org id>/teams/<team id>/model-access`) or key (`/orgs/<org id>/keys/<key id>/model-access`) level:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS -X PUT "$VOIDLLM_URL/api/v1/orgs/<org id>/teams/<team id>/model-access" -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"models":["claude-*"]}'
curl -sS "$VOIDLLM_URL/api/v1/orgs/<org id>/teams/<team id>/model-access" -H "Authorization: Bearer $KEY"
```

Expected: HTTP 200 with `{"models":["claude-*"]}` for both calls.

To limit spend on one model, see [Limit spend on one model](../security/rbac.md#limit-spend-on-one-model).

Budget alert channel (Pro, `403 feature_unavailable` otherwise). The destination URL of a Slack, Teams or webhook is a secret: it must come from the env file (for example `ALERT_WEBHOOK_URL`), never from the chat. `kind` is `webhook`, `slack` or `teams`; `thresholds` are percents (default `[80,100]`, at most 5); `scopes` are any of `org`, `team`, `user`, `key`:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
umask 077; mkdir -p "$HOME/.config/voidllm/keys"
RESP=$(jq -n --arg u "$ALERT_WEBHOOK_URL" '{name:"Budget alerts", kind:"slack", url:$u, thresholds:[80,100], scopes:["org","team","key"]}' \
  | curl -sS -X POST "$VOIDLLM_URL/api/v1/orgs/<org id>/budget-alerts" -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" -d @-)
echo "$RESP" | jq -r '.signing_secret // empty' > "$HOME/.config/voidllm/keys/alert-signing-secret.txt"
echo "$RESP" | jq '{id, name, kind, url_hint, thresholds, scopes, enabled, has_signing_secret}'
curl -sS -X POST "$VOIDLLM_URL/api/v1/orgs/<org id>/budget-alerts/<channel id>/test" -H "Authorization: Bearer $KEY" | jq .
```

Expected: HTTP 201 for the create. A `webhook` channel also returns a `signing_secret` once; the block saves it to the mode-600 file `~/.config/voidllm/keys/alert-signing-secret.txt` (empty for Slack and Teams, delete the empty file) and the user needs it to verify the signatures. The test returns HTTP 200 `{"ok":true,"status_code":200,"error":""}`. A second test within 10 seconds returns 429 `rate_limited`. More details are in [Budget Alerts](budget-alerts.md).

### 8. Clients

Each client uses a key from step 6 that you wrote to a file. Never print it.

**Claude Code.** Claude Code sends requests to `/v1/messages` under `ANTHROPIC_BASE_URL`. Set the base URL to the VoidLLM root **without `/v1`**. The models it asks for must exist with `provider: anthropic` (the `claude-*` wildcard covers it). Do not change the user's normal Claude Code setup. Add a separate shell function to their shell profile (`~/.bashrc` or `~/.zshrc`), after telling them, so that `claude-vl` uses VoidLLM and plain `claude` stays as it is:

```bash
claude-vl() {
  ANTHROPIC_BASE_URL="https://voidllm.example.com" \
  ANTHROPIC_AUTH_TOKEN="$(cat "$HOME/.config/voidllm/claude-code.key")" \
  ANTHROPIC_API_KEY= \
  CLAUDE_CONFIG_DIR="$HOME/.claude-vl" \
  claude "$@"
}
```

Copy or write the user's Claude Code key to `~/.config/voidllm/claude-code.key` with mode 600 (for example `install -m 600 "$HOME/.config/voidllm/keys/dev-laptop.key" "$HOME/.config/voidllm/claude-code.key"`). `CLAUDE_CONFIG_DIR` keeps the VoidLLM sessions separate from the normal ones. To pin models, the user can set `ANTHROPIC_MODEL` and `ANTHROPIC_DEFAULT_HAIKU_MODEL`. See [Coding Agents for Teams](coding-agents.md#claude-code).

**Codex.** Codex uses the Responses API. The model must be a VoidLLM model with provider `openai`, `custom`, `vllm` or `ollama` whose upstream supports `/responses`. In `~/.codex/config.toml` (append, keep existing entries; ask first if `model` or `model_provider` are already set):

```toml
model = "your-model"          # a VoidLLM model name or alias
model_provider = "voidllm"

[model_providers.voidllm]
name = "VoidLLM"
base_url = "https://voidllm.example.com/v1"
env_key = "VOIDLLM_API_KEY"
wire_api = "responses"
```

The user exports `VOIDLLM_API_KEY` from the key file in their shell profile, for example `export VOIDLLM_API_KEY="$(cat "$HOME/.config/voidllm/codex.key")"`. See [Coding Agents for Teams](coding-agents.md#codex-cli).

**Open WebUI.** Follow [Open WebUI](../deployment/open-webui.md): create a team key and pass it as `OPENAI_API_KEY` with `OPENAI_API_BASE_URL` set to `<url>/v1`.

**OpenAI SDKs and other tools.** Set the base URL to `<url>/v1` and the API key to a VoidLLM key, for example `OPENAI_BASE_URL` and `OPENAI_API_KEY`. Use a model name from `GET /v1/models`.

### 9. Verify, revoke and report

Send one tiny request per model, with a small `max_tokens` and a fixed neutral prompt. Use a created user key for the first model so that its budget shows usage, and the setup key for the rest. Ask the user first if there are more than a handful of models or if any is expensive. For wildcards, use one concrete id:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/keys/dev-laptop.key")
curl -sS -X POST "$VOIDLLM_URL/v1/chat/completions" -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"model":"claude-haiku-4-5","max_tokens":8,"messages":[{"role":"user","content":"Reply with the single word ok"}]}' \
  | jq '{model, usage, error}'
```

Expected: HTTP 200 with `usage` and no `error`. If a request fails, use the errors table below. Then check the budgets:

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS "$VOIDLLM_URL/api/v1/budgets/status" -H "Authorization: Bearer $KEY" \
  | jq '{currency, cost_enforced, unpriced_models, budgets: [.budgets[] | {scope, name, metric, window, limit, used, percent}]}'
```

Expected: HTTP 200. The key's budget shows `used` above zero after the test request (usage is recorded asynchronously, so wait a few seconds). `cost_enforced: false` means the license does not enforce cost budgets. Everything in `unpriced_models` counts as zero cost: tell the user.

Revoke the setup key, then confirm it no longer works (HTTP 204, then 401):

```bash
set -a; . ./voidllm.env; set +a; KEY=$(cat "$HOME/.config/voidllm/setup.key")
curl -sS -o /dev/null -w '%{http_code}\n' -X DELETE "$VOIDLLM_URL/api/v1/orgs/<org id>/keys/<SETUP_KEY_ID>" -H "Authorization: Bearer $KEY"
curl -sS -o /dev/null -w '%{http_code}\n' "$VOIDLLM_URL/api/v1/me" -H "Authorization: Bearer $KEY"
shred -u "$HOME/.config/voidllm/setup.key" 2>/dev/null || rm -f "$HOME/.config/voidllm/setup.key"
```

Final summary for the user, without any secret: the instance URL and version, the models created (and which are wildcards), the prices applied and the ones still missing, the teams, users and keys created (names and key hints only) and the path of each key file and password file, the limits set, the alert channel if any, the client configuration written (file and function names), and the open items. Remind the user that the bootstrap admin key in `voidllm.env` is still valid and has no expiry, and ask whether they want it removed from the file or rotated.

### Errors

| Status | Code | Meaning and fix |
|---|---|---|
| 401 | `unauthorized` | The key is missing, wrong, expired or revoked. Check that you use a `vl_uk_`, `vl_tk_` or `vl_sa_` key (not the `VOIDLLM_ADMIN_KEY` secret) and that the setup key has not expired. Create a new setup key. |
| 403 | `forbidden` | The role is too low for this call (for example models and pricing suggestions need `system_admin`), or the key may not do that in this org. Check `role` in `/me`. |
| 403 | `feature_unavailable` | The feature needs a Pro license (cost limits, budget alerts). Offer token limits or tell the user. |
| 403 | `limit_reached` | The plan's team limit is reached. |
| 403 | `model_access_denied` | The key's allowlist (org, team or key) does not include the model. Adjust the access list or use another key. |
| 400 | `bad_request` | A field is invalid. The message names it. Fix the body, do not retry unchanged. |
| 404 | `model_not_found` | The proxy does not know the model. List `GET /v1/models`, create the model or the matching wildcard, or fix the name. |
| 404 | `not_found` | The resource or price does not exist. Check the id or org. |
| 409 | `conflict` | The name, slug or email exists. Reuse the existing object. |
| 400 | `model_unpriced` | A cost limit applies and the model, served through a wildcard, has no price. Create an exact entry with a price (step 5). |
| 429 | `rate_limit_exceeded` | The request rate limit is reached. Wait for `Retry-After` and retry. |
| 429 | `tpm_limit_exceeded` | The tokens-per-minute limit is reached. Retry after `Retry-After` (the next full minute). |
| 429 | `token_limit_exceeded` | The daily or monthly token budget is used up. Do not retry. Raise the limit with the user's approval or wait for the reset (`Retry-After`). |
| 429 | `cost_limit_exceeded` | The daily or monthly cost budget is used up. Same as above. |

All VoidLLM errors have the form `{"error":{"code":"...","message":"...","request_id":"..."}}`. Give the `request_id` to the user when you report a problem. On `/v1/messages` the envelope is the Anthropic one, see [Errors on native endpoints](../api/overview.md#errors-on-native-endpoints).

## Related

- [Coding Agents for Teams](coding-agents.md) - the same setup by hand, with the hierarchy explained
- [API Reference](../api/overview.md) - all Admin API routes and the OpenAPI spec
- [Provider Setup](../models/providers.md) - provider fields and quirks
- [RBAC](../security/rbac.md) - roles, limits and model access
- [Suggested List Prices](../models/pricing.md) - where list prices come from
