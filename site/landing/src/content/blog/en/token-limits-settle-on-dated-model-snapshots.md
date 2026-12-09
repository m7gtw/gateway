---
title: "Token limits settle on dated model snapshots"
description: "A target can declare the snapshot names its provider answers with, so a TPM or TPD limit counts the measured tokens. Three Responses options now pass under budgets."
date: 2026-12-04
author: team
category: article
tags: [budgets, configuration, providers]
docs:
  - title: Response model different from the request
    href: /docs/features/quota-protocols/#response-model-different-from-the-request
  - title: The responses_cache_options flag
    href: /docs/features/quota-protocols/#responses_cache_options-flag
  - title: Budgets and TPM
    href: /docs/features/budgets-and-tpm/
draft: false
---

OpenAI answers a request for `gpt-4o-mini` as `gpt-4o-mini-2024-07-18`. Under a limit, the gateway settles a reservation only when the answer names a model it can prove. A budget had a place to declare the snapshot, the approved rate. A policy with only `tpm` or `tpd` has no rate, so its reservation stayed `unknown` and the counters kept the whole estimate. Measured against OpenAI on 2026-12-01, a 12-token call held 5,228 tokens of `tpm`.

## Declare the snapshot on the target

A target of a model alias now takes `response_models`, the names its provider may answer with:

```yaml
models:
  - id: chat-default
    targets:
      - provider: openai
        model: gpt-4o-mini
        response_models: [gpt-4o-mini-2024-07-18]
```

With the declaration, the same call settles at 11 input tokens and 1 output token, as JSON and as a stream.

The list holds up to 8 literal IDs, with no wildcard or prefix, and none equal to the target's `model`. A wrong list is refused at startup and in the models API. In the console the field is **Model catalog → Edit routing → Response models**, comma-separated.

## What the list does not do

- It does not change routing, credentials or price. It only says which answer names prove the same model.
- An answer with a name outside the list stays unproven, and its reservation stays `unknown`, as before.
- A budget keeps using the `response_models` of its [approved rate](https://m7gtw.com/docs/features/quota-protocols/#response-model-different-from-the-request). A target's list never proves a priced reservation.

There is no flag for it. An empty list changes nothing.

## Three Responses options under budgets

A Responses request that carried `prompt_cache_options`, `access_programs` or `background_options` under a budget or token limit was refused with `422 quota_profile_unsupported` before the provider. With `responses_cache_options` on, the gateway checks the shape of each option and sends it as given. The reservation is the same as for the request without them.

```yaml
features:
  responses_cache_options: true
```

| Option | Accepted |
| --- | --- |
| `prompt_cache_options` | `prewarm`, `comparison_response_id`, `mode` (`implicit` or `explicit`) and `ttl` of `30m` |
| `access_programs` | `cyber`: `standard`, `daybreak_blue` or `daybreak_red` |
| `background_options` | `completion_window` and `continuation_id`, only with `background: true` |

A `12h` cache lifetime is refused under a budget: its cache writes are a billed category the reservation does not price. `background_options` also needs `quota_background_responses`. The shapes were checked against OpenAI's API on 2026-11-29.

The flag is off by default, requires nothing and is in the Community edition. Without a budget or token policy the options are sent as given, flag or not.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
