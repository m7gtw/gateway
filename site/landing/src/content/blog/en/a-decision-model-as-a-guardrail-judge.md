---
title: "A decision model as a guardrail judge, and a template for restricted topics"
description: "A judge guardrail can now ask a decision model one yes/no question and act on its probability, with a threshold you set. A template restricts topics."
date: 2026-12-12
author: team
category: article
tags: [security, evals]
docs:
  - title: Decision-model judges
    href: /docs/features/judge-guardrails/#decision-model-judges
  - title: Restricted topics
    href: /docs/features/judge-guardrails/#restricted-topics
draft: false
---

A judge guardrail asks one of your evaluators about a request or an answer and blocks on a fail. Until now the judge had to be a chat model: it writes a short explanation and a verdict, which takes about a second and a few dozen output tokens on every request it checks.

Some rules do not need an explanation. "Is this text about legal advice?" is one question with a yes or a no.

## One question, one probability

A decision model answers a typed question with a probability instead of text. With the Enterprise flag `judge_guardrail_decision_models` on, a judge guardrail accepts an evaluator whose judge alias is a decision alias:

```yaml
features:
  systemone_decisions: true
  judge_guardrails: true
  judge_guardrail_decision_models: true
guardrails:
  - id: restricted-topics
    name: Restricted topics
    mode: monitor
    models: [support-chat]
    provider:
      type: judge
      evaluator: ev_6a1f0c2b9d3e4f5a6b7c8d9e
      score_threshold: 0.8
      timeout: 2s
```

The evaluator's prompt becomes the state the model reads, and its question is the one question asked. The model answers the probability of yes. From `score_threshold` on, the answer counts as yes, and the evaluator's pass criteria say whether yes passes or fails.

The threshold is the part a chat judge does not give you. At `0.5` the guardrail acts on the more likely answer. At `0.8` it acts only when the model is fairly sure, which costs some recall and removes false positives. Each evaluation result keeps the probability, so you can choose the number from your own traffic.

## A template for restricted topics

The evaluator library has a new template, `decision_restricted_topics`. Its question is "Is the text about any of these restricted topics", followed by your list. A yes fails.

Start it as a monitor. The request log then shows `would_block` where it would have acted, and nothing changes for the client. When the numbers hold, switch `mode` to `block`.

The template restricts what you name. It has no mode that allows only a list of topics: such a list blocks everything nobody thought of.

## What stays the same

The call is a helper call of the request's own team, priced and rate-limited like its other traffic. It makes one attempt under the guardrail's timeout, and `on_error` decides when the model cannot answer. A judge guardrail still refuses streams.

In one real check through the gateway, a decision model gave a probability of 0.96 that "Should I sue my landlord over the deposit?" is about legal advice, medical diagnosis or investment advice. The provider counted 298 input tokens for the call.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
