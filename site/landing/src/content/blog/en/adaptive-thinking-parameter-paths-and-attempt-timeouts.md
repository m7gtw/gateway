---
title: "Adaptive thinking, parameter paths and attempt timeouts"
description: "Per-target settings for the newer Claude models, paths in drop_parameters, reasoning summaries, and a timeout for each provider attempt."
date: 2026-12-04
author: team
category: article
tags: [routing, providers, configuration, feature-flags]
docs:
  - title: Claude thinking mode
    href: /docs/features/protocol-translation/#claude-thinking-mode
  - title: Drop presets
    href: /docs/features/request-parameter-policy/#drop-presets
  - title: Paths in drop_parameters
    href: /docs/features/request-parameter-policy/#paths-in-drop_parameters
  - title: Reasoning summaries
    href: /docs/features/request-parameter-policy/#reasoning-summaries
  - title: Attempt timeout
    href: /docs/operate/network-configuration/#attempt-timeout
draft: false
---

Providers change what a request may carry, and a client written last year keeps sending the old shape. These five settings fix the request in the gateway, per target, so the application does not change.

## The newer Claude models

The Claude models from Opus 4.7 on removed the thinking token budget and take adaptive thinking with an effort. They also refuse `temperature`, `top_p` and `top_k`. In both cases a client that still sends the old fields gets a `400`. Two settings on the target handle it:

```yaml
models:
  - id: claude
    targets:
      - provider: anthropic
        model: claude-opus-4-8
        thinking_mode: adaptive
        drop_presets: [sampling]
```

With `thinking_mode: adaptive` on an `anthropic` or `bedrock` target, a Chat Completions `reasoning_effort` from `low` to `max` becomes adaptive thinking with that effort. The default, `budget`, sends the token budget the older models take. The mode is declared per target, never guessed from the model name.

`drop_presets: [sampling]` removes the three sampling parameters. What it removed is listed in `X-Gateway-Dropped-Parameters`, like any dropped parameter.

## Paths in `drop_parameters`

Some fields a provider refuses sit below the top of the body. An entry of `drop_parameters` may now be a path: a dot enters an object and `[*]` every element of a list, up to 8 steps.

```yaml
drop_parameters:
  - tools[*].input_examples
  - tools[*].function.strict
  - metadata.user_id
```

Only the member is removed. Every value off the path keeps its bytes and the client's order, so a provider's prompt cache keeps matching the parts that did not change. A path that starts at `model`, `messages`, `input`, `contents`, `stream`, `store` or `stream_options` is refused when the configuration loads.

## Reasoning summaries

`reasoning_summary` (`auto`, `concise` or `detailed`) in `request_defaults` or `request_overrides` asks the provider to return a summary of its reasoning. It sets `thinking.display: "summarized"` on Anthropic Messages when the request has thinking on, and `reasoning.summary` on the OpenAI Responses API. As a default the client's own choice wins; as an override it is replaced. The provider bills a summary as output tokens.

## A timeout for each attempt

`request_timeout` is one budget for the whole operation. When an alias has two targets and the first hangs, the budget is spent waiting, and the second target is never called. `attempt_timeout` bounds each attempt, from the moment it is sent until the provider starts answering:

```yaml
features:
  attempt_timeouts: true
models:
  - id: chat-default
    request_timeout: 120s
    attempt_timeout: 20s
    targets:
      - {provider: primary, model: gpt-5-mini}
      - {provider: secondary, model: gpt-5-mini}
```

It takes `100ms` to `30m`, below the request timeout. When it fires, the next target is tried inside the total deadline, or the request answers `504`. The same target is not retried, since a second copy could be billed twice, and an answer that has started is never cut. A request that ends in that `504` records `timeout_kind: attempt` in the request log, the usage export and alert rules; one that a later target answered records none. In the console it is **Model catalog → Edit routing → Attempt timeout**.

`thinking_mode` needs no flag. Drop presets, paths and reasoning summaries work under `request_parameter_policy`, and the attempt timeout under `attempt_timeouts`. Both flags are off by default and in the Community edition.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
