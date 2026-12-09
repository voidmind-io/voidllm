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
    - "203.0.113.10"        # the exact address of your reverse proxy
    - "10.42.0.0/24"        # or a narrow range holding only the proxies
  proxy_header: X-Forwarded-For   # default
```

Entries are IP addresses, CIDR ranges, or the keywords `private` (10.0.0.0/8, 172.16.0.0/12,
192.168.0.0/16, fc00::/7), `loopback` and `linklocal`. Invalid entries (including IPv6 zones such as
`fe80::1%eth0`) stop VoidLLM at startup with an error naming the entry, and `proxy_header` must be a
valid HTTP header name. With `trusted_proxies` empty (the default) the header is ignored and the
TCP peer address is used. The Helm chart leaves it empty; set it to the pod CIDR of your ingress
controller.

When the connection comes from a trusted proxy, VoidLLM reads the header from the right and skips
every address that falls inside a trusted entry. The rightmost address that is not trusted is the
client; when every address in the header is trusted, the leftmost valid entry is used instead.
Entries a client prepends on the left are not used as long as the client itself is outside the trusted
entries. Addresses are normalised, so different spellings of one IPv6 address count as one client.

**Clients inside a trusted range cannot be told apart from proxies.** A real client whose address
lies in a trusted range is skipped like a proxy, and the next entry to its left, which that client
controls, is used instead. The login throttle then no longer limits that client. Therefore:

- List only the exact proxy addresses or the narrowest CIDR that covers them. A CIDR must cover only the ingress controller pods or nodes (for example a dedicated node pool), never the whole pod network, because workload pods in that range could reach VoidLLM directly and set their own header.
- Use `private` only when no clients connect from private ranges (office LAN, VPN, other pods) and
  VoidLLM is reachable only through the proxy. Behind a Kubernetes ClusterIP, any pod can reach
  VoidLLM directly, so `private` is not a safe choice there.
- Make sure clients cannot reach VoidLLM without passing through the proxy.

- **Nginx:** the examples above already set `X-Forwarded-For` with `$proxy_add_x_forwarded_for`.
- **Caddy:** `reverse_proxy` sets `X-Forwarded-For` by default.
- **Traefik:** sets `X-Forwarded-For` by default.

Only list proxies you control. Anything inside a listed range can send any `X-Forwarded-For` value
and fake its address.

## Important Notes

- **Streaming:** Ensure your reverse proxy does not buffer responses. SSE streaming requires `proxy_buffering off` (Nginx) or equivalent.
- **Timeouts:** Set upstream timeouts high enough for LLM responses (60s+). Short timeouts will kill streaming responses.
- **WebSocket:** Not required. VoidLLM uses HTTP POST for all proxy and MCP requests.
- **TLS:** Terminate TLS at the reverse proxy or ingress level. VoidLLM supports TLS on the admin port (`server.admin.tls`) but not on the proxy port.
