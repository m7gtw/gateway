---
title: "Auto routes that see the input and weigh your words"
description: "Auto routes now keep images, audio and files away from models that cannot take them, and the complexity score takes your own weights and word lists."
date: 2026-12-11
author: team
category: article
tags: [routing]
docs:
  - title: Image, audio and file input
    href: /docs/features/auto-routing/#image-audio-and-file-input
  - title: Tune the score
    href: /docs/features/auto-routing/#tune-the-score
  - title: Automatic pricing
    href: /docs/features/automatic-pricing/
draft: false
---

An auto-routed alias reads text to decide which model serves a request. That works until the request also carries a screenshot: the text says "simple", the request lands on a small text-only model, and the provider refuses it. Two changes make auto routes fit real traffic better.

## Images, audio and files go where they can be read

Set `modality_routing: true` on the router, and declare on each routed alias what its models take:

```yaml
models:
  - id: smart
    auto_route:
      strategy: complexity
      default: small
      tiers: {simple: small, complex: big}
      modality_routing: true
  - id: small
    input_modalities: [text]
    targets: [{provider: openai, model: gpt-4.1-nano}]
  - id: big
    input_modalities: [text, image, file]
    targets: [{provider: openai, model: gpt-4.1}]
```

A question with an image now goes to `big`, and the response says why: `X-Gateway-Auto-Route-Reason: modality_escalation`. The request moves up the tiers, never down, and never to an alias the key cannot call. When no alias can take the input, the gateway answers 422 before anything reaches a provider. An alias that declares nothing is checked against the model catalogs that automatic pricing already reads, and kept when no catalog describes it.

It works on the three strategies. On a trajectory session the move serves that request only: the next text turn goes back to the tier the agent's tool results chose.

## Your weights and your words

The complexity score adds seven dimensions (code, reasoning, technical terms, length and others) with built-in weights and English and Portuguese word lists. Each alias can now change them:

```yaml
      complexity:
        weights: {code: 0.40}
        keywords: {technical: [kafka, debezium, consumer lag]}
        token_thresholds: {simple: 20, complex: 600}
```

Your words are added to the built-in lists, or replace them with `mode: replace`. **Test routing** in the model editor shows what each dimension added to the score, so you can see a change work before you save it.

Both are off until you set them, and neither makes a model call.

Shipped in [m7gtw 0.1.4](https://github.com/m7gtw/gateway/releases/tag/v0.1.4).
