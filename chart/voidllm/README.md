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
- **Sub-500us overhead** - Go + Fiber, in-memory auth and model resolution
- **Built-in admin UI** - embedded in the binary, no separate deployment
- **RBAC** - org/team/user/key hierarchy with rate limits and token budgets
- **Load balancing** - round-robin, least-latency, weighted, priority with automatic failover
- **MCP Gateway** - proxy external MCP servers with scoped access control
- **Zero-knowledge** - never stores prompt or response content

## Configuration

See [values.yaml](values.yaml) for all configuration options.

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

## Links

- [GitHub](https://github.com/voidmind-io/voidllm)
- [Documentation](https://github.com/voidmind-io/voidllm/tree/main/docs)
- [Website](https://voidllm.ai)
- [Blog](https://voidllm.ai/blog)
