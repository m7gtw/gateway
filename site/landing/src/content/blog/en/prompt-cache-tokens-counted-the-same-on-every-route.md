---
title: "Prompt-cache tokens, counted the same on every route"
description: "Two fixes from one research pass: the whole prompt as one metric on every route, and token limits that settle when a provider answers with a dated snapshot."
date: 2026-12-01
author: team
category: article
tags: [observability, budgets]
docs:
  - title: Quota protocols, response models
    href: /docs/features/quota-protocols/#response-model-different-from-the-request
  - title: The structured usage query
    href: /docs/features/ask-ai/#the-structured-usage-query
  - title: Request events
    href: /docs/features/request-events/
draft: false
---

A prompt read from the provider's cache is still part of the prompt. Two places in m7gtw did not treat it that way, and both are fixed.

## The same prompt, two numbers

`input_tokens` is the provider's own count. Native Messages leaves the cache reads and writes out of it; Chat Completions, Responses and Gemini keep them in. One Claude prompt of 21,016 tokens showed 13 input tokens on `/v1/messages` and 21,016 on Chat Completions.

The usage query, the dashboards and m7 ai now have `prompt_tokens`: the whole prompt, cache included, the same on every route. Beside it come `cache_read_tokens`, `cache_write_tokens` and `prompt_token_reports`. A request whose split the valuation did not prove is left out of the sums and counted apart, never as zero.

## Token limits and dated snapshots

OpenAI answers `gpt-4o-mini` as `gpt-4o-mini-2024-07-18`. A `tpm` or `tpd` limit without a budget had no rate to accept that name, so the reservation stayed unknown and kept its estimate: a 12-token call held 5,228 tokens of the limit.

A target now declares the names it may answer with, up to eight literal IDs:

```yaml
models:
  - id: chat-default
    targets:
      - provider: openai
        model: gpt-4o-mini
        response_models: [gpt-4o-mini-2024-07-18]
```

With it, the same call settles at 11 input and 1 output tokens, as JSON and as a stream. An undeclared name stays unknown, as before. A budget keeps the `response_models` of its approved rate. There is no flag: an empty list changes nothing.

:::reproduce
Both fixes have PostgreSQL tests, from a clone of the repository:

```sh
git clone https://github.com/m7gtw/gateway.git
cd gateway
GATEWAY_TEST_DATABASE_URL=postgres://... go test ./internal/store -run 'TestUsagePromptTokensSameOnEveryRoutePostgres|TestQuotaReservationKeepsResponseModelsPostgres'
```
:::

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
