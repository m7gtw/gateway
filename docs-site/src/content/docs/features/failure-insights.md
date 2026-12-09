---
title: "Wasted spend and failure insights"
description: "Usage → Insights answers two questions about a time range: what did we pay for nothing, and what keeps failing."
---

Usage → Insights answers two questions about a time range: what did we pay for nothing, and what keeps failing.

- **Wasted spend** adds up retried sends, failed requests and answers that failed an evaluation.
- **Failure insights** groups failed provider sends, tool calls and gateway errors, each group with a triage status.
- Both are queries over what the gateway already records (the valuation ledger and the stored spans), never a model's guess, so the numbers add up exactly.

## Turn it on

### `failure_insights` flag

| Field | Value |
| --- | --- |
| What it does | Turns on Usage → Insights, `GET /insights/wasted-spend`, `GET /insights/failures` and the triage status of failure groups |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The console shows Usage → Insights and the three routes on this page answer. Both reads are queries over the valuation ledger and the stored spans; no model is called. A triage status and its note are stored per failure group |
| When off | The routes on this page answer `404 feature_disabled`. Nothing else changes with the flag off |
| Requires | `usage_valuation` and `span_store`. A tenant read: with plan entitlements a team's plan must include it |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/failure_insights` when `feature_management` is on |

```yaml
features:
  failure_insights: true
  usage_valuation: true
  span_store: true
```

### Permissions

| Action | Permission | Who |
| --- | --- | --- |
| Read wasted spend | `analytics:read` | Within your teams |
| Read failures | `logs:read` | Within your teams |
| Change a group's status | `insights:manage` | Team administrators of their teams, administrators everywhere |

## Wasted spend

Read the wasted spend of a time range with `GET /api/v1/admin/insights/wasted-spend` and the query parameters below:

```http
GET /api/v1/admin/insights/wasted-spend?from=&to=&team=
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `from`, `to` | The last 7 days | RFC 3339 times, at most 31 days apart | The time range |
| `team` | All teams you read | One team you read | Narrows the read to that team |

The read adds up three kinds, which never count one amount twice:

| Kind | What it is |
| --- | --- |
| `retried_sends` | Every earlier send of a retried or fallen-back request: the request's non-final [charge lines](/docs/features/usage-valuation/), by provider, model, outcome, reason and status |
| `failed_requests` | The final send of a request that ended in an error status, an answer an output guardrail blocked after a billed generation included, by provider, model, problem code (or `guardrail_blocked:<guardrail>`) and status |
| `failed_evaluations` | The final send of a request that answered but failed an evaluation, by evaluation |

Each group carries up to five evidence traces that open in the trace view.

### How amounts are counted

Amounts are exact decimals of what the ledger knows.

A send whose cost is not known (a provider that answered 502 may or may not have generated) is counted in `unknown` and never as zero. When any is unknown the total's `state` is `partial` and the console shows "at least".

### Where wasted spend is read from

- The wasted spend reads the ledger in the database; it has no analytics-store copy.
- With the analytics store as span engine, the failing evaluation results it keeps are read there: at most 5,000 requests per read, `truncated` past it.

## Failure insights

Read the failure groups of a time range with `GET /api/v1/admin/insights/failures` and the query parameters below:

```http
GET /api/v1/admin/insights/failures?from=&to=&q=&status=
```

The read groups the range's failures by team and kind, most frequent first:

| Kind | Grouped by |
| --- | --- |
| `provider_send` | A failed provider send: provider, alias, provider model, outcome (`provider_error`, `transport_failure`) and HTTP status |
| `tool_call` | A failed tool call: server and tool |
| `gateway_error` | A request that failed with no failed send under it (a guardrail that could not check, a quota, a timeout): the problem code and status |

### Query parameters

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `from`, `to` | The last 7 days | RFC 3339 times, at most 31 days apart | The time range |
| `q` | none | A spans-scope query in the [query language](/docs/features/query-language/) | Narrows the spans, so `model:support-chat` or `provider:openai` work |
| `status` | none | `open`, `acknowledged`, `resolved` or `ignored` | Lists only the groups in that triage state |
| `scope` | `spans` | Only `spans` is accepted | The query scope |

### What each group carries

- its count and distinct traces;
- the first and last time seen;
- up to five evidence traces;
- a fingerprint (32 hex characters), which names the group in the triage route.

`gateway_version` is the build of the gateway that answered. The failures read the span engine the trace explorer reads.

## Triage

A group's status is `open` until someone with `insights:manage` sets it. Send the change with `PUT /api/v1/admin/insights/failures/{fingerprint}`, the group's fingerprint in the path:

```http
PUT /api/v1/admin/insights/failures/{fingerprint}

{"team_id": "support", "status": "acknowledged", "note": "provider incident", "expected_version": 0}
```

| Field | Allowed values | Effect |
| --- | --- | --- |
| `team_id` | The group's team (required) | Names the team the group belongs to |
| `status` | `open`, `acknowledged`, `resolved` or `ignored` | The new triage status |
| `note` | At most 500 characters | A free note kept with the status |
| `expected_version` | The group's `status_version` (0 when none was recorded) | A stale one answers `409 version_conflict` |

Every change is audited (`insight.status.<status>`) and logged (`insight_status_changed`).

:::note[A resolved group can reopen]
A **resolved** group that fails again after it was resolved reads `open` again.
:::

## Fix with a coding agent

Each group in the console has **Copy fix prompt**: a plain-text prompt for a coding agent.

- It is built only from the group's recorded facts: kind, provider, model, outcome, problem code, tool, counts, first and last seen, gateway version and evidence trace IDs.
- The facts sit inside an explicit data block that the prompt tells the agent to treat as data, not instructions.
- It never contains request or answer content.

## From the trace explorer

The **Traces** toolbar has a **Failure insights** link that opens Usage → Insights on the same time range.

## See also

[Usage valuation](/docs/features/usage-valuation/) · [Trace explorer](/docs/features/trace-explorer/) · [Alert rules](/docs/features/alert-rules/) · [Topics](/docs/features/topics/) (clusters of traces into named topics with a model, when you want failures grouped by meaning rather than by provider and code)
