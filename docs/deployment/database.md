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

Two things to keep in mind:

- Encrypted columns (upstream provider keys, MCP tokens, alert webhook URLs) are copied as stored. The new instance must run with the same `VOIDLLM_ENCRYPTION_KEY`, otherwise these values cannot be decrypted.
- The `settings` table is copied in full, including the instance id and the cached licence. Stop the old instance before starting one on the new database, so two running instances never share the same instance id.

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

## When to Switch

| Scenario | Recommendation |
|---|---|
| Single instance | SQLite |
| Multiple instances / replicas | PostgreSQL + Redis |
| Need point-in-time recovery | PostgreSQL |
| Development / testing | SQLite |
| Docker single container | SQLite |
| Kubernetes with multiple pods | PostgreSQL |
