---
title: "Twelve small flags for cost and observability"
description: "Pricing coverage, cost per request, tool-call analytics, observe-only rate limits, webhook headers and more, each behind its own flag, off by default."
date: 2026-12-04
author: team
category: article
tags: [observability, configuration, feature-flags]
docs:
  - title: Pricing coverage
    href: /docs/features/usage-valuation/#pricing-coverage
  - title: Cost per request
    href: /docs/features/usage-valuation/#cost_request_insights-flag
  - title: Tool calls
    href: /docs/features/analytics-experience/#tool-calls
  - title: Observe-only rate policies
    href: /docs/features/rate-limits/#observe-only-policies
  - title: Evaluation monitors
    href: /docs/features/evaluation-monitors/
  - title: Tools a request offered, and review queues
    href: /docs/features/query-language/#tools-a-request-offered-and-review-queues
  - title: Send your own headers
    href: /docs/features/alerting/#send-your-own-headers
  - title: The service every signal names
    href: /docs/features/observability/#the-service-every-signal-names
draft: false
---

This post collects twelve small additions to cost reporting and observability. Each has its own feature flag and each is off by default, so you turn on only the ones you use. Three more need no flag of their own.

## The twelve flags

| Flag | What it adds | Requires | Edition |
| --- | --- | --- | --- |
| `pricing_coverage` | `gateway_pricing_coverage_total` counts every answered model call as `complete`, `partial`, `inconsistent` or `unavailable`; the usage query groups by `pricing_status`. The reported cost never changes | `usage_valuation` | Community |
| `cost_request_insights` | The median, p95, p99, largest and mean known cost of one request, and the most expensive requests, each opening its trace | `usage_valuation` | Community |
| `cost_price_source_label` | The `price_source` label (`catalog`, `price_book`, `price_book_override`) on `gateway_cost_usd_total` | `usage_valuation` | Community |
| `inference_request_metrics` | `gateway_inference_requests_total` and a duration histogram by provider, model, `streaming` and `outcome` (`ok`, `error`, `canceled`) | nothing | Community |
| `tool_call_analytics` | **Usage → Tools**: per tool the calls, failed calls, error rate and average latency, from the stored tool spans | `trace_explorer` | Community |
| `query_tool_fields` | Query fields `tools.available` and `tools.called` | `trace_query`, `span_store` | Community |
| `rate_limit_observe_mode` | A rate policy with `mode: observe` counts and never refuses | `rate_limits` | Community |
| `alert_webhook_headers` | Up to 10 headers of your own on a webhook alert channel; a secret one only by environment variable name | `alert_channels` | Community |
| `trace_latency_monitors` | Monitor type `trace_latency`: the average duration of the traces matching a query | `evaluation_monitors`, `span_store` | Enterprise |
| `quality_kpi_cards` | Requests, average duration, error rate and cost in the Quality tab beside the period just before | `evaluation_metrics`, `usage_analytics` | Enterprise |
| `query_review_queue` | Query field `review.queue`, the traces of a review queue's items | `trace_query`, `evals` | Enterprise |
| `alias_evaluator_usage` | The model editor lists the evaluators judging through an alias, and its delete warns | `evaluators` | Enterprise |

## Try a rate limit before enforcing it

An observed policy takes its slot in the same counter as an enforced one, and admits the request past the limit:

```yaml
features:
  rate_limits: true
  model_rate_limits: true
  rate_limit_observe_mode: true

rate_policies:
  - id: chat-hour-trial
    subject: model
    subject_id: chat-default
    requests_per_window: 600
    window: 1h
    mode: observe
```

The requests it would have limited show in the policy status (`would_limit`, `would_limit_15m`), in `gateway_rate_limit_would_limit_total`, on the request span and as the `rate_limit_would_limit` alert event. Setting `mode: enforce` later keeps the counter and its history.

## Find requests that offered tools and called none

With `query_tool_fields`, the request span counts the tools offered and the tool calls of the answer:

```text
tools.available>0 tools.called:0
```

## Without a flag of their own

- **Customer dimensions.** With `customer_portal` on, the structured usage query groups usage, cost and evaluation results by `customer_org`, `customer_team` and `customer_member`.
- **Monitors that count traces.** A `span_query` monitor with `counts: traces` counts the traces whose summary matches, with the new field `trace.tokens`.
- **OTLP resource.** Every exported log, span and metric carries `service.version`, and `deployment.environment.name` when `telemetry.otlp.deployment_environment` is set. `OTEL_RESOURCE_ATTRIBUTES` overrides both.

Every flag here is off by default. Eight are Community and four are Enterprise, as the table says.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
