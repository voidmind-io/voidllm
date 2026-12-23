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

VoidLLM checks right after it starts and then every 60 seconds. For each org that has an enabled channel it reads the usage of every budget, using the same counters that enforce the budgets, and compares it with every threshold of the channel. A threshold counts as reached when `used * 100 >= threshold * limit`, computed exactly, so 79,995 of 100,000 tokens has not reached 80 percent even though it displays as 80.00. A threshold that is reached for the first time in a budget window is sent once. The next day or month the window resets and the thresholds can fire again.

A check that is cut short (many orgs, a slow database) continues with the next org on the following pass, so one slow org cannot starve the others.

- **Thresholds**: 1 to 5 percentages between 1 and 100. The default is 80 and 100.
- **Scopes**: restrict a channel to `org`, `team`, `user` and `key` budgets. An empty list means all.
- **Budgets**: token and cost budgets, daily and monthly. A budget with no limit never alerts.
- **Names**: users appear by display name. Without one, the email is masked (`a***@example.com`), or the user ID is used. Names in Slack and Teams messages are cut to 200 characters.
- **Keys**: an alert follows a key through rotation. Rotating a key does not fire its thresholds again.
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

Destinations must use `https`. They must not point at loopback, private or cloud metadata addresses; this is checked when you save and again each time a connection is made, so a hostname that later resolves to an internal address is refused as well. If you run VoidLLM next to internal services and need that, set:

```yaml
settings:
  budget_alerts:
    allow_private_destinations: true
```

This also allows plain `http`. It is independent of `settings.mcp.allow_private_urls`.

### Slack

Create an incoming webhook in your Slack workspace (Slack app, Incoming Webhooks) and use its URL with `"kind": "slack"`. The message is a short summary plus a details block.

### Microsoft Teams

Create a workflow with the trigger "When a Teams webhook request is received" and a "Post card in a chat or channel" action, then use the generated URL with `"kind": "teams"`. VoidLLM posts an Adaptive Card in the message format these workflows accept. The workflow's trigger must be set to allow anyone to trigger it, because VoidLLM does not send credentials; keep the URL secret.

### Generic webhook

`"kind": "webhook"` posts the JSON payload below. The response to the create request contains a `signing_secret` exactly once. Store it, you cannot read it again. Rotate it with `PATCH` and `{"rotate_signing_secret": true}`; the new secret is returned once.

### Test a channel

`POST /api/v1/orgs/:org_id/budget-alerts/:id/test` sends one alert with `"test": true` and returns a coarse outcome without retrying:

```json
{ "ok": false, "status_code": 502, "error": "http_error" }
```

`error` is empty on success, `http_error` when the destination answered with a non-2xx status (see `status_code`), and `unreachable` for everything else (DNS, connection, timeout, blocked address). The detail is deliberately not revealed, so the endpoint cannot be used to probe internal networks. Each channel can be tested once every 10 seconds; more often returns `429` with `Retry-After`. The cooldown and the cap of four concurrent tests are enforced per instance, not across a cluster.

## Payload reference

```json
{
  "id": "01J...",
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
| `id` | Unique alert ID, the same on every retry. Use it to ignore duplicates |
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

Each webhook request carries:

- `X-VoidLLM-Timestamp`: Unix time in seconds when this attempt was sent,
- `X-VoidLLM-Signature: sha256=<hex>`: the HMAC-SHA256 of `"<timestamp>.<raw body>"`, keyed with the channel's signing secret,
- `X-VoidLLM-Event-Id`: the alert ID (also `id` in the body), stable across retries.

Compute the HMAC over the exact bytes you received, compare in constant time, and reject requests whose timestamp is more than 5 minutes off to prevent replays. Slack and Teams requests are not signed; keep those URLs secret.

Go:

```go
func verify(secret, timestamp, header string, body []byte) bool {
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || time.Since(time.Unix(ts, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(header)) == 1
}
```

Python:

```python
import hashlib, hmac, time

def verify(secret: str, timestamp: str, header: str, body: bytes) -> bool:
    try:
        if abs(time.time() - int(timestamp)) > 300:
            return False
    except ValueError:
        return False
    msg = timestamp.encode() + b"." + body
    want = "sha256=" + hmac.new(secret.encode(), msg, hashlib.sha256).hexdigest()
    return hmac.compare_digest(want, header)
```

## Delivery and history

Alerts are delivered from the database, not from memory. When a threshold is reached the alert is recorded as `pending`, and a dispatcher on any instance picks it up, so alerts survive restarts and crashes. Delivery uses the channel as it is at that moment: a changed URL or rotated secret applies to alerts still waiting, and an alert for a channel that was disabled or deleted in the meantime ends as `cancelled`. Deleting an organization permanently removes its channels, including their destinations and signing secrets.

Up to three attempts are made, waiting at least 1 second and then at least 5 seconds between them. The dispatcher polls about every 5 seconds, so a retry is picked up within about 5 seconds after it becomes due. A destination that answers `429` or `503` with `Retry-After` is waited for, up to one minute. Timeouts, network errors, `429` and `5xx` answers are retried; other `4xx` answers and redirects are not (redirects are never followed). Each request times out after 10 seconds. At most four alerts are sent at the same time per instance. The attempt is counted in the database before each request, so even a crash can never cause more than three requests for one alert.

On shutdown VoidLLM stops picking up alerts and gives running deliveries a few seconds to finish. Anything unfinished is released without counting an attempt, and is delivered after the restart or by another instance. Because a delivery can be interrupted after the destination received it, an alert may in rare cases arrive twice; use the `id` to deduplicate.

`GET /api/v1/orgs/:org_id/budget-alerts/events?limit=50` lists the latest alerts, newest first, with `status` (`pending`, `sent`, `failed` or `cancelled`), the number of `attempts` and a static `last_error_code`:

| Code | Meaning |
|---|---|
| `timeout` | The destination did not answer in time |
| `network` | The connection failed |
| `blocked_destination` | The destination resolved to an internal address |
| `http_3xx`, `http_4xx`, `http_5xx` | The destination answered with that class of status |
| `decrypt` | The stored URL could not be decrypted (wrong encryption key) |
| `channel_unavailable` | The channel was disabled or deleted before delivery |
| `unlicensed` | The license no longer covers budget alerts |

Response bodies of destinations are never stored or logged, and neither are destination URLs.

History is kept for 90 days by default. Change it with `settings.retention.budget_alert_events` (a duration such as `1000h`; a negative value keeps it forever). The age counts from the start of the budget window an alert belongs to, and is never shorter than 40 days, so the record that prevents an alert from repeating is never removed while its window is still running.

## Deduplication and multiple instances

Before sending, an instance records the alert in the database under a unique key made of channel, budget, window and threshold. Only the instance whose insert succeeded creates the alert, so it is sent once even when several instances share one database, or after a restart. Deleting and re-creating a channel starts fresh, and so does a threshold that was edited into a channel.

Accuracy depends on the budget counters. With one instance, or several instances sharing Redis for budgets, every instance sees the full usage. Several instances with in-memory counters each see only their own traffic, so alerts fire later than they should, the same way budget limits are enforced too loosely there.

Leases and retry times use each instance's wall clock, so keep the clocks of all instances synchronized (NTP). A clock that runs far ahead can take over an alert another instance is still sending.

Limitation: usage is checked once a minute. A threshold that is crossed after the last check of a window (for example in the final seconds before midnight UTC) is not alerted, because the next check already belongs to the new window.
