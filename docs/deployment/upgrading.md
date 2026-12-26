---
title: "Upgrading to 1.0"
description: "Upgrade any 0.0.x installation to VoidLLM 1.0"
section: deployment
order: 6
---
# Upgrading to 1.0

For most installations the upgrade is: back up, keep the encryption key, pull the new version, start it. You can go from any 0.0.x version straight to 1.0, and database migrations run at start. What stays stable from 1.0 on is described in [Versioning and Stability](../versioning.md).

## The Normal Case

**Before you run anything:**

- Read [You have to do something if](#you-have-to-do-something-if). Some steps come before the upgrade.
- Note your **encryption key**: `settings.encryption_key` in the YAML, or else `VOIDLLM_ENCRYPTION_KEY`. The new version needs the same one. With another key, existing API keys and sessions are refused with `401` and stored provider keys cannot be read.
- **Back up** the database and the key as described in [Backup](database.md#backup), but leave out its last step (`docker start`, or scaling to 1). The upgrade removes for good what earlier versions [left behind after deletions](database.md#upgrading), and only the backup brings it back.

With Helm, follow [Helm and GitOps](#helm-and-gitops) instead of the commands below.

**Docker Compose.** If your Compose file names a version, set it to the new one first. Stop VoidLLM, back up, then start the new version:

```bash
docker compose pull
docker compose stop
# back up now
docker compose up -d
```

**Docker.** The new container needs the same volume, config file and environment variables as the old one. Read them while the old container still exists:

```bash
docker inspect voidllm --format '{{range .Config.Env}}{{println .}}{{end}}{{range .Mounts}}{{.Name}} {{.Source}} -> {{println .Destination}}{{end}}'
```

If you started the old container without `-v ...:/data`, its data is in an anonymous volume that a new container does not use. Copy it into a named volume before you remove the old container. The `docker run` line is an example, add your own options to it:

```bash
docker pull ghcr.io/voidmind-io/voidllm:latest
docker stop -t 60 voidllm
# back up now
docker rm voidllm
docker run -d --name voidllm -p 8080:8080 \
  -e VOIDLLM_ADMIN_KEY -e VOIDLLM_ENCRYPTION_KEY \
  -v voidllm_data:/data \
  ghcr.io/voidmind-io/voidllm:latest
```

**Binary.** Stop VoidLLM, back up, replace the binary, start it.

## You Have to Do Something If

| If | Then |
|---|---|
| your Docker volume was first written by 0.0.33 or older | [change its owner](#docker-volumes-from-0033-or-older), or VoidLLM does not start |
| your database was first created by 0.0.6 | [add two columns](#databases-created-by-006), or VoidLLM does not start |
| you use Helm | [check the encryption key and your values](#helm-and-gitops) |
| you use `voidllm.yaml`, or scripts that change models | [check your models](#models) |
| anyone is or was team admin, or you use SSO or invites | [check users and roles](#users-teams-and-roles) |
| scripts use team keys, or read MCP server URLs | [check your MCP scripts](#mcp-servers) |
| you have token or cost budgets for Anthropic models, or keys of a deleted team | [check limits and keys](#budgets-keys-and-addresses) |
| an address of a model or MCP server holds a credential | [change it](#budgets-keys-and-addresses) |
| the PII filter is on | [check your clients](#pii-filter) |
| you ran a 1.0 alpha | [check your PII policies](#10-alpha-testers) |
| you come from 0.0.37 or older | [check what changed on the way](#versions-you-skip) |

## Docker Volumes From 0.0.33 or Older

**If** the volume was first written by 0.0.33 or older, it still belongs to UID 100, GID 101. The image now runs as UID 101, GID 102: an Alpine package update added a system user that took the old number, and since 0.0.36 the numbers are fixed, so this will not happen again. Without the change VoidLLM stops with:

```
startup failed ... apply sqlite pragma "PRAGMA journal_mode = WAL;": attempt to write a readonly database (1544)
```

The Helm chart is not affected. Stop VoidLLM and change the owner before you start the new version.

For a named volume, use its name in place of `voidllm_data` (`docker volume ls`; Compose adds the project name in front):

```bash
docker run --rm -v voidllm_data:/data alpine chown -R 101:102 /data
```

For a bind mount:

```bash
sudo chown -R 101:102 <directory>
```

## Databases Created by 0.0.6

**If** the database was first created by 0.0.6, even if you upgraded it to 0.0.7 later, VoidLLM does not start and logs:

```
startup failed ... get mcp server by alias "voidllm": ... no such column: code_mode_enabled
```

Stop VoidLLM and [back up](database.md#backup) first. Then run these two statements once, and start the new version after that:

```sql
ALTER TABLE mcp_servers ADD COLUMN code_mode_enabled INTEGER NOT NULL DEFAULT 1 CHECK (code_mode_enabled IN (0,1));
ALTER TABLE mcp_tool_calls ADD COLUMN code_mode INTEGER NOT NULL DEFAULT 0;
```

- **PostgreSQL:** if the log names a missing `code_mode_enabled` column, run them with `psql`.
- **Kubernetes with SQLite:** copy the database files out as in [Backup](database.md#kubernetes), run the statements with `sqlite3` on your computer and copy the files back as in [Restore](database.md#restore).
- **Docker with SQLite:** the image has no `sqlite3`, so use a helper container (it downloads `sqlite` from the Alpine package mirror). If you removed the old container already, replace `--volumes-from voidllm` with `-v voidllm_data:/data`.

```bash
docker run --rm --volumes-from voidllm alpine sh -c 'apk add --no-cache sqlite && sqlite3 /data/voidllm.db \
  "ALTER TABLE mcp_servers ADD COLUMN code_mode_enabled INTEGER NOT NULL DEFAULT 1 CHECK (code_mode_enabled IN (0,1));" \
  "ALTER TABLE mcp_tool_calls ADD COLUMN code_mode INTEGER NOT NULL DEFAULT 0;"'
```

## Models

- **If a script changes `base_url` or `provider`** of a model or deployment with a stored key: send `api_key` with the change, or `"api_key": ""` to remove the stored key. Without it the script gets `400 api_key_required`. A change of the path counts too. See [Stored upstream API keys](../api/overview.md#stored-upstream-api-keys).
- **If `voidllm.yaml` has models without `api_key`:** before the upgrade, compare them with what the UI shows. Where provider or address differ, also only in the path, set `api_key` in the file. Otherwise the stored key is removed at start. See [API keys of YAML models](../configuration.md#api-keys-of-yaml-models).
- **If `voidllm.yaml` has `fallback` lines, `settings.fallback_max_depth` is above `0` and you have an Enterprise or trial license:** remove the lines you do not want before the upgrade. They were not used before, and requests can now go to another provider and price.
- **If you deactivated a model from `voidllm.yaml`** and expect it back after a restart: activate it. It now stays off, and requests for it get `404 model_not_found`.
- **If `settings.health_check.health.enabled` is `true`** and a server or gateway drops requests without a key instead of answering them: switch the `health` probe off and use the `models` or `functional` probe. The `health` probe now sends no key, so such a server is shown as unhealthy.

## Users, Teams and Roles

- **If someone has the organization role `team_admin`:** the role is gone. The person becomes `member` of the organization and `team_admin` in every team they already belong to, and loses the admin rights if they are in no team. Before the upgrade, add them to their teams, or give them the role afterwards.
- **If any team membership has `team_admin`:** review the team admins of every team before the upgrade. Entries of people who were `member` of the organization had no effect before and count now. See [RBAC](../security/rbac.md#upgrading).
- **If `settings.sso.default_role` is `team_admin`:** change it to `member`. New users become `member` either way.
- **If invites are open whose creator has left or lost the right to invite:** send them again. The old link answers like an expired one, although the list shows it as `pending`.
- **If you remove users, memberships, teams or organizations:** first move what others still need. Removing them now also deletes the MCP servers that belong to them, and removing an organization membership revokes the person's keys bound to its teams.

## MCP Servers

- **If a script uses a team key or a team service account** to delete, activate or deactivate MCP servers, change their address, alias or sign-in, run OAuth discovery or unblock tools: give it the user key of a team admin or an org-level service account. Otherwise it gets `403`. See [Team keys and team service accounts](../mcp/servers.md#team-keys-and-team-service-accounts).
- **If a script reads `url`, `oauth_token_url`, `oauth_issuer` or `oauth_resource`** with a key that may not change the server: it now receives only scheme, host and port. Use a key that may change the server.

## Budgets, Keys and Addresses

- **If you have tight token or cost budgets for Anthropic models:** check them. Input and cache tokens of Anthropic streams are counted completely, so costs of such requests can be higher than before.
- **If clients still use keys of a deleted team:** create new keys in an existing team. The old ones are refused with `401`.
- **If you have put credentials directly into the address of a model or MCP server,** for example `user:password@` or a key in the query of the URL: change them once after the upgrade, and use the fields made for keys instead.

## PII Filter

**If** `settings.pii.enabled` is `true`, more values are replaced and more requests are refused, see [What changes when you upgrade](../security/pii.md#what-changes-when-you-upgrade).

- **If clients send token ids or prompt embeddings,** as LangChain's `OpenAIEmbeddings` does by default: set `check_embedding_ctx_length=False`. Otherwise they get `400 token_input_not_anonymizable`.
- **If clients send images to rerank or score,** or personal data in the names of unknown request fields: remove them, or the requests are refused.
- **If an alert or log filter matches `pii anonymization enabled`:** change it to `pii filter enabled`.

## 1.0 Alpha Testers

**If** you ran a 1.0 alpha and stored PII policies of organizations or teams: remove those you do not want applied. They apply now, also without a license. See [Without the license](../security/pii.md#without-the-license).

## Versions You Skip

- **If you come from 0.0.7 or older** and use global MCP servers: grant access per organization. It is [closed by default](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#008--2026-03-30).
- **If you come from 0.0.29 or older** and browser clients use the MCP endpoints: add their origins to [`settings.mcp.allowed_origins`](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0030---2026-09-30).
- **If you come from 0.0.36 or older** and run behind a reverse proxy: set [`server.trusted_proxies`](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0037---2026-12-09), so logins are throttled per client.
- **If you come from 0.0.37 or older** and use Redis without an Enterprise or trial license: run one instance. Without the license [limits and budgets apply per instance](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0038---2026-12-13).
- **If you come from 0.0.37 or older** and SSO users or their scripts sign in with a local password: use SSO. The [password no longer works](https://github.com/voidmind-io/voidllm/blob/main/CHANGELOG.md#0038---2026-12-13) for them.

## Helm and GitOps

In the commands here, `voidllm` is the release name. For another release, find its Secret and Deployment with `kubectl get secret,deploy -l app.kubernetes.io/instance=<release>`.

**1. Set your own encryption key.** If the chart generated the key and you render with `helm template` (many GitOps tools do), every render creates a new one. If a render has already replaced it, take the old key from your backup. Otherwise read the key in use:

```bash
kubectl get secret voidllm -o jsonpath='{.data.VOIDLLM_ENCRYPTION_KEY}' | base64 -d
```

Set exactly this value as `secrets.encryptionKey`, or put it into your own Secret and set `secrets.existingSecret`, see the [chart README](https://github.com/voidmind-io/voidllm/blob/main/chart/voidllm/README.md).

**2. Check your values file.** With more than one replica and no Redis, the chart only renders with `allowPerInstanceLimits: true`.

```bash
helm repo update
helm template voidllm voidllm/voidllm -f my-values.yaml > /dev/null
```

The chart has a schema for its values from 1.0, so this reports obvious mistakes, such as a word where a number is needed, and unknown keys under `pii` and `networkPolicy.egress.ner`. Unknown keys elsewhere are accepted, so a clean run does not prove that every value is right. Correct what it reports.

**3. Stop, back up and upgrade.** The backup leaves the Deployment scaled to zero.

```bash
helm upgrade voidllm voidllm/voidllm -f my-values.yaml
```

**4. Check that the pod is running.** If no pod starts, scale the Deployment back to 1.

## Going Back

Starting an older version on migrated data is not supported. To return to the old version:

1. Stop VoidLLM.
2. [Restore the backup](database.md#restore), but leave out the last step there (`docker start`, or scaling to 1), because it would start the new version again.
3. If the old image is 0.0.33 or older, give the volume back to its user: `chown -R 100:101 /data`.
4. Start the old version with the same encryption key.
