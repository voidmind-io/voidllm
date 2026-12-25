---
title: "RBAC"
description: "Role-based access control with org, team, user, and key hierarchy"
section: security
order: 1
---
# RBAC (Role-Based Access Control)

VoidLLM uses a hierarchical access control model: Organization -> Team -> User -> Key.

## Roles

| Role | Scope | Can do |
|---|---|---|
| `system_admin` | All orgs | Everything. Create orgs, manage all users, access all data. |
| `org_admin` | Their org | Manage teams, users, keys, models, settings within their org. |
| `team_admin` | One team | Manage that team: members, model and MCP access, MCP servers, PII policy, team keys. Can't create teams or manage org settings. |
| `member` | Their scope | Use keys, view own usage. No admin capabilities. |

Roles are hierarchical: `system_admin` > `org_admin` > `team_admin` > `member`. A higher role can do everything a lower role can.

### Organization roles and team roles

A person has an **organization role** (`org_admin` or `member`, set on the
org membership) and, separately, a **role in each team** they belong to
(`team_admin` or `member`, set on the team membership).

`team_admin` is a per-team role only. Being team admin of team A gives no
rights on team B, and the organization role never makes anyone a team admin.
A team admin may, in their own team only:

- add members (the user must already belong to the team's organization),
  change their role between `team_admin` and `member`, and remove them. A team
  admin can promote a member of the team to team admin;
- manage the team's model and MCP access, its MCP servers and its PII policy
  (loosening or removing a team PII policy needs an org admin). Reading the
  team's model access and MCP access also requires team admin, as before;
- see and rotate the team's team keys, and see the team in the dashboard and
  budget status.

A team always keeps at least one team admin: below org admin, the last team
admin of a team cannot be demoted or removed (409, code `last_team_admin`). An
org admin can still make that change.

`GET /api/v1/me` returns `teams`, the teams of the caller's organization with
the caller's role in each, which is how clients learn the per-team rights.

Team keys and team-bound service accounts do not manage teams, members or
policies through the admin API. They keep narrow rights: rotating team keys and
limited management of the MCP servers of their own team. They cannot delete,
activate or deactivate those servers, change their address, alias or sign-in, or
unblock tools (see
[Team keys and team service accounts](../mcp/servers.md#team-keys-and-team-service-accounts)).
An org-level service account acts as an org admin.

### Upgrading

Earlier versions allowed the organization role `team_admin`, which counted in
every team the person belonged to. Migration `0037_team_admin_per_team`
converts it: each person who held it becomes `team_admin` in every team of
that organization they already belong to, and their organization role becomes
`member`. Nobody loses rights they could use. Teams they are added to later
need an explicit team admin role. The migration cannot be reversed
automatically.

Existing `team_admin` entries on team memberships become effective after the
upgrade, including ones that were dormant because the person's organization
role was `member`. Review the team admins of every team before upgrading. When
someone leaves a team or is demoted, rotate the team keys they had access to:
a team key is a shared credential and keeps working for whoever holds it.

New users and the per-organization SSO default role (set via the SSO API)
accept only `org_admin` and `member`. The YAML `settings.sso.default_role`
accepts only `member`; a legacy `team_admin` there is still read, treated as
`member`, and logged as a warning at startup.

## System Administrators

System admin is a flag on the user account (`is_system_admin`), separate from
organization membership. Only system admins can change it.

- A change applies at once: running sessions and user keys get the new role
  on the handling instance and, with Redis, on all other instances. Without
  Redis the other instances follow on their periodic key cache refresh
  (`cache.key_ttl`, default 30s).
- If the handling instance cannot reload its key cache after a role change, it
  removes cached keys: all keys of the user when the system admin flag changed,
  the user's keys of that organization when an organization role changed.
- A system admin can sign in only with a membership in an organization that is
  not deleted. A user without one cannot be made system admin (`409`).
- The last system admin who can sign in cannot be demoted or deleted (`409`).
- An organization cannot be deleted, and a membership cannot be removed, while
  it is the only one of a system admin (`409`). Add the admin to another
  organization first. Deleting an organization ends the sessions that belong to
  it, so sign in again afterwards.
- Changing or deleting a user, or removing a membership, answers `409` when
  concurrent changes of system admins or memberships keep interfering with the
  request. Send it again.

## Passwords and Sessions

- An admin who sets a user's password (`PATCH /api/v1/users/{user_id}`) ends
  all sessions of that user. The request is applied completely or not at all.
- Users who change their own password keep the current session and end all
  others.

API keys are not affected by password changes.

## Key Types

| Prefix | Type | Scoped to | Created by |
|---|---|---|---|
| `vl_uk_` | User key | User's org | org_admin or self |
| `vl_tk_` | Team key | Specific team | team admin of that team |
| `vl_sa_` | Service account | Org or team | org_admin or team admin |
| `vl_sk_` | Session key | Login session (24h TTL) | System (on login) |

## Limits Inheritance

Rate limits (requests per minute / requests per day / tokens per minute), token budgets (daily /
monthly) and cost budgets (daily / monthly) can be set at four levels:
**org -> team -> user -> key**. Every level is checked independently on each
request, so the **most restrictive** limit anywhere in the hierarchy wins:

- Org allows 10,000 tokens/day
- Team allows 5,000 tokens/day
- User (the caller's org membership) allows 2,000 tokens/day
- Key allows 1,000 tokens/day
- Result: the key can use 1,000 tokens/day

Tokens per minute (`tokens_per_minute`) follow the same rule: a request is
rejected when the tokens counted in the current minute have reached the limit
at any level. Tokens served from an upstream prompt cache are not counted, so
the counter is the total tokens of a request minus its cached prompt-cache
reads. The counters of the key level are per key (a rotated key starts with its
own counter and keeps the limit), the others are shared by everything that
belongs to the user, team or org.

Token and cost budgets apply side by side: a request is rejected as soon as
any one of them is used up, at any level.

If a level has no limit set (0), it is treated as unlimited and the next
level's limit applies. If no limits are set anywhere, usage is unlimited.

Limit changes apply on the next request on the instance that handled the
change. With Redis configured, other instances are told to reload at once;
without Redis, other instances pick up the change on their periodic key
cache refresh (`cache.key_ttl`, default 30s).

### Budget windows

Daily budgets cover the current UTC day and reset at 00:00 UTC. Monthly
budgets cover the current UTC calendar month and reset at 00:00 UTC on the
1st. Usage is counted when a response completes, so a budget is checked
against the usage recorded so far: requests that are already running when a
budget runs out still finish, and they can take usage past the limit.

### Cost budgets

`daily_cost_limit` and `monthly_cost_limit` are amounts in the instance
currency (`settings.currency`, see [Configuration](../configuration.md#cost-budgets)).
The cost of a request is the estimate from the model's configured pricing, the
same figure the usage views show. A model without pricing adds no cost.

Cost budgets need a Pro license (or higher):

- Without one, cost limits can only be set to `0` (unlimited). A non-zero
  value is rejected with `403 feature_unavailable`.
- Cost usage is counted with or without a license.
- Cost limits that are already stored stay in place when a license lapses,
  but are not enforced until a license with cost budgets is active again.
  The license is checked on each request, so enforcement starts and stops
  without a restart.

### Limit spend on one model

There is no per-model budget. Limits apply to a key, user, team or org across all the models it may use. To cap what is spent on one expensive model, give that model its own key and restrict the key to it:

1. Create a `claude-opus-*` pattern entry first (`POST /api/v1/models` with `match_prefix: true`, the same provider and credentials as your `claude-*` entry), or plan to list concrete ids. An allowlist entry must be the name of an existing entry, an alias, or a concrete id that a pattern entry serves; `claude-opus-*` is otherwise rejected with 400 `unknown model`.
2. Create a key for the purpose, either a service-account key (`key_type: sa_key`) or a user key, with a `monthly_cost_limit` (Pro). The key can use every model until step 3 succeeds: if that call fails, delete the key and start again.
3. Restrict that key to the model with a key allowlist: `PUT /api/v1/orgs/:org_id/keys/:key_id/model-access` with `{"models": ["claude-opus-*"]}`. The models must also be allowed at the org and team level.
4. Hand out that key only for work that needs the expensive model. Everything else uses the normal keys, which can exclude the model with their own allowlist.

The key never appears on the command line or in the output here: the admin key goes in through a header file, and the minted key is saved to a mode-600 file.

```bash
umask 077
printf 'Authorization: Bearer %s\n' "$ADMIN_KEY" > admin.hdr   # file with mode 600; delete it afterwards
curl -sS -X POST "$VOIDLLM/api/v1/orgs/$ORG_ID/keys" \
  -H @admin.hdr -H "Content-Type: application/json" \
  -d "$(jq -n --arg sa "$SA_ID" '{name:"opus-budget", key_type:"sa_key", service_account_id:$sa, monthly_cost_limit:"200.00"}')" \
  > resp.json
jq -r .key resp.json > opus-budget.key && KEY_ID=$(jq -r .id resp.json)   # the key stays in the file
rm resp.json

curl -sS -X PUT "$VOIDLLM/api/v1/orgs/$ORG_ID/keys/$KEY_ID/model-access" \
  -H @admin.hdr -H "Content-Type: application/json" \
  -d '{"models": ["claude-opus-*"]}'
rm admin.hdr
```

The cap is per key: ten such keys have ten budgets, and a team's total spend on the model is not limited as a whole. To bound a whole team, also set a team cost limit, which applies to all of that team's keys together.

### Who may set limits

The same rules apply to request, token and cost limits:

| Level | Set by |
|---|---|
| Org | org admins of that org, system admins |
| Team | org admins, system admins. A `team_admin` may rename the team but not change its limits (`403 only org admins may change team limits`) |
| User | org admins, system admins (on the org membership) |
| Key | org admins, system admins (details below) |

On team and key updates, re-sending a limit's current value is accepted from
any caller who may update the object, so clients can send a full object back
unchanged.

The **user level** is set on the org membership, not on an individual key. It
caps a single user's aggregate usage across *every* API key they own in that
org — including keys created after the limit was set — so a user cannot
bypass a per-user budget by minting additional keys. Only org admins and
system admins may set user-level limits, via `PATCH
/api/v1/orgs/{org_id}/members/{membership_id}`.

**Key-level limits** may only be set by org admins and system admins —
`team_admin` can never set or raise limits on any key, including keys scoped
to their own team, since a team-scoped key (team key or team-bound service
account key) has no individual owner and a team admin could otherwise use it
to grant themselves an unlimited budget. A `member` can never set or raise
the limits on their own key, whether at creation
(`POST /api/v1/orgs/{org_id}/keys`) or update
(`PATCH /api/v1/orgs/{org_id}/keys/{key_id}`).

A machine caller (a service account key with no team scope, which resolves
to `org_admin`) may set limits on other keys in the org, but never on its own
key or on another key belonging to the same service account — this prevents
a compromised or self-service org-level service account from raising its own
budget.

**Service-account keys inherit their role from the service account, not from
the key itself:** a service-account key that belongs to a team-bound service
account resolves to `team_admin` scope; one that belongs to an org-level
service account (no team) resolves to `org_admin` scope. This binding lives
on the service account, not on the key row, so rotating or re-issuing a
service-account key never changes its scope.

**Deleting a service account immediately invalidates its keys.** Because a
service-account key's role and scope are entirely derived from the owning
service account, a `vl_sa_` key whose service account has been soft-deleted
(or no longer exists) is never loaded into the in-memory key cache — at
startup, on the periodic cache refresh, and immediately after key creation or
rotation. On top of that, deleting a service account evicts its keys from the
handling instance's cache immediately, and from every other instance's cache
immediately when Redis is configured, or otherwise on that instance's next
periodic cache refresh. Such a key stops authenticating the moment its
service account is deleted, even though the key row itself is untouched;
rotating a key still attached to a deleted service account is also rejected
with `400 service account not found`.

**Deleting a user, or removing them from an org, immediately revokes their
keys — unless they are a system admin.** Every `user_key` and session key
requires a surviving (non soft-deleted) owning user to be loaded into the
in-memory key cache, and, for ordinary users, also a surviving membership in
the key's own org — at startup, on the periodic cache refresh, and
immediately after key creation, rotation, or update. System admins are the
one exception: their privilege comes from the global `users.is_system_admin`
flag, not from an org membership, so a system admin's key remains cacheable
without a membership row (legacy deployments may have system admins with no
membership at all). Soft-deleting a user (`DELETE /api/v1/users/{user_id}`)
always revokes their keys immediately, system admin or not. Removing an org
membership (`DELETE /api/v1/orgs/{org_id}/members/{membership_id}`) evicts
the affected keys immediately unless the user is a system admin, in which
case their key keeps authenticating on its global privilege alone. Both
operations evict from the handling instance's cache immediately, and from
every other instance's cache immediately when Redis is configured, or
otherwise on that instance's next periodic cache refresh. Conversely, adding
a user back to an org (`POST /api/v1/orgs/{org_id}/members`) reloads the key
cache immediately so a key that could not previously be cached for lack of a
membership row becomes usable again without waiting for the next reload. A
user's keys in other organizations are unaffected by removing their
membership in one org.

**Team keys are shared team credentials.** A `team_key` is not tied to an
individual user and is not subject to per-user limits — only key-level,
team-level, and org-level limits apply to it. Handing a team key to someone
gives them the full team budget; there is no way to restrict a team key to a
single member's allowance.

**Key visibility below org admin.** Team admins see the team keys of the teams
they administer and their own keys. Team-scoped keys (team keys and team-bound
service account keys) see the team keys of their own team and their own keys.
Nobody below org admin sees another member's personal keys. Org admins see all keys in
their org. Removing a member from a team revokes that member's keys bound to
that team; their other keys are unaffected. A key bound to a team only
authenticates while its owner is a member of that team and the team exists;
deleting a team stops those keys as well.

## Model Access Control

Model access uses an allowlist model:

- **Org level:** which models the org can access (empty = all allowed)
- **Team level:** subset of org models (empty = inherit all from org)
- **Key level:** subset of team/org models (empty = inherit all)

Configure via UI (Organization -> Models tab, Team -> Models tab) or API.

## MCP Access Control

MCP server access for global servers is **closed by default** at the org level:

- **Org level:** must explicitly grant access to global MCP servers
- **Team level:** can restrict within org allowlist (empty = inherit all from org)

Org-scoped and team-scoped MCP servers are automatically accessible to their scope.

System admins bypass MCP access checks.

## User Onboarding

Three ways to add users:

1. **Invite Link** - admin creates invite, user sets password via link (expires in 7 days; see below)
2. **Manual Creation** - system admin creates user directly with email + password
3. **SSO Auto-Provisioning** - users created automatically on first SSO login (Enterprise)

An invite is only good while its organization exists and the person who
created it still exists and could still create it: a system admin, or an org
admin of that organization for a `member` invite. Otherwise the link answers
like an expired one, and the invite has to be sent again, for example after its
creator left. This is checked when the link is used, so a link works again if
its creator may issue it again before it expires, for example after being added
back to the organization. The invite list shows such an invite as `pending`
until it expires. A redemption that fails, for example because the email is
already registered, leaves the invite unused.

See [SSO documentation](../enterprise/sso.md) for SSO-based onboarding.
