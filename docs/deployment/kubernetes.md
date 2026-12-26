---
title: "Kubernetes Deployment"
description: "Deploy VoidLLM with Helm, Istio, and health probes"
section: deployment
order: 2
---
# Kubernetes Deployment (Helm)

## Basic Installation

```bash
helm repo add voidllm https://voidmind-io.github.io/voidllm
helm repo update

helm install voidllm voidllm/voidllm \
  --set secrets.adminKey=$(openssl rand -base64 32) \
  --set secrets.encryptionKey=$(openssl rand -base64 32)
```

Check bootstrap credentials in the pod logs:

```bash
kubectl logs deploy/voidllm | grep "BOOTSTRAP"
```

## Upgrading

Back up first, see [Backup](database.md#backup). If you come from a 0.0.x version, follow [Upgrading to 1.0](upgrading.md#helm-and-gitops).

## With PostgreSQL

The chart does not install PostgreSQL. Run it yourself, then either set `config.database.dsn` (see below), or set `postgresql.enabled=true` when your PostgreSQL is reachable inside the cluster as `<fullname>-postgresql` on port 5432 (`voidllm-postgresql` for a release named `voidllm`). With `postgresql.enabled` VoidLLM switches from SQLite to PostgreSQL and builds the connection address from `postgresql.auth`.

```bash
helm install voidllm voidllm/voidllm \
  --set postgresql.enabled=true \
  --set-string postgresql.auth.password="$POSTGRES_PASSWORD" \
  --set secrets.adminKey=$(openssl rand -base64 32) \
  --set secrets.encryptionKey=$(openssl rand -base64 32)
```

`POSTGRES_PASSWORD` is the password your PostgreSQL already has for this user. The chart places it into the connection address as it is, so it must not contain characters that would need percent-encoding there, such as `@ : / ? #`. Default username is `voidllm`, default database is `voidllm`.

By default this connection is unencrypted (`postgresql.sslmode` is `disable`). If you need encrypted database connections, use an external PostgreSQL with a custom DSN:

```bash
helm install voidllm voidllm/voidllm \
  --set config.database.driver=postgres \
  --set config.database.dsn="postgres://user:pass@external-db:5432/voidllm?sslmode=require"
```

## With Redis (Multi-Instance)

Redis enables distributed rate limiting, shared token and cost budgets, and instant cache invalidation. Requires an Enterprise license (or an active trial). Without Redis, rate limits and budgets are counted per pod, so with N replicas they are N times looser: run only one replica.

If Redis is configured but the license does not include multi-instance support, VoidLLM still starts, logs one warning and runs as if Redis were not configured: no Redis connection is made, and rate limits, budgets and caches are per pod. The license is checked at startup, so restart the pods after activating or renewing a license that adds multi-instance support. The License page in the UI shows when Redis is configured but inactive.

```bash
helm install voidllm voidllm/voidllm \
  --set postgresql.enabled=true \
  --set-string postgresql.auth.password="$POSTGRES_PASSWORD" \
  --set redis.enabled=true \
  --set replicaCount=3 \
  --set secrets.license="eyJ..." \
  --set secrets.adminKey=$(openssl rand -base64 32) \
  --set secrets.encryptionKey=$(openssl rand -base64 32)
```

Multi-instance requires both PostgreSQL (shared state) and Redis (distributed rate limiting, shared budgets, cache invalidation). The chart does not install Redis either: with `redis.enabled=true` it must be reachable as `<fullname>-redis-master` on port 6379, or set its address in `config.redis.url`. Use a single Redis endpoint (no Redis Cluster). If Redis becomes unreachable, each pod keeps enforcing budgets with its local counters and a database view refreshed every 60 seconds, and switches back to Redis on its own. See [Redis](../configuration.md#redis-enterprise).

**Schema migrations:** every pod runs pending migrations at startup. On PostgreSQL they are serialized by an advisory lock, so replicas starting together take turns and do not conflict. To run the schema change once, before any new pod starts, enable the Helm pre-upgrade hook:

```bash
--set migrations.hook.enabled=true
```

The chart then runs a Job (`voidllm migrate-schema`) before the Deployment is updated. Things to know:

- The hook runs on `helm upgrade` only. On the first `helm install`, pods migrate at startup as usual.
- The Job uses the release's existing ConfigMap and Secret, not the values of the upgrade in progress. If the same upgrade changes the database DSN or credentials, the Job migrates the old database or fails. Change credentials in a separate upgrade.
- The Job can be retried or interrupted, and an interrupted migration may run again, so it is not guaranteed to run only once.
- The hook is disabled by default and is most useful when `replicaCount` is greater than 1 and the database is PostgreSQL.

All costs, prices and budgets are in US dollars. The former `config.settings.currency` value was removed; a values file that still sets it keeps rendering, and the value is ignored. If it named another currency, check the prices and cost limits that were entered in it.

## Enterprise Features

Enterprise features are disabled by default and must be explicitly enabled. Add these to your existing `helm install` or `helm upgrade`:

**Audit Logging:**
```bash
--set secrets.license="eyJ..." \
--set config.settings.audit.enabled=true
```

**OpenTelemetry Tracing:**
```bash
--set config.settings.otel.enabled=true \
--set config.settings.otel.endpoint=tempo:4317
```

**SSO / OIDC:**
```bash
--set config.settings.sso.enabled=true \
--set config.settings.sso.issuer=https://accounts.google.com \
--set config.settings.sso.clientId=xxx \
--set secrets.ssoClientSecret=yyy \
--set config.settings.sso.redirectUrl=https://voidllm.company.com/api/v1/auth/oidc/callback
```

All three require a license key (`secrets.license`). See the [Enterprise docs](../enterprise/license.md) for activation.

See the full [values.yaml](https://github.com/voidmind-io/voidllm/blob/main/chart/voidllm/values.yaml) for all Helm configuration options.

## Istio Support

```yaml
istio:
  enabled: true
  virtualService:
    hosts:
      - voidllm.example.com
  gateway:
    servers:
      - port:
          number: 443
          name: https
          protocol: HTTPS
        tls:
          mode: SIMPLE
          credentialName: voidllm-tls
        hosts:
          - voidllm.example.com
```

## Health Probes

```yaml
livenessProbe:
  httpGet:
    path: /healthz
    port: 8080
  initialDelaySeconds: 5

readinessProbe:
  httpGet:
    path: /readyz
    port: 8080
  initialDelaySeconds: 5
```

| Endpoint | Purpose | Expected |
|---|---|---|
| `GET /healthz` | Liveness | 200 always |
| `GET /readyz` | Readiness | 200 (503 during graceful drain) |
| `GET /metrics` | Prometheus | Prometheus text format |

## Graceful Shutdown

VoidLLM supports phased graceful shutdown for zero-downtime deployments:

1. **SIGTERM received** - `/readyz` returns 503 (K8s stops routing new traffic)
2. **Drain period** (configurable, default 25s) - in-flight requests complete
3. **Force cancel** - remaining requests aborted if drain times out
4. **Cleanup** - flush usage/audit buffers, close DB, stop background tasks

```yaml
server:
  proxy:
    drain_timeout: 25s    # Must be less than K8s terminationGracePeriodSeconds
```
