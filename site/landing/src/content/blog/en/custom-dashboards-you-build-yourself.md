---
title: "Custom dashboards you build yourself"
description: "Pages of charts, figures, tables and notes over the gateway's usage metrics and traces, kept private or shared with a team or an organization."
date: 2026-12-04
author: team
category: article
tags: [observability, feature-flags, configuration]
docs:
  - title: Custom dashboards
    href: /docs/features/dashboards/
  - title: Share a dashboard
    href: /docs/features/dashboards/#share-a-dashboard
  - title: The widget library
    href: /docs/features/dashboards/#the-widget-library
  - title: Built-in dashboards and copies
    href: /docs/features/dashboards/#built-in-dashboards-and-copies
  - title: Limits and settings
    href: /docs/features/dashboards/#limits-and-settings
  - title: Query language
    href: /docs/features/query-language/
draft: false
---

The console's fixed screens do not always put what you look at every day in one place. With `custom_dashboards` on, **Observability → Dashboards** lets you build a page of your own: the spend of one product next to its error rate and its evaluation pass rate, for example.

## Four widgets, three sources

| Widget | What it shows |
| --- | --- |
| Time series | One metric over time, as a line or a bar chart, with an optional breakdown that draws the five largest groups |
| Single metric | One figure for the whole range |
| Table | 1 to 6 metrics side by side, one row per group |
| Markdown | A note of up to 4,000 characters |

A data widget reads the usage metrics with exact filters, the traces and spans a query-language query selects, or experiment results, to compare runs. The builder shows a live preview with real data. A widget takes a third, half, two thirds or the full width of the page, and you drag it to move it and pull its right edge to resize it.

## Sharing never widens access

A dashboard is private, for a team or for an organization. It keeps no data: each time someone opens it, the gateway answers every widget with that reader's own permissions, plan and teams. A shared dashboard never shows more than the Usage and Traces screens already show that person, and a widget the reader may not read says so in its own place.

## Versions, a library and built-in dashboards

- Every save is a version you can view and restore. The newest 50 are kept (`dashboards.versions_kept`).
- A library widget is kept once and linked by dashboards, so one change reaches all of them.
- Built-in dashboards (Traffic and errors, Latency, and Cost, Quality and Traces when their features are on) are read-only. **Copy** makes any dashboard you can open yours.
- **Add to dashboard** beside the chart of the Traces screen keeps that chart as a widget.

## Create one through the API

```sh
curl -sS -X POST "$GATEWAY/api/v1/admin/dashboards" \
  -b cookies.txt -H "X-CSRF-Token: $CSRF" -H "Content-Type: application/json" \
  -d '{
    "name": "Checkout overview",
    "visibility": "team",
    "team": "team_checkout",
    "definition": {
      "schema": 1,
      "range": "7d",
      "timezone": "America/Sao_Paulo",
      "widgets": [
        {"type": "single_metric", "title": "Spend", "source": "usage", "metric": "cost_usd"},
        {"type": "time_series", "title": "Slow traces", "source": "traces", "metric": "count",
         "scope": "traces", "query": "duration>5s"}
      ]
    }
  }'
```

## Turn it on

```yaml
features:
  usage_analytics: true
  custom_dashboards: true
```

The flag is off by default, requires `usage_analytics` and a database, and is Community. Some widgets need more: cost metrics need `usage_valuation`, evaluation metrics need `evaluation_metrics`, and widgets over traces need `span_store` and `trace_explorer`. The limits, such as 24 widgets per dashboard and 50 dashboards per person, live in the `dashboards` block and are read at startup.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
