---
title: "Evaluation metrics, the Quality view and monitors"
description: "Evaluation results become Prometheus and OTLP metrics, a Quality tab on Usage, and monitors that alert when a pass rate falls or judge spend rises."
date: 2026-12-04
author: team
category: article
tags: [evals, observability, feature-flags]
docs:
  - title: Evaluation metrics
    href: /docs/features/evaluation-metrics/
  - title: Pass rate
    href: /docs/features/evaluation-metrics/#pass-rate
  - title: The Quality tab
    href: /docs/features/evaluation-metrics/#the-quality-tab
  - title: Evaluation monitors
    href: /docs/features/evaluation-monitors/
  - title: Monitors in YAML
    href: /docs/features/evaluation-monitors/#monitors-in-yaml
draft: false
---

Evaluation results answer whether one request was good. Two flags turn them into numbers over time: `evaluation_metrics` publishes them as metrics and adds a Quality tab, and `evaluation_monitors` watches them and alerts.

## Results as metrics

With `evaluation_metrics`, every result is counted on `/metrics` and on the OTLP metrics push, in the same series:

- `gateway_evaluations_total`, by evaluation, assessment, source, version and model
- `gateway_evaluation_score`, a histogram with buckets from 0.1 to 1.0
- `gateway_evaluation_runs_total`, by status and reason
- `gateway_evaluation_judge_cost_usd_total`
- `gateway_evaluation_pending`

The labels are bounded (`evaluation.metrics.max_evaluations` is 200 by default). The pass rate is `pass / (pass + fail)` over results with status `ok`:

```text
sum by (evaluation) (increase(gateway_evaluations_total{assessment="pass"}[1h]))
/
sum by (evaluation) (increase(gateway_evaluations_total{assessment=~"pass|fail"}[1h]))
```

A window with no results has no pass rate. Leave the gap in the panel; do not fill it with zero.

## The Quality tab

`GET /api/v1/admin/analytics/query` answers pass rate, mean score, feedback count and judge spend by any dimension of the judged request. **Usage → Quality** is built on that query: the overall pass rate with the counts it stands on, a row per evaluator, and one evaluation in detail over time, by model and by route. Every figure on the tab is an answer of the same query, so the screen and the API agree.

## Monitors

With `evaluation_monitors`, a team watches an evaluator's pass rate, its result count, its judge spend, a span query or the evaluator's health. A monitor has an alert threshold and a warning threshold, a backtest over the last 7 days, mute and renotification.

```yaml
evaluation:
  monitors:
    items:
      - id: helpfulness-pass-rate
        name: Helpfulness pass rate
        team_id: payments
        type: evaluation_pass_rate
        evaluation: helpfulness
        comparison: lt
        threshold: 0.8
        warning_threshold: 0.9
        window: 1h
        every: 5m
        min_count: 20
        channels: [oncall]
```

This one alerts when the pass rate of `helpfulness` is below 0.8 over one hour with at least 20 results. The events `evaluation_monitor_alert` and `evaluation_monitor_recovered` reach the monitor's alert channels, signed, with a link to the matching traces. In the console, monitors live under **Evals → Monitors**; a YAML monitor is read-only there and can still be muted.

A monitor reads only its own team's results and spans.

Both flags are off by default, belong to the Enterprise edition and require `evaluation_results`. `evaluation_metrics` is an operator control. `evaluation_monitors` needs `alert_channels` to deliver.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
