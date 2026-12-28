---
title: "Troubleshooting"
description: "Common issues and solutions for VoidLLM"
section: root
order: 3
---
# Troubleshooting

## Startup Issues

### "admin key must be at least 32 characters"
Your `VOIDLLM_ADMIN_KEY` is too short. Generate one:
```bash
export VOIDLLM_ADMIN_KEY=$(openssl rand -base64 32)
```

### "VOIDLLM_ADMIN_KEY is set but database already has keys, ignoring"
This is normal on subsequent starts. The admin key is only used on first boot to create the bootstrap user. After that, it's ignored.

### "VOIDLLM_ENCRYPTION_KEY" missing
The encryption key is required for all deployments. It encrypts upstream API keys in the database:
```bash
export VOIDLLM_ENCRYPTION_KEY=$(openssl rand -base64 32)
```

### Can't find bootstrap credentials
VoidLLM prints credentials to stderr on first start only (container logs include stderr). Check container logs:
```bash
docker logs voidllm 2>&1 | grep "BOOTSTRAP"
kubectl logs deploy/voidllm | grep "BOOTSTRAP"
```

If you missed them, delete the database and restart to re-bootstrap.

## Proxy Issues

### 401 Unauthorized
- API key is wrong, expired, or revoked
- Check key format: must start with `vl_uk_`, `vl_tk_`, `vl_sa_`, or `vl_sk_`
- Session keys (`vl_sk_`) expire after 24 hours

### 404 Model not found
- The model name or alias doesn't exist in VoidLLM
- Check available models: `GET /api/v1/models` or the UI Models page
- If using aliases, make sure the alias is configured for the caller's org/team

### 502 Upstream unavailable
- The upstream LLM provider is unreachable
- Check the model's `base_url` in configuration
- Test connectivity: the model's health status on the Models page
- If using load balancing, check individual deployment health

### 429 Rate limit exceeded
- The caller has exceeded their rate limit (RPM/RPD, tokens per minute), token budget or cost budget; the error code (`rate_limit_exceeded`, `tpm_limit_exceeded`, `token_limit_exceeded`, `cost_limit_exceeded`) says which
- `tpm_limit_exceeded` clears at the next full minute (`Retry-After` says in how many seconds); tokens served from a prompt cache are not counted, and one large request can overshoot the limit before the next one is rejected
- `GET /api/v1/budgets/status` shows how much of each budget is used and when it resets
- Check limits on the org, team, user, and key level
- Most-restrictive-wins: the tightest limit anywhere in the hierarchy applies
- The user-level limit is set on the caller's org membership (`PATCH /api/v1/orgs/{org_id}/members/{membership_id}`) and applies across every API key that user owns in that org, even if each individual key has a higher or no limit
- Only org admins and system admins can set org-, team-, and user-level limits; key-level limits can also only be set by org admins and system admins (a `team_admin` can never set or raise limits on any key, even one scoped to their own team) — an org-level service account key may set limits on other keys but never on its own key or another key of the same service account

### Streaming responses cut off
- Look in the VoidLLM log for the warning `stream timeout exceeded, aborting upstream connection`. If it is there, the stream duration limit cut the stream. The limit in effect was the model's `timeout` if one is set, otherwise `server.proxy.max_stream_duration` (default 5m, at most 1h). A small model timeout applies even if the global value is large. The additional limit of Playground requests logs the same warning.
- `server.proxy.write_timeout` can cut a running stream without that warning. Both limits must be long enough, raising one does not raise the other, and with the defaults the write deadline is the shorter one.
- Do not rely on the upstream's logs: when the stream duration limit is reached, VoidLLM cancels the request, so the provider may record only a cancelled client or nothing, and it looks as if the model had failed. See [Time limits of streaming responses](configuration.md#time-limits-of-streaming-responses).
- Reverse proxy may be buffering responses - set `proxy_buffering off` in Nginx

## MCP Issues

### "access denied to MCP server"
Global MCP servers are closed by default. An org admin must grant access:
- UI: Organization -> MCP Servers tab -> toggle access
- API: `PUT /api/v1/orgs/{org_id}/mcp-access`

System admins bypass access checks.

### MCP tools not showing in Code Mode
- The server may not have `code_mode_enabled: true`
- Tools may not be cached yet - click "Refresh Tools" on the MCP Servers page
- Check if tools are blocked via the per-tool blocklist

### "server uses deprecated SSE transport"
VoidLLM does not support the pre-2025-03-26 SSE MCP transport. The upstream server needs to support Streamable HTTP (the current MCP spec).

## UI Issues

### Can't log in
- Check email and password (case-sensitive)
- Session keys expire after 24 hours - you may need to log in again
- If SSO is enabled, use the "Sign in with SSO" button instead

### Missing features in UI
- Some features require an Enterprise license (SSO, audit logs, OTel)
- Check System -> License for your current plan
- The UI shows upgrade prompts for locked features

## Database Issues

### SQLite "database is locked"
- Only one VoidLLM instance can write to SQLite at a time
- For multi-instance deployments, use PostgreSQL
- Check that no other process is accessing the database file

### PostgreSQL connection errors
- Verify DSN format: `postgres://user:pass@host:5432/dbname?sslmode=require`
- Check network connectivity between VoidLLM and PostgreSQL
- Verify credentials and database permissions

## Performance

### High latency
- Check the `/metrics` endpoint for proxy latency percentiles
- Without the PII filter VoidLLM adds under 2 ms - if latency is much higher, the upstream provider is slow. With the filter, see [Performance](security/pii.md#performance)
- Check circuit breaker status on the Models page - a tripped breaker adds retry latency

### High memory usage
- Check for large request/response bodies (VoidLLM buffers bodies in memory during proxying)
- If using Code Mode, reduce `pool_size` to limit WASM runtime memory

## Logging

### How do I enable debug logs?
Set the log level in `voidllm.yaml`:
```yaml
logging:
  level: debug
```
Debug also records the source file and line of each log call and is noticeably more verbose - switch back to `info` in production. LLM prompts, responses, and detected PII values never appear in logs at any level, including debug - by design, not configuration. Note that error messages returned by configured upstream services (for example an MCP server's error text) can appear in logs.

## Getting Help

- [GitHub Issues](https://github.com/voidmind-io/voidllm/issues) - bug reports and feature requests
- [Security](mailto:security@voidmind.io) - vulnerability reports
- [Contact](mailto:hello@voidmind.io) - general inquiries
