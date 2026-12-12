---
title: "One test suite, one set of recorded answers."
description: "X-Gateway-Cache-Group, or cache_group on a key, keeps a suite's cached chat answers in a group of their own. A group never reads another group or the default space."
date: 2026-12-12
author: team
category: article
tags: [testing, configuration]
docs:
  - title: Cache groups
    href: /docs/features/semantic-cache/#cache-groups
  - title: Cache group of a key
    href: /docs/features/key-policy/#cache-group-of-a-key
draft: false
---

Two test suites that ask a model the same question should not share the answer. One of them may be recording a new prompt while the other replays last week's. Until now the chat answer cache had one space per team, so they did share.

## A name on the request

With the flag `cache_groups` on, a request names its group in a header:

```sh
curl -sS -D - http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $GATEWAY_KEY" \
  -H "X-Gateway-Cache-Group: checkout-suite" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt","messages":[{"role":"user","content":"hello"}]}'
```

The answer is stored in `checkout-suite` and replayed only for requests in `checkout-suite`. The response says which group the lookup ran in:

```text
X-Gateway-Cache: hit
X-Gateway-Cache-Group: checkout-suite
```

A client that cannot set headers sends `"cache": {"group": "checkout-suite"}` in the body instead.

## A miss stays a miss

| Request | Reads and writes |
|---|---|
| No group | The default space |
| Group `a` | Group `a` only |
| Group `b` | Group `b` only |

A request in a group never falls back to the default space, and a request without a group never reads a group. That holds for exact matches and matches by meaning, for JSON answers and replayed streams, on PostgreSQL and on the Redis backend.

## Inside the team, not instead of it

The group is one more part of the cache key, after the organization and team the key already begins with. Two teams that both call their group `ci` have two unrelated groups. A client cannot use a name to reach another team's answers, because the name is never the whole key.

The name itself is hashed into the key. It is not logged and it is not a metric label: clients choose names, so a label would have no bound.

## A key that owns its group

For a CI key, an administrator sets the group on the key:

```yaml
features:
  semantic_cache: true
  exact_chat_cache: true
  cache_only_requests: true
  cache_groups: true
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
    cache_group: checkout-suite
```

Every chat request of the key runs in `checkout-suite`, with or without the header. A request that names another group answers `400 cache_group_mismatch`. With `cache_only` on the same key, the suite replays its own recordings and cannot spend: a request that was never recorded answers `504`.

A console key has the same setting under **Virtual keys → Manage → Cache group**, versioned and audited.

## Names

A name is 1 to 100 characters of letters, digits, `.`, `_`, `/` and `-`. Anything else answers `400 invalid_cache_group` before any lookup. `ci/checkout/v2` is a fine name.

## Record again

When a prompt changes, purge the group and record it again:

```sh
curl -sS -X DELETE "http://localhost:8080/api/v1/admin/semantic-cache?team=platform&group=checkout-suite" \
  -H "Authorization: Bearer $GATEWAY_ADMIN_TOKEN"
```

Only that team's entries of that group go. Other groups, the default space and another team's group of the same name stay.

## What it does not cover

Only Chat Completions has an answer cache, so the header does nothing on Messages, Responses or embeddings. An answer still expires with the alias `ttl`, 24 hours at most, so a suite that replays for longer records again.

The flag is off by default and is part of the Community edition.

Shipped in [m7gtw 0.1.6](https://github.com/m7gtw/gateway/releases/tag/v0.1.6).
