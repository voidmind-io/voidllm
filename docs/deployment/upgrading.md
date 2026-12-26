---
title: "Upgrading to 1.0"
description: "Upgrade any 0.0.x installation to VoidLLM 1.0"
section: deployment
order: 6
---
# Upgrading to 1.0

This page is for every installation that runs a 0.0.x version, or a 1.0 alpha. What stays stable from 1.0 on is described in [Versioning and Stability](../versioning.md).

## Before You Start

1. **Note your encryption key.** It is `settings.encryption_key` in the YAML, or else `VOIDLLM_ENCRYPTION_KEY`. With Docker, read it before you remove the old container:
   ```bash
   docker inspect voidllm --format '{{range .Config.Env}}{{println .}}{{end}}'
   ```
2. **Stop VoidLLM.**
3. **Back up** the database and the key, see [Backup](database.md#backup). Do not use a plain `cp` of `voidllm.db` on a running instance. The backup steps end with starting VoidLLM again (`docker start`, or scaling to 1). For the upgrade, leave that last step out.

The new version needs the **same encryption key**. With another key, VoidLLM still starts, but:

- Existing API keys and sessions are refused with `401`.
- Models added in the UI or the API log `failed to decrypt model api key` with `message authentication failed`.
- Other stored secrets, such as MCP credentials, cannot be read.

If you see this, stop VoidLLM, set the old key and start again.

## Upgrade

You can go from any 0.0.x version straight to 1.0. No version in between is needed. Database migrations run at start. Before you start the new version, check the sections on [old Docker volumes](#docker-volumes-from-0033-or-older) and [databases created by 0.0.6](#databases-created-by-006).

With Docker, pull the new image, remove the old container and start a new one with the same volume, config file and environment variables. If you started the old container without `-v ...:/data`, the data is in an anonymous volume that a new container does not use. Copy it into a named volume first.

With Helm, see [Helm and GitOps](#helm-and-gitops).

## Docker Volumes From 0.0.33 or Older

The image user changed from UID 100, GID 101 to UID 101, GID 102. A volume first written by 0.0.33 or older still belongs to the old user, and VoidLLM does not start:

```
startup failed ... apply sqlite pragma "PRAGMA journal_mode = WAL;": attempt to write a readonly database (1544)
```

With VoidLLM stopped, change the owner:

```bash
docker run --rm -v voidllm_data:/data alpine chown -R 101:102 /data
```

Use the name of your volume (`docker volume ls`; Compose adds the project name in front). For a bind mount, run `sudo chown -R 101:102 <directory>`. The Helm chart is not affected.

## Databases Created by 0.0.6

This applies if the database was first created by 0.0.6, even if you upgraded it to 0.0.7 later. VoidLLM does not start and logs:

```
startup failed ... get mcp server by alias "voidllm": ... no such column: code_mode_enabled
```

Stop VoidLLM, back up, and run these two statements once:

```sql
ALTER TABLE mcp_servers ADD COLUMN code_mode_enabled INTEGER NOT NULL DEFAULT 1 CHECK (code_mode_enabled IN (0,1));
ALTER TABLE mcp_tool_calls ADD COLUMN code_mode INTEGER NOT NULL DEFAULT 0;
```

The image has no `sqlite3`. With Docker, use a helper container (it downloads `sqlite` from the Alpine package mirror):

```bash
docker run --rm --volumes-from voidllm alpine sh -c 'apk add --no-cache sqlite && sqlite3 /data/voidllm.db \
  "ALTER TABLE mcp_servers ADD COLUMN code_mode_enabled INTEGER NOT NULL DEFAULT 1 CHECK (code_mode_enabled IN (0,1));" \
  "ALTER TABLE mcp_tool_calls ADD COLUMN code_mode INTEGER NOT NULL DEFAULT 0;"'
```

If you removed the old container already, use `-v voidllm_data:/data` instead of `--volumes-from voidllm`. On Kubernetes, copy the database files out as in [Backup](database.md#kubernetes), run the statements with `sqlite3` on your computer and copy the files back as in [Restore](database.md#restore). With PostgreSQL, if the log names a missing `code_mode_enabled` column, run the same statements with `psql`.

Then start the new version.

## What Behaves Differently

Check the parts that apply to you:

- [Everyone](#everyone)
- [Models and voidllm.yaml](#models-and-voidllmyaml)
- [Users, teams and roles](#users-teams-and-roles)
- [MCP servers](#mcp-servers)
- [Scripts and integrations on the admin API](#scripts-and-integrations-on-the-admin-api)
- [Paid license](#paid-license)
- [PII filter](#pii-filter)
- [1.0 alpha testers](#10-alpha-testers)
- [Versions you skip](#changes-from-versions-you-may-skip)

### Everyone

- **The license of the software changes.** Up to 0.0.39 VoidLLM was published under the Business Source License 1.1. From 1.0 the core is under the [Apache License 2.0](https://github.com/voidmind-io/voidllm/blob/main/LICENSE) and the license check and code of the paid features are under the [VoidLLM Enterprise License](https://github.com/voidmind-io/voidllm/blob/main/LICENSE-ENTERPRISE). Versions already published keep their license, and license keys keep working. If you build from source, fork or redistribute VoidLLM, read both texts.
- **Deletion cleanup.** The upgrade removes for good what earlier versions left behind: among others, MCP servers of deleted organizations, teams and users with their stored credentials, and SSO settings and alert channels of deleted organizations. Back up first. See [the full list](database.md#upgrading).
- **Keys of a deleted team** are refused with `401`. Create new keys in an existing team.
- **Anthropic streams are counted completely.** Input and cache tokens of Anthropic streams are counted completely, so costs of such requests can be higher than before. They count against token and cost budgets.
  - *Do:* check budgets that are set tight.
- **Credentials in addresses.** If you have put credentials directly into the address of a model or MCP server, for example `user:password@` or a key in the query of the URL, change them once after the upgrade, and use the fields made for keys instead.

### Models and voidllm.yaml

- **A stored upstream API key belongs to the whole address**, path included, and to the provider.
  - *You notice it:* a script that changes `base_url` or `provider` of a model or deployment with a stored key gets `400 api_key_required`, and nothing is changed.
  - *Do:* send `api_key` with the change, or `"api_key": ""` to remove the stored key. See [Stored upstream API keys](../api/overview.md#stored-upstream-api-keys).
- **The same rule applies to `voidllm.yaml`.**
  - *You notice it:* at start, an entry without `api_key` whose provider or address differs from the stored one loses the stored key, and the log says `removed the stored upstream API key because voidllm.yaml points to another provider or address`. This also happens when the address was changed in the UI and the file puts its own back.
  - *Do:* before the upgrade, compare your entries without `api_key` with what the UI shows. Where provider or address differ, also only in the path, set `api_key` in the file. See [API keys of YAML models](../configuration.md#api-keys-of-yaml-models).
- **Deactivated models stay off.** A model from `voidllm.yaml` that was deactivated in the UI or through the API is no longer served again after a restart.
  - *You notice it:* requests for it get `404 model_not_found`.
  - *Do:* activate it if you want it served.
- **Health probes send no API key.** This concerns you only with `settings.health_check.health.enabled: true`.
  - *You notice it:* a server or gateway that drops requests without a key, instead of answering them, is shown as unhealthy. Any HTTP answer, also `401` or `403`, counts as reachable.
  - *Do:* switch the `health` probe off (one setting for the whole instance) and use the `models` or `functional` probe.

### Users, teams and roles

- **The organization role `team_admin` is gone.** These users become `member` of the organization and `team_admin` in every team they already belong to. A user in no team loses the admin rights.
  - *Do:* before the upgrade, add these users to their teams, or give them the role afterwards.
- **Existing `team_admin` entries on team memberships count now**, also ones that had no effect because the person was a `member` of the organization.
  - *Do:* review the team admins of every team before the upgrade. See [RBAC](../security/rbac.md#upgrading).
- **`settings.sso.default_role: team_admin`** logs a warning and new users become `member`. Change it to `member`.
- **Invites of people who left stop working.** An invite is only good while the person who created it still exists and could still create it.
  - *You notice it:* the link answers like an expired one, although the invite list shows it as `pending`.
  - *Do:* send the invite again.
- **The last system admin is protected.** Demoting or deleting the last system admin who can sign in, or removing the only organization membership of a system admin, is refused with `409`.
- **Setting a password ends sessions.** When an admin sets a user's password, all sessions of that user end. API keys keep working.
- **Removing someone or something removes what belongs to it.** Removing an organization membership also removes the person's team memberships and revokes their keys bound to those teams. Deleting an organization, team or user, or removing a membership, also deletes the MCP servers that belong to it.

### MCP servers

- **Team keys and team service accounts have limited rights.** They can no longer delete, activate or deactivate the MCP servers of their team, change their address, alias or sign-in, run OAuth discovery or unblock tools.
  - *You notice it:* a script that uses such a key gets `403`.
  - *Do:* use the user key of a team admin or an org-level service account. See [Team keys and team service accounts](../mcp/servers.md#team-keys-and-team-service-accounts).
- **Server URLs are shortened for callers who may not change them.** They receive only scheme, host and port of `url`, `oauth_token_url`, `oauth_issuer` and `oauth_resource`. Logs carry only those too.

### Scripts and integrations on the admin API

The changes above for [models](#models-and-voidllmyaml), [users](#users-teams-and-roles) and [MCP servers](#mcp-servers) apply. In addition:

- **Audit log entries** carry the `org_id` of the organization that was changed, not of the person who made the change. Older entries are not rewritten. If you export or filter the audit log, see [Which organization an entry belongs to](../enterprise/audit.md#which-organization-an-entry-belongs-to).
- **`GET /api/v1/license`** reports `plan: "pro"` for Pro keys, which were reported as `enterprise` before. It no longer lists `custom_roles`, which was never a feature. Keys that carry it stay valid.

### Paid license

This concerns installations with a Pro, Enterprise or trial license.

- **Fallbacks from `voidllm.yaml` start to work** (license with fallback chains). Earlier versions did not use a `fallback` set in the file.
  - *You notice it:* with `settings.fallback_max_depth` above `0`, requests of a model that is unavailable now go to its fallback model, possibly at another provider and price.
  - *Do:* before the upgrade, check every `fallback` line in the file and remove those you do not want. A stored fallback is changed in the UI or the API, see [Load Balancing](../models/load-balancing.md).
- **A paid key in the configuration replaces a stored trial**, if it was issued after the trial. Otherwise a key stored in the database still wins over the configured one, and a warning at startup says so when a stored paid key hides a different one.
- **Several instances:** while old and new instances run side by side, an old one can write an older license key back. Upgrade all of them, then check System -> License.

### PII filter

This concerns installations with `settings.pii.enabled: true`. More is replaced and more requests are refused than before. Read [What changes when you upgrade](../security/pii.md#what-changes-when-you-upgrade) first. In short:

- Token ids and prompt embeddings are refused with `400 token_input_not_anonymizable`. LangChain's `OpenAIEmbeddings` needs `check_embedding_ctx_length=False`.
- Rerank and score requests with images, and requests with PII in the name of an unknown field, are refused.
- The log line `pii anonymization enabled` is now `pii filter enabled`. Adjust alerts that match the old text.

### 1.0 alpha testers

- **Stored PII policies of organizations and teams apply**, also without a license. See [Without the license](../security/pii.md#without-the-license).
- **A central detection service (`mode: remote`) no longer takes the instance out of the load balancer.** `/readyz` answers `200` while the service is down, and only requests that need detection are refused with `503`.
  - *Do:* monitor `pii_detector` in `/readyz` or the metric `voidllm_pii_ner_up`.

### Changes from versions you may skip

- MCP access to global servers is closed by default, grant it per organization ([0.0.8](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#008--2026-03-30)).
- Browser clients of the MCP endpoints need their origin in `settings.mcp.allowed_origins` ([0.0.30](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0030---2026-09-30)).
- Behind a reverse proxy, set `server.trusted_proxies` so logins are throttled per client ([0.0.37](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0037---2026-12-09)).
- Redis needs an Enterprise or trial license, without one limits and budgets apply per instance ([0.0.38](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0038---2026-12-13)).
- Users who sign in through SSO can no longer sign in with a local password ([0.0.38](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0038---2026-12-13)).
- If you use the PII filter: more kinds of values are replaced, for example by the new name rules, which are on by default ([0.0.39](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0039---2026-12-20)).

## Helm and GitOps

**Set your own encryption key** before you upgrade. If the chart generated the key and you render with `helm template` (many GitOps tools do), every render creates a new one.

In the commands here, `voidllm` is the release name. For another release, find its Secret and Deployment with `kubectl get secret,deploy -l app.kubernetes.io/instance=<release>`. Read the key in use:

```bash
kubectl get secret voidllm -o jsonpath='{.data.VOIDLLM_ENCRYPTION_KEY}' | base64 -d
```

Set exactly this value as `secrets.encryptionKey`, or put it into your own Secret and set `secrets.existingSecret`, see the [chart README](https://github.com/voidmind-io/voidllm/blob/main/chart/voidllm/README.md). If a render has already replaced it, take the old key from your backup.

**Check your values file** before the upgrade:

```bash
helm repo update
helm template voidllm voidllm/voidllm -f my-values.yaml > /dev/null
```

The chart has a schema for its values from 1.0, so this reports obvious mistakes, such as a word where a number is needed, and unknown keys under `pii` and `networkPolicy.egress.ner`. Unknown keys elsewhere are accepted, so a clean run does not prove that every value is right. Correct what it reports.

Then stop, back up and upgrade:

```bash
helm upgrade voidllm voidllm/voidllm -f my-values.yaml
```

Check that the pod is running. You scaled to zero for the backup, so if no pod starts, scale the Deployment back to 1. The chart does not render with more than one replica without Redis, unless you set `allowPerInstanceLimits: true`.

## Going Back

To return to the old version, stop VoidLLM and [restore the backup](database.md#restore). Leave out the last step there (`docker start`, or scaling to 1), because it would start the new version again. Then start the old version with the same encryption key. Starting an older version on migrated data is not supported.

For an image of 0.0.33 or older, the whole volume must belong to `100:101` again: `chown -R 100:101 /data`.
