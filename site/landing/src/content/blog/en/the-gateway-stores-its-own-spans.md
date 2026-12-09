---
title: "The gateway stores its own spans"
description: "With span_store on, each request becomes a trace of typed spans kept in PostgreSQL or in the analytics store, written off the request path."
date: 2026-12-04
author: team
category: article
tags: [observability, configuration, feature-flags]
docs:
  - title: Traces and the span store
    href: /docs/features/traces/
  - title: Where spans are stored
    href: /docs/features/traces/#where-spans-are-stored
  - title: Span store engines, measured
    href: /docs/benchmarks/span-store-engines/
  - title: Analytics store
    href: /docs/features/analytics-store/
  - title: Observability
    href: /docs/features/observability/
draft: false
---

The request log says what a request cost and how it ended. It does not say what happened in between. With `span_store` on, each request becomes a trace of typed spans kept next to the request log: the request, the routing decision, every provider attempt with its timing and the cost of its charge line, cache lookups, guardrail checks, MCP tools and the gateway's own helper calls.

## Turn it on

```yaml
features:
  usage_analytics: true
  span_store: true
spans:
  sample_rate: 1.0
  keep_always: [error, fallback, guardrail_flagged, evaluated]
  retention_days: 14
  caller_trace: join
```

Spans start when the flag is turned on; nothing is backfilled. Each request writes 3 to 5 span rows, more with retries, guardrails and tools.

The request path does one non-blocking send to a bounded queue after the answer. A writer samples by trace, values each span from the charge lines the request already wrote, and writes in batches. A full queue drops and counts, never waits. With the flag off nothing is collected.

`caller_trace: join` continues the W3C trace ID the caller sent. `link` gives the gateway its own trace ID and keeps the caller's as a span link, on the stored span and on the exported OTLP span.

## Two engines

`spans.engine` chooses where spans are written and read: `database` (PostgreSQL) or `analytics_store` (ClickHouse). Unset, it is derived at startup: the analytics store when the `analytics_store` block is configured, otherwise the database.

The [measured comparison](https://m7gtw.com/docs/benchmarks/span-store-engines/) records the trade. At 1.1 to 1.4 thousand requests per second, the analytics store engine removed about a quarter of PostgreSQL's WAL records per request and stored spans in about a seventh of the disk. In exchange, a trace opens in about 10 ms at a million spans, against about 0.5 ms on PostgreSQL, and spans written while ClickHouse is down are dropped and counted. Requests are never affected. The request log, the ledger, keys and authorization stay in PostgreSQL with either engine.

With the database engine, the `analytics_store_spans` flag copies spans to the analytics store for a longer retention (90 days by default), and a trace the database's retention dropped is read from that copy.

## What a span carries

- **Identity.** Every stored span carries the request's key, principal, team and, with `organizations` on, the organization; exported OTLP spans carry `gateway.key.id`, `gateway.principal`, `gateway.team.id` and `gateway.organization.id`; log lines carry the same. None of them is a metric label.
- **The attempt, explained.** Provider attempts carry the generation parameters the client sent, `ttfb_ms` on the answered attempt, `fallback_reason` and `retry` on later ones, and the price entry that valued the send. Events record `attempt_failed`, `retry`, `fallback`, `target_skipped`, `refused` and `quota_refused`.
- **MCP calls.** A tool call or a tool listing is a request log row (`mcp_tools_call`, `mcp_tools_list`), so its journey and trace open from the console.

`gateway_tokens_total` also gains `cache_write` and `reasoning` series.

## Read a trace

```text
GET /api/v1/admin/traces/{trace_id}
GET /api/v1/admin/requests/{id}/trace
GET /api/v1/admin/span-store
```

The console opens a trace drawer from the request log and the request journey. When a trace has no spans, the read says why: `spans_expired`, `spans_sampled_out` or `trace_not_found`.

`span_store` is off by default, is a Community flag, and requires `usage_analytics` and PostgreSQL. `analytics_store_spans` is Community too and requires `span_store` and the `analytics_store` block.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
