---
title: "Audit Logging"
description: "Track admin actions with async audit log"
section: enterprise
order: 3
---
# Audit Logging

Administrative actions are logged when audit logging is enabled. Recording requires an Enterprise license.

Entries that were recorded stay readable through `GET /api/v1/audit-logs` after the license ends or is downgraded: they are your records. Recording is decided at startup: without the license nothing new is recorded once VoidLLM has been restarted, and after a license is activated recording starts with the next restart. `GET /api/v1/audit-logs` answers with `recording`, which says whether the instance records now. The dashboard's Audit Log page shows a notice when what is recorded and what the license includes differ, and shows an upgrade notice instead of the list only when there is no license, nothing is recorded and nothing is recording.

## Enable

```yaml
settings:
  audit:
    enabled: true
    buffer_size: 500      # events buffered before flush (default: 500)
    flush_interval: 5s    # flush to DB at least every N seconds
```

Audit events are written asynchronously - they never block the admin API.

Entries are written shortly after the action from an in-memory queue, so the log is not a guaranteed record. `buffer_size` (default 500) sets how many entries the queue holds and `flush_interval` (default `5s`) how long an entry waits at most before it is written. A full queue drops new entries and logs a warning, a failed database write loses that batch and logs an error, and a crash loses what has not been written yet, which may leave no log line.

## View

**UI:** Navigate to Security -> Audit Log. Filter by action, resource type, actor, or time range.

**API:**

```bash
curl -H "Authorization: Bearer vl_uk_..." \
  "https://voidllm.example.com/api/v1/audit-logs?resource_type=key&action=create&limit=50"
```

## What's Logged

| Action | Resources |
|---|---|
| `create` | org, team, user, key, model, service_account, membership, invite |
| `update` | org, team, user, key, model, membership |
| `delete` | org, team, user, key, model, service_account, membership, mcp_server |
| `revoke` | key |
| `rotate` | key |
| `login` | session |
| `activate` / `deactivate` | model |
| `update` / `delete` | pii_policy (see [PII policy changes](#pii-policy-changes)) |

Each event records:
- **Who** - actor ID, actor type (user/service_account/system), API key ID
- **What** - action, resource type, resource ID, description (JSON of what changed)

A description lists the fields the request set, including `false` and `0`
(switched off, unlimited). Fields that are `null` or an empty string are left
out.

URLs in a description (server, base, token, redirect and issuer URLs) are reduced to scheme, host and port, because a path or query can carry a credential. A change of only the path or query therefore looks unchanged. Passwords, keys, tokens, secrets and budget alert destinations are redacted. Entries recorded by earlier versions are not rewritten.
- **When** - UTC timestamp
- **Where** - client IP address
- **Correlation** - request ID (links to usage log and proxy access log)

## Which organization an entry belongs to

`org_id` is the organization that was changed, not the one of the person or key
that made the change. A system admin who invites someone into another
organization leaves an entry in that organization's log. Organization admins see
the entries of their own organization only.

| Change | `org_id` |
|---|---|
| Anything under `/api/v1/orgs/{org_id}/...`, including its teams, keys, service accounts, members and invites | that organization |
| Creating, updating or deleting an organization | that organization |
| Creating a user | the organization the user is added to |
| Changing or deleting an MCP server by its id | the organization of the server, none for a global server |
| Connecting or disconnecting a per-user MCP account | the organization of the server, none for a global server |
| Creating a personal MCP server | the organization it is created in |
| PII policy writes | the organization of the policy |
| `login` and `logout` | the organization of the session |
| Changing or deleting a user account, changing one's own password | none |
| Models, deployments, global MCP servers, license | none |
| Failed logins | none |

Entries without an organization have an empty `org_id`, and only system admins
see them. Entries recorded by earlier versions are not rewritten.

## PII policy changes

Each successful `PUT` and `DELETE` of an organization or team [PII policy](../security/pii.md#per-organization-and-per-team-policies-pro) gives one entry with `resource_type` `pii_policy` (written from the queue described under [Enable](#enable)). A `PUT` is an `update`, also when it creates the policy. `org_id` is the organization the policy belongs to (not the one of the actor), and `resource_id` is the team id for a team policy and the organization id otherwise. Refused writes (`400`, `403`, `404`, `409`) are not recorded, and neither are reads, including the data protection report and its CSV download.

The `description` is a JSON document built from the stored policy before and after the write. The request body is never recorded for this resource.

```json
{
  "scope": "team",
  "org_id": "0198a1b2-...",
  "team_id": "0198a1c3-...",
  "revision_before": "0198a1d4-....2",
  "revision_after": "0198a1d4-....3",
  "direction": "both",
  "rules": {"ip_addresses": {"old": null, "new": true}},
  "min_score": {"old": 0.4, "new": 0.5},
  "always_mask": {"added": 2, "removed": 1},
  "never_mask": {"added": 0, "removed": 0}
}
```

| Field | Meaning |
|---|---|
| `scope` | `org` or `team` |
| `revision_before`, `revision_after` | The `revision` of the policy API. `none` when no policy was stored, or after a delete. `unreadable` when a policy that could not be read was deleted |
| `direction` | How the effective policy moved: `loosened`, `tightened`, `both` or `none` (the write changed nothing that applies). `unknown` when a policy that could not be read was deleted, or when the organization policy could not be read on a team policy write |
| `enabled`, `rules.*`, `min_score`, `common_word_min_score`, `context_rule` | Present only when changed. `old` and `new` are the stored values; `null` means the policy did not set the field, so it was inherited |
| `always_mask`, `never_mask` | How many entries were added and removed. No term is recorded, not even as a hash. Changing the type of an `always_mask` term counts as one removed and one added |

`direction` compares the effective policies before and after the write with the same rules that keep a team policy from being looser than the stored one: turning the PII filter or a rule family on, adding an `always_mask` term, removing a `never_mask` word, lowering a threshold and switching the context rule off tighten; the opposite loosens.

- **Organization policy:** all settings count, on top of the global configuration, also while the filter is off for the organization, because a team can switch it on and then inherits them.
- **Team policy:** nothing inherits from a team, so the filter switch decides first. Off before and after is `none`, whatever else changed. Switched off is `loosened` and switched on is `tightened`, whatever else changed. While it stays on, the settings are compared. The organization policy is the one the write itself saw.

`direction` judges the settings, not the installation: a threshold or the context rule counts although no name recognition model may be installed to act on it. It is the direction of the change for the scope that was written, at the time of the write. Deleting a team or organization ends its policies without a `pii_policy` entry; the deletion itself is recorded. The content of the policies of a deleted organization or team is permanently removed from the database; an empty row stays.

## What's NOT Logged

Audit logs contain only administrative metadata. They never include:
- Prompt or response content
- Request or response bodies from the proxy
- User passwords or API key plaintext

This is consistent with VoidLLM's [zero-knowledge architecture](../security/privacy.md).

## Retention

By default audit logs are kept indefinitely. To delete old rows automatically, set `settings.retention.audit_logs` to the maximum age to keep. A background job runs once immediately at startup and then every `settings.retention.interval` (default `24h`, minimum `1m`), so rows that are already older than the limit are deleted as soon as retention is enabled.

```yaml
settings:
  retention:
    audit_logs: 8760h   # keep one year; omit the key (or use 0s) to keep everything
    interval: 24h
```

Durations use Go syntax such as `720h` (the `d` unit is not supported, and a bare `0` is rejected: write `0s`). The maximum is 10 years. Deleted rows cannot be recovered, so export anything you need to archive via the API first.

The same `settings.retention` block also controls usage events and budget alert history, which has its own default; see [Budget alerts](../guides/budget-alerts.md).

The stock Helm chart does not pass `settings.retention` to the generated configuration. Helm users who want retention need to supply a custom config file.
