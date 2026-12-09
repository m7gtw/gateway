---
title: "Topics name what your traffic is about"
description: "The gateway summarises finished traces with your own model, groups the summaries and names the groups, each with its spend, latency and pass rate."
date: 2026-12-04
author: team
category: article
tags: [evals, observability, feature-flags]
docs:
  - title: Topics
    href: /docs/features/topics/
  - title: Findings raised as alerts
    href: /docs/features/topics/#findings
  - title: Cost controls of a topic map
    href: /docs/features/topics/#cost-controls
  - title: What Topics costs on each span engine
    href: /docs/performance/topics/
  - title: Content capture
    href: /docs/features/content-capture/
draft: false
---

A request log says how much traffic there was, not what it was about. With `topics` on, the gateway reads finished traces, sessions or coding-agent runs, has one of your own models describe each one, groups the descriptions and names the groups. The result is a map on **Evals → Topics**: what people ask for, how they feel, how runs end and what goes wrong.

## How a map is built

Each unit gets one summary call that covers every facet at once: **Intent**, **Sentiment**, **Outcome** and **Issues**. A fifth facet, **Signals**, is built from span fields and calls no model. The summary model reads only the sent view of content captured for evaluation, which is the request after the input guardrails.

The summaries are embedded and clustered inside the gateway, and each topic is named from its summaries. A live map places new units as traffic arrives and is refitted on a schedule; a snapshot describes one slice once.

Every call goes through the gateway to the aliases you choose, with your provider keys, as requests of the owning team.

## Two aliases are enough

```yaml
features:
  topics: true
topics:
  summary_model: summaries      # a chat alias
  embedding_model: embeddings   # an embeddings alias
  budget_usd_per_day: 1.00
```

`naming_model` defaults to `summary_model`. Then create a live map in **Evals → Topics → New live map**. **Estimate** shows how many units match and what a unit costs before you create it.

A map that uses only the Signals facet needs no model, no content capture and no budget.

## What a topic gives you

Each topic shows its units, share, spend, p50 and p95 latency, error rate, evaluation pass rate and the model deployments that served it, as a table, a treemap and a scatter. The query language takes the topic as a term, in the trace explorer and in evaluator rules:

```text
topic.intent:"Export Data" status:error -cache:hit
```

You can also make a dataset or an evaluator from a topic.

With `topics_findings`, topic changes (a new topic, a spike in share, spend, latency, errors or issues, a pass-rate drop) are raised as alerts, next to six cost and reliability detectors that need no map. With `topics_custom_facets`, a team writes its own facets.

## Cost is bounded

`budget_usd_per_day` is 1 US dollar by default, per organization and UTC day. When it is reached, the organization's maps pause with one alert, and reads keep working. A paused map resumes only when you ask.

Our own run against a real provider, with 24 traces, three model facets, a small chat model and a small embedding model, made 66 calls and cost US$0.0065 in the ledger: about US$0.27 per thousand traces at list prices.

Summary text is sealed under the content key and shown only to readers with `content_sent:read`.

The three flags are off by default and are Enterprise. `topics` requires `evals` and `span_store`, `topics_findings` requires `alert_rules` and `span_store`, and `topics_custom_facets` requires `topics`. The model facets also need a [capture policy](https://m7gtw.com/docs/features/content-capture/) whose purposes include `evaluation`, and `usage_valuation` with priced models: a map pauses when it meets a call with no known cost.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
