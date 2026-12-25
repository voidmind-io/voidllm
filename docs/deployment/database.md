---
title: "Database"
description: "SQLite, PostgreSQL setup, and migration between them"
section: deployment
order: 4
---
# Database

## SQLite (Default)

Zero configuration. VoidLLM creates a SQLite database at `/data/voidllm.db` on first start. Suitable for single-instance deployments.

No driver installation, no connection pooling, no external service. To back up, save the database and the encryption key, see [Backup](#backup).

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

A backup has two parts:

- The database.
- The encryption key (`settings.encryption_key` in the YAML, or `VOIDLLM_ENCRYPTION_KEY`). Without it, a restored database is of little use: stored provider keys cannot be decrypted and existing API keys are refused. Keep the key with your backup records, but in another safe place than the database copy, for example a secrets manager. Keep your `voidllm.yaml` too.

The database copy holds password hashes, encrypted secrets and usage data. Protect it.

### SQLite

Do not copy only `voidllm.db` while VoidLLM runs. SQLite writes new data to `voidllm.db-wal` first. A copy of `voidllm.db` alone misses recent data or is even empty.

Stop VoidLLM, copy all `voidllm.db*` files, start it again. The commands below assume the default path `/data/voidllm.db`.

#### Docker

The VoidLLM image has no `sqlite3`. A small helper container copies the files. `voidllm` is the name of your container. With Compose, use the id from `docker compose ps -a -q voidllm`.

```bash
backup="$PWD/voidllm-backup-$(date +%Y%m%d-%H%M)"
mkdir "$backup"

docker stop -t 60 voidllm
docker run --rm --volumes-from voidllm -v "$backup":/backup alpine \
  sh -c 'cp /data/voidllm.db* /backup/'
docker start voidllm
```

With the standalone binary, stop the process and copy the `voidllm.db*` files from its data directory.

#### Kubernetes

The names below are those of a Helm release called `voidllm`. For another release, find its Deployment, Secret and volume claim with `kubectl get deploy,secret,pvc -l app.kubernetes.io/instance=<release>`, and use its release name in the label selector. Scale to zero, then read the volume from a temporary pod. If a GitOps tool or an autoscaler manages the Deployment, pause it first.

```bash
kubectl scale deploy/voidllm --replicas=0
kubectl wait --for=delete pod -l app.kubernetes.io/instance=voidllm,app.kubernetes.io/name=voidllm --timeout=120s

kubectl apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: voidllm-backup
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    runAsGroup: 1000
    fsGroup: 1000
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: backup
      image: alpine
      command: ["sleep", "86400"]
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
      volumeMounts:
        - name: data
          mountPath: /data
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: voidllm-data
EOF
kubectl wait --for=condition=Ready pod/voidllm-backup --timeout=120s

archive=voidllm-backup-$(date +%Y%m%d).tar
kubectl exec voidllm-backup -- sh -c 'cd /data && tar cf - voidllm.db*' > "$archive"

# Check the archive: it lists voidllm.db and ends without an error.
tar tf "$archive"
```

Only when the check is good, remove the pod and start VoidLLM again:

```bash
kubectl delete pod voidllm-backup
kubectl scale deploy/voidllm --replicas=1
```

A volume snapshot taken while the Deployment is scaled to zero works too.

#### Without stopping VoidLLM

SQLite's own backup command gives a consistent copy of a running database. It needs all of this:

- `sqlite3` installed on the host, not in the VoidLLM container.
- The same host as VoidLLM, with direct access to the database directory on a local disk. Do not use it over a network share. With Docker Desktop, the files of a named volume are not reachable from your computer.
- Read and write access to the database files, as their owner or as root.

```bash
# Docker on Linux: find the directory of the volume with
#   docker volume inspect voidllm_data --format '{{ .Mountpoint }}'
sudo sqlite3 /var/lib/docker/volumes/voidllm_data/_data/voidllm.db \
  ".timeout 10000" ".backup '/backup/voidllm-$(date +%Y%m%d).db'"
```

### PostgreSQL

`pg_dump` can run while VoidLLM runs.

```bash
pg_dump -U voidllm -h postgres voidllm > backup.sql
```

## Restore

Stop VoidLLM first. Start it with the same encryption key as when the backup was made.

For SQLite, the commands below first copy the backup into a side directory of the same volume. A broken or missing backup then stops the command and leaves the database as it was. The volume needs free space for a second copy. Only then are the old files removed, including `-wal` and `-shm`: a leftover `-wal` file does not belong to the restored database and can damage it.

```bash
# Docker. "$backup" is the directory of the backup you made above.
docker stop -t 60 voidllm
docker run --rm --volumes-from voidllm -v "$backup":/backup alpine \
  sh -c 'rm -rf /data/restore && mkdir /data/restore && cp /backup/voidllm.db* /data/restore/ && rm -f /data/voidllm.db* && mv /data/restore/voidllm.db* /data/ && rmdir /data/restore && chown 101:102 /data/voidllm.db*'
docker start voidllm
```

`101:102` is the user of the current image. For an image of 0.0.33 or older, end the command with `chown -R 100:101 /data` instead.

On Kubernetes, scale to zero and start the temporary pod as shown above, then:

```bash
kubectl exec -i voidllm-backup -- sh -c 'rm -rf /data/restore && mkdir /data/restore && tar xf - -C /data/restore && rm -f /data/voidllm.db* && mv /data/restore/voidllm.db* /data/ && rmdir /data/restore' \
  < voidllm-backup-YYYYMMDD.tar
```

Delete the pod and scale the Deployment back to 1.

A backup made with `.backup` is a single file. Copy it into the side directory as `voidllm.db`, in place of the `cp /backup/voidllm.db* /data/restore/` step.

For PostgreSQL, restore into a new, empty database and point `database.dsn` to it:

```bash
psql -U voidllm -h postgres -d voidllm_restored -f backup.sql
```

## Upgrading

Take a backup before you upgrade. Schema migrations run at startup, and some change data for good. If you come from a 0.0.x version, follow [Upgrading to 1.0](upgrading.md).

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
