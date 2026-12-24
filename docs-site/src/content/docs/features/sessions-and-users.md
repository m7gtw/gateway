---
title: "Sessions and end users"
description: "Two more scopes of the Traces screen group the traffic the way people think about a product: by conversation and by customer."
---

Two more scopes of the Traces screen group the traffic the way people think about a product: by conversation and by customer.

- **Sessions** lists the traces that share a session ID and opens one as a conversation, turn by turn, with its own evaluation results and the results of its traces.
- **Users** lists the end users your application named and opens one with everything they did in a time range.

Both read what the [span store](/docs/features/traces/) already keeps. A session is the same `session_id` the request log and the trace explorer show; an end user is the same `end_user`; a result is the same [evaluation result](/docs/features/evaluation-results/). Nothing here is a second store or a second ID.

## Turn it on

The shipped profile records session IDs for **Request logs**. Enable `session_explorer` to open the session page in **Traces → Sessions**.

```yaml
features:
  span_store: true          # the gateway stores its own spans
  trace_explorer: true      # the Traces screen
  session_tracking: true    # X-Gateway-Session-Id is read and recorded
  end_user_tracking: true   # X-Gateway-End-User is read and recorded
  session_explorer: true    # Traces -> Sessions (this page)
  end_user_pages: true      # Traces -> Users (this page)
```

`span_store` and `trace_explorer` are documented with [the span store](/docs/features/traces/#span_store-flag) and [the trace explorer](/docs/features/trace-explorer/#trace_explorer-flag). The four flags of this page follow.

### `session_tracking` flag

| Field | Value |
| --- | --- |
| What it does | Records `X-Gateway-Session-Id` to group and filter the requests of one conversation or agent run |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The header must be one value of 1–128 printable characters, or the request answers `400 invalid_session_id` before any provider call. The session becomes a Request logs filter and column, a summary (`GET /api/v1/admin/sessions/{id}`), a field of spans and exports, and `gen_ai.conversation.id` on OTLP spans |
| When off | The header is ignored and the session summary answers `404 feature_disabled` |
| Requires | `request_logs`; otherwise the configuration is refused with `session_tracking requires request_logs`. An operator control |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/session_tracking` when `feature_management` is on |

### `end_user_tracking` flag

| Field | Value |
| --- | --- |
| What it does | Records a client-declared end user, from `X-Gateway-End-User` or the OpenAI `user` field, for filters and rankings |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The header must be one value of 1–128 printable characters, or the request answers `400 invalid_end_user`. The end user becomes a filter, a column, the `by_end_user` ranking and a field of spans; end-user budgets and rate limits build on it |
| When off | The header and the `user` field are not recorded |
| Requires | `usage_analytics`; otherwise the configuration is refused with `end_user_tracking and request_timing require usage_analytics`. An operator control |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/end_user_tracking` when `feature_management` is on |

### `session_explorer` flag

| Field | Value |
| --- | --- |
| What it does | The Sessions scope of the Traces screen, the session page and `POST /v1/sessions/{id}/close` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Traces → Sessions**, `GET /api/v1/admin/sessions` and the session overview and transcript routes answer ([API](#api)) |
| When off | Those routes answer `404 feature_disabled`; the session summaries stay, kept by the span store |
| Requires | `trace_explorer` and `session_tracking` (the routes answer `404 feature_disabled` without the latter); the close route also needs `evaluators`. A tenant read: with `feature_plan_entitlements` a team's plan must include it |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/session_explorer` when `feature_management` is on |

### `end_user_pages` flag

| Field | Value |
| --- | --- |
| What it does | The Users scope of the Traces screen, the end user page and `end_user` on `GET /evaluations` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Traces → Users**, `GET /api/v1/admin/end-users` and `GET /api/v1/admin/end-users/{end_user}` answer ([API](#api)) |
| When off | Those routes answer `404 feature_disabled`; the hourly end user rollup stays |
| Requires | `trace_explorer` and `end_user_tracking` (the routes answer `404 feature_disabled` without the latter). A tenant read: with `feature_plan_entitlements` a team's plan must include it |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/end_user_pages` when `feature_management` is on |

### What readers need

- `logs:read` to read the pages, as for the trace explorer;
- `analytics:read` with `usage_valuation` for the cost columns;
- `evals:read` with `evaluation_results` for the results;
- `content_sent:read` of the team for the conversation (below).

## What your application sends

A session is whatever your application calls one: a chat thread, a support ticket, an agent run. Send the same value on every request of it:

```http
POST /v1/chat/completions
Authorization: Bearer <key>
X-Gateway-Session-Id: support-4812
X-Gateway-End-User: customer-77
```

| Header | Bounds | Meaning |
|---|---|---|
| `X-Gateway-Session-Id` | one value, 1–128 printable characters | The session. A session belongs to the key's team: two teams that use the same ID have two sessions. |
| `X-Gateway-End-User` | one value, 1–128 printable characters | The end user, as your application names them. The gateway does not authenticate it: the console marks it **client-declared**. |
| `X-Gateway-Parent-Session-Id` | as above; needs [`agent_sessions`](/docs/features/observability/#agent_sessions-flag) | The session this one was started from (a subagent's run): it appears as a **child session** of the parent. |
| `X-Gateway-Agent-Id` | as above; needs [`agent_sessions`](/docs/features/observability/#agent_sessions-flag) | The agent that made the request: the session lists its agents. |

Reusing a session ID later extends the same session: its duration then runs from its first trace to its last. Judge calls, experiments and other calls the gateway makes for itself never carry your session ID, so evaluation traffic never appears inside your sessions.

## Sessions

**Traces → Sessions** lists the sessions **active** in the time range (their last trace ends after its start and their first trace begins before its end), the most recently active first.

Each row shows:

- the last activity, the session ID, its traces and requests, its duration;
- its cost (`≥` when some request could not be valued; *Unknown* when none could, never zero) and its tokens;
- the end user and the agents;
- a badge of every result of the session and its traces, and one column per **session evaluator** found on the page (the mean of its values, or passed/total).

**First input** shows each session's first user message for readers of the sent view. The footer counts every matching session and its traces.

The query bar takes the [query language](/docs/features/query-language/) in the **sessions** scope:

| Field | Type | Example |
|---|---|---|
| `session` | text | `session:support-*` |
| `end_user` | text | `end_user:customer-77` |
| `team` | text | `team:support` |
| `agent` | text (any of the session's agents) | `agent:researcher` |
| `parent_session` | text | `parent_session:run-42` |
| `duration` | duration | `duration>5m` |
| `cost` | money | `cost>0.05` |
| `valuation` | known, partial, unknown, none | `valuation:partial` |
| `tokens.total` | number | `tokens.total>10000` |
| `session.traces` | number | `session.traces>=3` |
| `session.requests` | number | `session.requests>10` |
| `session.failed_evaluations` | count of failed results | `session.failed_evaluations>=1` |
| `evaluation.<name>.assessment`, `evaluation.<name>.value`, `feedback.<name>.value` | as in the traces scope | `evaluation.helpfulness.value<3` |

An evaluation term selects the sessions with such a result, on the session itself or on any of its traces. Text search and topic terms are not read in this scope: search the text in the traces scope, then open the session from a trace.

**A team that moves.** When a team moves to another organization, each organization's part of a session stays apart on both span engines: readers of the former organization keep its part, readers of the new organization see only theirs, and a gateway-wide administrator sees one row per part (the session page and the transcript ask which with `organization`).

### The session page

Opening a session shows:

- **The header:** team, traces and requests, duration (first trace's start to last trace's end), cost, tokens, end user (a link to the end user page), agents, the session it was started from, and the failed and passed results of its traces. Previous and next (or the `k` and `j` keys) move along the list you came from.
- **Actions:** *Open its traces* (the traces scope with `session:<id>`), *Add to review queue* (the session as a queue item, with `review_multi_annotator`) and *Evaluate* (an on-demand run of a session evaluator, with `evaluators` and `evals:manage`).
- **Session results:** every result on the session itself, from a session-scope evaluator, a human or `POST /v1/scores` with a `session_id`, with the judge's reasoning for readers of the sent view and a link to the judge's trace. A result sent through the API appears at once, whether or not a session evaluator exists.
- **Child sessions:** the sessions started from this one, at most 200.
- **Transcript:** one turn per trace, the oldest first, the 20 most recent turns with *Load earlier turns* for the rest (details below).

### The transcript

Each turn shows its time, duration, model, model and tool calls, cost, tokens, the badge of its results (failed in red) and a link to the trace. A turn's badge names failed results first, then passed, then neutral or skipped ones (a result skipped because its content was not captured), never "0 passed".

**Content of a turn.** For a reader with `content_sent:read` of the team, it also shows the **user's last message** in the request as it was sent on (after the input guardrails) and the **answer**, each cut at 4,000 characters, text only; an answer that only calls tools shows its calls, one `tool call: name(arguments)` line each.

- Each turn shown is one audited read of the captured record.
- A reader who may only see that records exist sees each turn as *withheld*; anyone else sees *N turns, content not shown*.
- Content appears only when the team's [capture policy](/docs/features/content-capture/) keeps the sent view (the `evaluation` purpose, or `views: [sent]`).

**Thumbs and comments.** Where the session may record results for the turn's team, each turn has **thumbs up**, **thumbs down** and an optional **comment**. The server checks this as it checks the write (`evaluation_results`, `evals:manage`, a team the session administers, the team's plan); the transcript says so with `can_annotate`. A vote is:

- a reviewer's boolean result named `thumbs` on the turn's trace (source `human`, pass or fail);
- recorded through `POST /api/v1/admin/evaluations` with that route's team checks;
- audited (`eval.result_create`, then `eval.result_edit` when the other thumb or a comment changes it);
- counted wherever results are (the Feedback lens, the badge, Quality).

**One vote per reviewer and turn.** A second vote, from any page or two clicks at once, updates the first and is audited as an edit.

- The page reads the reviewer's own votes back (`GET /api/v1/admin/evaluations?mine=true`) to show them; on a turn of a team it may not write for, it shows that vote read-only and offers no button.
- A vote change keeps the comment the vote already had.
- The reviewer is the console identity that signed in (a named user, or a console credential), and a vote an administrator withdrew stays withdrawn when the reviewer votes again.

### Session evaluators and the idle window

A session-scope [evaluator](/docs/features/evaluators/) judges a session once it has been idle for `evaluation.session_idle` (or the evaluator's own `session_idle_seconds`), and every later request of the session pushes the run back. Until then the session shows no result and the evaluator lists the run as pending. When your application knows the conversation is over, it can say so:

```http
POST /v1/sessions/support-4812/close
Authorization: Bearer <key with scores:write>
```

```json
{"session_id": "support-4812", "runs_due": 1}
```

The session's waiting session-scope runs of the key's team become due now; a later request of the same session pushes them back by the idle window. A session with no waiting run answers `runs_due: 0`. It needs `session_explorer` and `evaluators` (both in the team's plan) and returns `404 feature_disabled` otherwise.

## End users

**Traces → Users** lists the end users of the time range, one row per team (an end user is named by a team's application), the most recently seen first. Each row shows:

- last and first seen, and the team;
- sessions: the sessions the end user owns (the session's first-written end user), active in the range; per team and organization, so a session of a team that moved counts once per part;
- traces begun in the range, traces in error, cost, tokens and the badge of their results.

The figures equal the sum of the trace summaries of the range.

The **users** scope of the query language takes `end_user`, `team`, `cost`, `valuation`, `tokens.total`, `user.traces`, `user.sessions`, `user.requests`, `user.errors`, `user.failed_evaluations` and the evaluation terms, matched against the end user's results.

The end user page shows those totals over the range and three tabs: **Traces** (the traces scope with `end_user:<id>`), **Sessions** (the sessions scope with the same term) and **Evaluations** (`GET /evaluations?end_user=<id>`: the results of the end user's requests and the results recorded on the sessions the end user owns, the session's first-written end user as its row shows; an erasure clears the session's end user, so its results leave the tab with it). *Open in Traces* and *Open in Sessions* take the term to the full screen.

### Erasure

An [end-user erasure](/docs/features/data-governance/) clears the end user from every stored span and summary and deletes their rows of the hourly rollup in the same transaction. An erased end user disappears from the list, the page and its Evaluations tab as soon as the erasure completes.

Their sessions show no end user: another end user who wrote to the same session does not take their place, so the session's results leave the Evaluations tab rather than move to someone else's.

On the analytics store engine (`spans.engine: analytics_store`) the spans and summaries there are cleared by a pass that applies completed erasures every 30 seconds, so the pages follow within that pass. With the analytics store span engine the erasure reaches the store on the gateway's next maintenance pass.

## API

All admin routes also answer under `/api/admin`; they take a console session and the reader's team scope; a team-scoped reader reads only what its teams recorded in their current organization, and naming another team returns nothing.

| Route | Purpose | Main parameters |
|---|---|---|
| `GET /api/v1/admin/sessions` | The sessions list | `q` (sessions scope), `from`, `to` (default the last 24 hours, at most 92 days), `cursor` (the `next_cursor` of the previous page), `limit` (1–200, default 50), `content=true` (first input; caps the page at 50), `totals=true` (count every match) |
| `GET /api/v1/admin/sessions/{id}/overview` | The session page | `team` (the team to read, when several of your teams hold the ID) |
| `GET /api/v1/admin/sessions/{id}/transcript` | The turns | `team` (409 `team_required` when several teams hold it), `cursor` (earlier turns), `limit` (1–50, default 20), `content=false` (skip the content reads) |
| `GET /api/v1/admin/end-users` | The end users list | `q` (users scope), `from`, `to` (default the last 24 hours, at most 92 days), `cursor` (the `next_cursor` of the previous page), `limit` (1–200, default 50), `totals=true` |
| `GET /api/v1/admin/end-users/{end_user}` | The end user page | `team` (one team), `from`, `to` (the range the totals cover) |
| `GET /api/v1/admin/evaluations?end_user=` | An end user's results | `end_user`, with the evaluations list's parameters |
| `POST /v1/sessions/{id}/close` | End a session's idle wait | key with `scores:write` |

Example:

```bash
curl -s -b cookies.txt \
  "https://gateway.example.com/api/v1/admin/sessions?totals=true&q=session.traces%3E%3D3%20session.failed_evaluations%3E%3D1"
```

```json
{
  "scope": "sessions",
  "data": [
    {
      "team_id": "support",
      "session_id": "support-4812",
      "first_at": "2026-11-26T10:00:00Z",
      "last_at": "2026-11-26T10:03:18Z",
      "duration_us": 198000000,
      "traces": 4,
      "requests": 4,
      "cost_state": "known",
      "cost_usd": "0.000052",
      "tokens": 315,
      "end_user": "customer-77",
      "agents": [],
      "evaluations": {"failed": 1, "passed": 2, "neutral": 0, "pending": 0, "errors": 0, "results": []},
      "scores": [{"name": "csat", "count": 1, "failed": 0, "mean": 4}]
    }
  ],
  "session_evaluators": ["csat"],
  "totals": {"rows": 1, "traces": 4, "cost_state": "known", "cost_usd": "0.000052", "tokens": 315},
  "has_more": false,
  "engine": "database"
}
```

The full schemas are in the [API reference](/docs/api/).

## Both span engines

Both engines show the same figures.

| | `spans.engine: database` | `spans.engine: analytics_store` |
| --- | --- | --- |
| Sessions | Read from the session summaries the span writer keeps in PostgreSQL | Grouped from the trace summary rows in the analytics store; a page's sessions are then folded exactly from their own rows |
| End users | An hourly rollup of the trace summaries by team, organization and end user, written in the same transaction as each batch of spans | The analytics store sums its trace rows on read, fast enough at that size |

On the database engine, an end user read takes the whole hours of its range from the rollup and the partial hours at its two ends from the trace summaries, so its figures are exact. A 30-day first page answers in about 76 ms at a million traces ([measured](/docs/performance/sessions-and-users/)).

Session lists bound the time range by activity; end user lists by the traces' start.

## Limits

- A list page holds at most 200 rows; results counted per page at most 1,000 (`evaluations_truncated`); an evaluation term matches at most 2,000 sessions or end users (`evaluation_filter_truncated`).
- A transcript page holds at most 50 turns and reads one captured record per turn; each side of a turn is cut at 4,000 characters; images, audio and reasoning are never part of a transcript (open the trace for them).
- A session lists at most 16 agents and 200 child sessions.
- An end user is one team's: the same name in two teams is two rows.
- Session summaries follow the span store's retention (`spans.retention_days`): a session older than that is no longer listed.
