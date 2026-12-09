---
title: "Destination health and circuit breakers"
description: "Use passive circuits to stop repeatedly calling a failing destination. Add explicit active checks when a provider supplies a suitable health or metadata endp..."
---

Use passive circuits to stop repeatedly calling a failing destination. Add explicit active checks when a provider supplies a suitable health or metadata endpoint. Both can share observations through the existing PostgreSQL database; Redis is not required.

These controls restrict eligible destinations. They grant no model access, add no retry and never replay a response after its first byte. Authentication, team/model permissions, conditions, financial admission and captured provider transport remain authoritative.

## Defaults and flags

| Flag | Default | Behavior |
| --- | --- | --- |
| [`circuit_breaker`](#circuit_breaker-flag) | Enabled in the bundled configuration | Existing passive circuit around Chat, operations, native Gemini, passthrough and video attempts |
| [`active_health_checks`](#active_health_checks-flag) | Disabled | Background checks only for targets with an explicit `health_check` |
| [`health_based_routing`](#health_based_routing-flag) | Disabled | Restricts new alias work using checks; requires `active_health_checks` |
| [`shared_circuit_breaker`](#shared_circuit_breaker-flag) | Disabled | Uses PostgreSQL admission/completion instead of process-local passive state; requires `circuit_breaker` |
| [`resilience_management`](/docs/features/resilience-management/#resilience_management-flag) | Enabled in the bundled configuration | Existing versioned API/console policy editor |

With the new flags disabled, circuits remain process-local. A replica restart or configuration replacement resets that local state. Up to 4,096 destinations are admitted; the gateway rejects additional destinations rather than evicting an open circuit.

A flag whose dependency is off makes the configuration invalid: the gateway refuses it with `edition flag <flag> requires <dependency>`.

### `circuit_breaker` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the process-local passive circuit breaker per upstream destination |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Chat, operations, native Gemini, passthrough and video attempts pass through the circuit: `failure_threshold` consecutive transport/429/5xx failures open it for `open_duration`, and an open destination is excluded |
| When off | Every attempt is sent with no circuit admission; `shared_circuit_breaker` and `resilience_management` cannot be on |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/circuit_breaker` when `feature_management` is on |

```yaml
features:
  circuit_breaker: true
```

### `shared_circuit_breaker` flag

| Field | Value |
| --- | --- |
| What it does | Moves passive circuit admission and completion from process memory to PostgreSQL, shared by every replica |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Failures, cut streams and half-open claims seen by different replicas add up in the shared row; each admission is one database action bounded by `resiliency.state_timeout`, and an admission database error fails closed with `503` before provider dispatch |
| When off | Circuits stay process-local and reset on a replica restart or configuration replacement |
| Requires | `circuit_breaker` and the PostgreSQL database; without storage the attempt fails before dispatch |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/shared_circuit_breaker` when `feature_management` is on |

```yaml
features:
  circuit_breaker: true
  shared_circuit_breaker: true
```

### `active_health_checks` flag

| Field | Value |
| --- | --- |
| What it does | Runs read-only background checks for targets that declare a `health_check`, and stores the observations in PostgreSQL |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Each eligible target is probed every `interval` with the provider's primary credential; no client payload is forwarded, no inference is run or billed, and the response body is not retained |
| When off | No probe runs; **Providers → Resilience** and `GET /api/v1/admin/resilience?version=2` report health as disabled; `health_based_routing` cannot be on |
| Requires | A `health_check` on each target to monitor, and the PostgreSQL database (without storage no check runs) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/active_health_checks` when `feature_management` is on |

```yaml
features:
  active_health_checks: true
```

### `health_based_routing` flag

| Field | Value |
| --- | --- |
| What it does | Restricts new alias work to targets whose fresh health observation allows them |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Unhealthy destinations are excluded; unknown or stale results follow `unknown_policy`; if every candidate is excluded, the request fails before dispatch |
| When off | Observations do not change routing: every target stays eligible whatever its observed health |
| Requires | `active_health_checks` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/health_based_routing` when `feature_management` is on |

```yaml
features:
  active_health_checks: true
  health_based_routing: true
```

## Configure passive circuits

```yaml
features:
  circuit_breaker: true
  shared_circuit_breaker: true
resiliency:
  circuit_breaker:
    failure_threshold: 3
    open_duration: 30s
  shared_circuit:
    half_open_lease: 30s
```

| Parameter (under `resiliency`) | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `circuit_breaker.failure_threshold` | `3` | 1–100 | Consecutive transport/429/5xx failures before opening |
| `circuit_breaker.open_duration` | `30s` | 1s–10m | Time before a half-open attempt |
| `shared_circuit.half_open_lease` | `30s` | 1s–10m, whole milliseconds | Database-clock exclusive claim for a shared half-open attempt; late completions are token-fenced |

A value outside its bounds stops the configuration from loading (`resiliency.circuit_breaker.failure_threshold must be 1..100`, `resiliency.circuit_breaker.open_duration must be 1s..10m`). The same keys can be edited at run time through [policy management](/docs/features/resilience-management/).

Closed admits requests and counts consecutive failures. Open excludes the destination until its deadline. Half-open admits one test while its claim is valid. A success or ordinary client error closes it; another failure reopens it. Canceled requests and requests known not to have been sent are neutral and release their claim.

### How cut streams count

The passive result is recorded at response headers, before copying a stream. A later stream interruption never introduces a retry, but it counts:

- when the provider cuts an answer that had already started (the client reads a `stream_interrupted` error event), the destination gets one more failure;
- an answer that merely starts does not clear failures left by cut streams; an answer relayed whole does;
- a client that hangs up, a deadline of the request and an administrative stop are not counted.

A destination that accepts requests and drops their streams therefore opens its circuit at `failure_threshold` cut answers in a row, and a half-open probe whose own answer is cut reopens it at once.

With `shared_circuit_breaker` the same holds across replicas: the cut and the pending mark are kept in the shared row (migration 205), so cut answers seen by different replicas add up. Native stateful Responses preserves its existing pinning and fallback rules. Realtime and unrelated resource helpers do not acquire a new passive circuit merely because shared state is enabled.

## Configure active checks

Declare a fixed read-only provider-relative endpoint on each target that should be monitored. The endpoint must actually exist for that provider; the following `/models` example is appropriate only when that account/API supports it.

```yaml
features:
  active_health_checks: true
  health_based_routing: true
resiliency:
  health_checks:
    interval: 30s
    timeout: 5s
    stale_after: 90s
    max_concurrent: 4
    failure_threshold: 2
    success_threshold: 1
    unknown_policy: deny
models:
  - id: chat-primary
    capabilities: [chat]
    targets:
      - provider: openai
        model: gpt-5.4-nano
        health_check:
          path: /models
          method: GET
          success_statuses: [200]
```

`path` is required and joins the configured provider BaseURL. It cannot select another host, add a query/fragment, traverse directories or use ambiguous path escapes. `method` defaults to GET; HEAD is the other supported method. Expected statuses default to `[200]`, with one to sixteen distinct 2xx codes.

| Parameter (under `models[].targets[]`) | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `health_check.path` | required | A fixed provider-relative path: no other host, query, fragment, traversal or ambiguous escape | Path of the probe, joined to the provider's base URL |
| `health_check.method` | `GET` | `GET` or `HEAD` | The HTTP method of the probe |
| `health_check.success_statuses` | `[200]` | 1–16 distinct 2xx codes | The answers that count as healthy; any other status is a failed observation |

An invalid target check stops the configuration from loading with `invalid target health check` or `invalid target health statuses`.

The check uses the provider's primary credential and captured CA/mTLS/proxy settings. It forwards no client payload or bearer credential. The response body is not retained, logged or interpreted as inference usage. A successful metadata endpoint proves only that endpoint/authentication: it does **not** certify model inference, remaining quota or every member of a credential pool. No automatic paid inference probe is performed, and a successful probe never closes a passive circuit.

| Parameter (under `resiliency.health_checks`) | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `interval` | `30s` | 1s–1h | Cadence for an eligible target check |
| `timeout` | `5s` | 100ms–1m | Bound on one check; a timeout is a failed observation |
| `stale_after` | `90s` | At least `interval` plus `timeout`, at most 24h | Freshness limit of an observation |
| `max_concurrent` | `4` | 1–64 | Worker concurrency for checks |
| `failure_threshold` | `2` | 1–100 | Consecutive failed checks before unhealthy |
| `success_threshold` | `1` | 1–100 | Consecutive successes before healthy |
| `unknown_policy` | `deny` | `deny` or `allow` | What a configured check with no fresh result means for routing |

Durations take whole milliseconds. A value outside these bounds stops the configuration from loading with `invalid active resilience duration` or `invalid active health policy`.

Targets without a configured check remain eligible. With health routing enabled, unhealthy destinations are excluded; unknown or stale results follow `unknown_policy`. If every candidate is excluded, the request fails before dispatch; the gateway does not silently override the policy. Background shutdown/cancellation is neutral. Removing a target or replacing its captured identity/policy fences old results.

## Shared state and failure behavior

PostgreSQL coordinates probe claims, freshness and optional shared circuits across replicas. Destinations are namespaced by captured account/credential-pool/network and policy identity. Current-version rows are bounded; obsolete completions cannot restore a replaced generation.

| Parameter (under `resiliency`) | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `state_retention` | `24h` | 10m–30d, whole milliseconds, at least `stale_after`, `half_open_lease` and `open_duration` | How long idle shared rows are kept before database-clock cleanup |
| `state_timeout` | `2s` | 100ms–1m, whole milliseconds | Bound on one shared-state action; distinct from PostgreSQL pool acquisition and per-statement timeouts |

```yaml
resiliency:
  state_retention: 24h
  state_timeout: 2s
```

Database-clock idle cleanup excludes active leases and removes unused material namespaces after rolling credential/network changes. Status shows the responding replica’s captured namespaces; it never claims an opaque material identity is newer than another.

Lease exclusivity lasts until the database deadline. A stalled old network call can overlap a new owner after lease expiration; its stale token cannot overwrite the new result. This is not an exactly-once network execution promise.

A shared admission database error fails closed with 503 before provider dispatch. A completion-write error is logged with request/trace correlation and does not replace a valid provider response. Health probes have their own correlated metadata events; they are not billed inference events. Observability exporters do not gate traffic.

Health eligibility applies to new alias work. Reads, polling and deletion of existing owned objects retain their original provider; an unhealthy destination never reroutes an object to another account. Signed continuation unavailability is reported as unavailability, without pretending the signed ID is invalid.

## Monitor and edit

**Providers → Resilience** shows policy separately from observations, with local/shared scope, freshness, unknown/unhealthy results and in-flight claims. Refresh reads observations; it does not run inference. Global viewers read; authorized administrators/operators edit, subject to operational flags and license ceilings. See [policy management](/docs/features/resilience-management/).

`GET /api/v1/admin/resilience?version=2` selects the new observation contract. Default/version1 retains the historical process projection. `GET /api/v1/admin/resiliency?version=2` selects the new policy projection. Older clients remain on their existing response shape; they cannot infer shared health from a process-only view.

Upgrade all replicas before enabling the new flags or persisting target policies. Back up PostgreSQL and follow the [migration procedure](/docs/operate/operations/). Keep earlier writers stopped while applying a newer schema; downgrading requires the documented backup/configuration procedure. Configuration changes apply to new attempts; admitted streams retain their captured state.

## See also

- [Policy management](/docs/features/resilience-management/)
- [Routing and admission](/docs/features/routing-and-admission/)
- [Provider network profiles](/docs/features/provider-network/)
- [Kubernetes availability](/docs/operate/kubernetes-availability/)
