---
title: "Application spans over OTLP and a public trace API"
description: "Your application sends its OpenTelemetry spans to the gateway, which joins them with its own into one trace, and a team key reads traces and results back."
date: 2026-12-04
author: team
category: article
tags: [observability, evals]
docs:
  - title: Application spans over OTLP
    href: /docs/features/otlp-ingest/
  - title: Public trace, evaluation and evaluator API
    href: /docs/features/public-trace-api/
  - title: Retention of results
    href: /docs/features/public-trace-api/#retention-of-results
  - title: A link back to the console on every span
    href: /docs/features/observability/#a-link-back-to-the-console-on-every-span
  - title: "OTLP ingest: application spans on each span engine"
    href: /docs/performance/otlp-ingest/
draft: false
---

The gateway stores its own spans for every request: routing, provider attempts, cache, guardrails, tools. Your application knows the other half: which agent ran, which tool it called, which model call the answer came from. With `otlp_ingest`, the application sends its OpenTelemetry spans to the gateway and both halves become one trace. With `public_trace_api`, a key of the team reads that trace back from code.

## Send spans

Nothing gateway-specific is installed. Any OpenTelemetry SDK exports with the standard OTLP/HTTP exporter and a key of the team that holds only the scope `traces:write`:

```bash
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=https://gateway.example.com/v1/traces
export OTEL_EXPORTER_OTLP_TRACES_HEADERS="Authorization=Bearer <key with traces:write>"
export OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf   # or http/json
```

GenAI and OpenInference spans become spans of kind `app` with a sub-kind such as agent, llm, tool or retrieval. When the application calls the gateway from inside its model span, the request carries that span's `traceparent`, and the gateway's request sits under it in the trace view.

Three things to know:

- **Content.** Messages never become attributes. They are stored, encrypted, only when the team's capture policy has the purpose `app_spans`. Judges and code evaluators read them only when the policy also has `evaluation`, and then from a view masked by the team's local guardrails.
- **Cost.** A model span the gateway did not serve carries its declared cost, or a price-book estimate, and counts in trace and session totals. A call the gateway served counts once, from the ledger.
- **Instrumentation issues** are stored per span and found with `issue:<code>` in the query language.

An upload is bounded to 4 MiB, 1,000 spans and 64 traces, with 8 uploads at once per replica, by default. Measured on one machine, a 100-span upload takes about 16 ms at the median on PostgreSQL and about 62 ms on the analytics store; the [performance page](https://m7gtw.com/docs/performance/otlp-ingest/) has the method.

## Read traces and results from code

```bash
curl -sS "https://gateway.example.com/v1/traces?scope=spans&from=-15m&q=span.kind:provider_attempt&limit=100" \
  -H "Authorization: Bearer <key with traces:read>"
```

A key reaches its own team only. `GET /v1/traces` pages traces or spans by query with a cursor, `GET /v1/evaluations` reads results, and `PUT /v1/evaluators/{name}` with `POST /v1/evaluators/{name}/publish` keeps evaluators as code from CI. The scopes are `traces:read`, `evaluations:read`, `evaluators:read` and `evaluators:write`. The Python, TypeScript and Go clients carry the same calls. The same flag also opens a team's review queues and comments to keys.

## Two smaller additions

- With `evaluation_result_retention`, evaluation results and dataset runs older than the metadata retention window are purged in bounded batches. Human annotations, the results of annotated or retained traces, and datasets are kept.
- With `telemetry.otlp.console_url` set, every exported span carries `gateway.console.url`, a link to that span in the console's trace view.

## Turn it on

```yaml
features:
  usage_analytics: true
  span_store: true
  otlp_ingest: true
  public_trace_api: true
```

All three flags are off by default. `otlp_ingest` and `public_trace_api` belong to the Community edition and require `span_store`. `evaluation_result_retention` belongs to the Enterprise edition and requires `metadata_retention` and `evals`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
