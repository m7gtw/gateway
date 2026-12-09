---
title: "Adaptive routing"
description: "With two or more targets for one alias, the gateway can order them by how healthy each provider connection and its keys have been on its own recent traffic...."
---

With two or more targets for one alias, the gateway can order them by how healthy each provider connection and its keys have been on its own recent traffic. It learns only from real requests and never sends one of its own, so there are no paid health checks. Flag: `adaptive_routing` (off by default).

It weighs:

- recent failures;
- a cooldown after consecutive failures;
- a credential pool with every key cooling;
- requests in flight;
- response-header latency.

It goes further than [latency routing](/docs/features/latency-routing/), which compares only header latency: adaptive routing reacts to errors and rate limits, keeps a bounded history and a decision log, and honors key-pool health.

## How to turn it on

```yaml
features:
  adaptive_routing: true
models:
  - id: chat
    capabilities: [chat]
    adaptive_routing:
      history: 50            # outcomes kept per target
      failure_threshold: 3   # consecutive failures before cooldown
      cooldown: 30s          # how long a cooled target goes last
    targets:
      - {provider: primary, model: gpt-4.1-mini}
      - {provider: secondary, model: gpt-4.1-mini}
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `adaptive_routing.history` | required (the console offers 50) | 10 to 1,000 | How many recent outcomes each target keeps; older ones fall out of the failure share |
| `adaptive_routing.failure_threshold` | required (the console offers 3) | 1 to 100 | Consecutive failures that put a target in cooldown |
| `adaptive_routing.cooldown` | required (the console offers 30s) | 1s to 10m | How long a cooled target goes last; afterwards one real request may try it again |

All three fields are required when the policy exists; the console offers 50, 3 and 30s when you add it.

The policy applies to aliases with two or more targets and the `chat`, `embeddings`, `moderations`, `rerank`, `messages`, `responses` or `generate_content` capability (the last three only order requests with `adaptive_routing_native`, below). It does not combine with target weights, `latency_routing`, `auto_route` or a `routing_strategy` other than `ordered`.

In the console it lives in the model editor (**Model catalog → Edit routing → Adaptive routing**); the API is the versioned model `PUT` with the `adaptive_routing` object. The configuration is validated even with the flag off, and the flag is classified as a model-policy feature for plan entitlements.

A policy outside these rules fails to load with one of:

- `model "chat" adaptive routing requires history 10..1000, failure_threshold 1..100 and cooldown 1s..10m`
- `model "chat" adaptive routing requires at least two targets and chat, embeddings, moderations, rerank, messages, responses or generate_content`
- `model "chat" adaptive routing cannot combine with target weights`
- `model "chat" adaptive routing cannot combine with latency_routing, auto_route or another routing_strategy`
- `model "chat" adaptive routing cannot apply to a wildcard alias`
- `adaptive routing configuration exceeds 4096 aliases`

### `adaptive_routing` flag

| Field | Value |
| --- | --- |
| What it does | Process-local adaptive target order from passive provider and key health: bounded failure history, cooldown after consecutive failures, credential pool availability, in-flight load and header latency, with a bounded decision history; no probing |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Aliases with an `adaptive_routing` policy order their targets by observed health on Chat Completions, embeddings, moderations and rerank; routing status adds `adaptive` |
| When off | The declared order applies immediately, without a migration; the policy stays validated and nothing is recorded |
| Requires | Nothing else. With [plans](/docs/features/entitlements/), the team's `adaptive_routing` entitlement |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/adaptive_routing` when `feature_management` is on |

```yaml
features:
  adaptive_routing: true
```

## Native Messages, Responses and generateContent

With the operator flag `adaptive_routing_native` (off by default, requires `adaptive_routing`), the same policy also orders the native routes of the alias: Anthropic `POST /v1/messages`, OpenAI `POST /v1/responses` and Gemini `POST /v1beta/models/{alias}:generateContent` (and `:streamGenerateContent`), when the alias routes them across two or more targets.

```yaml
features:
  adaptive_routing: true
  adaptive_routing_native: true
models:
  - id: claude
    capabilities: [messages]
    adaptive_routing: {history: 50, failure_threshold: 3, cooldown: 30s}
    targets:
      - {provider: anthropic-primary, model: claude-sonnet-4-5}
      - {provider: anthropic-secondary, model: claude-sonnet-4-5}
```

The guards are the same as on Chat:

- the decision reads the configuration snapshot of the request;
- a cooled target goes last until one recovery trial;
- the destination `admission.max_concurrency` ceiling and circuit breakers still refuse before send;
- only real traffic is observed.

One health history per alias is shared by its capabilities, so a Messages failure also demotes that target for the alias's Chat requests.

Calls that must stay on one target keep their order: a Responses request that is not replayable (`previous_response_id`, `conversation`, a stored `prompt`, `background`, hosted tools or encrypted reasoning items), and Messages with native skills; their outcomes still count. With the flag off these routes keep the declared order and record nothing.

### `adaptive_routing_native` flag

| Field | Value |
| --- | --- |
| What it does | Extends adaptive ordering to the native Anthropic Messages, OpenAI Responses and Gemini `generateContent` routes of an alias with an `adaptive_routing` policy |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Those routes use the same snapshot, cooldown, single recovery trial and destination ceilings; stateful calls keep their single target |
| When off | The native routes keep the declared order and record nothing; Chat Completions and the other capabilities are unchanged |
| Requires | `adaptive_routing`. It is an operator control, not a plan right |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/adaptive_routing_native` when `feature_management` is on |

```yaml
features:
  adaptive_routing: true
  adaptive_routing_native: true
```

## How it decides

Each request orders the targets it may use by, most significant first:

1. **Available before cooling.** A target goes last while it is in cooldown, while another request is trying it after a cooldown (recovery trial), or, for Chat, while its [credential pool](/docs/features/provider-credentials/) has every key cooling (key health, as recorded by the pool's last selection; other capabilities send with the primary key and ignore the pool's state).
2. **Recovery trial first.** A target whose cooldown just ended goes ahead of the others for one request, so it can prove it recovered even while a peer stays healthy.
3. **Lower failure share** over the target's bounded history. An outcome counts for ten cooldowns (5 minutes with `cooldown: 30s`) and then is forgiven, so one transient error does not demote a target for good.
4. **Fewer requests in flight** to that destination: on this replica, plus the other replicas' with [`shared_routing_state`](/docs/features/routing-and-admission/#shared_routing_state-flag) on.
5. **Lower header latency**, a moving average (`0.8 × previous + 0.2 × new`) of the time to the answer of buffered successful calls (for translated protocols this includes reading and translating the answer). A target with no sample yet sorts first, so a new or reset target gets real traffic.
6. **Declared order** breaks any remaining tie.

The order covers the fallbacks too: the next target tried is the next in this ranking. The decision is a pure function of the observed state; there is no randomness, so the same history always gives the same order.

**What counts as an outcome.**

| Event | Counts as |
| --- | --- |
| A transport failure, `401`, `403`, `408`, `429` and `5xx` | A failure of the target (its provider or its key) |
| A gateway deadline (the model's request timeout or a stream clock) that expires before the target answers | A failure of the target |
| For Chat through a credential pool, `401`, `403` and `429` | Nothing against the target: they belong to one key, which the pool cools by itself |
| A successful answer | A success |
| A successful answer the gateway then fails to translate | A failure |
| Other `4xx` answers | Not counted: they belong to the client |
| A client that disconnects, and refusals before send (capacity, circuit breaker, credential pool with no key, network policy) | Not an outcome |

Streams count by their status; only buffered answers feed the latency average.

**Cooldown and recovery.** After `failure_threshold` consecutive failures a target goes last for `cooldown`. When the cooldown ends, the next request puts it first as its recovery trial, and other requests keep treating it as cooling until that trial's result arrives (counted or not) or another cooldown passes; a trial refused before send leaves it cooling for that cooldown. A success clears the cooldown; a failure starts a new one. There is no probe: the trial is a client's own request.

**Pinned and narrowed requests.** A pinned continuation or [tag routing](/docs/features/routing-strategies/#by-tags) narrows the candidates; only those compete, and the state of the others is neither read nor reset. Stateful calls (Responses with server state, native skills) keep their declared order. The [circuit breaker](/docs/features/resilience/), admission limits, quotas and retries apply as before; adaptive routing only changes the order.

## How to monitor it

**Providers → Routing & destination capacity → Adaptive routing observations** shows, for each alias, the decisions made, plus the latest decisions with their reason (`best_health`, `unobserved`, `recovery_trial`, `all_cooling`). For each target it shows:

- its outcomes and failures in the window, and consecutive failures;
- cooldown or recovery trial;
- whether every key of its pool is cooling;
- requests in flight and header latency;
- how often it was the first choice.

The same data is in `GET /api/v1/admin/routing-status` under `adaptive` (`adaptive_routing` tells whether the flag is on), for global sessions with `providers:read`. The last 64 decisions are kept per alias.

## Limits

- **Per replica, except the in-flight count.** Each process has its own outcome history, latency, cooldowns and decisions; there is no consensus across replicas and no persistence, and a restart starts every target unobserved. With [`shared_routing_state`](/docs/features/routing-and-admission/#shared_routing_state-flag) on, only the in-flight count of rule 4 adds the other replicas' requests, as of the last sync (`routing_state.sync_interval`); the `in_flight` shown in the routing status stays this replica's.
- **State reset.** Any edit of the alias or of one of its target providers, or rotating a target's credential, resets that alias's state. Aliases removed from the configuration drop their state. A wildcard alias cannot use the policy.
- **Ceiling:** 4,096 adaptive aliases across the configuration.
- It adds no retry and no request. Turning the flag off or removing the policy goes back to the declared order immediately, without a migration.
