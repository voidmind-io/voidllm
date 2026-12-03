---
title: "Budget Alerts"
description: "Get notified in Slack, Microsoft Teams or any webhook when a token or cost budget reaches 80 or 100 percent, with signed payloads, retries and no prompt content."
section: guides
order: 2
---
# Budget Alerts

VoidLLM can notify you when a token or cost budget of an org, team, user or key crosses a percentage you choose. Alerts go to Slack, Microsoft Teams or any HTTPS endpoint that accepts JSON.

Budget alerts need a Pro license (the `cost_reports` feature). Without it you can still list channels and history, but creating, testing or enabling a channel returns `403 feature_unavailable`, and no alert is ever sent.

Alerts contain metadata only: who, which budget, how much. They never contain prompts, responses or key secrets.

## How it works

Every 60 seconds VoidLLM reads the usage of every budget of each org that has an enabled channel, using the same counters that enforce the budgets. For each channel it checks every threshold of the channel against every budget. A threshold that is reached for the first time in a budget window is sent once. The next day or month the window resets and the thresholds can fire again.

- **Thresholds**: 1 to 5 percentages between 1 and 100. The default is 80 and 100.
- **Scopes**: restrict a channel to `org`, `team`, `user` and `key` budgets. An empty list means all.
- **Budgets**: token and cost budgets, daily and monthly. A budget with no limit never alerts.
- **Limit**: up to 10 channels per organization.

If usage jumps past several thresholds between two checks (say from 40 to 100 percent), one alert per crossed threshold is sent.

## Set up a channel

Open the Alerts tab of your organization in the UI, or use the API. All endpoints need an org admin key (or system admin) and live under `/api/v1/orgs/:org_id/budget-alerts`.

```bash
curl -X POST https://voidllm.example.com/api/v1/orgs/$ORG_ID/budget-alerts \
  -H "Authorization: Bearer $VOIDLLM_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "Platform team Slack",
    "kind": "slack",
    "url": "https://hooks.slack.com/services/T000/B000/XXXX",
    "thresholds": [80, 100],
    "scopes": ["org", "team", "key"]
  }'
```

The destination URL is stored encrypted and is never returned by the API. Lists only show a hint such as `hooks.slack.com/…`. To change the URL, send a new one in a `PATCH`; leave it out to keep the stored one.

Destinations must use `https`. They must not point at loopback, private or cloud metadata addresses; this is checked when you save and again each time a connection is made, so a hostname that later resolves to an internal address is refused as well. If you run VoidLLM next to internal services and need that, set `settings.mcp.allow_private_urls: true`, which also allows plain `http` for alert URLs.

### Slack

Create an incoming webhook in your Slack workspace (Slack app, Incoming Webhooks) and use its URL with `"kind": "slack"`. The message is a short summary plus a details block.

### Microsoft Teams

Create a workflow with the trigger "When a Teams webhook request is received" and a "Post card in a chat or channel" action, then use the generated URL with `"kind": "teams"`. VoidLLM posts an Adaptive Card in the message format these workflows accept.

### Generic webhook

`"kind": "webhook"` posts the JSON payload below. The response to the create request contains a `signing_secret` exactly once. Store it, you cannot read it again. Rotate it with `PATCH` and `{"rotate_signing_secret": true}`; the new secret is returned once.

### Test a channel

`POST /api/v1/orgs/:org_id/budget-alerts/:id/test` sends one alert with `"test": true` and returns the outcome without retrying:

```json
{ "ok": false, "status_code": 502, "error": "http_5xx" }
```

## Payload reference

```json
{
  "event": "budget.threshold_reached",
  "test": false,
  "org": { "id": "01J...", "name": "Acme" },
  "scope": "key",
  "scope_id": "01J...",
  "scope_name": "ci-bot",
  "metric": "cost",
  "window": "daily",
  "threshold": 80,
  "percent": 83.5,
  "used": "8.35",
  "limit": "10.00",
  "currency": "EUR",
  "resets_at": "2026-12-04T00:00:00Z",
  "sent_at": "2026-12-03T14:02:11Z"
}
```

| Field | Meaning |
|---|---|
| `event` | Always `budget.threshold_reached` |
| `test` | `true` for the test button, `false` for real alerts |
| `scope` | `org`, `team`, `user` or `key` |
| `metric` | `tokens` or `cost` |
| `window` | `daily` or `monthly` (UTC day and month) |
| `threshold` | The configured percentage that was reached |
| `percent` | Actual usage, can exceed 100 |
| `used`, `limit` | Token counts as integers, cost as decimal amounts |
| `currency` | ISO 4217 code, only present for `cost` |
| `resets_at` | End of the budget window |
| `sent_at` | When the alert was created |

## Verify the signature

Each webhook request carries `X-VoidLLM-Signature: sha256=<hex>`, the HMAC-SHA256 of the raw request body keyed with the channel's signing secret, and `X-VoidLLM-Timestamp` with the Unix time of the attempt. Compute the HMAC over the exact bytes you received, compare in constant time, and reject alerts whose `sent_at` is far in the past if you want replay protection. Slack and Teams requests are not signed; keep those URLs secret.

Go:

```go
func verify(secret string, body []byte, header string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(header)) == 1
}
```

Python:

```python
import hmac, hashlib

def verify(secret: str, body: bytes, header: str) -> bool:
    want = "sha256=" + hmac.new(secret.encode(), body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(want, header)
```

## Delivery and history

Alerts are delivered in the background. Up to three attempts are made, waiting 1 second and then 5 seconds between them. Timeouts, network errors, `429` and `5xx` answers are retried; other `4xx` answers and redirects are not (redirects are never followed). Each request times out after 10 seconds.

`GET /api/v1/orgs/:org_id/budget-alerts/events?limit=50` lists the latest alerts, newest first, with `status` (`pending`, `sent` or `failed`), the number of `attempts` and a static `last_error_code`:

| Code | Meaning |
|---|---|
| `timeout` | The destination did not answer in time |
| `network` | The connection failed |
| `blocked_destination` | The destination resolved to an internal address |
| `http_3xx`, `http_4xx`, `http_5xx` | The destination answered with that class of status |
| `decrypt` | The stored URL could not be decrypted (wrong encryption key) |
| `queue_full` | Too many alerts were waiting; the alert was dropped |
| `shutdown` | VoidLLM stopped before delivery finished |

Response bodies of destinations are never stored or logged, and neither are destination URLs.

History is kept for 90 days by default. Change it with `settings.retention.budget_alert_events` (a duration such as `720h`; a negative value keeps it forever).

## Deduplication and multiple instances

Before sending, an instance records the alert in the database under a unique key made of channel, budget, window and threshold. Only the instance whose insert succeeded sends, so an alert is sent once even when several instances share one database, or after a restart. Deleting and re-creating a channel starts fresh, and so does a threshold that was edited into a channel.

Accuracy depends on the budget counters. With one instance, or several instances sharing Redis for budgets, every instance sees the full usage. Several instances with in-memory counters each see only their own traffic, so alerts fire later than they should, the same way budget limits are enforced too loosely there.

An alert that was recorded but not delivered because the process was killed stays `pending` and is not retried after a restart.
