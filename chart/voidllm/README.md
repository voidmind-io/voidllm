# VoidLLM Helm Chart

Privacy-first LLM proxy and AI gateway. Zero knowledge of your prompts.

## Quick Start

```bash
helm repo add voidllm https://voidmind-io.github.io/voidllm
helm repo update
helm install voidllm voidllm/voidllm \
  --set secrets.adminKey=$(openssl rand -base64 32) \
  --set secrets.encryptionKey=$(openssl rand -base64 32)
```

Open the service URL - VoidLLM prints bootstrap credentials to the pod logs:

```bash
kubectl logs deploy/voidllm | grep "BOOTSTRAP"
```

## Features

- **OpenAI-compatible proxy** - route to OpenAI, Anthropic, Azure, AWS Bedrock, Ollama, vLLM
- **Under 2 ms proxy overhead** without the PII filter - Go + Fiber, in-memory auth and model resolution
- **Built-in admin UI** - embedded in the binary, no separate deployment
- **RBAC** - org/team/user/key hierarchy with rate limits and token budgets
- **Load balancing** - round-robin, least-latency, weighted, priority with automatic failover
- **MCP Gateway** - proxy external MCP servers with scoped access control
- **Zero-knowledge** - never stores prompt or response content

## Configuration

See [values.yaml](values.yaml) for all configuration options.

[values.schema.json](values.schema.json) describes the values for editors and lets `helm install`, `upgrade`, `lint` and `template` report obvious mistakes, such as a word where a number is needed. It accepts whatever the templates can work with: the templates and VoidLLM remain the real check. Unknown keys are accepted, except under `pii` and `networkPolicy.egress.ner`, where a misspelled key would silently do nothing.

### Minimal

```yaml
secrets:
  adminKey: "your-admin-key-at-least-32-characters"
  encryptionKey: "base64-encoded-32-byte-key"
```

### With models

```yaml
config:
  models:
    - name: gpt-4o
      provider: openai
      base_url: https://api.openai.com/v1
      api_key: ${OPENAI_KEY}
      aliases: [default]

secrets:
  extraEnv:
    OPENAI_KEY: "sk-..."
```

### Single sign-on

SSO is configured under `config.settings.sso`, with the client secret in
`secrets.ssoClientSecret`. If your provider sends no `email_verified` claim, see
`config.settings.sso.allowMissingEmailVerified` and the
[SSO guide](../../docs/enterprise/sso.md).

### Behind an outbound proxy

VoidLLM honors the standard proxy variables for model providers, health probes,
the license heartbeat, the update check and the price catalog. MCP servers, alert
destinations and per-organization SSO connect directly unless
`settings.network.proxy_guarded_destinations` is enabled. Set the variables through `secrets.extraEnv`, which is mounted into the pod as environment
variables (the proxy URL may contain credentials, so it is stored in the Secret):

```yaml
secrets:
  extraEnv:
    HTTPS_PROXY: "http://proxy.corp.example:3128"
    NO_PROXY: "10.0.0.0/8,.corp.internal,mcp.local,localhost,127.0.0.1,.svc,.cluster.local"
```

Keep in-cluster services (the database, Redis, internal MCP servers and
self-hosted model servers) in `NO_PROXY`. To switch off the release check against
GitHub, add `VOIDLLM_SETTINGS_UPDATE_CHECK: "false"` to `secrets.extraEnv`. To route MCP, alert and SSO destinations through the proxy too, add `VOIDLLM_SETTINGS_NETWORK_PROXY_GUARDED_DESTINATIONS: "true"`. See the
[configuration reference](../../docs/configuration.md#outbound-proxy).

### With PostgreSQL

```yaml
postgresql:
  enabled: true
  auth:
    password: "your-db-password"
```

### With Redis (multi-instance)

Redis requires an Enterprise license (or trial). Without it VoidLLM ignores Redis and runs single-instance: rate limits and budgets are per pod, so N replicas are N times looser. Restart the pods after a license change.

```yaml
redis:
  enabled: true

replicaCount: 3

autoscaling:
  enabled: true
  minReplicas: 2
  maxReplicas: 10
```

Without Redis, `replicaCount > 1` or `autoscaling.enabled` makes the chart fail, because every pod would enforce its own limits. Set `allowPerInstanceLimits: true` to accept that on purpose.

An external Redis is configured with `config.redis.url`, a complete URL such as `rediss://:password@redis.example:6379` (percent-encode the password). The URL must not contain `${...}`: environment interpolation runs once over the config file, so references inside the stored value are not expanded. `config.redis.url` cannot be combined with `secrets.existingSecret`. The URL is stored in the chart Secret as `REDIS_URL` and never appears in the ConfigMap. With `secrets.existingSecret`, put `REDIS_URL` into that Secret and set `config.redis.urlFromSecret: true`.

The chart does not install Redis. For an in-cluster Redis reachable at `<fullname>-redis-master` with authentication:

```yaml
redis:
  enabled: true
  auth:
    enabled: true
    existingSecret: my-redis
    existingSecretPasswordKey: redis-password
```

Alternatively set `redis.auth.password`. With auth enabled and neither source set, the chart fails. The URL embeds `${REDIS_PASSWORD}`, so the password must not contain `@ : / ? # %`, quotes, backslashes or whitespace; otherwise use `config.redis.url`.

### With an existing Secret

```yaml
secrets:
  existingSecret: voidllm-secrets
```

The chart then creates no Secret. The Secret must contain `VOIDLLM_ADMIN_KEY` and `VOIDLLM_ENCRYPTION_KEY`, and optionally `VOIDLLM_LICENSE`, `VOIDLLM_SSO_CLIENT_SECRET`, `POSTGRES_PASSWORD` (with `postgresql.enabled`) and every variable referenced as `${VAR}` in `config.models` or `config.mcpServers`.

### Data retention

```yaml
config:
  settings:
    retention:
      usageEvents: 2160h
      auditLogs: 8760h
      budgetAlertEvents: 2160h
      interval: 24h
```

Only keys that are set are rendered.

### Name detection as its own container

PII protection with model-based name detection, the helper running next to VoidLLM or as a central service. Both need an **Enterprise license** and are beta. See [NER detection helper](../../docs/pii-ner.md).

`pii.ner.mode` is `disabled` (default), `sidecar` or `remote`. Either of the two switches on `settings.pii` with name detection, so PII pseudonymization applies to your models as described in [PII Pseudonymization](../../docs/security/pii.md).

```yaml
pii:
  ner:
    mode: sidecar
secrets:
  nerToken: "<openssl rand -hex 32>"
  license: "<Enterprise license key>"
```

```yaml
pii:
  ner:
    mode: remote
    remote:
      url: https://voidllm-ner.ner.svc:8443
      ca:
        secretName: voidllm-ner-ca   # or configMapName; key ca.crt
secrets:
  nerToken: "<the token of the helper>"
  license: "<Enterprise license key>"
```

- The chart does not render without `secrets.nerToken`. With `secrets.existingSecret`, put `VOIDLLM_NER_TOKEN` (and `VOIDLLM_LICENSE`) into that Secret; a missing token then stops the pod from starting.
- **Sidecar:** the helper gets the license from the Secret, not from VoidLLM: a key entered in the UI does not reach it. It keeps a copy of the key in force in its data directory and uses that copy when the Secret no longer holds one, see [Removing a license](../../docs/pii-ner.md#removing-a-license). Without a license the pod is ready and requests that need PII protection are refused. With a license VoidLLM is not ready until the helper has its model.
- **Sidecar resources:** `pii.ner.sidecar.resources`, by default a request of 500m CPU and 1 Gi and a limit of 2 CPUs and 2 Gi on top of VoidLLM. The CPU limit sets how many requests are worked on in parallel. The GLiNER model needs more.
- **Sidecar on a GPU:** set `pii.ner.sidecar.device: cuda`, `pii.ner.model: gliner-multi-pii-v1` (the default model is quantized and cannot run on a GPU), `pii.ner.sidecar.image` to an image you built from [Dockerfile.gpu](../../examples/ner-service/Dockerfile.gpu), request the card in `pii.ner.sidecar.resources` (for example `limits: {nvidia.com/gpu: 1}`, memory 4Gi) and, if your cluster needs it, `pii.ner.sidecar.runtimeClassName`. The image you build on has to be 1.0.0 or later (1.0.0-alpha.8 for pre-releases). Raise `pii.ner.timeout` to `5s` or more: the default of 2s is too short for several long texts at once. `sidecar.extraEnv` cannot override the device, model, token or socket the chart sets. A sidecar takes one card for every VoidLLM pod, so on Kubernetes a central helper (`mode: remote`) is usually the better fit for a GPU. See [GPU](../../docs/pii-ner.md#gpu).
- **Sidecar data:** `/data` of the helper is an `emptyDir` (limit `pii.ner.sidecar.dataSizeLimit`, 4Gi) unless `pii.ner.sidecar.persistence.enabled` is set; then only one replica is possible and an upgrade stops the old pod before it starts the new one (`maxSurge: 0`), so VoidLLM is briefly unavailable.
- **Sidecar stop:** a longer `terminationGracePeriodSeconds` does not help the helper. It gives running requests 10 seconds and a model that is still loading 10 seconds, whatever the pod allows, and a new helper waits at most 40 seconds for the old one to release the data directory.
- **Remote:** run the helper yourself, for example with [this example](../../examples/ner-service/README.md). With `networkPolicy.enabled`, list the helper pods in `networkPolicy.egress.ner.to` (or allow them in `networkPolicy.extraEgress`). The chart refuses to render without either when the URL has another port than 443, or names a private address, a `.svc` or `.cluster.local` host or a name without a dot (the check on the name is skipped once `networkPolicy.egress.https.except` differs from its default). Any other host name that resolves to a private address needs one of the two as well; the chart cannot see that, and the helper stays unreachable without it.
- Keep the version of the helper equal to the version of VoidLLM, also when you override `image.tag` (`pii.ner.sidecar.image.tag`). The `-ner` and helper images of an alpha pre-release are linux/amd64 only.

### NetworkPolicy

Off by default. Egress is limited to DNS, the in-cluster PostgreSQL and Redis, external database CIDRs, and HTTPS (443) to public addresses. In-cluster model servers (vLLM, Ollama) need an entry in `networkPolicy.extraEgress`.

```yaml
networkPolicy:
  enabled: true
  ingress:
    proxy:
      from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: ingress-nginx
    metrics:
      from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: monitoring
  egress:
    postgresCIDRs: ["10.20.0.0/24"]
  extraEgress:
    - to:
        - podSelector:
            matchLabels:
              app: vllm
      ports:
        - port: 8000
```

An empty `from` list allows any source on that port.

Notes:

- `/metrics` is served on every listener. With a separate admin port, `ingress.metrics.from` opens the proxy and the admin listener completely to that selector, because a NetworkPolicy cannot filter by path. Restrict it to the Prometheus pods (namespaceSelector plus podSelector).
- DNS defaults to kube-dns in `kube-system`. For NodeLocal DNSCache add `egress.dns.extraTo: [{ipBlock: {cidr: 169.254.20.10/32}}]`. On OpenShift use `egress.dns.namespace: openshift-dns`, `egress.dns.podLabels: {dns.operator.openshift.io/daemonset-dns: default}` and `egress.dns.ports: [53, 5353]`.
- The HTTPS rule excludes private, link-local, CGNAT and loopback IPv4 ranges. The generated rules are IPv4 only; add IPv6 destinations (`::/0`) through `extraEgress` on dual-stack clusters.

### Pod security

The pod meets the Pod Security `restricted` profile (non-root, `RuntimeDefault` seccomp, no privilege escalation, all capabilities dropped, read-only root filesystem, no service account token). The user and group stay at UID/GID 1000 so existing SQLite volumes remain writable. For a fresh install you can switch to the image's own user (101/102, verify against your image) by changing `podSecurityContext` and `securityContext` together. Do not change it on an existing volume.

Other options: `image.digest` (wins over the tag), `postgresql.sslmode`, `tmpSizeLimit`, `podDisruptionBudget`, `topologySpreadConstraints`, `priorityClassName`, `startupProbe`.

### With Istio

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

## Persistence

SQLite data is stored in a PersistentVolumeClaim by default. When using PostgreSQL, persistence can be disabled:

```yaml
persistence:
  enabled: false
```

## Upgrade notes

The chart now fails to render when `replicaCount > 1` or `autoscaling.enabled` is set without Redis (`redis.enabled` or `config.redis.url`), because limits and budgets would be enforced per pod. Enable Redis (Enterprise license) or set `allowPerInstanceLimits: true` to keep the previous behaviour.

The schema migration hook Job is now deleted after a failure as well, so its pod and secret environment do not linger. Use your log collection to capture its output.

The SQLite PersistentVolumeClaim (rendered whenever `persistence.enabled` and the driver is sqlite, even with `postgresql.enabled`) and the chart-managed Secret now carry `helm.sh/resource-policy: keep`, so they also survive `helm uninstall`. When you switch to `secrets.existingSecret` and the chart-managed Secret already exists in the cluster, the chart keeps rendering it so Helm does not delete the original encryption key. Remove it by hand once the keys are stored in your own Secret (encrypted upstream keys depend on `VOIDLLM_ENCRYPTION_KEY`). Under `helm template` no cluster lookup happens, so the Secret is not rendered there.

The ConfigMap now quotes string values, `redis.enabled` renders valid YAML, and an external Redis URL moved from the ConfigMap into the Secret.

## Links

- [GitHub](https://github.com/voidmind-io/voidllm)
- [Documentation](https://github.com/voidmind-io/voidllm/tree/main/docs)
- [Website](https://voidllm.ai)
- [Blog](https://voidllm.ai/blog)
