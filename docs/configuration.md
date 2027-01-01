---
title: "Configuration Reference"
description: "All VoidLLM YAML configuration options with examples"
section: root
order: 2
---
# Configuration Reference

VoidLLM is configured via a YAML file. By default it looks for `voidllm.yaml` in the current directory, or pass `--config /path/to/config.yaml`.

Environment variables are interpolated with `${VAR}` syntax. Use this for secrets:

```yaml
settings:
  admin_key: ${VOIDLLM_ADMIN_KEY}
  encryption_key: ${VOIDLLM_ENCRYPTION_KEY}
```

## Server

```yaml
server:
  # Reverse proxies whose forwarded client address is believed. See
  # "Client IP and trusted proxies" in the reverse proxy guide.
  # trusted_proxies: ["203.0.113.10"]  # exact proxy IPs or narrow CIDRs (or private / loopback / linklocal). Default: empty
  # proxy_header: X-Forwarded-For  # Header carrying the client address. Default: X-Forwarded-For
  # public_url: "https://llm.example.com"  # Externally reachable base URL (https, no trailing slash). Optional; needed for per-user OAuth login to MCP servers. Default: empty. Env fallback: VOIDLLM_SERVER_PUBLIC_URL
  # oauth_client_metadata_url: "https://docs.example.org/voidllm-client.json"  # Optional. https URL where the OAuth client metadata document is hosted when it cannot be fetched from public_url (internal instances). Used as the OAuth client id; requires public_url. Default: empty. Env fallback: VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL
  proxy:
    port: 8080              # Proxy port — LLM clients connect here
    read_timeout: 30s
    write_timeout: 120s     # Fixed deadline for writing a whole response; raise it for long streams. See MCP "Write timeout and long-lived streams" below
    idle_timeout: 60s
    drain_timeout: 25s      # Graceful shutdown drain window (5s–120s)
    max_stream_duration: 5m # Longest a streaming response may last when its model has no timeout.
                            # 10s to 1h inclusive, other positive values stop startup;
                            # 0s, a negative value or unset = 5m
    max_request_body: 20971520  # Largest accepted request body in bytes. Default 20 MB, maximum 100 MB

  # Optional: separate admin port for UI + Admin API
  admin:
    port: 0                 # 0 = everything on proxy port (default)
    # Dual-port mode only: largest request body the admin port accepts, in bytes.
    # Default 8 MiB, never above server.proxy.max_request_body.
    # max_request_body: 8388608
    tls:
      enabled: false
      cert: /certs/tls.crt
      key: /certs/tls.key
```

**Client IP behind a reverse proxy.** By default VoidLLM uses the TCP peer address as the client
address, so behind a reverse proxy every client appears to share the proxy's address and the login
throttle (10 attempts per minute per address) is effectively global. Set `server.trusted_proxies`
to the exact addresses of the proxies in front of VoidLLM (not a broad range such as `private`, which
also trusts any client inside it) and the address from `server.proxy_header` is used instead, for
login throttling and for the audit log. Invalid entries are rejected at startup. See
[Reverse Proxy](deployment/reverse-proxy.md#client-ip-and-trusted-proxies).

**Request body size and attachments.** `server.proxy.max_request_body` bounds every request body on
the proxy port. Images and PDFs sent in chat completions travel as base64 data URLs inside the JSON
body, and base64 is about 33% larger than the original file, so a 15 MB PDF needs roughly 20 MB of
body. Raise `max_request_body` if you expect large attachments.

In single-port mode the Playground uses the proxy limit. In dual-port mode the Playground tunnel is
served by the admin port, which has its own limit, `server.admin.max_request_body` (default 8 MiB,
and never above the proxy limit). The limit also applies to the admin port's unauthenticated
endpoints, so it stays low by default. Dual-port operators who want larger Playground attachments
raise `server.admin.max_request_body` deliberately, up to `server.proxy.max_request_body`. A request
over the limit is answered with `413` and the JSON error `request_too_large`.

### Time limits of streaming responses

**Stream duration limit** (`server.proxy.max_stream_duration`). It limits the total time from the
moment VoidLLM starts passing the upstream response to the client. The wait for the upstream's first
response does not count, and data that keeps flowing does not extend the limit. When it is reached,
VoidLLM cancels the upstream request and logs this warning, without a model name or request ID:

```
stream timeout exceeded, aborting upstream connection
```

A client that is still connected normally gets a final error event in the stream instead of the end
marker, and the usage record has status 502; a stream that has already ended successfully counts as
complete. The upstream only sees its client go away. Its logs show that or nothing at all, so the
cut is easily mistaken for a fault of the model.

**Model timeout** (`timeout` on a model entry). It replaces the global limit for that model; the two
are not combined, and the smaller one does not win. With a global limit of 5m, `timeout: 30m` lets
that model stream for 30 minutes, and `timeout: 1m` cuts it after one minute. The range of 10s to 1h
is not enforced for it. With fallback, the timeout of the model that finally answers counts.

**Write deadline** (`server.proxy.write_timeout`, default 120s, at least 1s; a negative value is
accepted and means no deadline on the proxy port). A separate, fixed deadline for writing the
response. Successful writes do not renew it, so it can cut a healthy stream on its own. The stream
is cut as soon as a write fails at or after the deadline, so a silent stream can stay open longer.
The connection then simply breaks: the client gets neither the end marker nor an error event.
Whichever of the two limits is reached first ends the stream, so raising only one does not help when
the other is shorter. With the defaults (120s and 5m) the write deadline comes first, and raising
only the stream limit has no effect.

`idle_timeout` (default 60s) concerns kept-alive connections waiting for their next request, not a
response in progress.

Reasoning models and long agent runs can need more than the defaults. Raise `write_timeout` together
with either `max_stream_duration` or the model's `timeout`.

**Playground.** Its requests run through VoidLLM itself, inside the process that serves the UI. They
get an additional limit below the write deadline of the port that serves the UI, so that the stream
ends in an orderly way before the connection is cut: 15 seconds below it, or half of it when the
deadline is 15 seconds or less. This limit only ever shortens a stream. With a separate admin port,
that port's write deadline follows `server.proxy.write_timeout` but stays between 30s and 120s, so a
Playground stream there ends after at most 105 seconds whatever is configured. Clients on the proxy
port are not affected.

## Database

```yaml
database:
  driver: sqlite            # sqlite (default) or postgres
  dsn: /data/voidllm.db    # SQLite file path or PostgreSQL DSN

  # PostgreSQL example:
  # driver: postgres
  # dsn: postgres://user:${DB_PASSWORD}@host:5432/voidllm?sslmode=require

  # Connection pool (PostgreSQL only)
  max_open_conns: 25
  max_idle_conns: 5
  conn_max_lifetime: 5m
```

For config-less startup (no YAML file), these environment variables set the database:

| Variable | Default | Description |
|---|---|---|
| `VOIDLLM_DATABASE_DSN` | `./voidllm.db` (standalone), `/data/voidllm.db` (Docker) | Database file path or PostgreSQL DSN |
| `VOIDLLM_DATABASE_DRIVER` | `sqlite` | Database driver - `sqlite` or `postgres` |

When a YAML file is used, these two variables are not applied automatically. Set `database.dsn` and `database.driver` in the YAML, or reference them with `${VOIDLLM_DATABASE_DSN}` interpolation.

`VOIDLLM_SERVER_PUBLIC_URL` (`server.public_url`), `VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL` (`server.oauth_client_metadata_url`), `VOIDLLM_ADMIN_KEY`, `VOIDLLM_ENCRYPTION_KEY` and `VOIDLLM_LICENSE` are used as a fallback with a YAML file too, and without one: a value set in the YAML wins, otherwise the environment variable is used. The two URL values are validated like their YAML counterparts. `VOIDLLM_LICENSE` is ignored when `settings.license_file` is set. See [Settings](#settings).

## Models

```yaml
models:
  - name: dolphin-mistral         # Unique model name
    provider: ollama              # openai, anthropic, azure, gemini, vertex, bedrock, vllm, ollama, custom
    base_url: http://localhost:11434/v1
    api_key: ${OLLAMA_KEY}        # Optional, depends on provider
    # timeout: 10m                # Optional duration. Streaming: replaces server.proxy.max_stream_duration
                                  # for this model. Non-streaming: limits the whole upstream call.
                                  # Unset: streams use the global limit; non-streaming requests get no total
                                  # limit from either setting, only a wait of at most 10 minutes per
                                  # attempt, after the request is sent, for the upstream to begin its response.
    # drop_params: [temperature, top_p]  # Optional. Request parameters removed from the body
                                  # before it is forwarded to this model's upstream.
    aliases:                      # Alternative names clients can use
      - dolphin
      - default
    max_context_tokens: 32000     # Informational, shown in UI
    pricing:                      # In US dollars, used for cost tracking and cost budgets
      input_per_1m: 0.15          # Price per 1M input tokens
      output_per_1m: 0.60         # Price per 1M output tokens
      # cached_input_per_1m: 0.075  # Per 1M cached-read input tokens (default: input_per_1m)
      # cache_write_per_1m: 0.1875  # Per 1M cache-write input tokens (default: input_per_1m)

  # Azure requires deployment name + API version
  - name: gpt-4o
    provider: azure
    base_url: https://mycompany.openai.azure.com
    api_key: ${AZURE_KEY}
    azure_deployment: my-gpt4o-deployment   # your Azure deployment name, not the model name
    azure_api_version: "2024-10-21"
```

Models can also be created via the Admin API and stored in the database.
DB models take precedence over YAML models on name collision.

The models served are the active ones in the database, which includes the YAML models. A model
that is deactivated through the Admin API or the UI is not served, also not after a restart and
also when `voidllm.yaml` defines it. A deleted YAML model that is still in the file is created
again at the next start, so the UI disables Delete for it: switch it off, or remove it from the
file and restart. A model removed from the file stays until it is deleted through the Admin API
or the UI. The Admin API reports this as `in_config_file` on every model: `true` for a YAML
model whose name is in the file this instance was started with.

Changes made through the Admin API reach other instances through Redis at once. Every instance
also reads the model list again every `cache.model_ttl` (default 60s), so a deleted, renamed or
deactivated model disappears everywhere, usually within that time. A reload that fails is tried
again at the next one.

### API keys of YAML models

The file is applied to its models and deployments at every start. An `api_key` in the entry
always wins. An entry without `api_key` keeps the key that was stored through the Admin API or
the UI only while the provider and address stay the same as stored. The address is the whole
of `base_url`, including its path, or the `region` for Bedrock without a `base_url`; see
[Stored upstream API keys](api/overview.md#stored-upstream-api-keys) for which spellings count
as the same address.

If they differ, the stored key is removed, a warning naming the model (and deployment) is
logged and a new API key is needed. This also applies when the address of the entry, or only
its path, was changed through the Admin API and the start puts the address from the file back:
the key entered for the other address is removed. To keep a key across such changes, set `api_key` in
the file and change it together with `base_url`.

A `base_url` taken from an environment variable that is empty at one start counts as a changed
address (possible for Bedrock, which then uses its own endpoint), so the key has to be entered
again. Changing between a single endpoint and deployments does not take the key along.

Deployments are matched by `name`. A renamed deployment is a new one and does not take over
the stored key of the old one.

**Dropping request parameters.** Some upstreams reject parameters that OpenAI-style clients
send by default. `drop_params` lists top-level request body fields that VoidLLM removes
before forwarding to that model. It applies to chat completions, the native
`/v1/messages` endpoint and `/v1/responses`, and also when the model is used as a fallback
target. Allowed names: `temperature`, `top_p`, `top_k`, `frequency_penalty`,
`presence_penalty`, `seed`, `stop`, `logit_bias`, `logprobs`, `top_logprobs`, `n`,
`parallel_tool_calls`. Names are trimmed, lowercased and de-duplicated; unknown names are
rejected at startup (YAML) or with a 400 (Admin API: `drop_params` on create and update,
an empty list clears it). The option is per model and not available on individual
deployments.

**Functional health probes.** `settings.health_check.functional.enabled` turns the
functional probe on for the whole instance. The probe sends a real request to the
upstream, so on paid providers every interval costs tokens. `functional_probe` on a model
or deployment decides per target: `true` probes it, `false` never probes it (its status
shows "not checked" for the functional level), and leaving it out follows the global
setting. A deployment value overrides the model value. The global switch stays the master
switch: when `health_check.functional.enabled` is `false`, no functional probe runs, even
for targets with `functional_probe: true`. In the Admin API the field is `functional_probe`
on models and deployments (send `null` on update to clear it); the UI offers it as
"Functional health probe: Default / On / Off".

```yaml
models:
  - name: local-llama          # self-hosted: probing is free
    provider: vllm
    base_url: http://vllm:8000/v1
    functional_probe: true
  - name: gpt-4o               # paid provider: reachability probes only
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: ${OPENAI_API_KEY}
    functional_probe: false
```

### Pattern entries

A model with `match: prefix` and a name that ends with a single `*` is a pattern entry. It
serves every requested model id that starts with the text before the `*`, so one entry
covers new models of a provider without a config change:

```yaml
models:
  - name: "claude-*"              # any id starting with "claude-"
    match: prefix                 # makes the name a pattern; without it "claude-*" is an exact name
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: ${ANTHROPIC_API_KEY}
    # probe_model: claude-haiku-4-5   # Optional. Concrete id for functional health probes.
```

The id the client asks for is sent upstream as the model id, so `claude-sonnet-4-6` is
forwarded to Anthropic as `claude-sonnet-4-6`. `claude-*`, `gpt-5*` and `*` (everything on
this provider) are valid names; with `match: prefix` a `*` anywhere but the end is rejected.
In the Admin API the flag is `match_prefix` (the UI sets it when the name ends with `*`).
Only models with the flag are patterns: a name containing `*` without it stays an exact
name that matches only itself.

- **Resolution order.** An exact model name wins, then an alias, then the longest matching
  pattern. Org and team aliases are resolved first, as for any model, and may point to a
  concrete id that a pattern serves.
- **Untyped model lists.** For `openai`, `anthropic`, `vllm`, `ollama` and `custom` the provider list carries no model type, so ids missing from the price catalog are classified by name: a chat entry drops ids with a token such as `tts`, `transcribe`, `audio`, `realtime`, `image`, `whisper`, `embedding`, `moderation` or `translate`, and an embedding entry keeps only embedding ids.
- **Requested ids.** A pattern is only applied to ids of 1 to 128 characters from
  `A-Z a-z 0-9 . _ : / @ -` in which no part between slashes is `.` or `..`. Any other id gets
  `404 model_not_found`, and so does asking for the pattern name itself. The rule covers only ids
  served through a pattern; an exact configured name or alias is not affected.
- **Providers.** `openai`, `anthropic`, `gemini`, `vertex`, `vllm`, `ollama` and `custom`.
  `bedrock` and `azure` are rejected (their upstream id comes from `bedrock_model_id` or
  `azure_deployment`), also on a deployment of a pattern entry. All deployments of a
  pattern entry must use the same provider.
- **No aliases, no duplicates.** A pattern entry cannot have aliases, and a pattern name can
  exist once. A pattern entry cannot be the `fallback` target of another model; it can have
  an exact model as its own fallback, and the fallback is called with its own model id.
- **Access.** Model allowlists (org, team, key) may contain a pattern name, which grants
  every id it matches, including models released later, or concrete ids. A concrete id is
  accepted in an allowlist when an entry serves it, and within a narrower list when the wider
  list names it or contains a matching pattern. Only names of pattern entries act as
  patterns in a list. Aliases in a list are stored as the model name they stand for.
  Granting a pattern grants new models automatically, so list concrete ids where that is not
  wanted. Concrete ids granted one by one are listed as items of their own by
  `GET /v1/models` and `GET /api/v1/me/available-models`.
- **Names in usage and metrics.** Usage events record the concrete model id, for example
  `claude-sonnet-4-6`, so reports group per real model. Prometheus labels and traces use the
  entry name (`claude-*`) only, which keeps their number bounded.
- **Pricing.** The price of the entry is used when it sets one. Otherwise the cost comes from
  the built-in list price catalog by the concrete id (see [Cost budgets](#cost-budgets)).
  The price is fixed when the request is admitted, so a catalog refresh while it runs does
  not change its cost. The check covers the deployments that can serve the requested endpoint. Cache savings in usage reports are
  not computed for ids served by a pattern entry.
  When a cost limit applies to the caller and the concrete model has no price, the request
  is rejected with `400 model_unpriced` ("this model has no price; ask an admin to set one")
  instead of being counted as free. Without a cost limit, or while cost budgets are not
  enforced, the request is served and records no cost. `GET /api/v1/budgets/status` lists such an entry under `catalog_priced_models`
  instead of `unpriced_models`, and `GET /api/v1/pricing/suggestions` does not suggest a
  price for it. That means: priced per request from the official list where the concrete
  model is listed there; otherwise the request is rejected under cost limits, or counted
  as 0 without one. The status judges every deployment that serves the entry, and a concrete
  id granted one by one is judged against the deployments serving it. Pattern entries of self-hosted providers (`vllm`, `ollama`, `custom`) have no
  catalog prices and stay in `unpriced_models`.
- **Health.** `/models` and connectivity probes work per entry as for any model. The
  functional probe needs a concrete model, so it is skipped unless `probe_model` is set (the
  id must match the pattern; it is the model id that costs a request per interval).
- **Listing.** `GET /v1/models` does not list the pattern name itself. It lists the model ids
  that the provider reports for the key configured on the entry (the provider's own model
  list, for example `claude-opus-5-5` and `claude-sonnet-5-5` for `claude-*` on `anthropic`),
  filtered by the entry's prefix and by the caller's org, team and key allowlists. VoidLLM
  fetches these lists in the background at startup, when a pattern entry is added or its
  endpoint or key changes, and then every hour; they are never fetched while a request is
  served. Only ids are read from the response (at most 1 MB per page; `anthropic` and
  `gemini` lists are followed for up to 10 pages). A response that is not a list, or that
  holds no valid id, counts as a failed fetch. If a fetch fails, the last good list stays in
  use and one warning without any provider response text is logged per failure streak. A
  list is only used for the endpoint and key it was fetched with: after you change either,
  the entry falls back as below until the new list arrives. For an entry with several
  deployments, only ids that all deployments report are listed. Until the first successful
  fetch, `openai`, `anthropic`, `gemini` and `vertex` entries fall back to the chat model ids
  of the built-in price catalog. `vertex` has no model list VoidLLM can fetch and always
  uses that catalog fallback. Entries of `vllm`, `ollama` and `custom` list nothing until
  their first successful fetch, so use exact entries for self-hosted models if the endpoint
  has no `/models` list. Ids that an exact entry, an alias or a longer pattern entry serves
  are listed once, for that entry. An id that an org or team alias of the caller resolves to
  another model is not listed, because a request for it would not reach the listed model.
  The provider's list contains every id the key can see, including fine-tuned and
  other account-specific models: a catch-all pattern such as `*` lists all of them, so use
  specific prefixes (`claude-*`, `gpt-*`).
  `GET /api/v1/me/available-models` keeps the pattern entry (`claude-*`, with `"pattern": true`)
  and adds `examples`, the same ids filtered by access, newest catalog release first.

Discovery lists the concrete ids that an allowlist grants as written; org and team aliases are
not applied to that list. A pattern entry whose provider or deployments cannot serve a pattern
(or whose deployments use different providers, which the Admin API prevents but concurrent
edits could still produce) is not routable; VoidLLM logs a warning for it at startup and treats
its name as an exact name.

Existing models are not affected: a model becomes a pattern entry only when `match: prefix`
(`match_prefix: true`) is set, so names that already contained a `*` stay exact names and
VoidLLM only logs an informational line for each at startup. In the Admin API, `probe_model`
and `match_prefix` are fields of model create, update and response, and `is_pattern` is part
of the response. Turning a pattern entry back into an exact name clears its `probe_model`; a
model that is the fallback target of another model cannot become a pattern entry.

## Cost budgets

The cost of a request is estimated from the model's `pricing` when the response completes:

```
cost = fresh input tokens  x input_per_1m        / 1,000,000
     + cached-read tokens  x cached_input_per_1m / 1,000,000
     + cache-write tokens  x cache_write_per_1m  / 1,000,000
     + output tokens       x output_per_1m       / 1,000,000
```

`cached_input_per_1m` and `cache_write_per_1m` fall back to `input_per_1m` when they are not set. The cost is stored with each usage event, so a price change applies to new requests only.

All amounts are US dollars: model prices, cost reports and cost budgets. For a self-hosted model there is no list price, so the owner of the instance enters a price of their own in US dollars. The former `settings.currency` setting no longer exists. A config file that still has it starts as before; a value other than `USD` is logged as a warning and has no effect, so check prices and cost limits that were entered in another currency. Usage recorded in another currency is not converted and counts as dollars.

Requests served by a [pattern entry](#pattern-entries) without a price of its own are priced from the list price catalog by the concrete model id; if the model is not in the catalog and a cost limit applies, the request is rejected with `400 model_unpriced`.

A model without any price (all four rates `0` or unset) records no cost. Its requests never use up a cost budget, but once a cost budget is used up by other models, requests to unpriced models in that scope are rejected too. `GET /api/v1/budgets/status` lists the unpriced models the caller can use (see [Budget status](api/overview.md#budget-status)). Pattern entries that are priced from the list price catalog are listed separately as `catalog_priced_models`.

Cost limits themselves are set per org, team, user and key through the Admin API or the UI (see [Limit fields](api/overview.md#limit-fields) and [RBAC](security/rbac.md#cost-budgets)). Setting and enforcing non-zero cost limits needs a Pro license; cost usage is counted either way.

Budgets are checked before a request is forwarded, against the usage recorded so far. Nothing is reserved up front and running streams are not cut, so requests that are in flight when a budget runs out can take it past its limit. With several clients running in parallel the overshoot is up to the cost of those concurrent requests.

Costs are counted at nano-unit precision (one billionth of a unit per step), so very small requests still count towards a budget; limits and reported usage stay in micro-units.

While old and new versions run side by side during the upgrade to the version that introduced this, cost budgets may be exceeded for up to about one database refresh interval, because the two versions keep separate shared counters. Token budgets are unaffected.

A rotated key keeps the daily and monthly token and cost budget of the key it replaced: the new key continues the same counters, and requests the old key makes during its grace period count toward them too. Request rate limits (requests per minute and per day) and the tokens-per-minute limit are not carried over to the budget lineage and stay per key (a rotated key copies the limit value but counts on its own). Changing a token or cost limit of one key of such a rotation lineage applies the same new value to its other keys that are not deleted (expired ones included), so they carry the same limits after the change; a deleted key keeps its last value, and two edits made at the same moment are applied one after the other, the later one wins; request rate limits, the tokens-per-minute limit and all other fields stay per key. Usage reports still list each key on its own.

### Tokens per minute

`tokens_per_minute` limits the tokens used in one clock minute, at the org, team, user (org membership) and key level; the most restrictive level wins and `0` means unlimited. It protects shared capacity (a GPU server, a provider quota) from bursts, for example coding agents that fan out. A request counts its total tokens minus the cached prompt-cache reads, and the minute counter starts at 0 on every full minute.

The check uses the tokens recorded so far in the current minute, like the budgets above: nothing is reserved up front and a running stream is not cut, so one large request can take a minute past the limit, and several requests that are in flight at the same time can overshoot it together, because a request's tokens are only counted when it completes. When a tokens-per-minute limit applies, with Redis enabled, each request performs one Redis read before it is forwarded (bounded at 100 ms) and one Redis write when it completes (bounded at 100 ms). The next request is then rejected with `429` and code `tpm_limit_exceeded` until the minute is over; `Retry-After` is the exact number of seconds to the next full minute. Without Redis the counters live in the memory of each instance and are lost on restart; with Redis they are shared by all instances (`rate:tpm:*` keys that expire after two minutes). If Redis is unreachable, requests are never blocked by it: after the first failed call the instance enforces tokens-per-minute and request rate limits with its own in-memory counters (per instance, so a cluster is limited more loosely) and does not call Redis for 5 seconds, then probes it with a single request. One warning is logged when this starts and one message when Redis is back. With no `tokens_per_minute` set on any level of a request, Redis is not contacted.

Without Redis, budget counters live in the memory of each instance and are loaded from the usage events of the current month at startup, so a restart does not reset them. Run a single instance, or see [Redis](#redis-enterprise) for shared budgets.

## Load Balancing

Models can have multiple deployments for redundancy and load distribution. VoidLLM routes requests across deployments and automatically falls back on failure.

```yaml
models:
  - name: gpt-4o
    strategy: round-robin        # round-robin, least-latency, weighted, priority
    max_retries: 2               # Default: number of deployments - 1
    aliases: [smart]
    max_context_tokens: 128000
    pricing:
      input_per_1m: 2.50
      output_per_1m: 10.00
    deployments:
      - name: azure-east
        provider: azure
        base_url: https://eastus.openai.azure.com
        api_key: ${AZURE_EAST_KEY}
        azure_deployment: my-gpt4o-deployment   # your Azure deployment name, not the model name
        weight: 2                # For weighted strategy
        priority: 1              # For priority strategy (lower = higher)
      - name: azure-west
        provider: azure
        base_url: https://westus.openai.azure.com
        api_key: ${AZURE_WEST_KEY}
        azure_deployment: my-gpt4o-deployment   # your Azure deployment name, not the model name
        weight: 1
        priority: 2
      - name: openai-fallback
        provider: openai
        base_url: https://api.openai.com/v1
        api_key: ${OPENAI_KEY}
        weight: 1
        priority: 3
```

**Strategies:**

| Strategy | Behavior |
|---|---|
| `round-robin` | Rotate through healthy deployments (default) |
| `least-latency` | Route to deployment with lowest measured latency |
| `weighted` | Random selection weighted by `weight` field |
| `priority` | Ordered fallback — try lowest priority number first |

**Retry behavior:**
- 5xx, timeout, connection refused → automatic retry to next deployment
- 4xx → return error immediately (client error, retrying won't help)
- Once streaming has started → no retry (committed to the deployment)

**Health integration:** The health checker probes each deployment independently. Unhealthy deployments are skipped during routing. If all deployments are unhealthy, VoidLLM tries all of them as a last resort.

**Circuit breakers:** Each deployment has its own circuit breaker. After repeated failures a deployment is temporarily removed from rotation and automatically recovers.

## MCP

VoidLLM is an MCP Gateway — it exposes built-in management tools and proxies requests to external MCP servers with access control, usage tracking, and session management.

### Built-in VoidLLM Tools

The built-in MCP server at `/api/v1/mcp/voidllm` provides management tools for IDE integration.

| Tool | Description | Min Role |
|---|---|---|
| `list_models` | Models with health. Admin sees strategy/deployments, member sees name/type only | member |
| `get_model_health` | Per-model or per-deployment health status | member |
| `get_usage` | Usage stats scoped to caller's key/org | member |
| `list_keys` | API keys. Member sees own, admin sees all | member |
| `create_key` | Create API key with optional expiry | member |
| `list_deployments` | Deployment details for a model | system_admin |

### External MCP Servers

Register external MCP servers (GitHub, Zapier, custom tools) and proxy requests through VoidLLM. Access any registered server via `/api/v1/mcp/:alias`.

**Scoping:** MCP servers can be registered at three levels:

| Scope | Created by | Visible to |
|---|---|---|
| Global | system_admin | All orgs (via access control) |
| Organization | org_admin | Members of that org |
| Team | team_admin | Members of that team |

**Session management:** VoidLLM automatically handles MCP sessions with upstream servers. On the first request, VoidLLM sends `initialize` to the upstream, stores the `Mcp-Session-Id`, and includes it on all subsequent requests. Expired sessions (404) trigger automatic re-initialization with a single retry. Sessions are per VoidLLM instance, in-memory only.

**Alias shadowing:** A team-scoped server with alias "github" takes priority over an org-scoped or global server with the same alias. Resolution order: team → org → global.

### Endpoints

```
POST /api/v1/mcp/:alias                — Proxy JSON-RPC to any registered MCP server
GET  /api/v1/mcp/:alias                — SSE stream (built-in voidllm server only)

POST /api/v1/mcp-servers               — Register global server (system_admin)
GET  /api/v1/mcp-servers               — List global servers (system_admin)
POST /api/v1/orgs/:id/mcp-servers      — Register org-scoped server (org_admin)
GET  /api/v1/orgs/:id/mcp-servers      — List org + global servers (member)
POST /api/v1/orgs/:id/teams/:id/mcp-servers  — Register team-scoped server (team_admin)
GET  /api/v1/orgs/:id/teams/:id/mcp-servers  — List team + org + global servers (member)
```

### Protocol

JSON-RPC 2.0 over Streamable HTTP (see the [supported MCP revisions](mcp/servers.md#supported-protocol-versions)). Supports both `application/json` and `text/event-stream` response formats. Authentication via standard VoidLLM Bearer token.

### IDE Setup (Claude Code)

These snippets use the Claude Code format, which needs `"type": "http"`. Cursor uses the same entries without `type`. See [IDE Integration](mcp/ide-integration.md) for each client.

Built-in VoidLLM tools:
```json
{
  "mcpServers": {
    "voidllm": {
      "type": "http",
      "url": "https://your-voidllm-instance/api/v1/mcp/voidllm",
      "headers": {
        "Authorization": "Bearer vl_uk_your_key"
      }
    }
  }
}
```

External server via VoidLLM proxy:
```json
{
  "mcpServers": {
    "github": {
      "type": "http",
      "url": "https://your-voidllm-instance/api/v1/mcp/github",
      "headers": {
        "Authorization": "Bearer vl_uk_your_key"
      }
    }
  }
}
```

### Configuration

```yaml
settings:
  mcp:
    call_timeout: 30s            # Max duration per proxied tool call (default: 30s)
    stream_idle_timeout: 120s    # Idle timeout for the streaming proxy path (default: 120s)
    stream_max_bytes: 104857600  # Byte ceiling for the streaming proxy path (default: 100 MiB; 0 = unbounded)
    tool_cache_ttl: 1h            # Fallback freshness window for the tool cache (default: 1h; 0 = never expires)
    allow_private_urls: false     # Allow localhost/private IPs for MCP server URLs
    allowed_origins:              # Origin allowlist for MCP endpoints (default: empty)
      - https://app.example.com
    health:
      enabled: true              # Enable MCP server health probing (default: true)
      interval: 60s              # Probe interval (default: 60s)

mcp_servers:
  - name: GitHub
    alias: github
    url: https://mcp.github.com/sse
    auth_type: bearer
    auth_token: ${GITHUB_TOKEN}
    protocol_version: auto        # MCP revision to pin this server to (default: auto)
```

MCP servers declared here are synced to the database at startup with `source: yaml`. Servers created via the Admin API (`source: api`) are never overwritten by YAML entries.

`protocol_version` (per server, also settable via the Admin API and the Admin UI) controls which MCP specification revision VoidLLM speaks to that upstream. `auto` (the default, and what an empty value normalizes to) probes the server automatically and needs no attention in the normal case. Set it explicitly, to one of the revisions in the [supported versions table](mcp/servers.md#supported-protocol-versions), only when auto-detection misidentifies a specific upstream. See [MCP Server Setup](mcp/servers.md#protocol-version) for details.

### Streaming

Requests proxied to an external MCP server through `/api/v1/mcp/:alias` (`HandleMCPProxy`) are streamed through transparently rather than buffered: VoidLLM does not read the full response before forwarding it, so a `tools/call` that sends `notifications/progress` before its result, or a long-lived `subscriptions/listen` response, both pass through intact.

Because of that, this path has no total-duration limit: `call_timeout` does not apply to it. Instead, `stream_idle_timeout` bounds how long the connection may go completely silent: the timer resets on every byte read from the upstream, so a healthy stream that keeps sending data, including the periodic SSE keep-alive comment lines the MCP spec recommends servers send on a long-lived stream, never trips it, no matter how long it has been open in total. Only genuine silence for the configured duration ends the stream. `call_timeout` continues to bound VoidLLM's own buffered calls to upstream servers (tool discovery, Code Mode tool execution) unchanged.

`stream_max_bytes` bounds the total number of bytes a single streamed response may carry, independent of `stream_idle_timeout`: an idle timeout alone does not stop an upstream that keeps trickling small amounts of data forever, or that sends an unbounded amount of data quickly. Once the ceiling is exceeded the stream ends exactly like any other mid-stream break, no error event is invented, the caller simply sees a truncated stream and, per the MCP spec, must retry as a new request. The default is 100 MiB. Set it to `0` to disable the limit entirely for deployments that need very long-lived `subscriptions/listen` streams to carry more data than that; understand that this also removes VoidLLM's only defense against a malicious or misbehaving upstream MCP server pushing unbounded data through the proxy, so only disable it for upstreams you trust.

#### Write timeout and long-lived streams

The write timeout that bounds an MCP stream is derived from `server.proxy.write_timeout` in both single- and dual-port mode; there is no separate `server.admin.write_timeout` setting. In **single-port** mode (the default: `server.admin.port` unset or equal to `server.proxy.port`), the proxy app serves the MCP routes directly, so `server.proxy.write_timeout` applies unchanged. In **dual-port** mode, the admin app serves the MCP routes instead, and its own `WriteTimeout` is derived from `server.proxy.write_timeout` rather than configured separately: `max(30s, server.proxy.write_timeout)`, clamped to at most 120s. A generously configured `server.proxy.write_timeout` (e.g. `1h`) therefore does NOT carry over to the admin app in dual-port mode: it is capped at 120s there, same as the admin app's `ReadTimeout` and `BodyLimit`, all three shared with the authenticated playground tunnel.

**`write_timeout: 0` is not supported: there is no way to configure an unlimited write deadline.** A bare `0` is not a valid YAML duration and fails config parsing at startup. A quoted/suffixed form that does parse, such as `write_timeout: 0s`, is then treated as "unset" and silently replaced with the 120s default before the server ever starts, in both single- and dual-port mode. Use an explicit duration comfortably longer than your longest expected stream instead (see the example below). In dual-port mode the effective deadline is additionally floored at 30 seconds and capped at 120 seconds by the derivation above, regardless of how large `server.proxy.write_timeout` is set: plan `subscriptions/listen` usage in dual-port mode around that fixed 30–120s ceiling, or run single-port mode if you need a longer one.

Whichever value results is a **hard ceiling on every MCP stream**, including a healthy `subscriptions/listen` response that is still receiving data: fasthttp's `WriteTimeout` is a single absolute deadline on the socket, set once before the response starts and never refreshed by a successful flush. Neither `stream_idle_timeout` nor `stream_max_bytes` above can extend it: the connection is simply cut once it elapses, regardless of how much healthy traffic is still flowing. A `subscriptions/listen` stream itself ends gracefully well before that hard cutoff and a client simply reconnects - see "Serving `subscriptions/listen` on VoidLLM's own MCP servers" below for exactly how much headroom is reserved for that.

If you run `subscriptions/listen` (or any other stream expected to outlive the default 120s) in production, raise the deadline to an explicit value instead:

```yaml
server:
  proxy:
    write_timeout: 1h   # comfortably longer than any expected subscriptions/listen stream
```

VoidLLM logs one WARN at startup whenever the MCP gateway is active, naming the currently configured `write_timeout`. Because no value ever makes it truly unlimited, this WARN fires on every MCP-enabled deployment regardless of how high `write_timeout` is raised: treat it as a reminder of the ceiling currently in effect, not as a sign of misconfiguration once you have deliberately chosen that ceiling. Raising `write_timeout` extends it for **every** route on that app, not just MCP, including the unauthenticated ones (login, invite redemption). This trades away one layer of defense against slow-client (slowloris-style) connection exhaustion on those routes; combine it with a reverse proxy or load balancer that enforces its own connection-level timeouts if that trade-off is a concern for your deployment.

#### Serving `subscriptions/listen` on VoidLLM's own MCP servers

Both built-in MCP servers (`/api/v1/mcp/voidllm`, the management server, and `/api/v1/mcp`, the Code Mode server) accept `subscriptions/listen` from clients. Only the Code Mode server honors `toolsListChanged`: its own `tools/list` content changes as upstream servers are added, removed, or have their tools change, and as an org's MCP access allowlist or tool blocklist is edited. The management server's tool list never changes at runtime, so it always acknowledges with an empty honored set: a client can still open the stream (it gets keep-alives and, eventually, a graceful end), but never receives a `notifications/tools/list_changed` event on it.

**Notification scoping.** A notification on the Code Mode server is delivered only to subscribers who can see the affected MCP server either immediately before or immediately after the change - the identical visibility decision `search_tools`/`list_servers` themselves apply (including the alias-priority rule when a team-scoped and an org-scoped server share the same alias, and the `code_mode_enabled` flag). No subscriber is ever notified about a server it cannot see. This applies precisely, at the finest granularity each kind of change is actually known to affect:

- A server's own tools change, or its blocklist changes: scoped to that one server's own visibility rules.
- A tool's inferred output schema is (re-)computed and turns out to differ from what was previously stored: scoped to that one server's own visibility rules, same as a tools-changed notification - never fired for a re-check that leaves the stored schema unchanged.
- An API key's own MCP access allowlist changes (`SetKeyMCPAccess`): scoped to that one key's own subscribers only.
- A team's own MCP access allowlist changes (`SetTeamMCPAccess`): scoped to that one team's own subscribers only.
- An org's own MCP access allowlist changes (`SetOrgMCPAccess`): scoped to that whole organization's own subscribers.
- A server is created, activated, deactivated, deleted, or has its alias or `code_mode_enabled` changed via the Admin API: notified on BOTH sides independently, since either can be a non-empty set on its own. Whoever could see the server under its scope immediately BEFORE the change is notified from a snapshot of that pre-change row - evaluated by the exact SAME access rules a live lookup uses (the alias-priority rule, the `code_mode_enabled` flag, and the org-level allowlist check for a global, non-builtin server), never a looser or more conservative fallback. Whoever can see the server under its scope immediately AFTER the change is notified from the already-refreshed live cache. A brand-new server has no BEFORE side; a deleted or deactivated one has no AFTER side; a rename or flipping `code_mode_enabled` from false to true are exactly the cases where the two sides differ from each other. The Admin API has no way to move an existing server between organizations or teams once created - the update endpoint accepts no organization or team field, so a server's scope never changes through it.

**Delivery is best effort, not guaranteed.** A `subscriptions/listen` notification is a hint that a client's own view may be stale, not a guarantee of exactly-once, exactly-complete delivery. Clients also pick up every change on their own next `tools/list` call regardless of whether a notification arrived, and should treat that as the source of truth. Two known ways a change can reach a client late:

- When a server that was hiding another server with the same alias (the alias-priority rule above) is removed, only the removed server's own BEFORE/AFTER sides are notified - the now-newly-visible sibling's own subscribers are not separately notified, since the mutation names only the removed server. Those subscribers still pick up the now-visible server on their next `tools/list`.
- If the cache refresh that runs after an admin change fails (for example a database error), the live cache used to resolve the AFTER side is not updated for that change, so the AFTER-side notification can be missed or delayed until a later refresh succeeds.

Within the affected key/team/org scope, an event can also occasionally fire even though the rendered `tools/list` output did not actually change for a given subscriber.

**Revoked credentials.** Every notification delivery re-checks the subscriber's own captured identity against the same in-memory API key cache the auth middleware itself uses, immediately before that one delivery: a subscriber whose key has since been revoked or deleted, has expired, or had its organization/team/role change receives no further events once that check reports it invalid. That check and the delivery it guards are not a single atomic operation, so one content-free event (a bare "your `tools/list` may have changed" signal, it never carries request or response content) racing an in-flight revocation within the very same instant is possible; VoidLLM does not claim otherwise. Independent of that per-delivery check, every open stream also re-validates on a fixed 10-second interval and ends gracefully (the same `resultType: "complete"` response described below) within that window once its own subscriber no longer validates, so a revoked subscriber's stream never stays open longer than that interval past its own key becoming invalid, even on a change that never sends it another notification at all.

**Limits**, checked before a stream is ever opened, in addition to one another: at most 4 concurrent `subscriptions/listen` streams per API key, at most 64 for all keys belonging to one organization combined, and at most 1024 per built-in `*Server` instance in total. Exceeding any of the three is rejected with a JSON-RPC error and HTTP 429, before any stream is opened.

A `subscriptions/listen` stream ends gracefully (a `resultType: "complete"` response, then the connection closes) strictly before the write timeout described above would otherwise kill it uncleanly: VoidLLM proactively closes it 5 seconds ahead of the effective write timeout for whichever app is serving it (`server.proxy.write_timeout` in single-port mode, or the 30s–120s dual-port floor/cap described above in dual-port mode). A client that wants to keep listening simply opens a new `subscriptions/listen` request when its stream ends this way, exactly as it would after any other graceful end. If the resulting budget would be less than 10 seconds (an unusually short `write_timeout`), VoidLLM refuses the `subscriptions/listen` request outright rather than opening a stream that would die almost immediately.

A slow or unresponsive client (one that stops reading without closing its connection outright) cannot hold a stream (and its slot) open indefinitely either: the underlying connection's write deadline is refreshed, pushed 10 seconds into the future, immediately before every individual write this stream performs (the acknowledgement, each delivered notification, each keep-alive comment, and the final graceful-end response), not set once for the whole stream. A write that cannot complete within that refreshed 10-second bound ends the stream exactly like any other connection failure, releasing its slot immediately.

**Shutdown.** At the very start of a graceful shutdown (before VoidLLM begins draining ordinary in-flight proxy/admin requests), every open `subscriptions/listen` stream on both built-in servers is signaled to end gracefully, and any NEW `subscriptions/listen` request from that point forward is refused with HTTP 503. Shutdown then waits up to 2 seconds (combined, across both servers) for those streams to actually finish sending their own graceful-end response before continuing with the rest of the shutdown sequence regardless.

### Tool Caching

Code Mode's tool cache (`GetTools`, `list_servers`, `search_tools`) refreshes each server's `tools/list` result lazily, on access, once it goes stale. How long a result stays fresh depends on whether the upstream sent a CacheableResult freshness hint (MCP `2026-07-28` §5, `ttlMs`/`cacheScope` on the `tools/list` response):

- **Upstream sent no hint** (every MCP server that has not adopted `2026-07-28` yet, in practice most upstreams today): `tool_cache_ttl` applies. Default `1h`; set to `0` to never expire an entry automatically; it is then only refreshed by an explicit invalidation (server update via the Admin API, or a manual refresh).
- **Upstream sent `ttlMs`**: that value is honored instead of `tool_cache_ttl`, clamped to a minimum of 1 second and a maximum of 24 hours. The minimum exists because Code Mode calls `GetTools` once per incoming request; without it, an upstream reporting `ttlMs: 0` would turn every incoming request into an upstream `tools/list` call. The maximum guards against an upstream hint effectively pinning a stale tool list forever.
- **Upstream sent `cacheScope: "private"`**: the result is still cached in memory for the configured TTL (VoidLLM calls `tools/list` with a single server-wide credential, so the authorization context is the same for every caller), but it is never written to the database. Any copy from before the upstream started reporting `private` is deleted from the database on the next fetch. `cacheScope: "public"`, or no `cacheScope` at all, is persisted as before.

Independent of TTL, VoidLLM also listens for change notifications on upstreams that speak the `2026-07-28` revision: when Code Mode is enabled, it opens one `subscriptions/listen` stream per such upstream and invalidates that server's cached tool listing as soon as a `notifications/tools/list_changed` event arrives, so the next `GetTools` call refetches immediately instead of waiting out `tool_cache_ttl`. A legacy upstream (anything older than `2026-07-28`) has no `subscriptions/listen` method to listen on at all, so it always relies on the TTL above. This stream reconnects on its own (with backoff) if the upstream drops it, and each VoidLLM instance in a multi-instance deployment holds its own stream per upstream independently: there is no cross-instance coordination for it, matching this repo's single-instance-without-Redis constraint for every other in-memory cache.

### Origin Validation

Every MCP endpoint (`/api/v1/mcp`, `/api/v1/mcp/voidllm`, `/api/v1/mcp/:alias`, both `POST` and `GET`) validates the `Origin` header when a caller sends one, per the MCP Streamable HTTP spec's mandatory DNS-rebinding protection. Requests with no `Origin` header (the normal case for CLIs, SDKs, and service-to-service integrations) are never affected.

This check is explicit-allow, the same principle VoidLLM applies to model access (an empty allowlist grants nothing):

- `allowed_origins` set: an `Origin` header must exactly match one of the listed values (e.g. `https://app.example.com`); anything else is rejected with HTTP 403. The request's own `Host` header plays no role.
- `allowed_origins` empty (default): only a built-in localhost allowlist is accepted, `http` or `https` on `localhost`, `127.0.0.1`, or `[::1]`, each with or without a port; anything else is rejected with HTTP 403.

**Why this doesn't compare against the request's `Host` header.** A naive fix (accept an `Origin` whose host matches the request's own `Host`) sounds like it should catch DNS rebinding, but it cannot: in that attack, an attacker's DNS record for e.g. `evil.example.com` first resolves to their own server, which serves a malicious page, and is then rebound to resolve to `127.0.0.1`, so the browser's *next* request from that same page goes to the local service instead. The browser's `Origin` header is fixed by the page's own URL (`https://evil.example.com`), and its `Host` header is generated from that identical URL, so the two headers agree by construction on every request, no matter what the DNS record currently resolves to. An attacker who controls the DNS record controls both headers identically; comparing one attacker-supplied value against another can never detect anything. This is exactly the gap the MCP Streamable HTTP conformance suite's `dns-rebinding-protection` scenario checks for. Restricting the default to a fixed set of hostnames (`localhost`/`127.0.0.1`/`[::1]`) closes it: no DNS record an attacker controls can make VoidLLM see one of those for a page the attacker's own server served.

**This is a breaking change for real deployments.** If you serve VoidLLM under a real domain and reach the MCP endpoints from a browser, set `allowed_origins` to that domain: the request's `Host` no longer helps you. VoidLLM always binds every network interface (there is no host-restricted listen option), so it cannot tell whether a given deployment is "really" loopback-only; it logs one WARN at startup whenever the MCP gateway is active and `allowed_origins` is empty, so a production deployment relying on the old (incorrect) behavior finds out at startup instead of via a wave of 403s from its browser clients.

### Privacy

MCP tool call arguments and results are not logged or stored. Only metadata is tracked: who called which tool on which server, duration, and status. Consistent with VoidLLM's zero-knowledge architecture.

### Metrics

```
voidllm_mcp_tool_calls_total{server, method, status}
voidllm_mcp_tool_call_duration_seconds{server, method}
voidllm_mcp_transport_errors_total{server, error_type}
```

## Settings

```yaml
settings:
  # Required: bootstrap admin key (≥32 chars)
  admin_key: ${VOIDLLM_ADMIN_KEY}

  # Required: AES-256-GCM encryption key (base64, 32 bytes)
  # Generate: openssl rand -base64 32
  encryption_key: ${VOIDLLM_ENCRYPTION_KEY}

  # Enterprise license key. A key stored in the database (entered in the UI or
  # renewed) wins over this one, except that a paid key replaces a stored trial
  # that has ended, or one it was issued after. See enterprise/license.md.
  license: ${VOIDLLM_LICENSE}
  # Or as a file path:
  # license_file: /etc/voidllm/license.jwt

  # First-run bootstrap
  bootstrap:
    org_name: "My Company"
    org_slug: "my-company"          # Auto-derived from name if empty
    admin_email: "admin@company.com"

  # Usage logging
  usage:
    buffer_size: 1000               # Events buffered before flush
    flush_interval: 5s
    drop_on_full: true              # Drop events when buffer full (never blocks proxy)

  # Token counting
  token_counting:
    enabled: true

  # Soft limit warning threshold
  soft_limit_threshold: 0.9        # Warn at 90% of limit

  # Background check for new VoidLLM releases (contacts api.github.com once
  # every 24 hours, release builds only). Default: true. Set false in networks
  # without outbound access to GitHub. Can also be set with the environment
  # variable VOIDLLM_SETTINGS_UPDATE_CHECK (true/false) when the YAML leaves it
  # unset; a value in the YAML always wins.
  update_check: true

  # Suggested list prices (data from models.dev, MIT). The bundled catalog is
  # always available; this setting only enables the daily online refresh.
  # See models/pricing.md.
  pricing:
    catalog_refresh: false
```

<a id="pii-anonymization"></a>

### PII pseudonymization

Opt-in pseudonymization of personal identifiers in outbound prompts. Off by default. What it protects and what it does not is described in [PII Pseudonymization](security/pii.md); this section lists every key.

```yaml
settings:
  pii:
    enabled: false              # master switch, default false
    action: pseudonymize        # only "pseudonymize" is supported

    # Rule based detection. Every key is optional; the values are the defaults.
    # Read only when enabled is true.
    rules:
      checksums: true           # IBAN of all countries (mod 97), Luhn for card numbers
      german_ids: true          # German identifier recognizers, tax ID check digit
      names: true               # salutation/title, given name, cue phrase and email name rules
      ip_addresses: false       # IPv4/IPv6 detection; off because version strings look like addresses

    # Fixed system prompt note that explains the placeholders to the model.
    system_hint: true           # default true, see docs/security/pii.md

    # Extra structured patterns on top of the built-ins.
    patterns:
      - type: PASSPORT_NO       # label, becomes part of the pseudonym
        regexp: '\b[A-Z]{1,3}[0-9]{6,9}\b'

    # Term lists. Opt-in; the name rules work without it but get stronger with name packs.
    gazetteer:
      enabled: false            # default false
      packs: []                 # embedded packs, see below; unknown names fail at startup
      dirs: []                  # directories with your own *.txt lists, read at startup
      terms: []                 # inline lists: [{type: NAME, values: ["Kwame"]}]
      options:
        case_insensitive: true  # default true

    # Model based detection of names, organizations and places (beta). In mode "managed" VoidLLM
    # starts the voidllm-ner helper itself. See docs/security/pii.md#model-detection-ner-beta.
    ner:
      enabled: false            # default false; needs the helper, ONNX Runtime and a model
      mode: managed             # managed (default), sidecar or remote; the last two need Enterprise
      # socket: /run/voidllm-ner/ner.sock       # sidecar: absolute path of the helper's Unix socket
      # url: https://ner.example.internal:8443  # remote: https URL of the helper
      # token: ${VOIDLLM_NER_TOKEN}             # sidecar and remote: at least 32 characters
      # ca_file: /etc/voidllm/ner-ca.pem        # remote: CA of the helper certificate; empty: system CAs
      # model_sha256: ""                        # sidecar and remote: only for a model outside the catalog
      binary: voidllm-ner       # helper executable, looked up on PATH
      model: distilbert-multilingual-ner-int8   # catalog id; downloaded once, signed. Or gliner-multi-pii-v1
      model_cache_dir: ""       # default: "ner-models" next to the SQLite file, else the user cache directory
      registry: ""              # mirror host replacing ghcr.io (same repository path and digests)
      # model_dir: /models/distilbert-ner   # a local model directory instead of "model" (custom model)
      # model_file: onnx/model_quantized.onnx   # only with model_dir; empty: the only .onnx file
      # model_kind: tokcls      # only with model_dir: tokcls or gliner
      device: cpu               # managed: cpu or cuda (NVIDIA GPU); cuda needs a model that is not quantized
      # gpu_id: 0               # number of the card, only with device cuda
      ort_dir: ""               # directory with libonnxruntime.so; empty: helper default (/usr/lib)
      labels: [PERSON, ORG, LOCATION, ADDRESS]   # labels the model does not support are dropped at start
      min_score: 0.5            # minimum score of a model span
      workers: 0                # parallel inference sessions; 0 = helper default
      threads: 0                # threads per session; 0 = helper default
      timeout: 2s               # deadline of the whole model call of one request
      socket_dir: ""            # default: "ner" next to the SQLite file, else below the temp directory
      cache:
        enabled: true           # remember checked texts per organization (spans only, memory only)
        ttl: 10m
        max_entries: 100000
      common_word_min_score: 0.9   # score from which a model NAME on an everyday word is kept
      never_mask: []            # words or phrases that never count as model hits (case-insensitive, whole words)
      context_rule: true        # drop an occupational family name after an article ("der Wagner")
```

| Key | Default | Meaning |
|---|---|---|
| `settings.pii.enabled` | `false` | Turns the PII filter on. Applies to external destinations by default, see the per-model `pii_filter` override. |
| `settings.pii.action` | `pseudonymize` | What happens to detected values. Only `pseudonymize` exists. |
| `settings.pii.rules.checksums` | `true` | IBAN detection for all countries with mod 97 check (spaced and compact), Luhn check for card numbers. Off restores the earlier format-only matching of German IBANs and 13-19 digit numbers. An organization or team that turns it on keeps that matching. |
| `settings.pii.rules.german_ids` | `true` | Tax number, pension insurance number, license plate, ID card, passport, postal code, commercial register, VAT ID, doctor and practice numbers, health insurance number, driving license; check digit for the 11 digit tax ID. Weak patterns need a cue word. Off, 11 digit numbers that do not start with 0 count as tax IDs without a check digit; an organization or team that turns it on keeps that matching. |
| `settings.pii.rules.names` | `true` | Name rules: salutation or title plus name, known given name plus capitalized word, cue phrases (`mein Name ist`, `Name:`, `my name is`), names in email local parts. |
| `settings.pii.rules.ip_addresses` | `false` | IPv4 and IPv6 addresses. |
| `settings.pii.system_hint` | `true` | Inserts a fixed note (about 270 tokens with Claude's tokenizer, other tokenizers differ) into the system prompt of every filtered request that explains the placeholders to the model. On by default, so existing PII deployments get it after an upgrade; enabling it invalidates a cached prompt prefix once. See [PII pseudonymization](security/pii.md#system-hint). |
| `settings.pii.patterns[]` | none | Custom `type` and `regexp` pairs. Both are required. |
| `settings.pii.gazetteer.enabled` | `false` | Turns the term lists on. |
| `settings.pii.gazetteer.packs[]` | none | Embedded packs: `company-forms`, `de-cities`, `de-firstnames` (small, curated) and `de-firstnames-large`, `en-firstnames`, `de-surnames`, `en-surnames`, `de-places`, `en-places` (generated from Wikidata, CC0, collision filtered; unpacked only when selected). |
| `settings.pii.gazetteer.dirs[]` | none | Directories of `*.txt` term files. The file format, including the optional `# role:` and `# match:` headers, is described in [PII Pseudonymization](security/pii.md#extending-the-lists). |
| `settings.pii.gazetteer.terms[]` | none | Inline term sets with a required `type` and a list of `values`. |
| `settings.pii.gazetteer.options.case_insensitive` | `true` | Case folding for the term lists. The word-level packs always require a capitalized word. |
| `settings.pii.ner.enabled` | `false` | Starts the `voidllm-ner` helper and adds model detection of names, organizations and places to the rules (beta). Requires `settings.pii.enabled`. With `model_dir`, VoidLLM does not start when the helper cannot start. With a catalog `model` the download and the helper start run in the background. While the helper is unavailable (this includes the time of the first download), no request is sent to a destination the PII filter applies to: a destination without the filter, for example a fallback, can still serve it with the text unchanged, otherwise the answer is `503`, and `/readyz` reports not ready (not in `mode: remote`, see [Helper as its own service](#helper-as-its-own-service)). |
| `settings.pii.ner.mode` | `managed` | Where the helper runs. `managed`: VoidLLM starts it (all editions). `sidecar`: it runs next to VoidLLM and is reached over a Unix socket. `remote`: it runs as its own service and is reached over HTTPS. `sidecar` and `remote` need an Enterprise license. See [Helper as its own service](#helper-as-its-own-service). |
| `settings.pii.ner.socket` | none | Only `sidecar`, required: absolute path of the helper's Unix socket, at most 104 bytes. Keep it in a directory that only VoidLLM and the helper can enter: whoever listens there receives the texts and the token. VoidLLM warns at startup when the directory is writable by its group or by others. |
| `settings.pii.ner.url` | none | Only `remote`, required: `https` URL of the helper, without user info, query or fragment, with a port from 1 to 65535 if it names one. A path is kept as a prefix. Proxy environment variables are not used and redirects are not followed. It must lead to one helper, or to helpers with the same token and model; spreading load over differently configured helpers is not supported. |
| `settings.pii.ner.token` | none | Only `sidecar` and `remote`, required: bearer token of the helper, at least 32 printable ASCII characters without spaces. Use `${ENV_VAR}`. |
| `settings.pii.ner.ca_file` | empty | Only `remote`: PEM file with the certificates that may sign the helper's certificate. When set, the system certificates are not used. An absolute path. The server reads it at startup and does not start when it is missing or holds no certificate; `voidllm migrate-schema` does not need it. |
| `settings.pii.ner.model_sha256` | empty | Only `sidecar` and `remote`: model hash (64 lowercase hex characters) the helper must report, for a model outside the catalog. Exclusive with `model`. Without it the helper must serve the catalog model named by `model`. |
| `settings.pii.ner.binary` | `voidllm-ner` | The helper executable, a path or a name on `PATH`. |
| `settings.pii.ner.model` | `distilbert-multilingual-ner-int8` | Id of a vetted model from the built-in catalog (`distilbert-multilingual-ner-int8`, `gliner-multi-pii-v1`). Downloaded once as a signed OCI artifact, by pinned digest, and verified at every start. Exclusive with `model_dir`; the default applies only when `model_dir` is unset. See [Model detection](security/pii.md#model-detection-ner-beta). |
| `settings.pii.ner.model_cache_dir` | empty | Absolute directory for downloaded models, created with mode `0700`. Empty: the directory in `VOIDLLM_SETTINGS_PII_NER_MODEL_CACHE_DIR` if set (the `-ner` image sets it to `/data/ner-models`), else `ner-models` next to the SQLite file, otherwise `voidllm/ner-models` in the user cache directory. Only with `model`. |
| `settings.pii.ner.registry` | empty | Host (and optional port, lowercase, no scheme or path) that replaces `ghcr.io` for the download, for a mirror with the same repository path and digests. Only with `model`. |
| `settings.pii.ner.model_dir` | none | A local model directory with `config.json`, `tokenizer.json` and the ONNX file, used instead of a catalog model (custom model). Must exist. Exclusive with `model`. |
| `settings.pii.ner.model_file` | empty | ONNX file relative to `model_dir`. Empty means the only `.onnx` file of the directory. Only valid with `model_dir`. |
| `settings.pii.ner.model_kind` | `tokcls` | With `model_dir`: `tokcls` (token classification, for example DistilBERT NER) or `gliner`. A catalog model brings its own kind. |
| `settings.pii.ner.device` | `cpu` | Only `managed`: `cpu` or `cuda` (NVIDIA GPU, needs your own image, see [GPU](pii-ner.md#gpu)). With `cuda` the helper runs on the GPU or not at all: there is no fallback to the CPU. A quantized model is refused, so `cuda` needs an explicit `model` (`gliner-multi-pii-v1`) or a `model_dir` with an FP32 model. |
| `settings.pii.ner.gpu_id` | `0` | Only with `device: cuda`: number of the card. |
| `settings.pii.ner.ort_dir` | empty | Directory with `libonnxruntime.so`. Empty keeps the helper default (`/usr/lib`). |
| `settings.pii.ner.labels[]` | `PERSON`, `ORG`, `LOCATION`, `ADDRESS` | Entity labels to request. Labels the model does not support are dropped at start and logged. |
| `settings.pii.ner.min_score` | `0.5` | Minimum score of a model span, above 0 and at most 1. |
| `settings.pii.ner.workers` | `0` | Parallel inference sessions, each with its own copy of the model. `0` keeps the helper default. |
| `settings.pii.ner.threads` | `0` | Intra-op threads per session. `0` keeps the helper default. |
| `settings.pii.ner.timeout` | `2s` | Deadline of the whole model call of one request, up to `1m`, including the time the request [waits for a busy helper](security/pii.md#busy-helper). A first request with a long history can need more, and so do several long texts at once, also on a [GPU](pii-ner.md#gpu) (`5s` is a good start there); see [Latency](security/pii.md#latency). |
| `settings.pii.ner.socket_dir` | empty | Directory for the helper socket and token file, created with mode `0700`, at most 60 bytes long. Empty: a `voidllm-ner` directory in `$XDG_RUNTIME_DIR` when that is a directory owned by you with mode `0700`, otherwise a `ner` directory next to the SQLite file, otherwise a new directory with a random name below the system temp directory. |
| `settings.pii.ner.cache.enabled` | `true` | Cache of checked texts: span offsets only, per organization, memory only. See [Cache](security/pii.md#cache). |
| `settings.pii.ner.cache.ttl` | `10m` | How long a cache entry is served after its last use, at most six times this counted from when it was stored. Validated only when the cache is enabled. |
| `settings.pii.ner.cache.max_entries` | `100000` | Entry cap; the least recently used entry is evicted first. Validated only when the cache is enabled. |
| `settings.pii.ner.never_mask[]` | none | Words or phrases that never count as model hits, matched case-insensitively as whole words. Applies to model spans only, never to rule or checksum spans. At most 1,000 entries of at most 100 characters, none empty. See [Tuning](security/pii.md#tuning). |
| `settings.pii.ner.context_rule` | `true` | Switches the determiner context rule of the [common word filter](security/pii.md#common-word-filter). |
| `settings.pii.ner.common_word_min_score` | `0.9` | Score from which a model `NAME` span on an everyday word without further evidence is kept, between `min_score` and 1. See [Common word filter](security/pii.md#common-word-filter). |

### Helper as its own service

With `mode: sidecar` or `mode: remote` the helper is not started by VoidLLM. The keys `binary`, `model_dir`, `model_file`, `model_kind`, `model_cache_dir`, `registry`, `ort_dir`, `workers`, `threads` and `socket_dir` belong to the helper then, and setting one of them in `voidllm.yaml` is a startup error.

VoidLLM starts whether or not the helper is reachable or licensed. It asks the helper for its state regularly and uses it only while the helper is ready, serves the expected model and accepts the token. Otherwise requests that need detection are refused, as with a managed helper that is down. The license of VoidLLM is checked on every request, so entering a key or a license running out takes effect without a restart. VoidLLM learns that the license of the helper ended with the next probe (up to 10 seconds) or the next refused request; until then texts already in the cache are still masked and served.

`/readyz` of the helper does not say whether the token is right, so VoidLLM also sends it an empty request, without any text, before it uses the helper and about once a minute afterwards. Texts are only sent to an endpoint that answered this the way a helper does. A ready helper goes down when it refuses the token or the license, serves another model, or fails this check three times in a row; a busy answer does not count.

`/readyz` in these modes:

| Situation | Status | Body |
|---|---|---|
| Helper ready, license includes the service | `200` | `"pii_detector":"ok"` |
| Helper ready or without its own license, the license of VoidLLM does not include the service | `200` | `"pii_detector":"license_required"` |
| Helper without a valid license, the license of VoidLLM includes the service | `200` | `"pii_detector":"helper_license_required"` |
| Helper not ready for any other reason, whatever the license of VoidLLM, `mode: sidecar` (and `managed`) | `503` | `"pii_detector":"down"` and `"pii_detector_reason"`: `loading`, `unreachable`, `unauthorized`, `wrong_model`, `unsupported_labels` or `invalid_response` |
| The same in `mode: remote` | `200` | `"status":"ok"`, `"pii_detector":"down"` and `"pii_detector_reason"` as above |

In `mode: sidecar`, as with the managed helper, every instance has a helper of its own, so a load balancer can send requests to an instance whose helper works. A central helper (`mode: remote`) is shared: its outage would take every instance out of the load balancer at once, with the API, the UI and the models without the PII filter. VoidLLM therefore stays ready, and only the requests that need detection are refused with `503`. Watch `pii_detector` in `/readyz` or the metric `voidllm_pii_ner_up` to notice the outage. A database error and a shutdown answer `503` in every mode.

A missing license never makes VoidLLM unready, so the license page stays reachable to enter a key. Requests that need detection are still refused. A helper without a license does not report anything else, so a wrong token or model only shows once it is licensed.

A refused request gets `503` with code `pii_detector_license_required` when a license is missing (of VoidLLM or of the helper), otherwise `pii_detector_unavailable`. System admins also see the state in `pii_ner` of `GET /api/v1/license`.

## Outbound proxy

VoidLLM honors the standard proxy environment variables. There is nothing to
configure in `voidllm.yaml` for the clients an administrator sets up:

| Variable | Meaning |
|---|---|
| `HTTPS_PROXY` | Proxy for `https://` targets (for example `http://proxy.corp.example:3128`) |
| `HTTP_PROXY` | Proxy for `http://` targets |
| `NO_PROXY` | Targets that bypass the proxy |

Lower-case variants (`https_proxy`, `http_proxy`, `no_proxy`) work too. Go reads
them once at process start, so restart VoidLLM after changing them.

`NO_PROXY` is a comma-separated list. Each entry is a host name, a domain with a
leading dot (`.corp.internal` matches every subdomain), an IP address, or a CIDR
range (`10.0.0.0/8`). Host names and IP addresses may carry a port
(`mcp.local:8443`); CIDR ranges may not, because Go's matcher only accepts bare
CIDRs. `*` bypasses the proxy for everything. Requests to `localhost` and loopback addresses never use
the proxy.

```bash
HTTPS_PROXY=http://proxy.corp.example:3128
NO_PROXY=10.0.0.0/8,.corp.internal,mcp.local,localhost,127.0.0.1
```

With the Helm chart, set them through `secrets.extraEnv` (see the chart README).

### Which traffic uses the proxy

| Traffic | Proxy |
|---|---|
| Model providers, health probes, upstream model lists | Yes |
| License heartbeat, update check, price catalog refresh | Yes |
| MCP servers (including OAuth discovery and token requests) | No, direct (unless `proxy_guarded_destinations`) |
| Budget alert destinations | No, direct (unless `proxy_guarded_destinations`) |
| Per-organization SSO discovery | No, direct (unless `proxy_guarded_destinations`) |

The first two rows are configured by administrators. The last three take URLs
that users can enter, so they are protected against requests to internal
addresses (SSRF). That protection checks the address VoidLLM actually connects
to. A proxy resolves the target itself, so VoidLLM could not verify that
address; these destinations therefore connect directly, with the connection-time
check, and ignore the proxy variables. When a proxy variable is set and the
opt-in below is off, VoidLLM logs one warning at startup:
`outbound proxy is set; MCP, alert and SSO destinations connect directly (set settings.network.proxy_guarded_destinations to route them through the proxy)`.

### Routing MCP, alert and SSO destinations through the proxy

If these destinations can only be reached through the proxy, opt in:

```yaml
settings:
  network:
    proxy_guarded_destinations: true   # default: false
```

or set `VOIDLLM_SETTINGS_NETWORK_PROXY_GUARDED_DESTINATIONS=true` (a value in the
YAML wins). With it on, `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` apply to these
destinations. For a request that goes through the proxy, VoidLLM resolves the
target host before sending and refuses the request if the host is an internal IP
address or any resolved address is internal (loopback, private, link-local,
cloud metadata), or if the name cannot be resolved. The connection to the proxy
itself is allowed for that request only; a request that bypasses the proxy via
`NO_PROXY` keeps the connection-time check, including when it targets the
proxy's own address. A host name on `allowed_private_hosts` skips the internal
address check but is still refused if it resolves to the metadata address
(including its IPv4-mapped, 6to4 and NAT64 forms), or if it cannot be resolved.

Residual risk: the proxy resolves the target again, so DNS rebinding through a
proxy cannot be excluded. List internal MCP servers in `NO_PROXY` so they are
reached directly, where the connection-time check applies, and keep the opt-in
off unless the proxy is required.

Redirects are never followed, with or without a proxy.

### Upgrade note

If `HTTPS_PROXY`, `HTTP_PROXY` or `NO_PROXY` are set in the environment of the
VoidLLM process, model provider, health probe, upstream model list, license
heartbeat, update check and price catalog traffic now follows them. Earlier
versions ignored the variables for most of these. Add provider hosts that must
be reached directly (for example self-hosted model servers) to `NO_PROXY`.

## Internal destinations (allowed_private_hosts)

MCP servers, MCP OAuth discovery, budget alert destinations and per-organization
SSO providers may not point to internal addresses (loopback, private,
link-local). To allow specific internal destinations without switching the
protection off, list them:

```yaml
settings:
  network:
    allowed_private_hosts:
      - 192.168.178.55        # one IP address
      - 10.20.0.0/16          # a CIDR range
      - mcp.corp.internal     # one host name, whatever it resolves to
      - .corp.internal        # every subdomain of corp.internal
```

An entry is an IP address, a CIDR range, a host name, or `.domain` for all
subdomains of a domain (not the domain itself). Invalid entries stop VoidLLM from
starting. The cloud metadata address `169.254.169.254` can never be allowed, and
an entry that includes it is rejected.

Homelab, one MCP server on the local network:

```yaml
settings:
  network:
    allowed_private_hosts: ["192.168.178.55"]
```

Corporate network, internal servers under one domain and one address range:

```yaml
settings:
  network:
    allowed_private_hosts: [".corp.internal", "10.20.0.0/16"]
```

Prefer this list over `settings.mcp.allow_private_urls: true` as soon as several
people can add MCP servers: that switch disables the protection for every
address, while the list opens only what you named. The switches
`settings.mcp.allow_private_urls` and `settings.budget_alerts.allow_private_destinations`
still work as before and allow everything for their area.

## Cache

```yaml
cache:
  key_ttl: 30s              # Periodic full key cache refresh from DB (see below)
  model_ttl: 60s            # Refresh of the model list and the model access rules
  alias_ttl: 60s            # Alias cache refresh
```

Limit changes made through the Admin API reload the key cache of the instance that handled them at once. With Redis, other instances are told to reload at once too; without Redis they pick up the change on their next `key_ttl` refresh.

## Circuit Breaker

Per-model circuit breaker for upstream provider errors. When a model's upstream
returns consecutive failures, the circuit opens and requests are rejected
immediately — preventing cascading failures.

```yaml
settings:
  circuit_breaker:
    enabled: false
    threshold: 5             # Consecutive failures before circuit opens
    timeout: 30s             # How long circuit stays open
    half_open_max: 1         # Probe requests in half-open state
```

## Logging

Controls log output level and format.

```yaml
logging:
  level: info               # debug, info, warn, error (default: info)
  format: json              # json (default) or text (local dev)
```

- `level: debug` additionally records the source file and line of each log call.
- `${ENV_VAR}` interpolation works here like everywhere in the config, e.g. `level: ${VOIDLLM_LOG_LEVEL:-info}`.
- LLM prompts, responses, and detected PII values never appear in logs at any level, including `debug` - by design, not configuration. Only metadata (token counts, durations, model names) is logged. Error messages returned by configured upstream services (for example an MCP server's error text) can appear in logs.

---

## Enterprise Features

The following features require a license key. See the
[Enterprise documentation](enterprise/license.md) for setup instructions.

### Redis (Enterprise)

Required for multi-instance deployments. Enables distributed rate limiting,
shared token and cost budgets, and instant cache invalidation across
instances. Single-instance deployments don't need Redis.

Redis requires an Enterprise license or an active trial. Without one, VoidLLM
still starts, logs one warning and runs exactly as if Redis were not
configured: no Redis connection is made, and rate limits, budgets and caches
are enforced per instance, so with N replicas they are N times looser. The
license is evaluated at startup only. After activating or renewing a license
that adds multi-instance support, restart VoidLLM to start using Redis; the
License page and `GET /api/v1/license` (`redis_configured`, `redis_active`,
`redis_status`, `redis_restart_required`) show the state. `redis_status` is
`disabled`, `active`, `unlicensed`, `unreachable` (licensed, but Redis did not
answer at startup) or `config_error` (invalid URL). If the license that enabled
Redis ends while the process runs, a restart is needed to stop using it. If
Redis did not answer at startup, only the shared budgets use it once it is
reachable, and they stop using it as soon as the license ends, without a
restart. Everything else that uses Redis (rate limits and cache
invalidation) needs a restart once Redis is reachable, although
`redis_restart_required` stays `false` then.

Multi-instance is part of the Enterprise plan. A license is entitled to Redis
when it carries `multi_instance`, `sso_oidc` or `audit_logs`; the latter two
exist only in Enterprise, so any SSO or audit-log key is an Enterprise key
(including keys issued before `multi_instance` existed). Pro licenses have none
of these. `GET /api/v1/license` lists the result in `entitled_features`.

A license receives new features from the platform when it is renewed.
VoidLLM does not swap a running license early to add them.

An invalid `redis.url` is reported as `config_error` with or without a license,
and never as "restart to activate".

```yaml
redis:
  enabled: false
  url: redis://:${REDIS_PASSWORD}@redis:6379/0
  key_prefix: "voidllm:"
```

A single Redis endpoint is required. Redis Cluster is not supported, because budget checks and writes touch several keys in one call.

**Shared budgets.** Each instance writes its own totals (tokens and cost per scope and window) to Redis every 250ms, and every 30s all of them again. A budget check adds up the totals of all instances in one round trip and only reads the budgets that are actually set. Totals of a stopped instance keep counting until their window ends. In addition, every instance reads the usage all instances have stored in the database every 60 seconds and enforces the larger of the two views. Usage recorded on one instance is normally visible on the others within a fraction of a second; if Redis loses its data or cannot be reached, within about one minute (the 60-second database refresh plus `settings.usage.flush_interval`). Usage events the usage logger dropped (`drop_on_full`) never reach the database, so they are missing from that view and from the counters after a restart.

**When Redis is unavailable.** Requests are not rejected because of Redis. Each instance keeps enforcing with its local counters and the database view described above, and tries Redis again once per second. When Redis answers again, each instance writes all its totals back, so nothing has to be reset by hand. An instance that reached Redis only after startup stops using it when the license ends; it then keeps counting the totals it last read until their window ends, so a budget that was used up stays used up. Redis being down at startup does not prevent startup. Failures are counted in `voidllm_budget_backend_errors_total`, and the switch to local enforcement and back is logged once each.

### Audit Logging (Enterprise)

Requires a license with the `audit_logs` feature.

```yaml
settings:
  audit:
    enabled: true
    buffer_size: 500
    flush_interval: 5s
```

### OpenTelemetry (Enterprise)

Requires a license with the `otel_tracing` feature.

```yaml
settings:
  otel:
    enabled: true
    endpoint: "tempo:4317"   # OTLP gRPC endpoint
    insecure: true           # Set false for TLS
    sample_rate: 1.0         # 0.0 = no traces, 1.0 = all traces
```

### SSO / OIDC (Enterprise)

Requires a license with the `sso_oidc` feature. Global config deployed via YAML,
per-org config managed via the UI.

```yaml
settings:
  sso:
    enabled: true
    issuer: "https://accounts.google.com"
    client_id: ${VOIDLLM_SSO_CLIENT_ID}
    client_secret: ${VOIDLLM_SSO_CLIENT_SECRET}
    redirect_url: "https://voidllm.company.com/api/v1/auth/oidc/callback"
    scopes: ["openid", "email", "profile"]
    allowed_domains: ["company.com"]
    allow_missing_email_verified: false   # see the SSO / OIDC guide
    default_role: "member"
    auto_provision: true
    group_sync: false
    group_claim: "groups"
```

Works with any OIDC provider: Google, Azure AD, Okta, Auth0, Keycloak, OneLogin, etc.
