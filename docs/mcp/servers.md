---
title: "MCP Server Setup"
description: "Register external MCP servers with access control and auth"
section: mcp
order: 2
---
# MCP Server Setup

Register external MCP servers to proxy tool calls through VoidLLM with access control, auth management, and usage tracking.

## Registration

Three ways to register MCP servers:

### YAML Config

```yaml
mcp_servers:
  - name: AWS Knowledge
    alias: aws
    url: https://knowledge-mcp.global.api.aws
    auth_type: none

  - name: Internal Tools
    alias: tools
    url: https://internal-mcp.company.com
    auth_type: bearer
    auth_token: ${MCP_TOOLS_TOKEN}
```

YAML servers are synced to the database at startup. Changes require a restart.

### Admin API

```bash
curl -X POST https://voidllm.example.com/api/v1/mcp-servers \
  -H "Authorization: Bearer vl_uk_..." \
  -H "Content-Type: application/json" \
  -d '{
    "name": "GitHub MCP",
    "alias": "github",
    "url": "https://mcp.github.com/sse",
    "auth_type": "bearer",
    "auth_token": "ghp_..."
  }'
```

API-created servers are stored in the database and can be managed without restarts.

### Admin UI

Navigate to MCP Servers in the sidebar. Click "Add Server", fill in name, alias, URL, and auth type. The UI also supports testing connectivity, managing tool blocklists, and toggling Code Mode per server.

## Scope

Servers can be registered at three levels:

| Scope | Visible to | Created by |
|---|---|---|
| **Global** | All orgs (with access grant) | system_admin |
| **Org** | Members of that org | org_admin |
| **Team** | Members of that team | team_admin |

Org-scoped and team-scoped servers are automatically accessible to their scope. Global servers require explicit access grants.

### Listing servers

`GET /api/v1/orgs/{org_id}/mcp-servers` returns the active global and org servers and your own active personal servers. Add `?view=manage` for the list used to manage servers:

| Scope | Active servers | Inactive servers |
|---|---|---|
| Global | every member of the org | system_admin |
| Org | every member of the org | org_admin and system_admin |
| Team | members of the team, org_admin and system_admin | team_admin of the team, org_admin and system_admin |
| Personal | the owner | the owner |

For a team server only your role in that team counts. A user key that is bound to a team lists and reads the servers of that team only, not of your other teams; org_admin and system_admin keep their full view. Team keys and service account keys get the same list with and without the parameter. Any other value of `view` is rejected with 400. The view only affects what is listed: it does not change which servers can be used or changed. `GET /api/v1/mcp-servers?view=manage` (system_admin) lists active and inactive global servers.

`GET /api/v1/mcp-servers/{id}` returns an active global server to every member. The members of a team can read its active servers and their tool lists (with a key bound to a team, only that team's); inactive team servers need the team admin of that team or an org admin.

The tool list (`GET /api/v1/mcp-servers/{id}/tools`) of a global server is returned only to callers who may use the server: the organization must have granted access, and team and key restrictions apply. Without access the answer is 403 and the upstream server is not contacted. System admins and the built-in server need no grant. For an inactive server the tool list never contacts the upstream server: it returns what is already cached, which may be an empty list. Refresh and connection test still contact it.

### Personal servers

Every member can also add a server only for themselves (`POST /api/v1/me/mcp-servers`, auth type none, bearer, header or `oauth_user`). A personal server is private from the other members of the org: it is not listed for them, they cannot call it, and it never appears in access grants. An org admin can switch the creation of new personal servers off with `mcp_personal_servers_enabled` on the org; servers that already exist keep working.

Org admins and system admins can see that a personal server exists (alias, name, owner) and delete it, for example when a member leaves. They cannot read its URL or credentials or call it through the API. A personal server is removed automatically when its owner is removed from the org or deleted, and when the org is deleted. Administrators are trusted parties: because admins can issue keys for users, an admin could act as a user, which is the same trust model as the rest of the admin API.

### Team keys and team service accounts

A team key or a service account of a team has limited rights on the servers of its own team:

| Allowed | Refused with 403 |
|---|---|
| Read the servers, their tool lists and blocklist (see below for sign-in per user) | Delete, activate or deactivate a server |
| Change `name`, `code_mode_enabled` and `protocol_version` | Change `alias`, `url`, `auth_type`, `auth_header`, `auth_token`, `oauth_token_url`, `oauth_client_id`, `oauth_client_secret`, `oauth_scopes` or `oauth_client_registration` |
| Block a tool | Unblock a tool |
| Refresh the tool list (see below) and test the connection | Run OAuth discovery again |

A `PATCH` that sets one of the refused fields is refused, also with the current value, and then nothing is changed. A field sent as `null` counts as not sent, and unknown fields are ignored, as for every caller. Send only the fields you want to change. These keys receive the server URL reduced to scheme, host and port. For everything else use the user key of a team admin or an org-level service account.

Servers with sign-in per user (`auth_type: oauth_user`) list and refresh tools with the account of the calling user. Team keys and service accounts have no user: for them a refresh answers 409 `oauth_connection_required`, and so does the tool list of an active server of this kind. The connection test answers 200 with `success: false`, because there is no user to test with.

### Deleting servers

Deleting a server, by itself or together with something else, deactivates it, clears its stored token and OAuth client secret, and removes its user connections, pending sign-ins, client registrations and cached tools. It cannot be restored.

| Deleted | Servers removed with it |
|---|---|
| Organization | Its org, team and personal servers |
| Team | The team's servers |
| User | The user's personal servers |
| Org membership | The member's personal servers in that org |

Global servers are never removed this way. With audit logging enabled, each server removed with something else gets its own `delete` entry that names what was removed with it, by id.

## Access Control

Global MCP servers are **closed by default** - organizations must explicitly grant access.

### Granting Access (UI)

1. Go to Organization -> MCP Servers tab
2. Toggle access for each global server
3. Save

### Granting Access (API)

```bash
curl -X PUT https://voidllm.example.com/api/v1/orgs/{org_id}/mcp-access \
  -H "Authorization: Bearer vl_uk_..." \
  -H "Content-Type: application/json" \
  -d '{"servers": ["server-uuid-1", "server-uuid-2"]}'
```

Team-level restrictions work the same way - teams can only restrict within what the org allows, never expand.

System admins bypass access checks entirely.

## Auth Types

| Type | Header sent to upstream | Config |
|---|---|---|
| `none` | No auth header | `auth_type: none` |
| `bearer` | `Authorization: Bearer <token>` | `auth_type: bearer`, `auth_token: <token>` |
| `header` | Custom header + value | `auth_type: header`, `auth_header: X-API-Key`, `auth_token: <key>` |
| `oauth_user` | `Authorization: Bearer <the caller's own token>` | `auth_type: oauth_user` (each user signs in, see below) |

Auth tokens are encrypted at rest with AES-256-GCM.

Stored credentials are bound to their destination. The auth token is bound to the server URL. The OAuth client secret is bound to the server URL and the token URL. When one of these changes, the credential bound to it is removed unless the same update supplies a new value. Switching the auth type away from `bearer`/`header` removes the auth token, and switching away from `oauth` removes the client secret. Credentials are always written together with their destination. A `PATCH` that sets `auth_token` must also send `url`, and one that sets `oauth_client_secret` must also send `url` and `oauth_token_url` (an empty `oauth_token_url` means discovery); otherwise the request is rejected with 400. The credential is bound to exactly the submitted values. API clients that rotate credentials must therefore include the current destination in the request. `auth_token` is only accepted for `bearer` and `header` servers, and `oauth_client_secret` only for `oauth` servers. An OAuth token URL must use HTTPS, including when switching a server to `oauth`.

The server response reports `has_auth_token` and `has_oauth_client_secret` (never the values), so you can see whether a credential is stored.

A server URL can carry a credential, so `url`, `oauth_token_url`, `oauth_issuer` and `oauth_resource` are returned in full only to callers who may modify the address of the server: a system admin for global servers, an org admin for org servers, a team admin of the team for team servers, and the owner for personal servers. Everyone else, team keys and team service accounts included, receives scheme, host and port. Logs and audit entries carry only those too.

Do not put credentials into the URL of a server with `auth_type: oauth_user`: the sign-in address handed to a user who connects to it contains the server's resource identifier, which is its URL. Use the auth token field (`auth_type: bearer` or `header`) for a static credential, on any server.

OAuth requests to the authorization server never follow redirects. When `oauth_token_url` is empty, the token endpoint is discovered from the server's `/.well-known/oauth-authorization-server` document, and discovery is only attempted for an https server URL, and the discovered endpoint is only accepted when it has the same origin (scheme, host and port) as the server URL. Redirects are not followed, so an authorization server that answers with a redirect must be configured with its final endpoint. If your authorization server is on another host, set `oauth_token_url` explicitly.

### Per-user sign-in (`oauth_user`)

Servers that publish OAuth metadata (for example a hosted MCP server that signs users in with their own account) can be added with `auth_type: oauth_user`. VoidLLM stores no shared credential for such a server: every user connects their own account, VoidLLM keeps that user's tokens encrypted, and each request to the server carries the token of the user who made it. A user who has not connected gets a clear error (HTTP 401 with JSON-RPC error `-32005`, naming the path `POST /api/v1/mcp-servers/{id}/oauth/connect`) and never falls back to another user's token.

Requirements and rules:

- `server.public_url` must be set (https). The redirect URI is `<public_url>/api/v1/mcp/oauth/callback`; for an authorization server that does not return the `iss` parameter it is `<public_url>/api/v1/mcp/oauth/callback/<issuer-key>` (a short hash of the issuer), so a response of another authorization server cannot arrive on it. `oauth-check` and `discover` report the `redirect_uri` to register for a manual client. Without it, creating or switching to `oauth_user` is refused with 400 `public_url_required`.
- Personal servers can use `oauth_user` on every license. On org, team and global servers it needs a Pro license (403 `feature_unavailable` otherwise).
- When the server is created, VoidLLM discovers its authorization server: the protected resource metadata (RFC 9728, from the `WWW-Authenticate` challenge or `/.well-known/oauth-protected-resource`), then the authorization server metadata (RFC 8414, with an OpenID Connect fallback). The `resource` of the metadata must equal the server URL exactly (RFC 9728 section 3.3). A separate authorization server is accepted only when the resource metadata lists it. Only https is used, redirects are not followed and responses are size capped. `POST /api/v1/mcp-servers/{id}/oauth/discover` runs discovery again; `POST /api/v1/mcp-servers/oauth-check` shows what would be found for a URL without storing anything.
- How VoidLLM identifies itself: a client id (and optional secret) an administrator entered as `oauth_client_id` / `oauth_client_secret` always wins (`manual`). Otherwise the server's `oauth_client_registration` decides: `auto` (the default) uses the client ID metadata document served at `<public_url>/oauth/client-metadata.json` (`cimd`) when the authorization server supports it, returns the `iss` parameter (the document is one fixed client and only `iss` protects it against mix-up) and the document is publicly reachable, and otherwise dynamic client registration (`dcr`) when the server offers a registration endpoint. `cimd` and `dcr` force one of the two and fail when the authorization server does not offer it. Without any usable way the server cannot be created. Changing `oauth_client_registration` on an existing server runs discovery again (sending the value it already has does nothing). Discovery stores what it finds. A change of the server URL, issuer, token endpoint, client id, resource or auth type disconnects the users (their stored tokens are removed); a change of only the authorization endpoint or revocation endpoint does not. A saved dynamic registration is reused only while the server stays on dynamic registration with the same client and redirect URI; switching from `dcr` to `cimd` deletes the saved registration, and switching back registers a new client. A client secret from a previous client is removed when the metadata document becomes the client. The request fails with 409 `server_changed` if the server was reconfigured while discovery ran. A sign-in on a server that uses the client metadata document is refused with 409 `oauth_not_ready` ("client registration changed, run discovery again") when the document URL no longer matches the stored client id (also with a forced `cimd`), or, in `auto` mode, when the document is no longer public. A dynamically registered client keeps working as long as its registration is intact, even if the authorization server stops advertising registration. See [Internal instances](#internal-instances).
- The sign-in uses the authorization code flow with PKCE (S256) and the RFC 8707 `resource` parameter. When a sign-in starts, the whole transaction (issuer, endpoints, client, resource, redirect URI, scopes) is pinned; the code is exchanged only with those values and only while the server still has them (`server_changed` otherwise). The `iss` parameter is checked by exact comparison before anything else in the response, error responses included. The authorization state is single use, valid for 10 minutes, and the callback only works in the browser that started the sign-in (an independent random cookie value).
- `POST /api/v1/mcp-servers/{id}/oauth/connect` returns the `authorization_url` to open; the callback redirects to `<public_url>/mcp-servers?oauth=connected` or `?oauth=error&code=<code>` and never carries tokens or provider messages. `GET` and `DELETE /api/v1/mcp-servers/{id}/oauth/connection` report and remove the caller's connection (the tokens are revoked at the authorization server where it offers a revocation endpoint). `GET /api/v1/me/mcp-connections` lists the caller's connections.
- Who may connect and check their own account: for an org server every user of the org; for a global server a user whose organization, team and key grants allow the server; for a team server the current members of the team (with a browser session or a user key that is not bound to a team) and org admins. A user key that is bound to a team can do this only for the servers of that team, unless it belongs to an org admin. System admins may do this for every shared server. Team keys and service account keys have no user and cannot connect. Everyone else receives 404. The callback checks the access again, so a user who was removed from the team while signing in, or whose server was deactivated meanwhile, gets `?oauth=error&code=server_unavailable` and no token is stored.
- A user who has a connection can always disconnect it (`DELETE .../oauth/connection`), also after losing access to the server and with a user key bound to another team: it only removes the user's own credential. The tokens are revoked as on any disconnect. A personal server is for its owner only.
- Connecting an account does not change which keys reach a server. A team server is called, through the MCP proxy or Code Mode, only with a key that is bound to that team, so a user who connected in the browser needs such a key to use it.
- When a user is removed from a team, the user keys bound to the team are revoked and the stored token of a team server can no longer be used. The token itself stays stored, and listed in `GET /api/v1/me/mcp-connections`, until the team, the server, the user or the org membership is removed; it becomes usable again if the user rejoins the team. The user can remove it by disconnecting. The same holds for a global server whose access grant was withdrawn.
- Tokens are refreshed 30 seconds before they expire, and once when the server rejects one. With several VoidLLM instances on one database, a lease in the database lets one instance at a time call the token endpoint; the others wait for its result. A refresh the authorization server refuses marks the connection `refresh_failed`; the user connects again.
- Tokens are bound to the server's URL, issuer, token endpoint, client id and resource, and to the auth type `oauth_user`. Changing any of them removes the stored tokens; changing only the authorization endpoint or the revocation endpoint does not. Deleting a server, a team (for its servers) or a user, or ending an org membership, removes them too.
- Tool lists of such servers differ per user. They are fetched with the user's own token, cached per user in memory, and never written to the shared tool cache or the database. Health checks probe the server without a credential; a `401` with a Bearer challenge counts as reachable. Output schemas that Code Mode infers from tool results are never recorded for these servers.
- Disconnecting drops the access token from memory on the instance that handled it at once; other instances may keep using their cached copy for up to a minute. The public callback is limited per client address, and `oauth-check` and `discover` once every 5 seconds per key.
- With `settings.mcp.allow_private_urls` enabled (an operator opt-in), discovery and the token requests may reach private addresses.

### Internal instances

With a client ID metadata document the authorization server fetches `<public_url>/oauth/client-metadata.json` itself, so it must be able to reach that URL from the internet. A VoidLLM that is only reachable inside a network (split DNS, private address) cannot be verified that way; the sign-in ends on an error page of the authorization server. Dynamic registration does not have this problem: VoidLLM sends the client metadata in the registration request, so no inbound access is needed.

VoidLLM decides whether the document is public by resolving the host of its URL. The rule is conservative: the document counts as public only when every address the host resolves to is a globally routable unicast address. Loopback, private (RFC 1918, ULA), link-local, shared (CGNAT, 100.64.0.0/10), documentation (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24, 2001:db8::/32), benchmarking (198.18.0.0/15), the IPv6 ranges 2001:2::/48 and 3fff::/20, multicast, unspecified and reserved (240.0.0.0/4) addresses, including their IPv4-mapped forms, make it not public, and so does a host that does not resolve. A split-horizon name that resolves to a public address from VoidLLM's own resolver counts as public even if the authorization server cannot reach it; use `dcr` there. The check never delays startup; it runs when a server is created or discovered and is cached for a minute. In `auto` mode a non-public document makes VoidLLM use dynamic registration. If the authorization server supports only client ID metadata documents, the request is refused with a message that names the options below.

Options for an internal instance:

- Use dynamic registration: set `oauth_client_registration` to `dcr` (or leave `auto`, which picks it for a non-public document).
- Host the document on a public URL and set `server.oauth_client_metadata_url` (or `VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL`). Copy what VoidLLM serves at `<public_url>/oauth/client-metadata.json`, which carries this URL as `client_id`, to that location without changing it, and make sure it is served as JSON over https. VoidLLM then uses this URL as the client id, and the reachability check applies to its host.
- Register a client by hand and enter it as `oauth_client_id` (and `oauth_client_secret`). Register the `redirect_uri` that `oauth-check` reports.

`server.public_url` can be set with `VOIDLLM_SERVER_PUBLIC_URL`, which is handy for container deployments. `POST /api/v1/mcp-servers/oauth-check` returns the chosen `client_mode`, `client_metadata_public` and, where the choice needs an explanation, `client_mode_reason`; it accepts an optional `oauth_client_registration` and `oauth_client_id` to preview what saving would do (a client id wins), and answers 400 `oauth_client_required` with an explanation when no mode applies; that error carries `details.issuer` and `details.redirect_uri`, the redirect URI to register for a client entered by hand.

## Protocol Version

VoidLLM auto-detects which MCP specification revision each upstream server speaks: it tries a modern `server/discover` request first and falls back to a legacy `initialize` handshake when the server doesn't understand it. This happens once per server (the result is cached for as long as the process runs) and needs no configuration.

`protocol_version` exists for the rare case where that auto-detection guesses wrong for a specific upstream. Setting it pins the server to a single revision and skips the probe entirely:

```yaml
mcp_servers:
  - name: Internal Tools
    alias: tools
    url: https://internal-mcp.company.com
    auth_type: bearer
    auth_token: ${MCP_TOOLS_TOKEN}
    protocol_version: "2025-11-25"  # only set this if auto-detection misidentifies this server
```

Or via the Admin API:

```bash
curl -X PATCH https://voidllm.example.com/api/v1/mcp-servers/{id} \
  -H "Authorization: Bearer vl_uk_..." \
  -H "Content-Type: application/json" \
  -d '{"protocol_version": "2025-11-25"}'
```

Leave it unset, or set it to `auto` (the default either way), for every normal setup. Valid values are `auto` or one of the specification revisions in the table below. The list comes from one place in the code, so the YAML configuration, the Admin API, and the Admin UI always accept the same values.

<a id="supported-protocol-versions"></a>

| Revision | Notes |
|---|---|
| `2026-07-28` | Stateless core: no initialize handshake, per-request metadata |
| `2025-11-25` | Initialize handshake, tasks and URL-mode elicitation |
| `2025-06-18` | Initialize handshake, `MCP-Protocol-Version` header, OAuth resource server model |
| `2025-03-26` | Streamable HTTP, the oldest revision VoidLLM understands |

`GET /api/v1/mcp-servers/protocol-versions` (any authenticated user) returns the same list as `supported_protocol_versions`, newest first.

## Tool Blocklist

Admins can block specific tools per server. The blocklist applies to Code Mode only: blocked tools are hidden from it and cannot be called from it. It does not apply to the MCP proxy (`/api/v1/mcp/{alias}`), which still lists and calls them.

Manage via UI (MCP Servers -> expand server -> toggle tools) or API:

```bash
# Block a tool
curl -X POST https://voidllm.example.com/api/v1/mcp-servers/{id}/blocklist \
  -H "Authorization: Bearer vl_uk_..." \
  -d '{"tool_name": "dangerous_tool"}'

# Unblock
curl -X DELETE "https://voidllm.example.com/api/v1/mcp-servers/{id}/blocklist?tool_name=dangerous_tool" \
  -H "Authorization: Bearer vl_uk_..."
```

## Configuration Options

```yaml
settings:
  mcp:
    call_timeout: 30s           # timeout per proxied tool call
    stream_idle_timeout: 120s   # idle timeout for the streaming proxy path (default: 120s)
    stream_max_bytes: 104857600 # byte ceiling for the streaming proxy path (default: 100 MiB; 0 = unbounded)
    allow_private_urls: false   # block MCP servers on localhost/private IPs
```

### Reaching internal MCP servers

By default VoidLLM refuses MCP servers on loopback, private and link-local
addresses. Name the internal destinations you want to allow in
`settings.network.allowed_private_hosts` (an IP address, a CIDR range, a host
name, or `.domain` for all subdomains):

```yaml
settings:
  network:
    # Homelab: one server on the local network
    allowed_private_hosts: ["192.168.178.55"]
    # Corporate: every host under one domain plus one range
    # allowed_private_hosts: [".corp.internal", "10.20.0.0/16"]
```

This also applies to OAuth discovery and token requests of these servers. The
cloud metadata address can never be allowed. When several users can add MCP
servers, use this list instead of `allow_private_urls: true`, which turns the
protection off for every address. See the
[Configuration Reference](../configuration.md#internal-destinations-allowed_private_hosts).

See [Configuration Reference](../configuration.md#mcp) for the full option list, including `allowed_origins` and `health`.

### Long-lived streams (`subscriptions/listen`)

The proxy path (`/api/v1/mcp/:alias`) streams responses through without buffering, so a `subscriptions/listen` response can stay open for as long as the upstream and caller both want it to. Two independent things can still end it early:

- **`stream_idle_timeout`** ends the stream if the upstream goes completely silent for that long. A healthy stream that keeps sending data (including periodic SSE keep-alive comments) never trips it.
- **`stream_max_bytes`** ends the stream once it has carried that many bytes in total, regardless of how it is paced. Default 100 MiB; set to `0` to disable for upstreams you trust with genuinely unbounded streams.

Neither of these is the usual reason a `subscriptions/listen` stream gets cut short in practice: **`server.proxy.write_timeout`** (120s by default) is. It is an absolute per-connection deadline that fasthttp never refreshes on a successful flush, so it ends even a perfectly healthy stream once it elapses. `0` is not a way around this: VoidLLM has no way to configure an unlimited write timeout, and a bare `write_timeout: 0` fails to parse at startup (see [Configuration Reference](../configuration.md#write-timeout-and-long-lived-streams) for why). If you run `subscriptions/listen` in production, raise `server.proxy.write_timeout` to an explicit duration comfortably longer than your longest expected stream instead, e.g. `1h`; there is no separate `server.admin.write_timeout` setting; the same guide covers the dual-port clamp (the effective deadline never exceeds 120s there regardless of this value) and what raising it means for unauthenticated routes sharing the same port. A stream itself still ends gracefully a few seconds before whatever write timeout is actually in effect, and a client that wants to keep listening simply opens a new `subscriptions/listen` request. VoidLLM logs a startup warning whenever the MCP gateway is active and the effective write timeout on whichever port serves it is finite at all, not only when it is left at the 120s default. Raising `write_timeout` to a longer explicit duration still triggers the same warning, since a `subscriptions/listen` stream still cannot outlive whatever value ends up configured, however large.

## Client Config Snippets

The MCP Servers page includes a copy button that generates the exact JSON config for your IDE. Click the chevron on any server to see the config snippet.

## Known Limitations

- **SSE transport not supported** - MCP servers using the deprecated SSE protocol (pre 2025-03-26 spec) are auto-detected and deactivated. Use Streamable HTTP instead.
- **Per-user OAuth needs a public URL** - servers with `auth_type: oauth_user` need `server.public_url` (https) to be set, and on org, team and global servers a Pro license. See [Per-user sign-in](#per-user-sign-in-oauth_user).
