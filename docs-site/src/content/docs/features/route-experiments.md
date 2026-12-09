---
title: "Route experiments"
description: "A route experiment scores the two sides of a canary alias with one of your evaluators, and can roll the canary back when its quality falls."
---

A route experiment scores the two sides of a [canary](/docs/features/canary-routing/) alias with one of your [evaluators](/docs/features/evaluators/), and can roll the canary back when its quality falls.

- **What it compares.** A canary already splits an alias's traffic between a stable side and a canary side. For each side the experiment reports how many of your team's traces went there, how many passed and failed the evaluator, their errors, tokens, cost per trace and p95 duration, and how much better or worse the canary is.
- **Guarded rollback.** With **guarded rollback** the gateway rolls the canary back when its pass rate falls too far below stable.
- **No extra plumbing.** No feature flag service and no subject tag are needed: the side of a trace is the gateway's own routing decision, recorded on the trace (`canary.side`).

## Turn it on

### `route_experiments` flag

| Field | Value |
| --- | --- |
| What it does | Turns on route experiments: Evals → Route experiments in the console and the `/api/v1/admin/route-experiments` routes |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A team creates experiments on canary aliases, reads the per-side readout and may ask for guarded rollback; the monitor scheduler reads every running experiment with guarded rollback on each tick |
| When off | Every route on this page answers `404 feature_disabled`, and the scheduler judges no experiment. Nothing else changes with the flag off |
| Requires | `canary_routing`, `evaluators` and `span_store`. A tenant resource: with plan entitlements a team's plan must include it (otherwise `403 entitlement_forbidden`). Guarded rollback also needs `canary_auto_rollback` and `routing_versions` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/route_experiments` when `feature_management` is on |

```yaml
features:
  route_experiments: true
  canary_routing: true
  evaluators: true
  span_store: true
```

### Permissions

| Permission | Who holds it |
| --- | --- |
| `route_experiments:read` | Every built-in role that reads evals, within its teams |
| `route_experiments:manage` | Team administrators of their teams, administrators everywhere |

## How to run one

1. **The operator gives the alias a canary policy** (`canary` on the model, flag `canary_routing`).

   For guarded rollback the operator also turns on `canary_auto_rollback`, sets `canary.auto_rollback` on the alias and lists your team in `canary.auto_rollback.evaluation_teams`. The alias is shared, so the operator names whose quality verdict may roll it back, team by team.

   ```yaml
   models:
     - id: support-chat
       canary:
         target: 1
         percent: 10
         auto_rollback:
           max_error_rate: 0.2
           evaluation_teams: [support]   # at most 64 team IDs; empty: no team may
   ```

2. **Your team has an evaluator live on the alias's traffic**, with pass criteria: Evals → Evaluators, scope span or trace, a filter such as `model:support-chat`.
3. **Create the experiment**: Evals → Route experiments → New experiment, or the API.

   ```http
   POST /api/v1/admin/route-experiments

   {
     "team_id": "support",
     "name": "New model on support-chat",
     "alias": "support-chat",
     "evaluator_id": "ev_6a1f0c2b9d3e4f5a6b7c8d9e",
     "min_samples": 50,
     "max_drop": 10,
     "window_minutes": 1440,
     "guarded_rollback": true
   }
   ```

### Experiment fields

| Field | Default | Bounds | Meaning |
| --- | --- | --- | --- |
| `team_id` | required | A team you manage | The team whose traffic and evaluator are read. Never changes |
| `name` | required | 1-120 characters | The experiment's name |
| `alias` | required | An enabled model alias with a canary policy | The alias whose two sides are scored. Never changes |
| `evaluator_id` | required | An evaluator of the experiment's team | The evaluator whose own runs are counted |
| `min_samples` | 50 | 5-100000 | Judged traces each side needs before a decision |
| `max_drop` | 10 | more than 0, at most 100 | Percentage points the canary's pass rate may fall below stable's |
| `window_minutes` | 1440 | 5-10080 | The trailing window the readout reads (never before the experiment started) |
| `guarded_rollback` | false | | Roll the canary back on a regression (needs the operator's opt-in above, and `routing_versions` on so the rollback reaches every replica) |

Limits and common refusals:

- A team holds at most 50 experiments; past it the create answers `409 limit_reached`. Delete an ended one.
- The team and the alias never change; create another experiment instead.
- `guarded_rollback` without the operator's opt-in answers `400 rollback_unavailable`.

## Reading the result

`GET /api/v1/admin/route-experiments/{id}` (and the experiment's page) returns the readout.

### Readout fields

| Field | Meaning |
| --- | --- |
| `traces`, `errors` (per side) | The team's traces that went to the side, and their errors |
| `pass`, `fail`, `judged`, `pass_rate` (per side) | The evaluator's verdicts on the side; `pass_rate` is a percent |
| `cost_usd`, `cost_per_trace_usd` (per side) | Exact decimals; null when unknown |
| `tokens_per_trace`, `p95_ms` (per side) | Tokens per trace and p95 duration |
| `pass_rate_lift` | Canary minus stable, in points |
| `cost_per_trace_lift` | In percent |
| `decision` | One of the four values below |
| `truncated` | An evaluation read reached 2,000 traces, so the counts are lower bounds and no rollback is decided on them. Shorten the window |

### Decisions

| `decision` | When |
| --- | --- |
| `collecting` | A side has fewer than `min_samples` judged traces |
| `holding` | The canary is within `max_drop` of stable |
| `regressed` | The canary is more than `max_drop` points below stable |
| `no_canary` | The alias lost its canary policy |

### What counts as a pass or a fail

Only the evaluator's **own runs** count, by its ID:

- A score a client or a reviewer sent under the same name never counts, nor a [judge guardrail](/docs/features/judge-guardrails/)'s check with the same evaluator.
- A trace with a failing run is a fail, and a pass only without one.
- A reviewer who corrects one of the evaluator's results (with result write access) changes it here too, as everywhere else the result is read.

### Which traffic is read

Only your team's traffic counts, and of it only what was recorded in its current organization; another organization's traces on the same alias never enter your numbers.

The readout reads the span engine the trace explorer reads (the database or the analytics store).

## Guarded rollback

On every tick of the monitor scheduler (`evaluation.monitors.tick`, 1 minute by default) the gateway reads every running experiment with guarded rollback.

When the decision is `regressed` and the alias trusts the experiment's team, the gateway:

1. Sets the canary percent to 0 through the canary auto-rollback: immediately on the replica, and as an audited routing version written once, reason `evaluation_pass_rate`.
2. Ends the experiment as `rolled_back` once the rollback is stored (or held on the replica without the store).

Promotion stays a human action.

:::caution[A rollback that could not be written]
A rollback that could not be written as a routing version (the GitOps file owns the alias, another change came first, the write failed) is logged as `route_experiment_rollback_not_written` and ends the experiment as `stopped` with the reason `rollback_not_written:<state>`. Check the alias by hand.
:::

### Why an experiment ends

| Status | Reason | When |
| --- | --- | --- |
| `rolled_back` | | The canary regressed and the rollback was stored (or held on the replica without the store) |
| `stopped` | `rollback_not_written:<state>` | The rollback could not be written as a routing version |
| `stopped` | `canary_removed` | The alias lost its canary |
| `stopped` | `canary_at_zero` | The canary is already at 0 |
| `stopped` | `evaluator_removed` | Its evaluator was deleted |

Stop an experiment with `POST /route-experiments/{id}/stop`; delete it with `DELETE`. A rollback it made stays: it is a routing version.

## API

| Route | Permission |
| --- | --- |
| `GET /api/v1/admin/route-experiments` | `route_experiments:read` |
| `POST /api/v1/admin/route-experiments` | `route_experiments:manage` |
| `GET /api/v1/admin/route-experiments/{id}` | `route_experiments:read` |
| `PUT /api/v1/admin/route-experiments/{id}` (with `expected_version`) | `route_experiments:manage` |
| `POST /api/v1/admin/route-experiments/{id}/stop` | `route_experiments:manage` |
| `DELETE /api/v1/admin/route-experiments/{id}` | `route_experiments:manage` |

- Change a running experiment with `PUT /api/v1/admin/route-experiments/{id}` (the same fields and `expected_version`). A stale version answers `409 version_conflict`; an ended experiment answers `409 experiment_ended`.
- End it with `POST /api/v1/admin/route-experiments/{id}/stop`.
- Remove it with `DELETE /api/v1/admin/route-experiments/{id}`.

### Audit and logs

Every write is audited (`route_experiment.create`, `.update`, `.stopped`, `.rolled_back`, `.delete`); the watcher logs `route_experiment_regressed` and `route_experiment_ended`.

## See also

[Canary routing](/docs/features/canary-routing/) · [Evaluators](/docs/features/evaluators/) · [Evaluation monitors](/docs/features/evaluation-monitors/) · [Judge guardrails](/docs/features/judge-guardrails/)
