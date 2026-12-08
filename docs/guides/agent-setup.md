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
2. The admin API key. On the first start, when `VOIDLLM_ADMIN_KEY` is set, VoidLLM creates the first organization and a system admin user and prints a `vl_uk_...` API key, an email and a password **once, to stderr** (`docker logs` shows it). Save the `vl_uk_...` key. The value of the `VOIDLLM_ADMIN_KEY` variable itself is only the trigger for this bootstrap and is not accepted as an API key.
3. An env file with mode 600 that holds the URL, the admin key and the provider keys, so none of them ever appears in the chat. The examples use `~/.config/voidllm/voidllm.env`; any path works if you tell the agent:

   ```bash
   mkdir -p ~/.config/voidllm && chmod 700 ~/.config/voidllm
   install -m 600 /dev/null ~/.config/voidllm/voidllm.env
   cat >> ~/.config/voidllm/voidllm.env <<'EOF'
   VOIDLLM_URL=https://voidllm.example.com
   VOIDLLM_ADMIN_API_KEY=vl_uk_...
   OPENAI_API_KEY=sk-...
   ANTHROPIC_API_KEY=sk-ant-...
   EOF
   ```

   Only add the providers you use. Do not commit this file.
4. `bash`, `curl` (7.55 or newer), `jq` and `openssl` on the machine. The agent needs permission to run shell commands.

### The prompt

Copy this, adjust the URL and the file name:

```text
Read https://voidllm.ai/docs/guides/agent-setup.md and set up my VoidLLM instance at https://voidllm.example.com. The env file is ~/.config/voidllm/voidllm.env: the admin key is VOIDLLM_ADMIN_API_KEY there, and the provider keys are in the same file. Follow the guide's safety rules.
```

If your agent cannot open URLs, save the page as a Markdown file in the project and point the agent at it.

### Agent notes

- **Claude Code.** Allow the Bash tool for `curl` and `jq`. Claude Code asks before each command unless you have allowed them, which is a good way to see what it does.
- **Codex.** Use it with shell access enabled. The guide tells it how to write the Codex provider entry for VoidLLM.
- **Any other agent.** It needs a shell, `curl`, `jq` and the ability to read a local file. Anything that can fetch a web page or read a local Markdown file can follow the runbook.

The agent will ask before anything that costs money beyond a few test tokens, and it will ask you to confirm prices before it applies them. Read the final summary: it lists what was created and where the key files are, without the keys.

---

## Part B: Runbook for agents

This part is addressed to you, the agent. Follow the steps in order. Replace `<...>` placeholders with values from earlier responses.

Conventions used in every block:

- `VL_DIR` is the directory for key files and helpers. `VL_ENV` is the env file. Use the directory and file the user named. If the user named none, use the defaults `$HOME/.config/voidllm` and `$VL_DIR/voidllm.env`. Edit the first line of each block if the defaults do not apply. Every shell call is a fresh shell, so keep that line in every call.
- Example names: the user `dev@example.com` (display name "Dev One"), the team `platform`, and keys named after the person and the client (`dev-claude-code`, `dev-codex`). Use the real names the user gives you.
- Status codes: the helper `vl` below prints `HTTP <code>` to stderr and the body to stdout. Check the status line against the "Expected" text before you go on. Where a block uses plain `curl`, `-o "$TMP" -w '%{http_code}'` does the same.
- Responses show a few conventions: a model's `input_price_per_1m` and `output_price_per_1m` come back as `0` when unset, and `cached_input_price_per_1m` and `cache_write_price_per_1m` are left out of the model when unset (0); in the price catalog (`lookup`, `suggestions` `list`) a price the source does not list is `null`; `drop_params` come back sorted; `created_at` is `YYYY-MM-DD HH:MM:SS` in UTC while `expires_at` is RFC 3339; in `budgets/status` the `limit` and `used` values are strings and `percent` is a number.

### 1. Safety rules and setup key

Rules. They are not optional.

1. Never print, echo, log or summarise a key, password, webhook URL or signing secret. This covers `cat` on key files and `env`, `set` or `printenv` output. Use `jq` filters that select only non-secret fields.
2. Never paste a key into the chat, into a file other than a mode-600 file, into a command-line argument that others can see in the process list (use `-d @-`, `jq --arg` and the helpers below), or into a repository.
3. Create a short-lived setup key and use it for everything else (below). Revoke it at the end.
4. Never send, store or log prompt content. Test requests use a fixed neutral text such as `Reply with the single word ok`.
5. Ask the user before anything that costs money beyond a few test tokens (large test requests, loops over many models, load tests).
6. Ask the user before deleting or changing anything that already exists. This guide only adds things, apart from the setup key and the optional admin key rotation at the end.
7. If a response contains a secret you did not expect, do not repeat it. Tell the user that it was returned.

Write the helper file. It holds no secret. `vl` calls the API with a key read from a file at call time (the setup key, or the file named in `VL_KEYFILE`), and `vl_save` writes a secret from stdin to a mode-600 file only when it is non-empty, so a failed call never leaves a file that contains `null`:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; (umask 077; mkdir -p "$VL_DIR/keys")
cat > "$VL_DIR/vl.sh" <<'EOF'
vl() {  # vl METHOD PATH [curl args]; key file: $VL_KEYFILE, default setup.key
  local tmp code kf="${VL_KEYFILE:-$VL_DIR/setup.key}"
  tmp=$(mktemp) || return 1
  code=$(curl -sS -o "$tmp" -w '%{http_code}' -X "$1" "$VOIDLLM_URL$2" \
    -H @<(printf 'Authorization: Bearer %s\n' "$(cat "$kf")") \
    -H 'Content-Type: application/json' "${@:3}")
  printf 'HTTP %s\n' "$code" >&2
  cat "$tmp"; rm -f "$tmp"
}
vl_state() {  # vl_state NAME VALUE: remember a non-secret id for later calls
  printf '%s=%s\n' "$1" "$2" >> "$VL_DIR/state.env"
}
vl_save() {  # vl_save FILE: store stdin as a secret, mode 600, never empty or null
  local s; s=$(cat)
  if [ -z "$s" ] || [ "$s" = null ]; then return 1; fi
  ( umask 077; printf '%s\n' "$s" > "$1" )
}
EOF
```

Read your own identity with the admin key:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a
TMP=$(mktemp); CODE=$(curl -sS -o "$TMP" -w '%{http_code}' "$VOIDLLM_URL/api/v1/me" -H @<(printf 'Authorization: Bearer %s\n' "$VOIDLLM_ADMIN_API_KEY"))
echo "HTTP $CODE"; jq . "$TMP"
jq -r '"ORG_ID=\(.org_id)\nADMIN_USER_ID=\(.id)\nCURRENCY=\(.currency)"' "$TMP" > "$VL_DIR/state.env"; rm -f "$TMP"
```

The last line saves the non-secret ids to `$VL_DIR/state.env`. Later blocks source it next to `vl.sh`, so they use `$ORG_ID`, `$ADMIN_USER_ID` and `$CURRENCY` instead of pasted ids. Add further ids (`TEAM_ID`, `SETUP_KEY_ID`) with `vl_state NAME VALUE` as the blocks show; with several teams use names such as `TEAM_ID_PLATFORM`.

Expected: HTTP 200 with `id` (the user id), `email`, `display_name`, `role` (`system_admin`), `org_id`, `is_system_admin` and `currency` (the ISO 4217 label that prices and cost limits are in). If `role` is not `system_admin`, stop and tell the user: models and prices cannot be managed with this key. HTTP 401 means the key is wrong, for example the `VOIDLLM_ADMIN_KEY` trigger value instead of the printed `vl_uk_` key.

Create the setup key with an expiry of 24 hours (RFC 3339, UTC). It is a user key owned by the admin user, so it has the admin's role. On macOS replace `date -u -d '+24 hours'` with `date -u -v+24H`:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
TMP=$(mktemp)
CODE=$(jq -n --arg uid "$ADMIN_USER_ID" --arg exp "$(date -u -d '+24 hours' +%Y-%m-%dT%H:%M:%SZ)" \
  '{name:"agent-setup (temporary)", key_type:"user_key", user_id:$uid, expires_at:$exp}' \
  | curl -sS -o "$TMP" -w '%{http_code}' -X POST "$VOIDLLM_URL/api/v1/orgs/$ORG_ID/keys" \
      -H @<(printf 'Authorization: Bearer %s\n' "$VOIDLLM_ADMIN_API_KEY") -H "Content-Type: application/json" -d @-)
echo "HTTP $CODE"
jq -er .key "$TMP" | vl_save "$VL_DIR/setup.key" \
  && { jq '{id, key_hint, key_type, expires_at}' "$TMP"; vl_state SETUP_KEY_ID "$(jq -r .id "$TMP")"; } \
  || { echo "no key saved"; jq . "$TMP"; }
rm -f "$TMP"
```

Expected: HTTP 201. The plaintext key is in the `key` field of the response and only there, once. The block writes it to the mode-600 file and prints only `id`, `key_hint`, `key_type` and `expires_at`. The `id` is saved as `SETUP_KEY_ID`. On failure it saves nothing and prints the error body (an error body holds no key).

Verify that the setup key works and has the role you need:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl GET /api/v1/me | jq '{role, org_id, currency}'
```

From here on, use `vl` (the setup key) and never `VOIDLLM_ADMIN_API_KEY`.

### 2. Discover

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
curl -sS "$VOIDLLM_URL/healthz"; echo
vl GET /api/v1/license | jq '{edition, valid, features, max_orgs, max_teams, trial, days_left}'
vl GET "/api/v1/models?include_inactive=true&limit=100" \
  | jq '{has_more, models: [.data[] | {id, name, provider, is_active, is_pattern, source, input_price_per_1m, output_price_per_1m}]}'
vl GET /api/v1/pricing/catalog/info | jq .
vl GET /api/v1/orgs/$ORG_ID/teams | jq '.data[] | {id, name, slug}'
```

Expected:

- `/healthz`: `{"status":"ok","version":"...","uptime_seconds":N}`. Note the version.
- `GET /api/v1/license` (any role): `edition` (`community`, `enterprise` or `dev`), `valid`, `features` (the enabled feature names), `max_teams` (`-1` is unlimited). Cost limits and budget alerts need the feature `cost_reports` (a Pro license or higher). If it is not in `features`, plan with token and request limits only, and tell the user that cost caps need a license (there is a 30-day trial). `max_teams` is the number of teams you may create.
- `GET /api/v1/models` (system admin): `{"data":[...],"has_more":false}`. If `has_more` is true, repeat with `&cursor=<next_cursor>`. Models with `source: "yaml"` come from the config file. Do not change them through the API; tell the user.
- `GET /api/v1/pricing/catalog/info`: `source`, `license`, `snapshot_date`, `refresh_enabled`, `last_refresh_at`, `last_refresh_error_code` and `entries`. It tells you how recent the list prices are; a non-empty `last_refresh_error_code` means the last online refresh failed and the snapshot may be old.
- Existing teams, so you do not create duplicates. No output from the last command means there are no teams yet.

Note what already exists and build on it.

### 3. Ask the user for what is missing

Ask once, in one message, only what you do not know yet:

- Which providers (OpenAI, Anthropic, Azure, Bedrock, Vertex, Gemini, a self-hosted vLLM or Ollama, other OpenAI-compatible) and which env file variable holds each provider key.
- Which models are needed. If the user does not care, propose one wildcard entry per provider (step 4).
- The budget per person and per team, in the instance currency (`currency` from `/me`), and whether a cost cap, a token cap or both are wanted. If `cost_reports` was not in the license `features`, offer token caps and say that cost caps need Pro. If you could not read the license, try the cost limit and fall back to token limits when the call returns `403 feature_unavailable`.
- Who gets keys: the user themselves, named people (emails), teams, a CI service account.
- Optional, ask once and otherwise leave unset: model access restrictions (which team or key may use which models), a budget alert channel (Slack, Teams or webhook, whose URL must come from the env file), key expiry dates, and request or tokens-per-minute limits. Unset means unlimited or unrestricted.
- Which clients will use VoidLLM: Claude Code, Codex, Open WebUI, an SDK.

### 4. Models

Prefer one wildcard (pattern) entry per provider, for example `claude-*`, so that new model versions work without reconfiguration. Create exact entries when a provider cannot use a pattern or when you need a model-specific setting such as a price.

A pattern entry has `match_prefix: true` and a name that ends with a single `*`. It serves every requested id that starts with the text before the `*`, and sends the requested id upstream. It cannot have aliases. Allowed providers for patterns are `openai`, `anthropic`, `gemini`, `vertex`, `vllm`, `ollama` and `custom`.

Provider quirks:

| Provider | Fields | Notes |
|---|---|---|
| `anthropic` | `base_url: https://api.anthropic.com`, `api_key` | Claude 5.5 models reject `temperature`, `top_p` and `top_k`. Set `drop_params: ["temperature","top_p","top_k"]`. On a `claude-*` wildcard this applies to every Claude model served by that entry. Claude Code needs `provider: anthropic` models. |
| `openai` | `base_url: https://api.openai.com/v1`, `api_key` | Needed by Codex (Responses API). Newer GPT models reject `max_tokens`; clients must send `max_completion_tokens`. |
| `azure` | `azure_deployment` (your deployment name), `azure_api_version` (for example `2024-10-21`), `base_url` (your resource URL), `api_key` | No wildcard. One entry per deployment. |
| `bedrock` | `region`, `bedrock_model_id`, optional `bedrock_auth` (`api_key` or `iam`) | No wildcard. `base_url` may be left empty. Only chat models. |
| `vertex` | `gcp_project`, `gcp_location`, `base_url`, `api_key` | Wildcard is possible. |
| `gemini` | `base_url`, `api_key` | Wildcard is possible. |
| `vllm`, `ollama`, `custom` | `base_url` (for example `http://gpu-host:8000/v1`), `api_key` only if the server needs one | Usually no price (self-hosted). |

Other fields: `type` (`chat`, `embedding`, `reranking`, `completion`, `image`, `audio_transcription` or `tts`; empty means chat), `max_context_tokens`, `aliases` (exact entries only), `timeout` (a Go duration such as `2m`), and `probe_model` (a concrete id matching a pattern, used for health probes). The full list is in [Provider Setup](../models/providers.md) and in the [OpenAPI spec](../api/overview.md).

Find concrete model ids. VoidLLM has no endpoint that lists or searches the price catalog (only lookup by id and the catalog info), and `test-connection` only reports how many models the provider returned. Ask the provider itself, with the provider key from the env file. The key goes into the request through a process substitution, never into the command line:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a
curl -sS https://api.openai.com/v1/models -H @<(printf 'Authorization: Bearer %s\n' "$OPENAI_API_KEY") | jq -r '.data[].id' | sort
curl -sS "https://api.anthropic.com/v1/models?limit=100" -H @<(printf 'x-api-key: %s\n' "$ANTHROPIC_API_KEY") -H 'anthropic-version: 2023-06-01' | jq -r '.data[].id'
```

To pick by price, drop the non-chat models and look up the rest. Prefer the current generation over older, cheaper ids unless the user wants the cheapest option:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
IDS=$(curl -sS https://api.openai.com/v1/models -H @<(printf 'Authorization: Bearer %s\n' "$OPENAI_API_KEY") \
  | jq -r '.data[].id | select(test("tts|transcribe|whisper|dall-e|image|realtime|audio|embedding|moderation|search"; "i") | not)' | sort)
for id in $IDS; do
  printf '%s ' "$id"
  vl GET "/api/v1/pricing/catalog/lookup?provider=openai&name=$id" 2>/dev/null | jq -c '[.match.input_price_per_1m, .match.output_price_per_1m, .match.approximate] // "no price"' 2>/dev/null || echo "no price"
done
```

Show the user the ids that fit their request and use them in the next steps (price lookup, `model_name` of test-connection, client settings). Then test the connection. This call does not store anything. It is a system admin call; the response is HTTP 200 with `{"success":true|false,"message":"..."}` for nearly all outcomes, so read `success`, not the HTTP status. Give `model_name` as a concrete model id (a pattern name is not a model id), because Anthropic, Gemini and Vertex probes need one:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
jq -n --arg k "$ANTHROPIC_API_KEY" '{provider:"anthropic", base_url:"https://api.anthropic.com", api_key:$k, model_name:"<concrete id>"}' \
  | vl POST /api/v1/models/test-connection -d @-
```

If `success` is false, the message says why (`authentication failed (HTTP 401)`, `Unable to reach the provided URL`, a missing field). Fix the cause or ask the user. Do not create the model.

Create the model. The `api_key` is encrypted at rest and never returned:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
jq -n --arg k "$ANTHROPIC_API_KEY" '{name:"claude-*", match_prefix:true, provider:"anthropic", base_url:"https://api.anthropic.com", api_key:$k, drop_params:["temperature","top_p","top_k"]}' \
  | vl POST /api/v1/models -d @- \
  | jq '{id, name, provider, is_pattern, match_prefix, is_active, drop_params}'
```

Expected: HTTP 201 with the model object, `is_active: true` and, for a wildcard, `is_pattern: true`. Errors: 400 `bad_request` with the field in the message (for example `provider must be one of: ...`, `name: match_prefix needs a name ending with a single "*"`), 409 `conflict` when a model with this name exists.

Examples for the other providers (same call, different body):

```bash
# OpenAI wildcard
jq -n --arg k "$OPENAI_API_KEY" '{name:"gpt-*", match_prefix:true, provider:"openai", base_url:"https://api.openai.com/v1", api_key:$k}'
# OpenAI, one exact entry (use this when you need a model-specific price or alias)
jq -n --arg k "$OPENAI_API_KEY" '{name:"<concrete openai id>", provider:"openai", base_url:"https://api.openai.com/v1", api_key:$k, aliases:["<alias>"]}'
# Azure, one deployment
jq -n --arg k "$AZURE_API_KEY" '{name:"gpt-4o", provider:"azure", base_url:"https://<resource>.openai.azure.com", azure_deployment:"<deployment>", azure_api_version:"2024-10-21", api_key:$k}'
# Bedrock, one model
jq -n --arg k "$BEDROCK_API_KEY" '{name:"claude-sonnet-bedrock", provider:"bedrock", region:"eu-central-1", bedrock_model_id:"<bedrock model id>", api_key:$k}'
# Self-hosted vLLM
jq -n '{name:"llama-local", provider:"vllm", base_url:"http://gpu-host:8000/v1"}'
```

Verify:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl GET /v1/models | jq -r '.data[].id'
```

`GET /v1/models` lists a wildcard entry literally (`claude-*`). That is a pattern, not an id you can request: clients and tests must use a concrete id such as the one you found above. The proxy request in step 9 is the real test. `GET /api/v1/models/health` may be empty right after creation; that is normal until the first health probe has run.

### 5. Prices

A model without a price counts as zero cost. This silently weakens cost budgets and cost reports. Never invent a price. The only sources are the built-in list price catalog (models.dev data, USD per 1M tokens) and prices the user gives you.

Look up the list price of each concrete model id from step 4:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl GET "/api/v1/pricing/catalog/lookup?provider=anthropic&name=<concrete id>" | jq .
```

Expected: HTTP 200 with `match` (`model_id` (the catalog entry that matched), `canonical_id` (the provider-independent id such as `anthropic/claude-opus-4-7`, may be empty and only useful for recognising the same model at several providers), `input_price_per_1m`, `output_price_per_1m`, `cached_input_price_per_1m`, `cache_write_price_per_1m`, `approximate`), `source` and `snapshot_date`. A price that the source does not list is `null`. HTTP 404 `not_found` means no list price exists. For Bedrock pass `bedrock_model_id` instead of `name`.

Show the user the prices, the `snapshot_date` and whether `approximate` is true. Apply a price to an **exact** model only after the user confirms. Catalog prices are USD. If `currency` is not `USD`, ask the user for the amount in their currency instead of converting yourself.

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl PATCH /api/v1/models/<model id> -d '{"input_price_per_1m": 3.0, "output_price_per_1m": 15.0}' \
  | jq '{name, input_price_per_1m, output_price_per_1m, cached_input_price_per_1m, cache_write_price_per_1m}'
```

Expected: HTTP 200 with the updated model. Omit fields that the catalog lists as `null`, and set `cached_input_price_per_1m` and `cache_write_price_per_1m` only when the catalog lists them. Unset input and output prices read back as `0`, unset cache prices are omitted.

Wildcard entries: do not set one price on the entry, because the models it serves cost different amounts. A request served by an unpriced wildcard is priced at admission from the catalog by its concrete model id (USD instances only). If the concrete model is not in the catalog, or the instance currency is not USD, and a cost limit applies to the caller, the request is rejected with `400 model_unpriced` ("this model has no price; ask an admin to set one"). Without a cost limit it is served and records no cost. Fix: create an exact entry for that model with a price, or set a price on the entry if every model it serves costs the same.

Confirm that nothing important is unpriced:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl GET /api/v1/pricing/suggestions \
  | jq '{unpriced_count, differs_count, currency, data: [.data[] | {model_name, provider, reason, pattern, read_only}]}'
```

Expected: HTTP 200. Only models that need attention are listed (`unpriced`, or `differs` from the list price); a model that is missing from the list is priced or not in the catalog. Entries with `reason: "unpriced"` and `pattern: true` are wildcards, which are priced per request as described above. Any exact model that is `unpriced` and not self-hosted needs a price. `read_only: true` means the model comes from the config file; tell the user to edit it there. Self-hosted models (`vllm`, `ollama`, `custom`) have no list price and cost zero unless the user supplies one.

### 6. Teams, users and keys

Limits on keys, teams and org memberships:

- Token limits are integers: `daily_token_limit`, `monthly_token_limit`, `tokens_per_minute`.
- Request limits are integers: `requests_per_minute`, `requests_per_day`.
- Cost limits are decimal strings in the instance currency: `daily_cost_limit`, `monthly_cost_limit`, for example `"150.00"`. `"0"` or omitted means unlimited.
- `0` means unlimited for every limit. The most restrictive level wins (org, team, membership, key).
- Where to put a budget: a **team** limit is a shared pool for all keys of that team. A **per-person** budget goes on the person's key, or on the person's org membership, which covers all of that person's keys (`PATCH /api/v1/orgs/$ORG_ID/members/<membership id>` with the same limit fields; get the membership id from `GET /api/v1/orgs/$ORG_ID/members`).
- Licence: cost limits need a Pro license. Without it, a non-zero cost limit returns `403 feature_unavailable` ("cost limits require a Pro license"). Token and request limits work in every edition. If you get this, tell the user and offer token limits instead of silently dropping the limit. Community also limits the number of teams (`403 limit_reached`, "team limit reached for your plan").

Create a team (token and rate limits, valid in every edition):

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
RESP=$(vl POST /api/v1/orgs/$ORG_ID/teams -d '{"name":"Platform","slug":"platform","monthly_token_limit":40000000,"tokens_per_minute":400000}')
echo "$RESP" | jq '{id, name, slug, monthly_token_limit, tokens_per_minute}'
vl_state TEAM_ID "$(echo "$RESP" | jq -r .id)"
```

Expected: HTTP 201. The slug is lowercase letters, digits and hyphens, 2 to 63 characters (409 `conflict` if it exists). With a Pro license you can add `"monthly_cost_limit":"500.00"` to the body.

Create a user. The password is required (8 to 72 bytes); generate it, save it to a mode-600 file and tell the user the path. Roles are `member`, `team_admin` or `org_admin`:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
(umask 077; mkdir -p "$VL_DIR/passwords"); PW=$(openssl rand -base64 18)
printf '%s\n' "$PW" | vl_save "$VL_DIR/passwords/dev@example.com.txt" || echo "password not saved"
jq -n --arg pw "$PW" --arg org "$ORG_ID" '{email:"dev@example.com", display_name:"Dev One", password:$pw, org_id:$org, role:"member"}' \
  | vl POST /api/v1/users -d @- | jq '{id, email, display_name}'
```

Expected: HTTP 201 (409 `conflict` if the email exists). The response does not show the org role, so check it:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl GET /api/v1/orgs/$ORG_ID/members | jq '.data[] | {id, user_id, role}'
```

The new user's `user_id` must be listed with the role you asked for. To avoid handling passwords, use [invite links](../security/rbac.md#user-onboarding) instead. Add the user to the team (HTTP 201; role is `team_admin` or `member`) and check it:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl POST /api/v1/orgs/$ORG_ID/teams/$TEAM_ID/members -d '{"user_id":"<user id>","role":"member"}' | jq .
vl GET /api/v1/orgs/$ORG_ID/teams/$TEAM_ID/members | jq '.data[] | {user_id, role}'
```

Create a key for the user, counted against the team. A user key with a `team_id` requires that the user is a member of that team (else 400 `user is not a member of the specified team`). Key types: `user_key` (needs `user_id`), `team_key` (needs `team_id`), `sa_key` (needs `service_account_id`; create the service account first with `POST /api/v1/orgs/$ORG_ID/service-accounts` and body `{"name":"ci-bot","team_id":"$TEAM_ID"}`). Make one key per person and client, named `<person>-<client>` (for example `dev-claude-code`, `dev-codex`), so each can be revoked and measured alone. Set `PERSON` to the person's short name (the examples use `dev`). The plaintext key is shown once, so save it to a file immediately and never print it:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
PERSON=dev
RESP=$(jq -n --arg name "$PERSON-claude-code" --arg uid "<user id>" --arg tid "$TEAM_ID" \
  '{name:$name, key_type:"user_key", user_id:$uid, team_id:$tid, monthly_token_limit:5000000, tokens_per_minute:200000, requests_per_minute:60, expires_at:"2027-06-30T00:00:00Z"}' \
  | vl POST /api/v1/orgs/$ORG_ID/keys -d @-)
echo "$RESP" | jq -er .key | vl_save "$VL_DIR/keys/$PERSON-claude-code.key" \
  && echo "$RESP" | jq '{id, key_hint, key_type, name, monthly_token_limit, tokens_per_minute, expires_at}' \
  || { echo "no key saved"; echo "$RESP" | jq .; }
```

Expected: HTTP 201 and the key file at `$VL_DIR/keys/<person>-claude-code.key`. With a Pro license add `"monthly_cost_limit":"150.00"` for a per-person cost cap. Tell the user the path, never the value. A key for another person must reach them through a secure channel chosen by the user; do not paste it anywhere. Only org admins and system admins can set key limits. `expires_at` is optional and RFC 3339.

Verify: `GET /api/v1/orgs/$ORG_ID/keys` lists the keys (hint only):

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl GET /api/v1/orgs/$ORG_ID/keys | jq '.data[] | {id, name, key_type, key_hint, monthly_token_limit, expires_at}'
```

### 7. Optional: model access and budget alerts

Model access lists restrict which models a level may use. An empty list means no restriction. A list may contain a wildcard such as `claude-*`. Names must exist (400 `unknown model: <name>`), and a team or key list must be allowed by the levels above it. Set one at the org (`/api/v1/orgs/$ORG_ID/model-access`), team (`/api/v1/orgs/$ORG_ID/teams/$TEAM_ID/model-access`) or key (`/api/v1/orgs/$ORG_ID/keys/<key id>/model-access`) level:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl PUT /api/v1/orgs/$ORG_ID/teams/$TEAM_ID/model-access -d '{"models":["claude-*"]}'
vl GET /api/v1/orgs/$ORG_ID/teams/$TEAM_ID/model-access
```

Expected: HTTP 200 with `{"models":["claude-*"]}` for both calls.

To limit spend on one model, see [Limit spend on one model](../security/rbac.md#limit-spend-on-one-model).

Budget alert channel (Pro, `403 feature_unavailable` otherwise). The destination URL of a Slack, Teams or webhook is a secret: it must come from the env file (for example `ALERT_WEBHOOK_URL`), never from the chat. `kind` is `webhook`, `slack` or `teams`; `thresholds` are percents (default `[80,100]`, at most 5); `scopes` are any of `org`, `team`, `user`, `key`:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
RESP=$(jq -n --arg u "$ALERT_WEBHOOK_URL" '{name:"Budget alerts", kind:"slack", url:$u, thresholds:[80,100], scopes:["org","team","key"]}' \
  | vl POST /api/v1/orgs/$ORG_ID/budget-alerts -d @-)
echo "$RESP" | jq '{id, name, kind, url_hint, thresholds, scopes, enabled, has_signing_secret}'
echo "$RESP" | jq -er .signing_secret | vl_save "$VL_DIR/keys/alert-signing-secret.txt" || echo "no signing secret (normal for slack and teams)"
vl POST /api/v1/orgs/$ORG_ID/budget-alerts/<channel id>/test | jq .
```

Expected: HTTP 201 for the create. A `webhook` channel also returns a `signing_secret` once; the block saves it to the mode-600 file `$VL_DIR/keys/alert-signing-secret.txt` and the user needs it to verify the signatures. The test returns HTTP 200 `{"ok":true,"status_code":200,"error":""}`. A second test within 10 seconds returns 429 `rate_limited`. More details are in [Budget Alerts](budget-alerts.md).

### 8. Clients

Each client uses a key from step 6 that you wrote to a file. Never print it. Do not edit the user's shell profile or existing client configuration (`~/.bashrc`, `~/.zshrc`, `~/.codex/config.toml`) unless they ask. Write helper files into `$VL_DIR` and tell the user what to add.

The scripts below are templates. They read the key from a fixed place on the machine of the person who uses them: `$HOME/.config/voidllm/claude-code.key` and `$HOME/.config/voidllm/codex.key`. For the user you are working with, install their key there yourself (`install -m 600 "$VL_DIR/keys/<person>-claude-code.key" "$HOME/.config/voidllm/claude-code.key"`). For other people, the human hands over the script and the key file through a secure channel; you do not send them. Write one script per person (`claude-code-<person>.sh`) only if the settings differ.

**Claude Code.** Claude Code sends requests to `/v1/messages` under `ANTHROPIC_BASE_URL`. Set the base URL to the VoidLLM root **without `/v1`**. The models it asks for must exist with `provider: anthropic` (the `claude-*` wildcard covers it), and the model setting must be a concrete id, not `claude-*`. Write a separate shell function to a file the user can source, so that `claude-vl` uses VoidLLM and plain `claude` stays as it is. The block fills in the URL now and reads the key at run time:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a
cat > "$VL_DIR/claude-code.sh" <<EOF
claude-vl() {
  ANTHROPIC_BASE_URL="$VOIDLLM_URL" \\
  ANTHROPIC_AUTH_TOKEN="\$(cat "\$HOME/.config/voidllm/claude-code.key")" \\
  ANTHROPIC_API_KEY= \\
  CLAUDE_CONFIG_DIR="\$HOME/.claude-vl" \\
  claude "\$@"
}
EOF
```

Tell the user to run `source` on the script (with its real path) and then `claude-vl`. Adding that `source` line to `~/.bashrc` or `~/.zshrc` is their choice; do it only if they ask. `CLAUDE_CONFIG_DIR` keeps the VoidLLM sessions separate from the normal ones. To pin models, the user can set `ANTHROPIC_MODEL` and `ANTHROPIC_DEFAULT_HAIKU_MODEL` to concrete ids. See [Coding Agents for Teams](coding-agents.md#claude-code).

**Codex.** Codex uses the Responses API. The model must be a VoidLLM model with provider `openai`, `custom`, `vllm` or `ollama` whose upstream supports `/responses`, set to a concrete id. Use a key of its own (`<person>-codex`, created like the Claude Code key in step 6). Write this snippet to `$VL_DIR/codex-config.toml`; the user adds it to `~/.codex/config.toml` (keeping existing entries, and taking care if `model` or `model_provider` are already set), unless they ask you to do it:

```toml
model = "your-model"          # a VoidLLM model name, alias or concrete id
model_provider = "voidllm"

[model_providers.voidllm]
name = "VoidLLM"
base_url = "https://voidllm.example.com/v1"
env_key = "VOIDLLM_API_KEY"
wire_api = "responses"
```

Also write `$VL_DIR/codex.sh` for the user to source, containing `export VOIDLLM_API_KEY="$(cat "$HOME/.config/voidllm/codex.key")"`. See [Coding Agents for Teams](coding-agents.md#codex-cli).

**Open WebUI.** Follow [Open WebUI](../deployment/open-webui.md): create a team key and pass it as `OPENAI_API_KEY` with `OPENAI_API_BASE_URL` set to `<url>/v1`.

**OpenAI SDKs and other tools.** Set the base URL to `<url>/v1` and the API key to a VoidLLM key, for example `OPENAI_BASE_URL` and `OPENAI_API_KEY`. Use a concrete model id or alias, not a wildcard name from `GET /v1/models`.

### 9. Verify, rotate, revoke and report

Do all checks before you revoke the setup key.

Send one tiny request per model, with a small token cap and a fixed neutral prompt, using a concrete id. Test each person's models with that person's key (`VL_KEYFILE` makes `vl` use that file), so that their budget shows usage; use the setup key for anything else. Ask the user first if there are more than a handful of models or if any is expensive. Newer OpenAI models reject `max_tokens` (HTTP 400 `unsupported_parameter`, passed through from the provider), so use `max_completion_tokens` for OpenAI models:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
# Anthropic model via the OpenAI-compatible endpoint
VL_KEYFILE="$VL_DIR/keys/$PERSON-claude-code.key" vl POST /v1/chat/completions \
  -d '{"model":"<concrete claude id>","max_tokens":8,"messages":[{"role":"user","content":"Reply with the single word ok"}]}' | jq '{model, usage, error}'
# OpenAI model
vl POST /v1/chat/completions \
  -d '{"model":"<concrete openai id>","max_completion_tokens":16,"messages":[{"role":"user","content":"Reply with the single word ok"}]}' | jq '{model, usage, error}'
```

Expected: HTTP 200 with `usage` and no `error`. If a request fails, use the errors table below.

When Codex is a client, test the Responses API with the Codex key (the model needs a provider that supports it, step 8):

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
PERSON=dev
VL_KEYFILE="$VL_DIR/keys/$PERSON-codex.key" vl POST /v1/responses \
  -d '{"model":"<concrete openai id>","max_output_tokens":16,"input":"Reply with the single word ok"}' | jq '{status, model, usage, error}'
```

Expected: HTTP 200 with `status: "completed"`.

If you set a model access list in step 7, also test that it works as a restriction. Ask with a key that is restricted for a model it may not use (a concrete id outside the list):

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
PERSON=dev
VL_KEYFILE="$VL_DIR/keys/$PERSON-claude-code.key" vl POST /v1/chat/completions \
  -d '{"model":"<concrete id outside the list>","max_tokens":8,"messages":[{"role":"user","content":"Reply with the single word ok"}]}' | jq '.error'
```

Expected: HTTP 403 with `error.code` `model_access_denied`. Any other result means the restriction is not in effect.

When Claude Code is a client, also test the native endpoint the way Claude Code calls it (Bearer auth and an `anthropic-version` header):

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
VL_KEYFILE="$VL_DIR/keys/$PERSON-claude-code.key" vl POST /v1/messages -H 'anthropic-version: 2023-06-01' \
  -d '{"model":"<concrete claude id>","max_tokens":8,"messages":[{"role":"user","content":"Reply with the single word ok"}]}' | jq '{type, model, usage, error}'
```

Expected: HTTP 200 with `type: "message"`. Then check the budgets (usage is recorded asynchronously, so wait a few seconds):

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl GET /api/v1/budgets/status \
  | jq '{currency, cost_enforced, unpriced_models, budgets: [.budgets[] | {scope, name, metric, window, limit, used, percent}]}'
```

Expected: HTTP 200. `limit` and `used` are strings, `percent` is a number. Read `used`, not `percent`: with a large limit `percent` rounds to a small number. The key's budget shows `used` above zero after the test request. `cost_enforced: false` means the license does not enforce cost budgets. `unpriced_models` lists the models you may use that have no explicit price. A wildcard entry (a name ending with `*`) appears there even though its requests are priced per request from the list price catalog, as long as the instance currency is USD, the entry has no explicit price and the concrete model is in the catalog; without a catalog price they are rejected with `model_unpriced` while a cost limit applies. An exact (non-wildcard) entry in the list really counts as zero cost, and so does a concrete id that a wildcard serves when the catalog has no price for it. Tell the user precisely which of the two cases applies to each name.

The bootstrap admin key in the env file has no expiry and stays valid. Recommend that the user replaces it, and do it only after they agree. Rotating issues a new key for the same admin user and lets the old key expire after a 24-hour grace period. The bootstrap key is named `Bootstrap Admin Key`. Do this while the setup key is still valid:

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl GET /api/v1/orgs/$ORG_ID/keys | jq '.data[] | select(.name=="Bootstrap Admin Key") | {id, key_hint}'
RESP=$(vl POST /api/v1/orgs/$ORG_ID/keys/<bootstrap key id>/rotate)
echo "$RESP" | jq -er .new_key.key | vl_save "$VL_DIR/admin.key" \
  && echo "$RESP" | jq '{new_key: {id: .new_key.id, hint: .new_key.hint}, old_key}' \
  || { echo "rotation failed"; echo "$RESP" | jq .; }
VL_KEYFILE="$VL_DIR/admin.key" vl GET /api/v1/me | jq '{email, role}'
```

Expected: HTTP 200 for the rotation (`new_key` and `old_key`, the new key only in the mode-600 file `$VL_DIR/admin.key`), then HTTP 200 for `/me` with `role: "system_admin"`. Then delete the old key at once instead of waiting for the grace period: `VL_KEYFILE="$VL_DIR/admin.key" vl DELETE /api/v1/orgs/$ORG_ID/keys/<old key id>` (HTTP 204). Remove the `VOIDLLM_ADMIN_API_KEY` line from the env file or replace its value with the new key, with the user's agreement. Tell the user to keep `admin.key` outside any file an agent can read, for example in a password manager, and to delete the file.

Revoke the setup key, then confirm that it no longer works and that the new user key does (HTTP 204, then 401, then 200):

```bash
VL_DIR="${VL_DIR:-$HOME/.config/voidllm}"; set -a; . "${VL_ENV:-$VL_DIR/voidllm.env}"; set +a; . "$VL_DIR/vl.sh"; . "$VL_DIR/state.env"
vl DELETE /api/v1/orgs/$ORG_ID/keys/$SETUP_KEY_ID
vl GET /api/v1/me >/dev/null
VL_KEYFILE="$VL_DIR/keys/$PERSON-claude-code.key" vl GET /api/v1/me | jq '{email, role}'
shred -u "$VL_DIR/setup.key" 2>/dev/null || rm -f "$VL_DIR/setup.key"
```

Final summary for the user, without any secret: the instance URL and version, the licence edition, the models created (and which are wildcards), the prices applied and the ones still missing, the teams, users and keys created (names and key hints only) and the path of each key file and password file, the limits set, the alert channel if any, the client files written (`claude-code.sh`, `codex.sh`, the `config.toml` change), and the open items. If you did not rotate the bootstrap admin key, say that it is still valid and has no expiry, and recommend rotating it (the steps above) or moving it out of the env file.

### Errors

| Status | Code | Meaning and fix |
|---|---|---|
| 401 | `unauthorized` | The key is missing, wrong, expired or revoked. Check that you use a `vl_uk_`, `vl_tk_` or `vl_sa_` key (not the `VOIDLLM_ADMIN_KEY` secret) and that the setup key has not expired. Create a new setup key. |
| 403 | `forbidden` | The role is too low for this call (for example models and pricing suggestions need `system_admin`), or the key may not do that in this org. Check `role` in `/me`. |
| 403 | `feature_unavailable` | The feature needs a Pro license (cost limits, budget alerts). Offer token limits or tell the user. |
| 403 | `limit_reached` | The plan's team limit is reached. |
| 403 | `model_access_denied` | The key's allowlist (org, team or key) does not include the model. Adjust the access list or use another key. |
| 400 | `bad_request` | A field is invalid. The message names it. Fix the body, do not retry unchanged. |
| 400 | provider's own code, for example `unsupported_parameter` | The upstream provider rejected the request and VoidLLM passed its error through unchanged (the body is the provider's error, not VoidLLM's). Typical case: `max_tokens` on a model that needs `max_completion_tokens`. Fix the request. Upstream errors keep the upstream status. |
| 404 | `model_not_found` | The proxy does not know the model. List `GET /v1/models`, create the model or the matching wildcard, or fix the name. A wildcard name is not a model id. |
| 404 | `not_found` | The resource or price does not exist. Check the id or org. |
| 409 | `conflict` | The name, slug or email exists. Reuse the existing object. |
| 400 | `model_unpriced` | A cost limit applies and the model, served through a wildcard, has no price. Create an exact entry with a price (step 5). |
| 429 | `rate_limit_exceeded` | The request rate limit is reached. Wait for `Retry-After` and retry. |
| 429 | `tpm_limit_exceeded` | The tokens-per-minute limit is reached. Retry after `Retry-After` (the next full minute). |
| 429 | `token_limit_exceeded` | The daily or monthly token budget is used up. Do not retry. Raise the limit with the user's approval or wait for the reset (`Retry-After`). |
| 429 | `cost_limit_exceeded` | The daily or monthly cost budget is used up. Same as above. |

VoidLLM's own errors have the form `{"error":{"code":"...","message":"...","request_id":"..."}}`. Give the `request_id` to the user when you report a problem. On `/v1/messages` the envelope is the Anthropic one, see [Errors on native endpoints](../api/overview.md#errors-on-native-endpoints).

## Related

- [Coding Agents for Teams](coding-agents.md) - the same setup by hand, with the hierarchy explained
- [API Reference](../api/overview.md) - all Admin API routes and the OpenAPI spec
- [Provider Setup](../models/providers.md) - provider fields and quirks
- [RBAC](../security/rbac.md) - roles, limits and model access
- [Suggested List Prices](../models/pricing.md) - where list prices come from
