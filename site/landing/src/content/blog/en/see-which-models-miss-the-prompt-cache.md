---
title: "See which models miss the prompt cache"
description: "A prompt-caching view per alias, key and team, with low and falling hit rates flagged, missed savings priced per model, and two alert rules."
date: 2026-12-01
author: team
category: article
tags: [observability, configuration]
docs:
  - title: Prompt caching, hit rate
    href: /docs/features/prompt-caching/#hit-rate-low-and-falling-caches
  - title: Alert rules, built-in rules
    href: /docs/features/alert-rules/#built-in-rules
draft: false
---

A request that misses the provider's prompt cache still succeeds, and costs more. With `cost_optimization` on (a Community flag, off by default), **Analytics → Prompt caching** shows how much of each alias's prompt the provider read from its cache.

## What the view shows

The hit rate is cache reads over the whole prompt, cache included, of the requests whose measurement split is proven. A group is **low** under 20% with at least 10,000 prompt tokens, and **falling** when the second half of the range is 20 points or more below the first. Both thresholds are defaults you can change. You can group by alias, requested model, key or team, and `GET /api/v1/admin/prompt-cache` returns the same figures.

Missed savings are an upper bound priced per model: the uncached tokens at that model's input price less its cache-read price. A model without both prices stays unknown. No rate is averaged across models, so a cheap model never hides an expensive one.

In a run against Anthropic and OpenAI on 2026-12-01, a `gpt-4.1-mini` alias whose prompts started with a new session ID each time read nothing from the cache. It was flagged low, with $0.0114 of missed savings. The Claude and `gpt-4o-mini` aliases read 99.4% to 99.9%.

## Alerts

Alert rules gain `cache_hit_rate` and `uncached_prompt_tokens`, and two built-ins: `prompt_cache_hit_drop` fires when the hit rate of the last 24 hours is at least 20 points below the daily baseline of 7 days, and `prompt_cache_low_hit_rate` when it is under 20%. Both need at least 50 samples.

:::reproduce
The view's logic and the alert rules have tests, from a clone of the repository:

```sh
git clone https://github.com/m7gtw/gateway.git
cd gateway
go test ./internal/gateway -run TestPromptCacheViewFlagsAndPricesPerModel
GATEWAY_TEST_DATABASE_URL=postgres://... go test ./internal/gateway -run TestAlertRulesPromptCachePostgres
```
:::

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
