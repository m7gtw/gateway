---
title: "Evaluators with scopes, versions and code"
description: "An evaluator now says where it runs on live traffic, keeps every save as a version, and can be a JavaScript function instead of a model judge."
date: 2026-12-04
author: team
category: article
tags: [evals, observability, feature-flags]
docs:
  - title: Evaluators
    href: /docs/features/evaluators/
  - title: Scopes and when a run happens
    href: /docs/features/evaluators/#scopes-and-when-a-run-happens
  - title: Code evaluators
    href: /docs/features/evaluators/#code-evaluators
  - title: The template library
    href: /docs/features/evaluators/#the-template-library
  - title: Run on chosen traffic
    href: /docs/features/evaluators/#run-on-chosen-traffic
draft: false
---

An evaluator in m7gtw judges the traffic the gateway already carries. With the `evaluators` flag, each one owns where it runs: a scope, a filter, a sample rate and a status. With `code_evaluators`, it can also be your own JavaScript.

## Scope, filter and sampling

The scope is one span, a whole trace or a whole session. A trace evaluator runs after the trace has gone 3 minutes without a new span (`evaluation.trace_idle`), a session evaluator after 30 minutes (`evaluation.session_idle`). The trace detail shows the wait as **Pending · up to N min**.

The filter is written in the [query language](https://m7gtw.com/docs/features/query-language/) of the Traces screen. Sampling is a keyed hash of the target, so every replica picks the same traces. The status is draft, active, paused or disabled.

```json
{
  "team_id": "platform", "name": "goal", "judge_model": "chat-judge",
  "scope": "trace", "filter": "tag.env:prod", "sample_rate": 0.25,
  "max_daily_cost_usd": "2.00",
  "prompt": "Did the assistant complete what the user asked?\nFirst request: {{input}}\nLast answer: {{output}}",
  "output": {"data_type": "boolean", "pass": {"op": "eq", "value": 1}}
}
```

Send it to `POST /api/v1/admin/evals/evaluators` and it is saved as a draft at version 1. `GET …/preview` answers how many traces matched in 24 hours and 7 days and what a week of judging costs. `POST …/publish` makes it active.

## Versions and cost

Every save is a version. Live traffic runs the published one. Two versions compare as a line diff, with results, pass rate, errors, judge cost and tokens for each, and **Restore** writes an old spec as a new version.

The editor's test pane runs a draft on real traffic and stores nothing. A daily cost ceiling (`max_daily_cost_usd`) skips runs and pauses the evaluator when it is reached. A backfill over past traffic is an explicit, capped action with a dry run.

## Code evaluators

A code evaluator defines `function evaluate(data)`. It calls no model and costs nothing.

```js
function evaluate(data) {
  // a trace evaluator: data.spans are the trace's spans
  const errors = data.spans.filter((s) => s.status === "error").length;
  return { value: errors, assessment: errors ? "fail" : "pass", reasoning: errors + " error spans" };
}
```

It runs in a sandbox with no host operation and a fresh instance per run. The default limits are 500 ms, an 8 MiB heap and a 16 KiB source. A run that passes a limit is an error result such as `code_timeout`.

The same flag adds two more things:

- A template library of more than 60 judges, decision models, code and rules in nine categories.
- Runs on traffic you choose: **Evaluate selection** on the Traces screen, **Evaluate** on a trace, or a run over a query from the evaluator's **Runs** tab.

Evaluators can also be declared in the configuration file (`evaluation.evaluators`). This needs only `evaluators`, and `code_evaluators` as well for a declared code evaluator. The console shows a declared evaluator and offers no edit.

Both flags are off by default and belong to the Enterprise edition. `evaluators` requires `evaluation_tracing`, `trace_query`, `span_store` and `eval_capture`. `code_evaluators` requires `evaluators`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
