---
title: "What a cache hit saved, from the call it replaced."
description: "With cache_hit_savings, a stored chat answer keeps the cost, tokens and latency of the call that produced it. A hit records them as its saving. Nothing is estimated."
date: 2026-12-12
author: team
category: article
tags: [observability]
docs:
  - title: Savings of a hit
    href: /docs/features/semantic-cache/#savings-of-a-hit
  - title: Savings of a cache hit in valuation
    href: /docs/features/usage-valuation/#savings-of-a-cache-hit
draft: false
---

A request answered from the chat answer cache calls no provider and spends nothing. The question people ask next is how much the cache saved, and until now the gateway did not answer it with a number of its own.

## The usual answer is a price list

The common way to report a saving is to take the tokens of the cached answer and multiply them by a price when the hit is served, or later, when a dashboard is read. That figure moves. Change a price, repoint an alias to another model or add a discount, and last month's savings change with it.

It also has no source. No call was made at that price.

## Keep what the call cost

The gateway already values every provider call when it runs, with the price in force at that moment, and writes the amount to the usage ledger. With the flag `cache_hit_savings` on, that record goes with the answer into the cache:

| Kept with a stored answer | From |
|---|---|
| Input and output tokens, cached input and reasoning tokens | The call's usage |
| Cost in USD, its price source and time | The call's valuation, when it is a known amount |
| Time to complete, time to the first byte | The call's own timing |

The record is sealed with the answer, in PostgreSQL and in the Redis backend. It holds no question and no key.

## A hit copies it

When a later request hits that answer, the gateway copies the record into the hit's usage event:

```json
{
  "cache_kind": "exact",
  "avoided_input_tokens": 1840,
  "avoided_output_tokens": 312,
  "cache_saving": {
    "cost_usd": "0.004216",
    "currency": "USD",
    "priced_at": "2026-12-11T14:02:09Z",
    "price_source": "manual",
    "latency_ms": 2140
  }
}
```

`cost_usd` is the amount the original call's usage event holds, to the digit. `latency_ms` is that call's duration minus the hit's own, never below zero. Nothing here is priced when the hit is served, so a price change next week does not touch it.

## Unknown stays unknown

Some answers have no record. They were stored before the flag was on, or their call had no known cost: no price for the model, valuation off, or a request a person's own plan paid for.

A hit on one of those records no saved cost. Not zero, and not an estimate. The usage query counts those hits apart, so a total always says how many hits it stands on.

## Savings are not spend

The saving sits in its own fields. The hit's own valuation does not change. No budget, quota, allowance or charge reads a saving, and the spend counter `gateway_cost_usd_total` does not include it.

## Read it by alias, team and key

The structured usage query sums the savings by any dimension and time bucket:

```sh
curl -sS -b "$COOKIE_FILE" \
  "http://localhost:8080/api/v1/admin/analytics/query?group_by=team&bucket=day&metrics=cache_hits,saved_cost_usd,saved_cost_hits,saved_latency_ms"
```

`saved_cost_usd` is an exact decimal. `cache_hits` minus `saved_cost_hits` is the number of hits whose saving is unknown. The query filters by the reader's teams and organization, as every usage query does.

The console shows the same figures under **Usage**, and three counters export them: `gateway_semantic_cache_saved_cost_usd_total`, `gateway_semantic_cache_saved_tokens_total` and `gateway_semantic_cache_saved_latency_seconds_total`, labelled by alias.

## Turn it on

```yaml
features:
  semantic_cache: true
  usage_valuation: true
  cache_hit_savings: true
```

Answers stored from then on carry their record. The flag is off by default and is part of the Community edition.

Shipped in [m7gtw 0.1.6](https://github.com/m7gtw/gateway/releases/tag/v0.1.6).
