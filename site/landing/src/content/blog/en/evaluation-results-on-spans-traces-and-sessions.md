---
title: "Evaluation results on spans, traces and sessions"
description: "Every score now names what it judged and whether it passed, feedback joins requests by your own ID, and each judge call is a labelled trace of its own."
date: 2026-12-04
author: team
category: article
tags: [evals, observability, feature-flags]
docs:
  - title: Evaluation results
    href: /docs/features/evaluation-results/
  - title: Feedback keys
    href: /docs/features/evaluation-results/#feedback-keys
  - title: The origin of a request
    href: /docs/features/evaluation-tracing/#the-origin-of-a-request
  - title: Judge traces
    href: /docs/features/evaluation-tracing/#judge-traces
  - title: The session Playground
    href: /docs/features/evaluation-tracing/#the-session-playground
  - title: Send with your console session
    href: /docs/features/playground/#send-with-your-console-session
draft: false
---

A score used to be a number with a name. With `evaluation_results`, every result records what it judged: a span, a trace, a session, an experiment item or a run. With `evaluation_tracing`, the judge's own model calls become traffic you can filter, price and open.

## What a result holds

Each result has a scope with its `trace_id`, `span_id`, `request_id` or `session_id`, and an assessment: `pass`, `fail` or `none`. The assessment comes from the evaluator's pass criteria, from the API or from a reviewer.

```json
{"data_type": "numeric", "min": 0, "max": 1, "pass": {"op": "gte", "value": 0.7}}
```

A result also has a status. A judge that fails, is refused or finds the capture expired leaves an `error` or `skipped` result with its reason, and only `ok` results are counted. Edits keep every earlier value and are audited. Judge reasoning is stored encrypted and shown only to people who may read content.

Results show on request log rows, in the trace drawer, in the request journey and on the session. Over OTLP each one is a child span of the judged span.

## Feedback by your own ID

Your application can send results with `POST /v1/scores`, aimed at a span, a trace, a request or a session. When the ID you have is your own (a ticket, an order), send it on the requests:

```bash
curl -s https://gateway.example.com/v1/chat/completions \
  -H "Authorization: Bearer $GATEWAY_KEY" -H "X-Gateway-Feedback-Key: INC-2026/42" \
  -d '{"model":"chat-default","messages":[{"role":"user","content":"My order is late"}]}'
```

Later, a score with `"join_key": "INC-2026/42"` attaches to every request of your team that carried the header, the 100 newest. The key is stored on the request log row and the request span. It is never a usage tag, a metric label or an analytics dimension.

## Judge calls as their own traffic

With `evaluation_tracing`, every request log row has an `origin`: `app`, `evaluation`, `experiment`, `playground`, `helper`, `shadow` or `replay` (a stored request an operator sent again, with the `request_replay` flag). The gateway decides it from its own call path. No header or body field a client sends is read for it.

The origin is a filter on the request log, Usage and Cost, and Cost shows evaluation, experiment and playground spend as their own lines. A `helper` call, one the gateway makes for its own features, also names its kind, such as `guardrail` or `summary`, and its parent request.

Each judge run is a trace: a root `judge` span, the judge's request and attempts under it, and a link to the judged span and back. The judged trace's totals do not change. A result carries its judge trace, judge request and judge cost from the ledger, retries included.

The console Playground can also send with your console session instead of a typed key. Those requests run as you, in a team you may use, with origin `playground`, and are billed to that team.

Both flags are off by default and belong to the Enterprise edition. `evaluation_results` requires `evals` and `storage.provider_encryption_key_env`; `span_store` is recommended, so results attach to the exact span. `evaluation_tracing` requires `evaluation_results`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
