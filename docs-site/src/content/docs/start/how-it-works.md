---
title: "How it works"
description: "This page follows a request from the moment it arrives until the response goes back to the app: twelve stages, from correlation to measurement. Each stage ex..."
---

This page follows a request from the moment it arrives until the response goes back to the app: twelve stages, from correlation to measurement. Each stage exists only if its flag is on.

- Checks come first: key, permissions, guardrails, limits and budget run before the cache and before any provider is called.
- The gateway is stateless; PostgreSQL is the system's only state.

## The path of a call

1. **Correlation.** The request gets a `request_id` and a `traceparent`, or inherits the ones the client sent. Both are carried through to the end.
2. **Authentication.** The client's key is checked by its hash, in PostgreSQL, on every request. A missing, revoked or expired key gets `401 unauthorized`; if the database is down, a managed key fails closed. JWTs from an IdP and ephemeral realtime tokens are also accepted.
3. **Authorization.** The gateway checks the route scope (`route:chat`...), the key's model allowlist, the team policy and the organization ceiling. Anything outside that: 403 (a model outside the key's or the team's allowlist gets `403 model_forbidden`).
4. **Validation.** The body is read with a size limit and a deadline, and the JSON must be unambiguous. By default the limit is 1 MiB on chat and 8 MiB on the other routes ([HTTP input limits](/docs/operate/http-input-limits/)). The alias must declare the requested capability, or the request gets `422 capability_unsupported`.
5. **Input guardrails.** The team's policies mask or block sensitive data before anything is sent.
6. **Limits and budget.** RPM is checked, and budget and TPM are **reserved** atomically in PostgreSQL. No balance left: 429 (`rate_limit_exceeded` for a rate limit, `quota_exceeded` for a budget or token limit, with a `Retry-After` header when the window says when it reopens).
7. **Cache.** With the policy on, a hit in the exact or semantic cache returns the response without calling the provider. Authorization and limits have already been applied before the cache.
8. **Routing.** Among the alias's targets, the gateway chooses by weight, latency, cost, load, tags or the meaning of the question, respecting the circuit breaker and each target's concurrency ceiling.
9. **Translation and sending.** If the provider does not speak the OpenAI format, the protocol adapter translates the request, or refuses with 422 whatever has no equivalent. The provider credential is added here; the client's key never leaves the gateway.
10. **Fallback.** A transport error, 429 or 5xx before the first byte of the response makes the gateway try the next target. Once the response has started, there is no new attempt.
11. **Response.** The response comes back in the OpenAI format, streaming when requested. Output guardrails can mask or block non-streaming responses.
12. **Measurement.** The gateway:
    - records tokens, latency, status and estimated cost;
    - settles the budget reservation;
    - feeds analytics, metrics and traces;
    - if configured, sends the capture to evals and the record to log destinations.

    Prompts and responses do not go to logs or telemetry.

## Where each piece lives

| Piece | Role |
|---|---|
| **Gateway** (Go binary) | Stateless; several replicas behind a load balancer |
| **PostgreSQL** | Keys, managed configuration, usage, budgets, audit, evals. It is the system's only state |
| **Redis or Memcached** (optional) | Exact cache shared between replicas |
| **OTLP Collector, Prometheus, Grafana** (optional) | Telemetry outside the request path; the gateway works without them |
| **Console** (`/ui`) and **documentation** (`/docs/`) | Served by the gateway itself |

## Failures

- **Database down:** inference continues with the last configuration snapshot. Managed keys, RPM and budgets fail closed.
- **Provider down:** fallback and circuit breaker.
- **Cache down:** the gateway continues without a cache.
- **Incident:** the emergency stop cuts all inference traffic at once.

[Continuity](/docs/security/business-continuity/) · [Incident response](/docs/security/incident-response/).

## Try it

The [Quickstart](/docs/start/quickstart/) runs one call through these stages on your machine; [routing and resilience](/docs/features/feature-routing/) shows how to configure the routing and fallback stages.
