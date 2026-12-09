---
title: "A multi-region profile, certified on two regions"
description: "One PostgreSQL primary, a gateway fleet per region and a replica you promote: the profile, what it measured on two GKE regions, and three changes the run led to."
date: 2026-12-04
author: team
category: article
tags: [deploy, observability, configuration]
docs:
  - title: Run on Kubernetes in production
    href: /docs/operate/kubernetes-production/
  - title: Several clusters or regions
    href: /docs/operate/kubernetes-production/#3-several-clusters-or-regions
  - title: A database far from the gateway
    href: /docs/operate/managed-postgres/#a-database-far-from-the-gateway-admission_timeout
  - title: Exact cache series
    href: /docs/features/observability/#exact-cache-series
  - title: Installing with Helm
    href: /docs/operate/operations/#installing-with-helm
draft: false
---

m7gtw now documents a way to run in several regions, and the profile was certified on two GKE regions. It has one write authority: a PostgreSQL primary, highly available in its home region. Each region runs its own gateway fleet behind a global load balancer, and a cross-region replica waits to be promoted if the home region is lost.

Keys, budgets and rate limits are rows in that one database, so they stay exact in every region without conflict resolution.

## The database URL lists both hosts

Every fleet gets the primary first and the replica second, and asks for the host that accepts writes:

```text
GATEWAY_DATABASE_URL=postgres://gateway:PASSWORD@10.100.0.3:5432,10.100.1.5:5432/gateway?sslmode=verify-ca&target_session_attrs=read-write
```

After a promotion the fleets find the new primary by themselves. In the run, with 5 requests per second per region, each region answered `503` for about 48 seconds, both served again 3 to 4 seconds after the promotion, no data was lost and nothing was redeployed.

A region cut off from the database refuses what needs it with `503` and calls no provider: 1,657 of 1,680 requests were refused in the test, and the region served again when the path came back.

## A longer admission timeout far from the primary

A region far from the primary pays several round trips per request: between us-central1 and us-east1 that added about 0.66 s per request. Each database step that admits a request was bound by a fixed 2 seconds, and under concurrent budget traffic nearly every request in the second region failed with `503`. The bound is now a setting, `storage.database.admission_timeout` (default `2s`, `250ms` to `30s`, restart required):

```yaml
storage:
  database:
    max_connections: 25
    connect_timeout: 1s
    admission_timeout: 5s
```

It stays fail-closed: a step that does not finish in time still refuses the request.

## Two more additions from the run

- **Exact cache metrics.** On GKE the exact cache missed on every embeddings request and `/metrics` showed nothing about it. `gateway_exact_cache_lookups_total` and `gateway_exact_cache_stores_total` now count hits, misses, bypasses and skipped stores with a fixed reason, and the shipped alert `GatewayExactCacheNotStoring` fires when answers are skipped and none is stored.
- **Helm `service.annotations`.** Annotations of the gateway Service pass through unchanged, for the settings a cloud load balancer controller reads there, such as the GKE NEG and BackendConfig reference.

None of this has a feature flag, and it is in both editions. The guide, [Run on Kubernetes in production](https://m7gtw.com/docs/operate/kubernetes-production/), goes from one node to several regions with the measured numbers, and the validation kit is `deploy/validation/gke-multiregion/`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
