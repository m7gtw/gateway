---
title: "Metrics behind a key, and refusals that name the policy"
description: "Require a scoped key on /metrics, scrape through a TLS sidecar with the Helm ServiceMonitor, and read which rate policy refused a request in the 429 message."
date: 2026-12-04
author: team
category: article
tags: [observability, security, configuration]
docs:
  - title: Metrics authentication
    href: /docs/features/observability/#metrics-authentication
  - title: The Helm ServiceMonitor
    href: /docs/operate/operations/#servicemonitor
  - title: The 429 answer of a rate policy
    href: /docs/features/rate-limits/#the-429-answer
  - title: Where spend by origin is read
    href: /docs/features/evaluation-tracing/#where-you-read-it
draft: false
---

Four small changes for the people who operate the gateway: `/metrics` can require a credential, the Helm ServiceMonitor can scrape over TLS, a rate-limit refusal says which policy refused, and the spend of guardrails and judges is documented as its own lines.

## A key for `/metrics`

By default `/metrics` answers anyone who reaches it, and a network or ingress policy keeps it private. When the network cannot do that, turn `metrics_auth` on. `/metrics` then answers only a bearer gateway key that holds the `metrics:read` scope.

```yaml
features:
  metrics_endpoint: true
  metrics_auth: true
keys:
  - id: prometheus
    principal: prometheus
    team: platform
    kind: service_account
    sha256_env: PROMETHEUS_KEY_SHA256
    scopes: [metrics:read]
```

The scrape key reads the metrics and nothing else, and it can be revoked or rotated like any key. The shared admin token is refused here. Only a global administrator grants the scope, since the series cover every team: in the console, **Virtual keys → Create key**, tick **Metrics scrape (metrics:read)**.

Without a bearer the answer is `401`. A valid key without the scope gets `403 scope_forbidden`. If the key lookup fails, the answer is `503`, never the series.

With the Helm chart, the ServiceMonitor reads the key from a Secret, so the value never appears in the rendered manifest:

```yaml
serviceMonitor:
  enabled: true
  authorization:
    secretName: prometheus-m7gtw
    key: token
```

The install notes warn when an Ingress routes `/metrics` while the flag is off.

## ServiceMonitor over TLS

The gateway serves plain HTTP. When a sidecar proxy or a service mesh serves the Pod's `http` port over TLS, set `serviceMonitor.scheme: https` and, if needed, `serviceMonitor.tlsConfig`. The chart refuses `tlsConfig` without `https`, where Prometheus would ignore it.

## A 429 that names its policy

A `429 rate_limit_exceeded` now gives the policy ID, its limit, its window and the reset in UTC, as budget refusals already did:

```json
{"error": {"code": "rate_limit_exceeded", "message": "Inference request limit exceeded: policy chat-minute allows 60 requests per minute; it resets at 2026-11-26T15:04:00Z"}}
```

The text is the same on every route a policy counts, passthrough and the Realtime `error` event included. `Retry-After` is unchanged. The message carries only the operator's policy ID, never a counter or another subject's ID.

## Guardrail and judge spend apart

With evaluation tracing on, a guardrail check that calls a model is the `guardrail` line of `by_helper_kind`, and a judge is the `evaluation` line of `by_origin`, on `GET /api/v1/admin/valuation` and in **Cost estimates**. Neither is mixed into the application's spend. A moderation check without a price counts as unknown, never as zero.

`metrics_auth` is off by default, requires `metrics_endpoint` and is in the Community edition. The other three changes have no flag of their own.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
