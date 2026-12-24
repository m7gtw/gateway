---
title: "Agent usage"
description: "The Agent usage page shows the agents that call models through the gateway: how much each is used, how fast it answers, what it costs and how often it fails,..."
---

The Agent usage page shows the agents that call models through the gateway: how much each is used, how fast it answers, what it costs and how often it fails, and how its versions differ. It reads the request spans the [span store](/docs/features/traces/) already keeps; there is no agent SDK to install.

## Enable agent identification

The shipped profile opens Agent usage and collects spans. To populate the page with client-declared agents, enable agent sessions and session tracking and send the headers below. Session tracking validates every supplied session ID.

```yaml
features:
  span_store: true
  trace_explorer: true
  agent_sessions: true     # reads X-Gateway-Agent-Id and X-Gateway-Agent-Version
  session_tracking: true   # agent_sessions needs it
  agent_insights: true     # this page
```

`span_store`, `trace_explorer`, `session_tracking` and `agent_sessions` are documented with [the span store](/docs/features/traces/#span_store-flag), [the trace explorer](/docs/features/trace-explorer/#trace_explorer-flag), [sessions](/docs/features/sessions-and-users/#session_tracking-flag) and [the agent session graph](/docs/features/observability/#agent_sessions-flag).

### `agent_insights` flag

| Field | Value |
| --- | --- |
| What it does | The Agent usage page: the agents that use the gateway, their usage over time, latency, cost, error rate and versions, and a comparison of two versions |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Observability → Agent usage** and the `GET /api/v1/admin/agent-usage` routes answer ([API](#api)); request spans record each agent's version and its keyed digests, and the version catalogue `gateway_agent_versions` is written |
| When off | The routes answer `404 feature_disabled` and no version is recorded; the catalogue stays |
| Requires | `trace_explorer`; `agent_sessions` to read declared agents. A tenant read: with `feature_plan_entitlements` the team's plan must include it |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/agent_insights` when `feature_management` is on |

### What readers need

As everywhere in the [content ladder](/docs/features/access-control/):

- `logs:read` to read the page;
- `analytics:read` with `usage_valuation` for costs;
- `content_structure:read` of the team for tool names, and `content_sent:read` for instructions text.

## Which requests count as an agent

A request belongs to an agent when the client names it, or when the gateway recognizes the run:

```http
POST /v1/chat/completions
X-Gateway-Session-Id: run-42
X-Gateway-Agent-Id: planner
X-Gateway-Agent-Version: 2026-11-26.1
```

| Header | Bounds | Meaning |
|---|---|---|
| `X-Gateway-Agent-Id` | 1–128 printable characters; needs `agent_sessions` | The agent. A [recognized coding-agent run](/docs/features/agent-recognition/) names its agent too. |
| `X-Gateway-Agent-Version` | 1–64 characters kept; needs `agent_sessions` | Optional. The version the client gives its agent. |

### Versions without a declared version

Without a declared version the gateway gives each version a fingerprint (`v-` and eight hex digits) of what the request was made of. A change to any of these is a new version:

- its instructions (chat system and developer messages, the Messages `system`, the Responses `instructions`);
- the names of the tools it offered;
- the model alias.

The request span records the version and keyed digests (HMAC, keyed from the provider encryption key, else the session signing key) of the instructions and of the tool names, never their text, so a reader without the sent view cannot test a guessed prompt against them.

:::caution
Without either key each replica keys its own digests, and fingerprints differ between replicas.
:::

A small catalogue keeps, per version, the models, the hashes, the tool names and a recent request to read the instructions from.

## The page

- **Agent usage**: requests per step of the time range for the eight most used agents, the rest as *other agents*.
- **Recent agents**: one row per team and agent, most recently seen first: last seen, versions, p95 latency of its requests, tokens, cost (`≥` when some request could not be valued, *Unknown* when none could, never zero), spans of its traces and error rate.
- **Most expensive agents** and **Highest latency agents**: the ten first by cost and by p95 latency.
- **The agent panel**: its versions with the same figures, declared or fingerprinted, the models and the tools, and links to the agent's spans (*View spans*) and sessions (*View sessions*).
- **Compare two versions**: whether the model, the tools and the instructions changed; the tools added and removed for readers of the records' structure; the two versions' instructions side by side for readers of the sent view (each read is an audited read of a captured record; a version whose requests were not captured shows *Not captured*).

## API

All routes also answer under `/api/admin`, with a console session and the reader's team scope.

| Route | Purpose | Parameters |
|---|---|---|
| `GET /api/v1/admin/agent-usage` | Agents, series and rankings | `from`, `to` (default the last 24 hours, at most 92 days), `team` (one team) |
| `GET /api/v1/admin/agent-usage/{agent}` | One agent's versions | `team` (one team's agent), `from`, `to` |
| `GET /api/v1/admin/agent-usage/{agent}/compare` | Two versions side by side | `team` (required), `a` and `b` (the two versions), `from`, `to` |

```json
{
  "agents": [
    {"team_id": "support", "agent": "planner", "requests": 312, "errors": 4, "spans": 1288, "versions": 2,
     "p95_duration_us": 2140000, "tokens": 410233, "cost_state": "known", "cost_usd": "0.412",
     "first_at": "2026-11-25T10:00:00Z", "last_at": "2026-11-26T09:58:12Z"}
  ],
  "series": [{"team_id": "support", "agent": "planner", "points": [{"at": "2026-11-26T09:00:00Z", "requests": 14, "errors": 0}]}],
  "highest_latency": [],
  "most_expensive": [],
  "valuation_shown": true,
  "step_seconds": 3600
}
```

The schemas are in the [API reference](/docs/api/).

## Limits and engines

- Figures are read from the spans of the engine in use (`spans.engine`), the catalogue from the database on both engines.
- A version's catalogue keeps at most 8 models and digests and 64 tool names (each cut to 64 bytes on a character boundary); a list holds at most 500 agents.
- p95 latency is the continuous 95th percentile of the requests' durations, as on the Usage page, on both engines.
- An agent is one team's: the same name in two teams is two rows. Agents and versions are what the client declared or the gateway derived; they are not authenticated.
- Requests recorded while the flag was off have no version: their agent appears with no versions until it sends new traffic.
