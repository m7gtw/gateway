---
title: "Maritaca AI, priced in BRL and USD"
description: "Connect the Sabiá models with one preset and price each call from Maritaca AI's published list, in BRL and in USD, night, Flex and Batch prices included."
date: 2026-12-04
author: team
category: article
tags: [providers, configuration, feature-flags]
docs:
  - title: Maritaca AI
    href: /docs/features/maritaca/
  - title: How a call is priced
    href: /docs/features/maritaca/#how-a-call-is-priced
  - title: Conversion rate
    href: /docs/features/maritaca/#conversion-rate
  - title: Display currency
    href: /docs/features/display-currency/
draft: false
---

Maritaca AI serves the Sabiá models (Sabiá 4, Sabiá 4 Thinking, Sabiazinho 4, S5 and S5 Nano) through an OpenAI-compatible API, and publishes its prices in BRL per million tokens. The gateway connects to it with the `maritaca` preset. With `price_source_maritaca` on, it prices each call from that list and records the amount in BRL and in USD.

## Connect and price

```yaml
features:
  price_source_maritaca: true
  usage_valuation: true
fx:
  price_rates:
    BRL: "5.4984"
providers:
  - id: maritaca
    preset: maritaca
models:
  - id: sabia
    capabilities: [chat]
    targets:
      - provider: maritaca
        model: sabia-4
```

The key goes in `MARITACA_API_KEY`. The gateway serves Chat Completions, the Responses API and the Batch API on this connection.

`fx.price_rates.BRL` is how many BRL one USD costs. The default, 5.4984, is the ECB reference rate of 2026-11-27. The gateway never fetches this rate: it stays the one you set, so recorded costs are reproducible. A later change never revalues a recorded call.

## How a call is priced

1. Standard prices apply by default.
2. Night prices apply to a request sent from 22:00 to 06:00 Brasília time.
3. Flex and Batch prices apply when the answer reports `service_tier: "flex"` or the request ran in a provider batch.
4. Cached input keeps its own price in every window and tier.

The discounts never combine. An answer without a cache counter is priced as all uncached input, which never understates the cost.

The docs work one example. A `sabia-4` call at 14:00 Brasília time with 1,000 input tokens, 400 of them cached, and 100 output tokens costs R$ 0.005500, which is US$ 0.001000291 at 5.4984. The same call at 23:00 costs R$ 0.004000.

Each valuation reports `amount_usd`, `native_currency: BRL` and `native_amount`. The frozen rate keeps `native_per_usd` and, at night, `price_window: night`.

## Limits worth knowing

Maritaca AI has no embeddings model and no image endpoint. An alias that asks one of its targets for a capability it lacks stops the configuration from loading, with the reason.

Maritaca AI bills built-in tools (web search, code execution, Data Ocean, image generation) apart from the tokens, and the gateway does not price those charges. A request that turns a tool on is recorded with an unknown cost, never as a token-only cost.

The preset is priced from the list only while `base_url` stays the official one. A manual price book entry for the same model wins over the list.

The flag is off by default, requires nothing else and is in the Community edition. Valuation needs `usage_valuation`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
