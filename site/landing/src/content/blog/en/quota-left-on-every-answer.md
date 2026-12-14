---
title: "Your quota left, on every answer"
description: "An opt-in set of response headers tells a client what its own budgets and token limits have left, so it can slow down before a refusal instead of after one."
date: 2026-12-14
author: team
category: article
tags: [budgets, configuration]
docs:
  - title: Quota remaining
    href: /docs/features/response-headers/#quota-remaining
  - title: Budgets and TPM
    href: /docs/features/budgets-and-tpm/#responses
draft: false
---

A client that calls a provider directly can read `x-ratelimit-remaining-tokens` and pace itself. Behind a gateway, the limits that matter are often the gateway's own: a team's tokens per minute, a key's daily budget. Until now a client learned about them only when a request was refused.

## One header per limit

Turn the option on in the gateway's configuration:

```yaml
server:
  response_headers:
    quota_remaining: true   # default false
```

Every answer the quota admitted then carries one header per dimension that one of the caller's own policies limits:

```text
HTTP/1.1 200 OK
X-Gateway-Quota-Remaining-Tokens-Minute: 4480
X-Gateway-Quota-Remaining-USD-Day: 0.999479
```

Tokens per minute and per day are integers; budgets of a day, week, month, quarter, year or lifetime are exact US dollar decimals. When a key and its team both limit the same dimension, the header holds the smaller amount left. The value counts the current request's reservation as spent, so it is a safe lower bound.

## Only what is yours

The headers report the counters of the caller's key, team, user, end user or per-child template, the same ones a refusal names the limit of. A global, provider, model, organization or customer budget belongs to the operator and never appears.

The values come from the transaction that admitted the request, so the option adds no database query, and with it off the gateway reads and sends nothing.

## A refusal that says "never"

A related fix: a request whose own reservation is larger than a policy's whole limit, say `max_tokens: 128000` under a 50,000 tokens-per-minute policy, used to get `429` and a `Retry-After`. SDKs retry that, forever. It now gets `422 quota_request_exceeds_limit` with no `Retry-After`, and a message that names the policy, the reservation and the output limit to lower.

Shipped in [m7gtw 0.1.8](https://github.com/m7gtw/gateway/releases/tag/v0.1.8).
