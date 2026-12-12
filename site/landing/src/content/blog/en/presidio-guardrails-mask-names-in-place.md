---
title: "Presidio guardrails mask names in place, and take entities described in words"
description: "A Presidio guardrail can now replace what the analyzer finds instead of blocking, in requests, answers and streams. The reference detector takes your own labels."
date: 2026-12-12
author: team
category: article
tags: [security]
docs:
  - title: Masking with Presidio
    href: /docs/features/guardrails/#masking-with-presidio
  - title: The detection service
    href: /docs/features/content-capture/#the-detection-service
draft: false
---

A pattern finds a card number or a CPF. It does not find a person's name or a street address: those need a model that reads the sentence. The gateway already calls such a model through the Presidio analyzer contract, but until now a finding could only block the request.

## A finding is replaced, and the request goes on

With the flag `guardrail_presidio_mask` on, a guardrail of `provider.type: presidio` accepts `mode: mask`. The analyzer answers each finding with its character offsets, and the gateway puts `[REDACTED:<ENTITY>]` there:

```yaml
features:
  guardrails: true
  guardrail_presidio_mask: true
guardrails:
  - id: names
    name: Names and addresses
    mode: mask
    stages: [input, output]
    provider:
      type: presidio
      endpoint: http://pii-detector:8080
      entities: [PERSON, LOCATION]
      language: pt
```

"Fale com Maria Silva hoje" reaches the provider as "Fale com [REDACTED:PERSON] hoje". The same happens to a JSON answer and to a streamed one.

| Where | What happens to a finding |
|---|---|
| Request text | replaced in every text of the request, in one analyzer call |
| JSON answer | replaced in the visible text |
| Streamed answer | replaced window by window, before the text is released |

Where the gateway cannot rewrite, it does not let the value through. A finding inside a tool call or reasoning withholds the answer with the refusal. In a stream, a finding that starts in text already sent ends the stream. Offsets that do not fit the text count as a failed check, and `on_error` decides.

Run it as a monitor first: `mode: monitor` with `monitor_action: mask` records `would_mask` and changes nothing.

## An entity described in words

The repository's reference detection service runs a multilingual GLiNER model behind the same contract. That model takes its labels as words, so you add an entity by describing it:

```bash
docker run -d -p 8080:8080 \
  -e PII_LABELS='{"employee badge number": "BADGE_ID"}' \
  pii-detector:0.1.0
```

List `BADGE_ID` in the guardrail's `entities` and it is found, blocked or masked like any other type. A request's `entities` now also narrows what the model is asked, which makes a check faster.

## What it costs

A named-entity model is slower than a pattern. On a 12-core laptop CPU the reference service took 0.2 s for a few hundred characters and 2.9 s for 7,000. Keep the local detectors for what has a check digit, and use the analyzer for what only a model can find.

The flag is off by default and is part of the Community edition.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
