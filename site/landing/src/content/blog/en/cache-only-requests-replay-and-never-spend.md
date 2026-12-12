---
title: "A CI key that replays answers and cannot spend."
description: "Cache-Control: only-if-cached, or cache_only on a key, answers a chat request from the cache or with a 504. No provider is called on a miss, a stream or a fallback."
date: 2026-12-12
author: team
category: article
tags: [testing, configuration]
docs:
  - title: Cache-only requests
    href: /docs/features/semantic-cache/#cache-only-requests
  - title: Cache-only keys
    href: /docs/features/key-policy/#cache-only-keys
draft: false
---

A test suite that calls a model pays for every run and gets a different answer each time. The chat answer cache already stores answers. What was missing was a way to say "the cache or nothing".

## The cache or a 504

With the flag `cache_only_requests` on, a request can ask for it with a standard header:

```sh
curl -sS http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $GATEWAY_KEY" \
  -H "Cache-Control: only-if-cached" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt","messages":[{"role":"user","content":"hello"}]}'
```

A stored answer comes back as any hit, as JSON or as a replayed stream. A miss answers `504`, the status RFC 9111 gives this directive, with its own code:

```json
{"error": {"code": "cache_miss_only_if_cached", "message": "No cached answer for model \"gpt\" and the request sent Cache-Control: only-if-cached; no provider was called"}}
```

The code tells a replay miss from a real upstream timeout in a CI log. The response says `X-Gateway-Cache: miss`.

## Nothing reaches a provider

A miss ends the request. The alias's other targets and its retries are not tried, and a request moved to a fallback alias is cache-only there too. A streamed request gets the `504` before any byte.

The calls the gateway would make for the request are refused as well: the embedding of the question, a context-overflow summary, the embedding an auto route uses to choose. So a cache-only request matches exactly, never by meaning.

Rate limits, concurrency, quota admission and input guardrails still run first. A cache-only request over its RPM answers `429`.

## A key that cannot opt out

A header is a client's choice. For a CI key, an administrator sets it on the key:

```yaml
features:
  semantic_cache: true
  exact_chat_cache: true
  cache_only_requests: true
models:
  - id: gpt
    targets: [{provider: openai, model: gpt-4o-mini}]
    semantic_cache: {enabled: true, ttl: 24h, scope: team}
keys:
  - id: ci-replay
    principal: ci
    team: platform
    kind: service_account
    sha256_env: CI_REPLAY_KEY_SHA256
    allowed_models: [gpt]
    scopes: [route:chat]
    cache_only: true
```

With `cache_only` on, a client `Cache-Control: no-cache` yields `504`, not a provider call. A console key has the same setting under **Virtual keys → Manage → Cache-only**, versioned and audited.

Record the suite once with an ordinary key of the same team. Then run it with the cache-only key as often as you like.

## Combinations

| Request | Result |
|---|---|
| `only-if-cached`, answer stored | The stored answer |
| `only-if-cached`, entry expired | `504` |
| `only-if-cached, no-cache` | Always `504` |
| `only-if-cached, no-store` | A lookup only |

## What it does not cover

Only Chat Completions has an answer cache, so on Messages, Responses, embeddings and the other JSON inference routes a cache-only request always answers `504`. Realtime sessions, passthrough aliases and quota-reserved video jobs do not read the setting: give a CI key only the route scopes it needs.

A recording stays inside its organization and team, like every cache entry.

The flag is off by default and is part of the Community edition.

Shipped in [m7gtw 0.1.6](https://github.com/m7gtw/gateway/releases/tag/v0.1.6).
