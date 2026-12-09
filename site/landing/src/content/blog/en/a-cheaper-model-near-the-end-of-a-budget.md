---
title: "A cheaper model near the end of a budget"
description: "A budget policy can name cheaper model aliases for its last stretch: from a percentage of the budget on, requests are served by the cheaper alias."
date: 2026-12-04
author: team
category: article
tags: [budgets, routing, feature-flags]
docs:
  - title: Cheaper model near the budget
    href: /docs/features/budgets-and-tpm/#cheaper-model-near-the-budget
  - title: When the cheaper alias cannot serve
    href: /docs/features/budgets-and-tpm/#when-the-cheaper-alias-cannot-serve
  - title: Request ceilings
    href: /docs/features/request-ceilings/
draft: false
---

A budget that only refuses stops a team in the middle of a task. With `budget_fallbacks` on, a budget policy names cheaper model aliases for its last stretch. Once the subject's spend reaches a percentage of the budget, requests for the expensive alias are served by the cheaper one. The budget still refuses at 100%.

## Tiers on the policy

A policy takes up to five tiers, each a percentage from 1 to 99 and an alias. `from` limits a tier to some requested aliases; without it the tier covers every alias except its own.

```yaml
features:
  budget_limits: true
  budget_fallbacks: true
quotas:
  policies:
    - id: team-acme
      subject: team
      subject_id: acme
      budget_usd: "500"
      budget_period: month
      budget_fallbacks:
        - at_percent: 80
          model: chat-mini
          from: [chat]
        - at_percent: 95
          model: chat-nano
```

From 80% of the $500, `chat` is served by `chat-mini`. From 95%, every alias is served by `chat-nano`. The tiers are also edited in the console's policy editor (**Budget & TPM**, **Budget fallbacks**) and with `PUT /api/v1/admin/quota-policies/{id}`.

## How a request is switched

The gateway reads the counter before it admits or reserves anything. The counter is the one the reservation charges: settled requests plus every reservation still open in the window, so a burst switches before anything settles.

The tier's alias then serves the request as if the client had named it. It passes the key's allowed models, the plan, feature rights, its rate limit and [request ceilings](https://m7gtw.com/docs/features/request-ceilings/), and the reservation prices the model that runs.

It applies to Chat Completions, Messages, Responses and GenerateContent, streamed or not. Every budget subject takes tiers except `model` and `provider`.

## What the client sees

- `X-Gateway-Fallback: budget:<alias>` names the alias that served.
- `X-Gateway-Budget-Fallback: policy=<policy ID>; at_percent=<percent>` names the tier.
- The request log keeps the client's alias as `requested_model`, and the request event adds `budget_fallback`.

If the cheaper alias cannot serve the request, for example a chat-only alias for a Messages request, the gateway refuses with `422 budget_fallback_unavailable` before any provider call. The message names the policy, the percentage and the alias.

:::note[Concurrency]
Requests that read the counter at the same moment can all see it below a threshold, so a few may run on the expensive alias past it. The reservation bounds them, and the budget refuses at 100% as always.
:::

The flag is off by default, requires `budget_limits` and PostgreSQL, and is in the Community edition. Writing tiers from the console or the API also needs `quota_management`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
