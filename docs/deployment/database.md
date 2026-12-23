---
title: "Database"
description: "SQLite, PostgreSQL setup, and migration between them"
section: deployment
order: 4
---
# Database

## SQLite (Default)

Zero configuration. VoidLLM creates a SQLite database at `/data/voidllm.db` on first start. Suitable for single-instance deployments.

No driver installation, no connection pooling, no external service. The database file is the only thing you need to back up.

## PostgreSQL

For production deployments with high write throughput or multi-instance setups:

```yaml
database:
  driver: postgres
  dsn: postgres://voidllm:${DB_PASSWORD}@postgres:5432/voidllm?sslmode=require
  max_open_conns: 25
  max_idle_conns: 5
  conn_max_lifetime: 5m
```

PostgreSQL is required when running multiple VoidLLM instances behind a load balancer. SQLite does not support concurrent writes from multiple processes.

## Migration (SQLite to PostgreSQL)

```bash
voidllm migrate \
  --from sqlite:///data/voidllm.db \
  --to postgres://user:pass@host:5432/voidllm
```

The migration is bidirectional, transactional per table, and batched. Every table is transferred: users, organizations, teams, keys, models and deployments, MCP servers and access rules, budget alert channels and events, audit logs, usage data, SSO configuration, and the `settings` table.

Before anything is written, the command checks the source: it must be a VoidLLM database whose schema matches this binary (start the source instance once with this version if it is older, or use the matching version if it is newer), and it must not be the same database as the target (including hard links, symlinks and a target that already holds the source's instance id; pass `--force` to overwrite such a target on purpose). The target's columns must match the source's. With `--dry-run` the target is never opened. The target is cleared in a single transaction only after all checks pass.

Two things to keep in mind:

- All encrypted columns (upstream provider keys, MCP tokens and OAuth secrets, alert webhook URLs and signing secrets) are copied as stored. The new instance must use the same encryption key: `settings.encryption_key` from the YAML, or `VOIDLLM_ENCRYPTION_KEY` when that is unset. Otherwise these values cannot be decrypted.
- The `settings` table is copied in full, including the instance id and any cached licence. Stop the old instance before starting one on the new database, so two running instances never share the same instance id.

After the copy, set `database.driver` and `database.dsn` to the target.

## Backup

### SQLite

```bash
# While VoidLLM is running (SQLite supports concurrent reads)
cp /data/voidllm.db /backup/voidllm-$(date +%Y%m%d).db
```

### PostgreSQL

```bash
pg_dump -U voidllm -h postgres voidllm > backup.sql
```

## Upgrading

Take a backup before you upgrade. Schema migrations run at startup, and some change data for good.

Migration `0038_deletion_cleanup` cleans up what earlier versions left behind after deletions:

- MCP servers of a deleted organization, team or user are deleted.
- Every deleted MCP server loses its stored token and OAuth client secret, its user connections, pending sign-ins, client registrations and cached tools.
- SSO configurations and budget alert channels of deleted organizations are removed.
- The content of the PII policies of deleted organizations (organization and team scope) and of deleted teams is permanently removed: settings, term lists and author. An empty row stays in `pii_policies` for each.
- User connections and pending sign-ins of deleted users are removed, also on servers that stay.
- Pending sign-ins that were started from a deleted organization are removed, also those for global servers.

This cannot be undone except by restoring the backup. Live organizations, teams and users and their servers are not touched.

## When to Switch

| Scenario | Recommendation |
|---|---|
| Single instance | SQLite |
| Multiple instances / replicas | PostgreSQL + Redis |
| Need point-in-time recovery | PostgreSQL |
| Development / testing | SQLite |
| Docker single container | SQLite |
| Kubernetes with multiple pods | PostgreSQL |
