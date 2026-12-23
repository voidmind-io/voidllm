---
title: "OpenTelemetry"
description: "Distributed tracing with Jaeger, Tempo, or Datadog"
section: enterprise
order: 4
---
# OpenTelemetry Tracing

Export distributed traces to Jaeger, Grafana Tempo, Datadog, or any OTLP-compatible backend. Requires an Enterprise license.

## Enable

```yaml
settings:
  otel:
    enabled: true
    endpoint: "tempo:4317"        # OTLP gRPC endpoint
    insecure: true                # set to false for TLS
    sample_rate: 1.0              # 1.0 = trace every request
```

## What's Traced

| Span | Description |
|---|---|
| `proxy.handle` | Root span covering the entire proxy request lifecycle |
| `proxy.upstream` | Child span measuring time-to-first-byte from the LLM provider |
| `pii.filter` | Child span of `proxy.handle` covering the [PII filter](../security/pii.md) of a request |

Attributes include: model name, provider, status code, token counts, duration, and request ID.

## PII filter span

`pii.filter` appears on a request to which the [PII filter](../security/pii.md) applies, once per request however many deployments and fallback models are tried. It covers chat, `/v1/messages` and `/v1/responses`; the Playground preview has no span. Its duration is the time spent pseudonymizing the request body, checking it when the request is refused over its content, or compiling the policy when that fails.

| Attribute | Type | Meaning |
|---|---|---|
| `pii.result` | string | `masked` (at least one value replaced), `clean` (nothing to replace) or `refused` |
| `pii.error_code` | string | Only when refused: the error code of the API, such as `pii_policy`, `pii_detector_unavailable`, `pii_detector_license_required` (name detection as its own service without an Enterprise license of VoidLLM or of the helper), `attachments_not_anonymizable` or `token_input_not_anonymizable` |
| `pii.policy_level` | string | The most specific level of the policy: `global`, `org` or `team` |
| `pii.replacements.<type>` | int | Replaced values by type in the last request built for a deployment the filter applies to, the same count the statistics use, repeats included: `name`, `org`, `location`, `email`, `phone`, `iban`, `credit_card`, `tax_id`, `ip_address`, `national_id`, `custom`, `other`. Not set when refused |
| `pii.name_recognition.ran` | bool | Whether model based name recognition was asked |
| `pii.name_recognition.duration_ms` | float | Only when it ran |
| `pii.name_recognition.cache` | string | Only when it ran and had text to check: `hit` (every text came from the cache) or `miss` |

A field that is dropped before forwarding (`drop_params`, provider translation) is not counted. If a model without the filter answers after that, the statistics count nothing for the request, while the span still describes the last filtered attempt. A refusal sets the span status to error with the error code as description. If the filter itself crashes, the status is `pii_filter_failed` and there is no `pii.result`. A refused span does not mean the request failed: a fallback to a private model may still have answered it.

The span carries no value, pseudonym, field name, term, model output or other text of the request. With tracing off, or for a request that is not sampled, nothing is collected.

## Trace Propagation

Trace context (`traceparent` header) is propagated to upstream providers for end-to-end distributed tracing. If your LLM provider supports OpenTelemetry, you get a complete trace from client -> VoidLLM -> provider.

## Log Correlation

When tracing is active, every log line automatically includes `trace_id` and `span_id`. This makes it easy to find related logs for a specific trace in tools like Grafana Loki or Elasticsearch.

Example log entry:
```json
{
  "time": "2026-04-01T12:00:00Z",
  "level": "INFO",
  "msg": "proxy request",
  "trace_id": "abc123...",
  "span_id": "def456...",
  "model": "gpt-4o",
  "status": 200
}
```

## Sample Rate

For high-traffic deployments, reduce the sample rate to control tracing volume:

```yaml
settings:
  otel:
    sample_rate: 0.1    # trace 10% of requests
```

A sample rate of 1.0 traces every request. 0.1 traces 10%. 0.0 disables tracing while keeping the configuration in place.

## Backend Setup Examples

### Grafana Tempo

```yaml
settings:
  otel:
    enabled: true
    endpoint: "tempo:4317"
    insecure: true
```

### Jaeger

```yaml
settings:
  otel:
    enabled: true
    endpoint: "jaeger:4317"
    insecure: true
```

### Datadog

```yaml
settings:
  otel:
    enabled: true
    endpoint: "datadog-agent:4317"
    insecure: true
```

Datadog requires the OTLP ingest to be enabled on the Datadog Agent.
