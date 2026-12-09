---
title: "Canary routing"
description: "A canary sends a share of an alias's traffic to one new target while the rest stays on the targets you trust. Promotion is always a human save. A canary:"
---

A canary sends a share of an alias's traffic to one new target while the rest stays on the targets you trust. Promotion is always a human save. A canary:

- keeps each key or session on its side;
- can copy traffic to a shadow target whose answers are thrown away;
- rolls back automatically when the canary misbehaves;
- keeps every saved version of the alias so you can roll back in one click.

Four flags, all off by default:

| Flag | Kind | What it turns on |
| --- | --- | --- |
| `canary_routing` | model policy (plan right) | The split of an alias with a `canary` policy |
| `canary_shadow` | operator, requires `canary_routing` | Shadow copies (`canary.shadow`) |
| `canary_auto_rollback` | operator, requires `canary_routing` | Automatic rollback (`canary.auto_rollback`) |
| `routing_versions` | operator, requires `admin_model_editor` and PostgreSQL | Versioned alias configuration with rollback |

This is the gateway's own canary between provider targets. Canaries of the gateway release itself (Argo Rollouts, Flagger, a mesh) stay with your delivery tool; the [N-1/N upgrade test](/docs/operate/upgrade-n1-n/) covers two releases on one database.

## How to turn it on

```yaml
features:
  canary_routing: true
  canary_shadow: true
  canary_auto_rollback: true
  routing_versions: true
models:
  - id: chat
    capabilities: [chat]
    targets:
      - {provider: primary, model: gpt-4.1-mini}     # 0: stable
      - {provider: primary, model: gpt-5-mini}       # 1: canary
      - {provider: lab, model: candidate-2026-11}    # 2: shadow
    canary:
      target: 1
      percent: 10
      sticky: key              # key (default), session or request
      shadow:
        target: 2
        percent: 50
        max_concurrency: 4
      auto_rollback:
        min_requests: 20
        max_error_rate: 0.2
        max_latency: 4s
        window: 5m
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `canary.target` | required | Index of one of the alias's `targets` | The canary target |
| `canary.percent` | required | 0 to 100 | The share of keys, sessions or requests on the canary side |
| `canary.sticky` | `key` | `key`, `session` (the session header, else the key) or `request` (a new draw each request) | What keeps a caller on its side |
| `canary.header` | `X-Gateway-Session-Id` | 1 to 64 letters, digits or dashes, never a credential or hop-by-hop header; sticky `session` only | The session header |
| `canary.shadow.target` | required with `shadow` | Index of another target than the canary | The shadow target |
| `canary.shadow.percent` | 100 | 1 to 100 | Share of eligible requests copied |
| `canary.shadow.max_concurrency` | 4 | 1 to 64 copies in flight for the alias, per replica (64 for every alias together) | Bound on concurrent shadow copies |
| `canary.auto_rollback.min_requests` | 20 | 5 to 10,000 | Canary outcomes in the window before a decision |
| `canary.auto_rollback.max_error_rate` | 0.5 | 0.01 to 1 | Failure share that rolls the canary back |
| `canary.auto_rollback.max_latency` | unset: latency never triggers | 1ms to 10m | Mean header latency of buffered answers that rolls the canary back |
| `canary.auto_rollback.window` | 5m | 1m to 1h | The window the outcomes are counted in |
| `canary.auto_rollback.evaluation_teams` | empty: no team may | At most 64 team IDs, no repeats | Teams whose [route experiments](/docs/features/route-experiments/) may roll back on quality |

Rules for the policy:

- At least one target must stay stable (neither canary nor shadow).
- The canary and shadow targets need a provider and model that no other target of the alias uses. Routing tells targets apart by provider and model, so a "same model, new parameters" canary needs its own provider connection.
- The policy cannot combine with `auto_route`, `passthrough` or a wildcard alias.

In the console it lives in the model editor (**Model catalog → Edit routing → Canary**); the API is the model `PUT` with the `canary` object. The policy is validated even with the flags off.

A policy outside these rules fails to load with a message such as `model "chat" canary requires at least one stable target besides the canary and shadow targets`, `model "chat" canary and shadow targets need a provider and model no other target of the alias uses` or `model "chat" canary cannot combine with auto_route or passthrough`.

### `canary_routing` flag

| Field | Value |
| --- | --- |
| What it does | Applies an alias's `canary` policy: a keyed digest of the key or session draws its side once, the stable side never reaches the canary or shadow target and the canary side tries the canary target first |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The split runs on every route listed below; routing status adds `canary` |
| When off | An alias with a policy routes only to its stable targets (the kill switch); the policy stays validated |
| Requires | Nothing else. With [plans](/docs/features/entitlements/), the team's `canary_routing` entitlement |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/canary_routing` when `feature_management` is on |

```yaml
features:
  canary_routing: true
```

## How the split works

- **The side is drawn once.** With `sticky: key` (or `session`), the side comes from an HMAC of the organization, team, key, alias and session value, keyed by the deployment (see [keyed pin IDs](/docs/features/routing-and-admission/#sticky-routing-affinity)): every replica draws the same side for the same key, with no shared state. A key stays on its side while the percent holds; raising the percent only moves more keys to the canary. With `sticky: request` each request is drawn at random.
- **The stable side never reaches the canary or the shadow.** The split removes those targets from the candidates before any strategy runs, the way tag routing does: weights, latency routing, adaptive order and affinity work inside the side as usual.
- **The canary side tries the canary first**, then falls back to the stable targets in their usual order. Fallback, retries, circuit breakers, admission limits and budgets are unchanged.
- **A continuation** (a Responses request with `previous_response_id` or a conversation) is not split, whatever the flag: it keeps every target except the shadow, so it reaches the provider holding its state; when that provider is not a candidate the answer is `409 continuation_target_unavailable`. Other single-send calls (native skills, hosted tools) are split like any request.
- **With `canary_routing` off**, an alias with a policy routes to its stable targets only. Turning the flag off is the kill switch.
- If tag routing or target conditions leave no target on the request's side, the answer is `503 no_eligible_target`.

Applies to Chat Completions and the routes translated through it, the native operation routes (Messages, Responses, embeddings, moderations, rerank, images and the others) and native Gemini `generateContent`.

## Shadow copies

With `canary_shadow`, a sample of eligible requests is copied in the background to the shadow target:

- **Eligible:** stateless Chat Completions, embeddings, moderations, rerank, Messages and Responses sent by a client; Responses only with `"store": false`, so no stored response is left at the shadow provider. No copy starts while the replica drains. Never stateful calls (continued Responses, native skills), images, audio, video, files, batches or realtime, and never the gateway's own internal calls.
- **The copy is the client's body**, sent as the same key to the same route, with only the `anthropic-version`, `anthropic-beta` and `openai-beta` headers; no idempotency key, session or tag header. It runs the alias pipeline again (guardrails, budgets, quota) and reaches only the shadow target, once.
- **Never affects the caller.** It starts after the caller's request was admitted and routed, runs on its own context with the alias's request timeout (at most 10 minutes), and its answer is discarded. It reads and writes no exact, semantic or chat answer cache, makes no fallback, capture or affinity pin, and is not counted against the caller's RPM.
- **Charged and logged as shadow.** Its usage is recorded and charged to the same key, team and attributed customer, with the usage tag `shadow=true` (source `gateway` with tag provenance) and the request ID `<request>-shadow`. It counts against budgets, TPM and TPD like any request of the key (only RPM and per-model rate limits leave it out), so a key near its token limit should not be shadowed at a high `percent`. The gateway's own nested calls of a copy (guardrails, summaries) are ordinary internal calls.
- **Bounded.** Past `max_concurrency` copies of the alias (or 64 in all) a copy is dropped and counted.

### `canary_shadow` flag

| Field | Value |
| --- | --- |
| What it does | Copies a sample of stateless requests in the background to `canary.shadow.target`, as the same key and charged to it, with the answer discarded |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Eligible requests are copied at `canary.shadow.percent`, bounded by `max_concurrency`; caches are bypassed; never for files, batches, realtime or stateful calls |
| When off | No copy is sent; the shadow target is still never reached by the stable or canary side |
| Requires | `canary_routing`. It is an operator control, not a plan right. Each copy costs a provider call on the shadow target |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/canary_shadow` when `feature_management` is on |

```yaml
features:
  canary_routing: true
  canary_shadow: true
```

## Automatic rollback

With `canary_auto_rollback`, every outcome of the canary target counts: transport failures, `401`, `403`, `408`, `429` and `5xx` are failures (as for [adaptive routing](/docs/features/adaptive-routing/)), and buffered successful answers give a header latency. Once the window holds `min_requests` outcomes, a failure share above `max_error_rate` or a mean latency above `max_latency` rolls the canary back:

1. On that replica the canary percent becomes 0 at once: new requests go to the stable side.
2. With `routing_versions` and PostgreSQL, the gateway saves the alias with `percent: 0` as a routing version (`source: auto_rollback`, actor `system:canary_auto_rollback`, audit action `model.auto_rollback`), so every replica and the console follow. The write uses the configuration version, so a concurrent human save or another replica's rollback wins and this one stops (`rollback_stored`: `stored` once the live alias shows percent 0, `superseded`, `conflict`, `failed`, `file_owned` when the GitOps file owns the alias, or `local` without the store).

Raising the percent again, or making the canary the stable target, is a normal save by a person.

### `canary_auto_rollback` flag

| Field | Value |
| --- | --- |
| What it does | Sets the canary percent to 0 when the canary target's error rate or mean latency in the window passes its threshold |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The rollback applies on the replica at once and is written as an audited routing version when the store allows; promotion stays a human action |
| When off | `canary.auto_rollback` is not evaluated and the canary keeps its percent; [route experiments](/docs/features/route-experiments/) cannot use guarded rollback |
| Requires | `canary_routing`; `routing_versions` and PostgreSQL to store the rollback for every replica (otherwise it stays `local`). It is an operator control |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/canary_auto_rollback` when `feature_management` is on |

```yaml
features:
  canary_routing: true
  canary_auto_rollback: true
```

A team can also roll the canary back on **quality**: a [route experiment](/docs/features/route-experiments/) with guarded rollback scores both sides with one of its evaluators and uses this same rollback (reason `evaluation_pass_rate`) when the canary's pass rate falls more than `max_drop` points below stable. It only acts on an alias that has `auto_rollback` here and lists the experiment's team in `auto_rollback.evaluation_teams` (at most 64 team IDs; empty, no team may).

## Routing versions and rollback

With `routing_versions`, every console or API save of an alias records the saved model as an immutable version (table `gateway_routing_versions`), in the same transaction as the save. The first versioned save of an alias also records the model it replaced as version 1 (`baseline`). The newest 50 versions are kept per alias.

- `GET /api/v1/admin/models/{id}/routing-versions` (`models:read`) lists them, newest first: version, source (`baseline`, `save`, `rollback`, `auto_rollback`), actor, request ID, configuration version, time and the stored model.
- `POST /api/v1/admin/models/{id}/routing-versions/{version}/rollback` with `{"version": <configuration version>}` (`models:manage`, CSRF) saves that version's model again as a new version (`source: rollback`, `rolled_back_from`). It goes through every check of a model save: permissions, license, GitOps file ownership, validation and the configuration version (`409` when it changed). The audit action is `model.rollback`.
- In the console: **Model catalog → Edit routing → Routing versions**, with **Roll back to vN** on each earlier version.

### `routing_versions` flag

| Field | Value |
| --- | --- |
| What it does | Records every console or API save of a model as an immutable version (the last 50 per alias), listed in the model editor and rolled back in one click as a new audited save |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Saves write a version in the same transaction; the list and rollback endpoints answer |
| When off | Saves record no version; both endpoints answer `404 feature_disabled` ("Routing versions are disabled"); stored versions stay in the table |
| Requires | `admin_model_editor` and PostgreSQL (without the store the endpoints answer `503 storage_unavailable`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/routing_versions` when `feature_management` is on |

```yaml
features:
  admin_model_editor: true
  routing_versions: true
```

## How to monitor it

`GET /api/v1/admin/routing-status` (global `providers:read`) adds `canary_routing` and `canary`: per alias, the configured and effective percent, stickiness, stable and canary outcomes and failures, the window's outcomes, failures and mean latency, whether it rolled back (when, why, whether it was stored), and the shadow counters (sent, answered, failed, dropped at the bound, sampled out, not eligible, in flight). The console shows them in **Providers → Routing & destination capacity → Canary routing**. With Prometheus, `/metrics` adds `gateway_canary_requests_total{side="stable"|"canary"}`, `gateway_canary_rolled_back` and `gateway_canary_shadow_total{result="sent"|"dropped"|"failed"}`, with no alias, key or tenant label.

## Limits

- Counters, the rollback window and shadow bounds are per replica. The side of a key is the same on every replica that shares the provider encryption key (or the session signing key); without either key each replica draws its own sides, and during a provider-key rotation replicas on the old and new key can disagree until all restarted.
- Routing versions record console and API saves and rollbacks while `routing_versions` is on; deletes, GitOps applies and saves made with the flag off are not versions, so the version before the newest is not always the state right before it. Rolling back a deleted alias creates it again.
- A rollback is replayed through the model `PUT`, so it appears as two requests in the request log and metrics.
- A local rollback without the store lasts until the policy changes.
- Rotating the provider encryption key redraws every key's side once.
- Shadow copies add load and cost on the shadow target and run the guardrails again; size `percent` and `max_concurrency` accordingly.
