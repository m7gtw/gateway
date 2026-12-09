---
title: "Your own subscription, through the gateway."
description: "Claude Code on a Claude plan and Codex on a ChatGPT plan can run through the gateway: your plan pays, the gateway records who used what."
date: 2026-12-04
author: team
category: article
tags: [providers, agents, security, feature-flags]
docs:
  - title: Subscription passthrough
    href: /docs/features/subscription-passthrough/
  - title: Usage valuation
    href: /docs/features/usage-valuation/
  - title: Budgets and token limits
    href: /docs/features/budgets-and-tpm/
draft: false
---

A team that gives everyone a coding agent has two kinds of traffic. Some of it runs on API keys the company pays per token. Some of it runs on plans people are signed in to: a Claude plan in Claude Code, a ChatGPT plan in Codex. The first kind already passes through the gateway. With `subscription_passthrough`, the second kind can too.

The plan keeps paying. The gateway adds what it adds to every request: who made it, how many tokens, token limits, guardrails, sessions and traces.

## One subscription, one person.

Each person signs in to the official client with their own plan, and the gateway relays that person's own requests. It does not serve one subscription to several people: the providers' terms forbid that, and nothing in the gateway does it. Following the provider's terms stays with the person who signs in and with whoever runs the gateway.

## How a request travels.

Both providers document a gateway in front of their client. The client keeps its own credential in `Authorization`, and the gateway key goes in a header of its own:

```sh
export ANTHROPIC_BASE_URL=https://gateway.example.com
export ANTHROPIC_CUSTOM_HEADERS="X-Gateway-Key: gw_your_gateway_key"
```

On the gateway, a connection says that it holds no credential and relays the client's:

```yaml
features:
  subscription_passthrough: true

providers:
  - id: claude-plan
    protocol: anthropic
    base_url: https://api.anthropic.com
    auth:
      type: client_subscription

models:
  - id: claude-sonnet-4-5
    capabilities: [messages]
    targets:
      - provider: claude-plan
        model: claude-sonnet-4-5
```

The gateway authenticates the person by the gateway key, applies its policies and sends the client's request to the provider's official host: the client's headers, query string and body as it sent them, once. The answer goes back as the provider sent it, with its retry time and plan limit headers, so the client's own refresh and backoff keep working.

## What the gateway refuses to do.

These are rules of the request path, not options:

- **No stored credential.** It lives in memory for one request. It is not written to the database, a log, a span, a cache or a captured body.
- **No other destination.** A `client_subscription` connection accepts the provider's official host and nothing else; the configuration does not load otherwise.
- **No retry, no fallback, no cache.** One send. A fallback to a connection with a key would bill per token without anyone asking, and a cache could hand one person's answer to another.
- **No silent switch.** A request that carries your plan's credential and names an alias the company's key pays for is refused, not served with the key.
- **No call of its own.** An evaluation, a replay or a batch cannot use such an alias: there is no person's credential to make the call with.

## Covered, not free and not unknown.

A request your plan paid for has tokens and no dollar amount. Recording it as zero would say it cost nothing; recording it as unknown would say a price is missing. It is neither, so it gets its own valuation state, `covered`, with the reason `covered_by_subscription`.

When you have a price for that model, the gateway also records what the request would have cost per token, in a separate field that no total adds. Dollar budgets do not count these requests. Token limits do.

## Adding a client is adding data.

What differs between Claude Code and Codex is a profile: the official host, the header that carries the credential, how a plan sign-in is told from an API key, the routes the client calls. The request path is one, and its rules are the same for both. Codex was added as a second profile and a test file.

:::reproduce
The tests run the whole path against a local stand-in provider, with made-up credentials: `go test ./internal/gateway -run 'TestSubscription|TestCodex'`. `TestSubscriptionPassthroughPostgres` turns on every sink that keeps something of a request and then searches every table and every log line for the credential.
:::

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
