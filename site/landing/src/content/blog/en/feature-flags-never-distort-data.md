---
title: "Feature flags never distort data"
description: "Every m7gtw feature flag was run on and off against PostgreSQL and its recorded usage, cost and budget rows compared. Six flags keep data complete."
date: 2026-12-04
author: team
category: article
tags: [feature-flags, budgets, testing]
docs:
  - title: Feature flags and data integrity
    href: /docs/reference/feature-flag-integrity/
  - title: The budget_limits flag
    href: /docs/features/budgets-and-tpm/#budget_limits-flag
  - title: Request journey
    href: /docs/features/observability/#request-journey
  - title: All variables
    href: /docs/reference/variables/
draft: false
---

A feature flag in m7gtw changes what the gateway does or unlocks a feature. It never makes the gateway record a wrong value. With any flag on or off, the usage, cost and budget data is either correct or marked as unknown, never a zero that stands for "not measured". We now test that for every flag in the catalog.

## How each flag was classified

`scripts/flag-integrity-audit.py` runs the gateway binary on PostgreSQL against a local upstream that reports known usage. For each flag it changes only that flag, sends the same requests, and compares the recorded rows with the shipped configuration. It runs in three profiles: the shipped configuration, a USD budget on the team, and `services`, which starts what some flags need, such as an MCP server, an OIDC issuer, Redis and a Vault dev server.

```sh
python3 scripts/flag-integrity-audit.py --work /tmp/flag-audit --only stream_usage
```

You should see one line per flag and a `report.json` with every difference. The script needs Docker and Go. Every flag is exercised; there is no "untested" class.

## Six flags keep data complete

All but six flags record the same data on and off. The six are `usage_analytics`, `usage_valuation`, `durable_usage`, `stream_usage`, `manual_price_catalog`, and `budget_limits` once budgets are in use. Their default is now the safe value in both editions: `stream_usage` and `manual_price_catalog` on, and the first three on whenever a database is configured.

Your explicit value still wins. When one of them is set away from its safe value, the gateway logs `feature_integrity_risk`, the console shows the risk under the flag, and the flag's docs block carries a "Data integrity" warning.

## Budgets switched back on count the real spend

If a gateway restarts with every quota flag off after budgets were in use, it logs `quota_off_period_opened`. On the next start with budgets on, it charges each request served meanwhile to the windows of the request's own instant, at the approved rate and the measured tokens. The charge is keyed on the usage row, so a restart or a second replica records nothing twice. The log says `quota_backfill_done`, and `quota_backfill_unpriced` for requests it cannot price.

We measured it with the binary: on, off and on in one day, four requests valued US$0.000100, and the team's day budget shows US$0.000100. Before, it showed US$0.000050.

## The journey shows reservations and receipts

The [request journey](https://m7gtw.com/docs/features/observability/#request-journey) now lists a request's budget reservations and durable receipts:

```text
GET /api/v1/admin/requests/{id}/journey
```

A reservation charged later is marked `backfill`. A request the process died during shows a `502` row with `outcome_indeterminate`, an `unknown` reservation and an `indeterminate` receipt. Content capture writes the request side before the provider is called, so that request can still be replayed.

The journey needs `request_journey`, a Community flag. Replay needs `request_replay`, which is Enterprise.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
