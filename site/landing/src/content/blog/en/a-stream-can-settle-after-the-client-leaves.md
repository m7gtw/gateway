---
title: "A stream can settle after the client leaves"
description: "When a client drops a stream, the gateway can keep reading the provider's answer so the usage is measured and the reservation settles, for all or per key."
date: 2026-12-04
author: team
category: article
tags: [budgets, configuration, feature-flags]
docs:
  - title: When the client disconnects
    href: /docs/features/stream-usage/#when-the-client-disconnects
  - title: Per key and per alias
    href: /docs/features/stream-usage/#per-key-and-per-alias
  - title: Unknown spend and disconnects compared
    href: /docs/benchmarks/unknown-spend-and-disconnects/
  - title: Financial reconciliation
    href: /docs/features/quota-finance/
draft: false
---

By default, a client that leaves in the middle of a stream ends the provider call with it. The final usage never arrives, so under a budget the reservation stays held as `unknown`: the provider may have charged for what it generated. A coding agent that opens a last call on exit and drops it leaves one unknown reservation on every run.

With `stream_settle_on_disconnect` on, the gateway stops writing to the client and reads the provider's answer to its end. The usage is measured and the reservation settles. The request is still recorded as cut by the client.

```yaml
features:
  stream_usage: true
  stream_settle_on_disconnect: true
```

## The trade

:::caution[The provider bills the whole answer]
With the flag on, a client that gives up no longer stops the generation. The provider produces, and bills, the whole answer up to the request's own output limit.
:::

That is why off remains the default. Leave it off where clients cancel long answers on purpose. Turn it on where unknown reservations from abandoned streams are the problem. The docs [compare both behaviours](https://m7gtw.com/docs/benchmarks/unknown-spend-and-disconnects/).

## One client on, the rest off

One switch for the whole gateway is often too much. With `stream_settle_overrides` on, a key or a model alias takes `on`, `off` or `inherit`:

```yaml
features:
  stream_usage: true
  stream_settle_on_disconnect: false
  stream_settle_overrides: true
keys:
  - id: coding-agent
    stream_settle_on_disconnect: "on" # quote it: YAML reads a bare on as true
models:
  - id: chat-mini
    stream_settle_on_disconnect: "off"
```

The key's value wins over the alias's, and the alias's over the global flag. An override set to `on` does not need the global flag. A console key is set under **Virtual keys → Manage → Settle on disconnect** or with `PUT /api/v1/admin/keys/{id}/stream-settle`, and the change is audited.

The request log's **Settle on disconnect** column says which setting applied and where it came from: `on:key`, `off:alias`, `on:global`.

## Where it applies, and its bounds

It covers Chat Completions, Responses, Anthropic Messages and Gemini `streamGenerateContent`, native and translated. It counts from the moment the call goes out to the provider.

The read after the disconnect is bounded:

- the stream's idle and maximum-duration clocks keep counting;
- it stops after 256 KiB plus 1 KiB per token the reservation holds;
- the emergency stop ends it at once.

When a bound ends the read, nothing is measured and the reservation stays held, as with the flag off. Passthrough routes, non-streaming calls and realtime sessions are not covered.

Both flags are off by default, require `stream_usage` and are in the Community edition. They change without a restart.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
