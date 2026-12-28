---
title: "License Activation"
description: "Activate, verify, and manage VoidLLM Enterprise licenses"
section: enterprise
order: 1
---
# License Activation

VoidLLM Enterprise features are gated by a license key - a signed JWT (Ed25519). The same binary serves all tiers. Enterprise features are simply unlocked when a valid license is present.

## Software License and License Key

The license key described on this page is separate from the license of the source code. The source is under the [Apache License 2.0](https://github.com/voidmind-io/voidllm/blob/main/LICENSE), except for the files under the [VoidLLM Enterprise License](https://github.com/voidmind-io/voidllm/blob/main/LICENSE-ENTERPRISE). You may run VoidLLM, also in production, as published by VoidMind or with changes to files that are not under the Enterprise License, without a license key and with the features VoidMind makes available without one. You may also offer VoidLLM with these features to others as a hosted service. Using the features and limits that need a license key in production requires a Pro or Enterprise subscription, a trial or another written agreement with VoidMind. Production use of those features is also covered while VoidLLM still accepts a license key that was issued to you, see section 3 of the license. Offering those features and limits to others as a hosted or managed service needs the written agreement of VoidMind. Copies of VoidLLM that you pass on must hold the Enterprise files unmodified and must not have those features unlocked. This also applies to keys issued before the source was under these two licenses; nothing changes in how they work.

## Obtain a License

Purchase a Pro or Enterprise subscription at [voidllm.ai](https://voidllm.ai/#pricing). You'll receive a license key - a signed JWT that encodes your plan, features, and limits. Prices: Pro €99/month, Enterprise €399/month, Enterprise Plus from about €1,000/month billed annually (contact us). To evaluate first, see [30-day trial](#30-day-trial).

## Activate

Three ways to provide the license:

**Environment variable (recommended for Docker/K8s):**

```bash
export VOIDLLM_LICENSE="eyJhbGciOiJFZERTQSIs..."
```

**Config file:**

```yaml
settings:
  license: ${VOIDLLM_LICENSE}
```

**License file:**

```yaml
settings:
  license_file: /etc/voidllm/license.jwt
```

In Kubernetes, store the license in a Secret via the Helm chart:

```bash
helm install voidllm voidllm/voidllm \
  --set secrets.license="eyJhbGciOiJFZERTQSIs..."
```

## Verification

The license is verified locally at startup - no network call required. VoidLLM also performs a daily background heartbeat to `license.voidllm.ai` to check subscription status (renewal, cancellation, payment issues). If the heartbeat fails (e.g., air-gapped deployment), VoidLLM continues operating with the last known license state.

The heartbeat takes a new key from the license server and persists it to the database when:

- the license is close to expiry (< 7 days) and the new key expires later, or
- the same license was issued again with another plan, other features or other limits, also when features were removed, and its expiry is not earlier.

This means container restarts don't require re-supplying the license after the initial activation.

A key stored in the database, entered in the UI or renewed by the heartbeat, wins over the configured one (`VOIDLLM_LICENSE`, `settings.license` or `settings.license_file`). The exception is a paid key in the configuration that was issued after a stored trial: it replaces the trial in the database at startup. When there is no usable stored key at startup, a valid configured key is used. A stored trial that has ended is also replaced by a valid paid key from the configuration while VoidLLM runs, usually within a minute or so.

A failed heartbeat (network error, unreadable answer, HTTP 408, 429 or 5xx) is retried after 1 minute, 5 minutes, 15 minutes, 1 hour and then hourly, each with a little random delay. Other HTTP 4xx answers are retried hourly. After an answer, the next heartbeat follows 24 hours later. A failed heartbeat never changes the license in use.

## Several instances

Instances that share a database share the license. A key activated in the UI on one instance, a renewal and the end of a trial reach the others at once when Redis is connected, and within a minute otherwise. The Redis message only says that something changed; the key is never sent through Redis. If the database cannot be read, or holds no usable key, an instance keeps the license it has.

The instances also share the time of the next heartbeat, so normally only one of them calls the license server, also while retrying.

During a rolling upgrade, instances that still run an older version can write an older key back to the database, so check the license page after the upgrade is complete.

The license applies to feature checks as soon as an instance has taken it over. Audit logs, OpenTelemetry, SSO and Redis are still started only at startup, on every instance.

If the license is invalid or expired and no other key takes over, VoidLLM falls back to Community mode - the proxy keeps running, enterprise features are simply disabled. No downtime, no data loss. PII rules stored per organization or team [stay in force](../security/pii.md#without-the-license).

**CLI verification:**

```bash
voidllm license verify < license.jwt
```

**UI:** System -> License shows your current plan, features, and expiry date.

## What Each Plan Unlocks

| Feature | Community | Pro | Enterprise |
|---|---|---|---|
| Unlimited orgs + teams | 1 org, 3 teams | Yes | Yes |
| Usage across all organizations | | Yes | Yes |
| Cost reports | | Yes | Yes |
| Cost budgets | | Yes | Yes |
| Budget alerts | | Yes | Yes |
| Per-user sign-in on shared MCP servers (personal servers need no license) | | Yes | Yes |
| PII rules per organization and team (beta) | | Yes | Yes |
| SSO / OIDC | | | Yes |
| Cross-model fallback chains | | | Yes |
| Audit logs | | | Yes |
| OpenTelemetry | | | Yes |
| Multi-instance (Redis) | | | Yes |
| PII detection as its own service, as a sidecar or remote helper (beta) | | | Yes |

Name detection with a helper that VoidLLM starts itself is free in every edition.

## Name detection helper as its own container

The [`voidllm-ner` container](../pii-ner.md#as-a-service-of-its-own) of a sidecar or remote setup checks the license itself. Give it the same Enterprise key as VoidLLM, through `VOIDLLM_LICENSE` or `VOIDLLM_NER_LICENSE_FILE`; a key entered in the VoidLLM UI does not reach it.

- Without the license in either place, VoidLLM still starts and the UI stays reachable, and requests that need PII protection are refused (`503`, `pii_detector_license_required`).
- A license file of the helper is read again within a minute; a key in `VOIDLLM_LICENSE` needs a restart of the helper.
- After an upgrade from Pro to Enterprise, enter the new key at the helper too.
- The helper keeps a copy of the key in its data directory and uses it when the configured key is removed. To remove a license, also delete `state.json` or the volume, see [Removing a license](../pii-ner.md#removing-a-license).
- The helper sends its own daily heartbeat and appears under the license in the customer portal. It does not count as an installation.

## Long-term keys without internet access

VoidLLM can run with a license key that is valid for a long term on a host without internet access. It checks the signature and the end date of the key itself. The daily license call then fails, logs a warning and is retried, and changes nothing for a key that is still valid. You may also block `license.voidllm.ai` at the firewall, see [Network Egress](../security/network-egress.md#2-license-heartbeat).

Enter the key in any of the ways under [Activate](#activate), or under System -> License in the UI.

When no instance that shares the database can reach the license server:

- the key is not renewed automatically,
- a trial that was ended early is not noticed.

One instance that can reach it is enough for all of them.

Before the key ends, enter the new one under System -> License. A key that was entered in the UI or renewed by the heartbeat is stored in the database, and a stored paid key wins over `VOIDLLM_LICENSE`, `settings.license` and `settings.license_file` for as long as it is valid. Changing only the configuration does not replace it. In the last four days of a paid license the License page shows a notice with the end date.

A [`voidllm-ner` container](#name-detection-helper-as-its-own-container) of a sidecar or remote setup needs the new key separately.

## 30-day trial

Try the paid features for 30 days, free and without payment data.

**How to request:** as a system admin open System -> License in the UI. The License page links to the trial form on [voidllm.ai/trial](https://voidllm.ai/trial) with your instance ID prefilled. Confirm your email address, copy the key from the email, and paste it into System -> License to activate it. Most features work at once. Audit logs, OpenTelemetry, SSO and Redis are started only at startup: if one of them is configured, the License page says that a restart is needed for it.

**What is sent:** your instance sends nothing. The trial form is a page on voidllm.ai that your browser opens; it receives the email, optional company name, and consent choices you enter, plus the instance ID from the link. No prompts, responses, or usage data are included, and no payment data is collected.

**What happens after 30 days:** the key stops working. If a valid paid key is set in the configuration, VoidLLM goes back to it, usually within a minute or so. Otherwise an hourly check switches the running instance back to Community mode, and the License page shows that the license has expired. If audit logs, SSO, OpenTelemetry or Redis were enabled at startup, they stay active until you restart VoidLLM, and the page tells you so. The proxy keeps running throughout. Audit entries already recorded stay readable through the API and on the Audit Log page.

An ended trial is remembered in the database, also when it ran out while VoidLLM was stopped and its key is still stored or configured. `GET /api/v1/license` reports it as `trial_used`.

**Heartbeat:** activating a key in the UI also starts the daily license heartbeat, so you do not need to restart for it.

## Past offers

Founding Member licenses (a one-time payment for lifetime Enterprise access) are no longer offered. Existing Founding Member licenses keep working.

## Graceful Degradation

VoidLLM never stops working because of a license issue:

- **Expired license:** Falls back to Community, except that an ended trial goes back to a valid paid key from the configuration. Proxy keeps routing. Enterprise UI features show an upgrade prompt. Audit logs, SSO, OpenTelemetry and a connected Redis stay active until the next restart.
- **Invalid license:** Same as expired - Community mode.
- **Network unreachable:** Continues with last known license state. Logs a warning and retries.
- **License revoked:** A paid license keeps running until its end date and then falls back to Community. A trial ends at the next heartbeat, with the same result as an expired trial. Active requests are not interrupted.
