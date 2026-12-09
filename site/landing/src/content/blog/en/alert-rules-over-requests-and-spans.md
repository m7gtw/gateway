---
title: "Alert rules over requests and spans"
description: "Rules over the request log and the stored spans, matched as traffic arrives or on a schedule, with an Alerts screen, a 24-hour backtest and built-in rules."
date: 2026-12-04
author: team
category: article
tags: [observability, configuration, feature-flags]
docs:
  - title: Alert rules
    href: /docs/features/alert-rules/
  - title: Backtest before you save
    href: /docs/features/alert-rules/#backtest-before-you-save
  - title: Built-in rules
    href: /docs/features/alert-rules/#built-in-rules
  - title: Who sees what
    href: /docs/features/alert-rules/#who-sees-what
  - title: Alert channels
    href: /docs/features/alerting/
draft: false
---

With `alert_rules` on, you define the conditions you call critical over the request log and the stored spans: a burst of 5xx answers on one model, a guardrail blocking a team, p95 latency over a limit. What a rule finds becomes an alert on the console's **Alerts** screen, and the rule's channels deliver it to Slack, Microsoft Teams, email, PagerDuty or a webhook.

## One rule

```yaml
features:
  alert_rules: true
  alert_channels: true        # only to deliver alerts
alerting:
  channels:
    - id: oncall
      name: On-call
      kind: slack
      url_env: ONCALL_SLACK_WEBHOOK_URL
      events: [alert_rule]
  alert_rules:
    items:
      - id: checkout-5xx
        name: 5xx burst on checkout
        scope: team
        team_id: checkout
        mode: scheduled
        signal: requests
        filters:
          - {field: status, op: gte, values: ["500"]}
        metric: count
        operator: gte
        threshold: 10
        window: 5m
        every: 1m
        severity: critical
        channels: [oncall]
```

Rules are also managed through `/api/v1/admin/alert-rules` and in the console. A rule reads only the metadata the request log and the spans already hold, never prompts, answers or headers.

## Realtime or scheduled

A **realtime** rule has filters only. Each request and span is matched in memory as it is recorded, and a match goes to a bounded queue, so the request path does no I/O. Use it when one occurrence matters.

A **scheduled** rule judges a metric (`count`, `error_rate`, latency average and percentiles, `spend_usd`, `total_tokens` and more) against a threshold over a window, optionally per value of one field. It runs on a fixed interval or a five-field cron schedule in UTC, on one replica at a time by a database lease, and resolves its own alerts when the condition no longer holds.

## Before and after a rule fires

- **Backtest 24 h** in the rule editor answers what an unsaved rule would have matched in the last 24 hours, without notifying anyone.
- **Built-in rules**, each off until you turn it on: daily spikes in spend, traffic, latency and error rate against the baseline of the previous days, traffic to deprecated models, and two for the prompt-cache hit rate.
- There is one active alert per rule and group, across replicas, with a cooldown between notifications. On the Alerts screen you acknowledge, resolve and mute alerts, and open the matching request or trace.
- PagerDuty opens one incident per alert and closes it when the alert resolves.

Access is three permissions inside the roles: `alert_rules:read`, `alert_rules:manage` and `alert_rules:global`. A session sees and changes only the alerts and rules of its teams and organization. Other features raise alerts through the same screen, scoped to an organization when they belong to one; `GET /api/v1/admin/alerts?source=topics` filters the list by the feature that raised them.

`alert_rules` is off by default, requires PostgreSQL and is a Community flag; delivery needs `alert_channels`. [Alert rules](https://m7gtw.com/docs/features/alert-rules/) has the full rule model.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
