---
title: "Human review over traces, with several annotators"
description: "Review queues take traces and spans, several people review one item with a final value and a disagreement mark, and automations fill queues from traffic."
date: 2026-12-04
author: team
category: article
tags: [evals, observability, feature-flags]
docs:
  - title: Human review
    href: /docs/features/human-review/
  - title: Several reviewers per item
    href: /docs/features/human-review/#several-reviewers-per-item
  - title: Calibration
    href: /docs/features/human-review/#calibration
  - title: Automations
    href: /docs/features/human-review/#automations
  - title: Review queues and comments over the public API
    href: /docs/features/public-trace-api/#review-queues-and-comments
draft: false
---

A review queue is where people score what the gateway served. With `review_multi_annotator`, a queue takes traces and spans beside requests, sessions and experiment items, and several people can review the same item. With `review_automations`, a query fills the queue from live traffic.

## Reviewing a trace

The reviewer reads each item as the trace view shows it, with the judges' results beside the queue's form. The runner is full screen and works from the keyboard: digits choose an option, `Ctrl`+`Enter` saves and opens the next item, and `Shift`+`→` skips. A draft is saved as you go.

## Several reviewers per item

A queue sets `annotators_per_item` from 1 to 10. Each reviewer holds their own lock on the item.

```json
{
  "team_id": "team_support",
  "name": "Support answers",
  "instructions": "Read the whole trace. A refusal is not helpful.",
  "score_names": ["helpful", "tone"],
  "required_names": ["helpful"],
  "scope": "trace",
  "annotators_per_item": 2,
  "lock_timeout_seconds": 900
}
```

Send it to `POST /api/v1/admin/evals/queues`, or fill the same fields under **Evals → Review → Queues**.

When the last review comes in, the gateway computes a final value per field: the shared value when everyone agreed, the value of a strict majority, or the mean of numbers. A tie has no final value until someone who administers the team and holds `reviews:calibrate` settles it. Text answers are listed, never aggregated. The item records whether its reviewers disagreed. A reviewer sees who else reviewed an item, never what they answered.

Calibration compares what people answered on a label with what each judge answered, over a period, and adds the agreement between reviewers.

## Automations

An automation sends what matches a query to a queue or a dataset: a share of it, up to a total and a daily cap.

```json
{
  "team_id": "team_support",
  "name": "Failed helpfulness",
  "query": "evaluation.helpfulness.assessment:fail",
  "destination": "queue",
  "destination_id": "queue_5c1f...",
  "sample_rate": 0.05,
  "max_items": 1000,
  "daily_cap": 50
}
```

It is created with `POST /api/v1/admin/automations`, or from the Traces screen with **Automate this query**. An automation only looks forward and never searches captured text. At its total cap it pauses and says why.

## Review from outside the console

With `public_trace_api`, a key with the `reviews:write` scope works the team's queues through `/v1/review-queues` and writes comments through `/v1/comments`. The key reviews as one more annotator, under the queue's seats and lock timeout. It reads no target content there, and it never takes an item another reviewer holds.

Review is four permissions: `reviews:annotate`, `reviews:assign`, `review_queues:manage` and `reviews:calibrate`.

Both review flags are off by default and belong to the Enterprise edition. `review_multi_annotator` requires `evals`. `review_automations` requires `evals`, `trace_query` and `span_store`, and `review_multi_annotator` to send anything to a queue. `public_trace_api` is a Community flag, off by default; its review routes also need `evals`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
