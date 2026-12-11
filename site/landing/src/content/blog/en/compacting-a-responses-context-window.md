---
title: "Compacting a Responses context window, as a metered call."
description: "POST /v1/responses/compact goes through the gateway like any model call: the key's limits, budgets, guardrails, usage and traces all apply."
date: 2026-12-11
author: team
category: article
tags: [providers, agents, budgets, configuration]
docs:
  - title: Compaction
    href: /docs/features/capabilities/#compaction
  - title: Responses compaction under a budget
    href: /docs/features/quota-protocols/#responses-compaction
draft: false
---

A long agent session outgrows its context window. The Responses API has an answer for that: send the window to `POST /v1/responses/compact` and get back a shorter one, an encrypted `compaction` item that carries the earlier state plus the items the provider kept. You pass that window as-is into your next `/v1/responses` call.

The gateway now serves that route. Until now a client that asked for it got a `405`.

## A model call like any other.

A compaction reads your whole window and writes a new one, so the provider bills it in tokens like any answer. The gateway treats it that way:

- the `openai_responses` flag, a key with `route:responses`, an alias that declares `responses`;
- the key's RPM and concurrency, and the model's rate limits;
- input guardrails on the window you send, output guardrails on the readable items that come back;
- usage and cost in the request log, traces and the analytics, with the same request and trace IDs as every other call.

There is no setting of its own. If Responses works for an alias, compaction does too:

```bash
curl -sS "$GATEWAY_URL/v1/responses/compact" \
  -H "Authorization: Bearer $GATEWAY_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"assistant","input":[{"role":"user","content":"Plan a trip to Lisbon."},{"role":"assistant","content":"Day 1: Alfama. Day 2: Belém."}]}'
```

## Under a budget.

A budget reserves the worst case of a call before sending it. A Responses request names its worst case in `max_output_tokens`; a compaction names none, because the provider decides how long the compacted window is. Its worst case is what the model writes at most in one answer.

So under a budget or a TPM ceiling the reservation holds the `max_output_tokens` of the model's approved rate, and settles at the answer's real usage. A rate without it is refused before any call, with `output_limit_required`, rather than let through unbounded. The compacted window you send back on the next turn is admitted too: a `compaction` item with its encrypted content is bounded by the request's bytes, like a reasoning item.

## What it refuses.

A compaction answers one JSON object, so `stream` and `background` are refused before any call. It exists only on the native Responses API: an alias that would translate through Chat Completions answers `422 capability_unsupported` instead of a lossy imitation. And because a compaction stores nothing at the provider, it falls back to the next target like any stateless Responses request.

Shipped in [m7gtw 0.1.4](https://github.com/m7gtw/gateway/releases/tag/v0.1.4).
