---
title: "Cache"
description: "Repeated questions cost the same every time. The cache returns the answer already obtained without calling the provider."
---

Repeated questions cost the same every time. The cache returns the answer already obtained without calling the provider.

- **Isolated:** one team never receives another team's answer.
- **After admission:** authorization and limits apply before the cache.
- **Behind flags:** each part has a feature flag, listed below with the page that documents it.

## What exists

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **Exact cache** | Same question, same parameters: same answer, for a TTL. Isolated by identity, team and credential | [`exact_cache`](/docs/features/exact-cache/#exact_cache-flag) | [Exact cache](/docs/features/exact-cache/) |
| **Semantic cache** | Answers questions with the same meaning by comparing embeddings; exact or by similarity | [`semantic_cache`](/docs/features/semantic-cache/#semantic_cache-flag) | [Semantic cache](/docs/features/semantic-cache/) |
| **Backends** | Per-process memory, or Redis and Memcached shared across replicas, switchable from the console | `distributed_exact_cache`, `cache_backend_management` | [Backends](/docs/operate/cache-backends/) |
| **Chat cache on Redis** | Keeps the chat answer cache in the Redis backend instead of PostgreSQL, shared by every replica on the namespace | [`distributed_semantic_cache`](/docs/features/semantic-cache/#distributed_semantic_cache-flag) | [Semantic cache](/docs/features/semantic-cache/#shared-across-replicas-on-redis) |
| **Client control** | `Cache-Control: no-store` or `{"cache": {"no-cache": true}}` | (always) | [Semantic cache](/docs/features/semantic-cache/#client-control) |
| **Status and purge** | Hit and miss panel, backend health check and per-model purge | [`exact_cache`](/docs/features/exact-cache/#exact_cache-flag) | [Exact cache](/docs/features/exact-cache/#monitoring-and-clearing) |

## Guarantees

- **Before the cache:** authorization and RPM apply; a hit does not bypass revocation or limits.
- **In PostgreSQL:** the semantic cache content is encrypted.
- **In Redis and Memcached:** the exact cache content is also encrypted and tamper-proof, and so is the chat cache when it lives in Redis.

## What this cache is not

Managed bearer authentication has a separate optional [credential cache](/docs/features/managed-key-cache/). Its snapshots, expiry proof and security constraints do not cache model responses or require a response-cache backend.
