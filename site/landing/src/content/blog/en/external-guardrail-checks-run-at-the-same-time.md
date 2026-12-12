---
title: "External guardrail checks of one stage run at the same time"
description: "With a new flag, the provider guardrails that only block check the text together: a stage waits for its slowest check, the first refusal wins, every outcome is recorded."
date: 2026-12-12
author: team
category: article
tags: [security, performance]
docs:
  - title: Checks made at the same time
    href: /docs/features/guardrails/#checks-made-at-the-same-time
draft: false
---

A request that passes a moderation model, a prompt-injection service and a PII analyzer used to wait for the three, one after the other. Each is a network call, so the stage took the sum of their times before the provider saw anything.

## What can run together, and what cannot

Order matters for a guardrail that changes the text: a mask must run before the checks that should never see the value. So the local guardrails still run first, in the declared order, and so does any external check that rewrites.

The external checks that only block are different. They all read the same text, the one the masks left, and none changes it. With the flag `guardrail_concurrent_checks` on, the gateway sends them together:

```yaml
features:
  guardrails: true
  guardrail_concurrent_checks: true
```

Nothing else changes in the guardrails themselves.

## The first refusal wins

The first check to block answers the request: `400 guardrail_blocked` on input, the refusal on output. A required check that fails answers `503 guardrail_unavailable` the same way. The checks still running are cancelled.

The record stays complete. In the request event each guardrail has its outcome:

| Check | Outcome |
|---|---|
| The one that blocked | `blocked` |
| One that had already answered | `passed`, or `error_allowed` for a failure under `on_error: allow` |
| One that was cancelled | `incomplete` |

`incomplete` is the outcome a monitor already records when an enforcing guardrail cuts it off, so dashboards and queries need no new value.

## What it buys

With two stand-in services that each take 200 ms, the input stage of one gateway process took 404 ms one after the other and 203 ms together (the best of five requests each). The gain grows with the number of checks: the stage costs its slowest check, not their sum.

## What it costs

Every check of a run is called, also when another one blocks first. One after the other, a block spares the calls after it. For a service billed per call, that is the trade. The flag is off by default and is part of the Community edition.

Each window of a streamed answer is read the same way.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
