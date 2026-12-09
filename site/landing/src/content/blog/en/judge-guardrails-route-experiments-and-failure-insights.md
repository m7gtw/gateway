---
title: "Judge guardrails, route experiments and failure insights"
description: "An evaluator can now block a request, score the two sides of a canary and roll it back, and Usage → Insights shows what you paid for nothing."
date: 2026-12-04
author: team
category: article
tags: [evals, routing, observability, feature-flags]
docs:
  - title: Judge guardrails
    href: /docs/features/judge-guardrails/
  - title: What a judge guardrail adds to a request
    href: /docs/performance/judge-guardrails/
  - title: Route experiments
    href: /docs/features/route-experiments/
  - title: Guarded rollback
    href: /docs/features/route-experiments/#guarded-rollback
  - title: Wasted spend and failure insights
    href: /docs/features/failure-insights/
  - title: Evaluators
    href: /docs/features/evaluators/
draft: false
---

Evaluators score traffic after it happened. Three new flags put those scores to work: an evaluator that decides on the request path, an evaluator that compares the two sides of a canary, and a screen that adds up failed and wasted spend.

## An evaluator as a guardrail

With `judge_guardrails`, a guardrail's provider type can be `judge`: the gateway asks a published evaluator of the team about the request (input) or the answer (output) and acts on its verdict. It suits rules a pattern cannot express, such as "does this answer promise a refund?".

```yaml
guardrails:
  - id: no-refund-promises
    name: No refund promises
    mode: monitor            # monitor first; block when you trust it
    models: [support-chat]
    stages: [output]
    provider:
      type: judge
      evaluator: ev_6a1f0c2b9d3e4f5a6b7c8d9e
      max_tokens: 64
      max_input_chars: 8000
      timeout: 3s
      on_error: block
```

A fail at input is refused with `400 guardrail_blocked` and the provider is never called. In monitor mode nothing changes and the outcome is recorded as `would_block`. When the judge cannot answer, `on_error` decides. Each decision is written as an evaluation result.

Every check is a model call. In our measurement the gateway itself added about 5 ms at the median to a guarded request; the judge model's own latency comes on top and is the larger part.

## Score the two sides of a canary

A canary alias already splits traffic between a stable and a canary side. With `route_experiments`, an experiment reports for each side the team's traces, the evaluator's pass rate, errors, tokens, cost per trace and p95 duration, and the lift.

```text
POST /api/v1/admin/route-experiments

{
  "team_id": "support",
  "name": "New model on support-chat",
  "alias": "support-chat",
  "evaluator_id": "ev_6a1f0c2b9d3e4f5a6b7c8d9e",
  "min_samples": 50,
  "max_drop": 10,
  "guarded_rollback": true
}
```

With guarded rollback, the gateway sets the canary to 0 percent when its pass rate falls more than `max_drop` points below stable. The alias is shared, so the operator lists the teams whose verdict may roll it back in `canary.auto_rollback.evaluation_teams`. Guarded rollback also needs `canary_auto_rollback` and `routing_versions`. Promotion stays a human action.

## What you paid for nothing

With `failure_insights`, **Usage → Insights** answers two reads over a time range, both from the valuation ledger and the stored spans, with no model call:

- **Wasted spend** adds up three kinds that never count an amount twice: earlier sends of retried requests, failed requests, and answers that failed an evaluation.
- **Failure insights** groups failed provider sends, tool calls and gateway errors, each group with counts, first and last seen, evidence traces and a triage status.

```text
GET /api/v1/admin/insights/wasted-spend?from=&to=&team=
```

Each failure group has **Copy fix prompt**, a prompt for a coding agent built from the group's recorded facts and never from request or answer content.

## Flags and editions

All three flags are off by default. `judge_guardrails` (requires `guardrails` and `evaluators`) and `route_experiments` (requires `canary_routing`, `evaluators` and `span_store`) are Enterprise. `failure_insights` (requires `usage_valuation` and `span_store`) is Community.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
