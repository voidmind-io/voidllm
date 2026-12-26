---
title: "Versioning and Stability"
description: "What VoidLLM keeps stable from 1.0, what it does not, and which version gets fixes"
section: root
order: 4
---
# Versioning and Stability

From 1.0 VoidLLM follows semantic versioning: changes that break the proxy API (`/v1`), the admin API (`/api/v1`), `voidllm.yaml` or the Helm values come only in a new major version. Anything replaced is announced at least one minor version before. Features marked as beta (PII filter, name detection, detection service) are excluded until they leave beta. Security fixes may break something if there is no other way, and the release notes say so. Fixes arrive in the latest release.

## What Counts as Breaking

This applies to documented behaviour.

| Area | Breaking, so only in a new major version |
|---|---|
| Proxy API (`/v1`) | An endpoint, or a documented way to send the key, is removed. A request that worked is refused. A response field, header, status or error code that VoidLLM itself sets is removed, renamed or changes its meaning. |
| Admin API (`/api/v1`, including the MCP endpoints) | An endpoint, field or built-in MCP tool is removed or renamed, or changes its type or meaning. A new field becomes required. A role loses a permission it needs for a documented task. |
| `voidllm.yaml` | A key is removed or renamed, or a value changes its meaning. A file that loaded no longer loads. A default changes so that an unchanged file behaves differently. |
| Helm chart values | A value is removed or renamed, or changes its meaning. The same values no longer render, or the upgrade needs a manual step. |
| Metrics (`/metrics`) | A `voidllm_` metric or one of its labels is removed or renamed, or changes its type or unit. |

New endpoints, fields, keys, values, metrics, labels and error codes can come in a minor release. Write clients so that they ignore fields they do not know.

What a model provider accepts and returns is up to the provider. VoidLLM forwards it.

## Database

A newer release migrates the database when it starts. You can skip versions, and the [upgrade guide](deployment/upgrading.md) lists any manual step. Downgrades are not supported: to return to an older version, restore the [backup](deployment/database.md#backup) you took before the upgrade. The table layout is not an interface; use the admin API.

## Not Covered

- **Beta features**, until they leave beta:
  - the [PII filter](security/pii.md), with its settings, policies, API endpoints, statistics and data protection report (JSON and CSV)
  - [name detection](security/pii.md#model-detection-ner-beta), with its settings, models and images
  - the [detection service](pii-ner.md#as-a-service-of-its-own), including its `/v1/detect` API
- **The web UI**, including the CSV and JSON files it builds in the browser. To automate, use the admin API.
- **Undocumented behaviour**, for example the wording of error messages and log lines, and undocumented endpoints or fields.
- **Urgent security fixes**, as described above.

## Before Something Is Removed

Anything replaced is announced at least one minor version before the release that removes it, in the [changelog](../CHANGELOG.md), in the release notes and in the documentation of the part concerned. The removal itself comes only in a new major version, except for the cases listed above.

## Which Version Gets Fixes

Fixes arrive in the latest release, including security fixes, free for everyone. There are no backports to older versions. See the [security policy](../SECURITY.md#supported-versions).
