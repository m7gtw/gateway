---
title: "Analytics export"
description: "Analytics export takes the usage summary into a spreadsheet or your monthly report: the same view you see in Analytics, as CSV. Flag: analytics_export, which..."
---

Analytics export takes the usage summary into a spreadsheet or your monthly report: the same view you see in [Analytics](/docs/features/analytics-experience/), as CSV. Flag: `analytics_export`, which requires `usage_analytics`.

## `analytics_export` flag

| Field | Value |
| --- | --- |
| What it does | Exports the authorized, bounded analytics summary as CSV |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Usage → Export summary CSV** and `GET /api/v1/admin/analytics/export` return the file described below |
| When off | `GET /api/v1/admin/analytics/export` answers `404 feature_disabled`; analytics itself is unchanged |
| Requires | `usage_analytics` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/analytics_export` when `feature_management` is on |

```yaml
features:
  analytics_export: true
```

## How to use it

**In the console:** **Usage → Export summary CSV**. The file uses exactly the period and filters applied on the screen.

**Through the API:** `GET /api/v1/admin/analytics/export`, with the same filters as analytics: `from`, `to` (up to 90 days), `principal`, `model`, `team`, `provider`, `key_id` and `operation`. Each filter accepts an exact value of up to 256 bytes.

## What is in the file

- The summary for the period and, with `analytics_comparison`, the previous period of the same length.
- Up to **20 groups per dimension** (model, team, provider...), sorted by number of events.
- Tokens reported by the provider, the coverage (`token_reports` and `calls`), and the mean and p95 of the duration.

The `X-Analytics-Truncated-Dimensions` header lists the dimensions that went over 20 groups; `X-Analytics-Export-Scope: summary-and-top-dimensions` and `X-Analytics-Dimension-Limit: 20` make the scope explicit.

Not in the file: cost, prompts, responses, credentials and the time series. For individual events, use the **Request logs** export; for cost, **Cost estimates** in Analytics.

## How to read the numbers

- **Tokens** are only those reported by the provider. `token_reports` counts events with at least one counter (including zero); missing information is not zero.
- **Token coverage** is `token_reports` divided by `calls`, the file's last column, never by `requests`. Both count every event, helper calls and fallback attempts included, so the share is at most 100%. `requests` counts each client request once and leaves those events out: [how requests are counted](/docs/features/evaluation-tracing/#how-requests-are-counted).
- **Duration** is the gateway's, end to end: it is not TTFT nor provider-only latency.
- **Success** is HTTP 200 to 399; **error**, 400 or above.
- Values that a spreadsheet would interpret as formulas are neutralized.

## Who can use it

The same authorization as analytics. Team roles export only their own team; `operator` does not export usage. The response is `no-store`.

## Limits

- A window of up to 90 days and a 5 s query.
- The panels are separate queries: a new event can appear between them.

## See also

- [Analytics](/docs/features/analytics-experience/).
- [Logs, traces and metrics](/docs/features/observability/).
