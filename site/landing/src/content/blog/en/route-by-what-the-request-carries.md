---
title: "Route by what the request carries"
description: "A target can now be limited to requests with tools, images, streaming or an output limit above a number: five typed choices and no expression language."
date: 2026-12-12
author: team
category: article
tags: [routing, feature-flags, configuration]
docs:
  - title: Request attributes
    href: /docs/features/conditional-routing/#request-attributes
  - title: Why there is no policy language
    href: /docs/features/conditional-routing/#why-there-is-no-policy-language
  - title: Modality routing
    href: /docs/features/auto-routing/#image-audio-and-file-input
draft: false
---

Conditional routing in m7gtw restricts which targets of an alias may serve a request. Until now a condition read who was asking: the key, its team and the usage tags the operator admits. Some decisions depend on the request itself. A model that is good with tools should get the requests that declare tools. A request that asks for 30,000 output tokens belongs on a model that can produce them.

With the new Community flag `request_attribute_routing`, a target's condition can read five things about the request.

## What a condition looks like

```yaml
features:
  conditional_routing: true
  request_attribute_routing: true
models:
  - id: chat
    capabilities: [chat]
    targets:
      - provider: primary
        model: long-output-model
        when:
          request: {max_tokens_above: 8000}
      - provider: primary
        model: everyday-model
        when:
          request: {max_tokens_up_to: 8000}
```

| Attribute | Matches |
| --- | --- |
| `tools: true` or `false` | The request declares at least one tool, or none |
| `images: true` or `false` | The request carries image input in any turn, or none |
| `stream: true` or `false` | The request asks for a streamed answer, or not |
| `max_tokens_above: N` | The request sets an output limit greater than N |
| `max_tokens_up_to: N` | The request sets no output limit, or one no greater than N |

Every attribute you set must hold, together with the key, team and tag conditions of the same target. The two limits are complements, so the example above covers every request exactly once.

## It fails closed

A condition is read on Chat Completions, Messages and Responses. On any other operation the gateway reads nothing of the request, and a target with a request condition is not eligible there. It is never treated as a target without conditions.

An output limit that is not a whole number matches neither threshold. With the flag off, an alias that declares a request condition answers `503 request_attribute_routing_disabled` before any provider is called. The stored condition is kept, and turning the flag off never widens a target.

## Typed choices, on purpose

Other gateways express this with a rule language evaluated on every request. m7gtw has none, in routing or anywhere else. Each attribute is one fixed comparison with a bound you can read. An unknown member, a null or a wrong type is refused when you save, and the console builds its form from the same five fields. The reasons are in [why there is no policy language](https://m7gtw.com/docs/features/conditional-routing/#why-there-is-no-policy-language).

An alias without a request condition pays nothing: the request is not read for it.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
