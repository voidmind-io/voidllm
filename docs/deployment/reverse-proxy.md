---
title: "Reverse Proxy"
description: "Configure Nginx, Caddy, or Traefik in front of VoidLLM"
section: deployment
order: 3
---
# Reverse Proxy Configuration

VoidLLM works behind any reverse proxy (Nginx, Traefik, Caddy, K8s Ingress).

## Nginx

```nginx
location /v1/ {
    proxy_pass http://voidllm:8080;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_buffering off;              # Required for SSE streaming
}

location / {
    proxy_pass http://voidllm:8080;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_buffering off;
}
```

## Caddy

```
voidllm.example.com {
    reverse_proxy voidllm:8080
}
```

Caddy handles TLS automatically via Let's Encrypt.

## Traefik

```yaml
http:
  routers:
    voidllm:
      rule: "Host(`voidllm.example.com`)"
      service: voidllm
      tls:
        certResolver: letsencrypt
  services:
    voidllm:
      loadBalancer:
        servers:
          - url: "http://voidllm:8080"
```

## Client IP and trusted proxies

By default VoidLLM uses the address of the TCP connection as the client address. Behind a reverse
proxy that is the proxy itself, so all users share one address: the login throttle (10 attempts per
minute per address) counts them together and the audit log records the proxy address. Tell VoidLLM
which proxies to believe:

```yaml
server:
  trusted_proxies:
    - private               # 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, fc00::/7
    # - "203.0.113.10"      # a single address
    # - "198.51.100.0/24"   # a CIDR range
  proxy_header: X-Forwarded-For   # default
```

Entries are IP addresses, CIDR ranges, or the keywords `private`, `loopback` and `linklocal`.
Invalid entries stop VoidLLM at startup with an error naming the entry. With `trusted_proxies`
empty (the default) the header is ignored. The Helm chart presets `private`.

When the connection comes from a trusted proxy, VoidLLM reads the header from the right and skips
trusted hops; the first address that is not a trusted proxy is the client. Entries a client adds on
the left of the header are never used.

- **Nginx:** the examples above already set `X-Forwarded-For` with `$proxy_add_x_forwarded_for`.
- **Caddy:** `reverse_proxy` sets `X-Forwarded-For` by default.
- **Traefik:** sets `X-Forwarded-For` by default.

Only list proxies you control. If a listed range also contains machines that clients or other
tenants can reach VoidLLM from directly, those machines can send any `X-Forwarded-For` value and
fake their address, which defeats the login throttle for them.

## Important Notes

- **Streaming:** Ensure your reverse proxy does not buffer responses. SSE streaming requires `proxy_buffering off` (Nginx) or equivalent.
- **Timeouts:** Set upstream timeouts high enough for LLM responses (60s+). Short timeouts will kill streaming responses.
- **WebSocket:** Not required. VoidLLM uses HTTP POST for all proxy and MCP requests.
- **TLS:** Terminate TLS at the reverse proxy or ingress level. VoidLLM supports TLS on the admin port (`server.admin.tls`) but not on the proxy port.
