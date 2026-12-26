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

- **Organization role `team_admin` is gone.** These users become `member` of the organization and `team_admin` in every team they already belong to. A user in no team loses the admin rights. Check these users and add them to their teams before the upgrade, or give them the role afterwards.
- **`settings.sso.default_role: team_admin`** logs a warning and new users become `member`. Change it to `member`.
- **Leftovers of deletions are removed for good:** MCP servers of deleted organizations, teams and users, and SSO settings and alert channels of deleted organizations, among others. See [the full list](database.md#upgrading).
- **Keys of a deleted team** are refused with `401`. Create new keys in an existing team.
- **For 1.0 alpha testers:** stored PII policies of organizations and teams apply, also without a license. See [Without the license](../security/pii.md#without-the-license).

Changes from versions you may skip:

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

Then stop, back up and upgrade:

```bash
helm repo update
helm upgrade voidllm voidllm/voidllm -f my-values.yaml
```

Check that the pod is running. You scaled to zero for the backup, so if no pod starts, scale the Deployment back to 1. The chart does not render with more than one replica without Redis, unless you set `allowPerInstanceLimits: true`.

## Going Back

To return to the old version, stop VoidLLM and [restore the backup](database.md#restore). Leave out the last step there (`docker start`, or scaling to 1), because it would start the new version again. Then start the old version with the same encryption key. Starting an older version on migrated data is not supported.

For an image of 0.0.33 or older, the whole volume must belong to `100:101` again: `chown -R 100:101 /data`.
