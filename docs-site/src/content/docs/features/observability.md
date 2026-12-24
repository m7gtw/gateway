---
title: "Logs, traces and metrics"
description: "The gateway gives every request an ID, propagates the W3C trace to the provider, records the metadata in the console and exports logs, traces and metrics to..."
---

The gateway gives every request an ID, propagates the W3C trace to the provider, records the metadata in the console and exports logs, traces and metrics to the tools you already use. When a user says "the response was slow" or "it failed", this is how you find that request and see what happened: which model, which provider, how many attempts, how long.

- **Correlation:** `X-Request-Id` and `traceparent` follow the request to the provider and back.
- **Console history:** request logs, the request journey and the agent session graph.
- **Export:** logs and traces over OTLP, metrics on `/metrics` (Prometheus) or over OTLP.

:::note[Metadata only]
Logs, traces, metrics and request history omit prompts and responses. The separate [encrypted content capture](/docs/features/content-capture/) feature can retain request and response content only when explicitly enabled; it is not a telemetry exporter.
:::

## Correlation

1. The client can send `X-Request-Id` (1 to 128 characters) and a W3C `traceparent`. Without valid values, the gateway generates its own.
2. The response returns `X-Request-Id` and the request's `traceparent`.
3. Each call to the provider gets the same `X-Request-Id` and the `traceparent` of a child span. Retries and fallbacks show up as separate spans in the same trace.

To investigate: copy the `request_id` or the `trace_id` from the console and find, in your log backend, the `request` log and every `upstream_attempt` with the same ID.

Internal model helpers called within a request retain its trace and use a fresh server span plus a separate provider-attempt span. Their existing derived request IDs, such as `<request_id>.classify`, `.route`, `.route-index` and `.cache`, identify the helper operation. A background operation without an existing request span starts its own trace.

Outbound model-catalog pages also carry the initiating request ID and a fresh child `traceparent`, including public catalogs and authenticated connection discovery. The catalog still uses the configured provider credential, refuses redirects and keeps its existing cache behavior; a cached result makes no outbound call. Correlation headers contain identifiers only, never a prompt, response or credential.

## Failure events and ownership

Unexpected server failures log one safe cause at their owning boundary, with `status`, `code`, route where available and the trusted HTTP request/trace/span IDs. A storage library returns its error to that owner; it does not add a second global logger. `failAs` preserves existing domain event names and finite provider/resource metadata, while canonical status/cause/correlation fields cannot be replaced by added attributes.

- `request_failed` and domain events such as `feature_refresh_failed` identify gateway failures. A committed change whose refresh fails still reports the existing synchronization outcome; logging does not undo the write.
- `provider_response_failed` and agent HTTP events describe an upstream **attempt**, using finite HTTP status/cause/provider metadata. They never include response bodies, authorization, headers or URLs. Join them to the final HTTP event with `request_id`; an attempt may fail before a successful fallback, so its status is not necessarily the client's final status.
- `database_step_slow` (WARN, `step`, `took_ms`, `bound_ms`, `slow_since_last_report`) reports a database step that took more than half of its bound, at most once a minute per step, before the bound starts refusing requests ([see a slow database before it fails](/docs/operate/managed-postgres/#see-a-slow-database-before-it-fails)). `usage_record_lost` and `execution_record_lost` (ERROR, with `reason`) report a record given up, also counted in `gateway_deferred_writes_dropped_total`; `usage_record_refused` (ERROR, with `request_id` and the error) reports a usage record the database refused for good, kept with an unknown cost ([usage records the database did not take in time](/docs/operate/managed-postgres/#usage-records-the-database-did-not-take-in-time)).
- A client cancellation is Info/499, not a server/provider fault. Operator stop remains the expected 503 policy outcome. SCIM retains its SCIM error envelope when classifying these outcomes.
- Cached failures still produce an event for the current request with `cache_replayed`; caching does not erase that request's failure journey.
- `otlp_logs_export_failed` and `otlp_traces_export_failed` use finite `reason` (`encode`, `request`, `transport`, `http_status`), `status` and dropped-record/span counts.
  - They use the existing base JSON handler, bypassing export of their own diagnostics. This avoids recursive failures when a Collector is down; endpoint/query/response text is never logged.
  - `telemetry_shutdown_failed` identifies the affected signal and cleanup failure.
  - These are batch/background diagnostics, not invented single-request spans.

For example, filter structured output by the returned request ID:

```sh
jq 'select(.request_id == "example-request-id") | {msg, request_id, trace_id, span_id, route, status, code, error}' gateway.jsonl
```

The console's request-log explorer remains persisted request metadata; it does not become an index of every stdout/OTLP event. Use the matching IDs in the configured log backend to find detailed causes. CLI/configuration errors before the runtime logger is initialized retain their existing stderr diagnostics.

## History in the console

With `usage_analytics` (PostgreSQL), each authorized call becomes an event with key, team, model, provider, status, duration and tokens. The console uses these events in **Request logs** and in [Analytics](/docs/features/analytics-experience/), without Prometheus or Grafana.

| Feature | Flag |
| --- | --- |
| Selectable columns and server-side sorting | `request_log_columns` |
| Filter by exact HTTP status | `request_log_status_code` |
| CSV export of up to 10,000 filtered rows | `request_log_export` |
| Automatic refresh of the first page every 5 s, while the tab is visible | `request_log_live_tail` |
| Time to first byte (`ttfb_ms`; TTFT for streams) | `request_timing` |
| How many attempts to the provider each request made (Attempts column) | `request_attempts` |
| Which deadline ended an operation (`timeout_kind`; Timeout column) | Recorded by [timeout controls](/docs/features/stream-timeouts/); column selection uses `request_log_columns` |
| The end user of your app (`X-Gateway-End-User` or OpenAI's `user` field) | `end_user_tracking` |
| Session (`X-Gateway-Session-Id`), to follow a conversation or an agent run | `session_tracking` |
| Request journey: stages, related trace requests, recording gaps and a permalink in the request details | `request_journey` |
| Agent session graph: the steps of a session with declared agents, turns and parent/child sessions, apart from what the gateway observed ([below](#agent-session-graph)) | `agent_sessions` |
| Agent runs: coding-agent runs recognized from the requests alone, listed by agent, task and owner and opened as a thread ([agent runs](/docs/features/agent-recognition/)) | `agent_recognition` |
| Verified client address of each request, kept apart from usage with its own retention, for filtering, journey, export and erasure ([details](/docs/security/source-ip-controls/#persisted-client-addresses)) | `client_source_metadata` |
| Recycle bin: deleted keys, teams and workloads, with author and request ID | `recycle_bin` |

- **End user:** 1 to 128 characters, declared by the key, not authenticated. It becomes a filter, a column and the `by_end_user` ranking. An invalid header gives `400`.
- **Session:** filtering Request logs by a session shows its summary (requests, errors, duration, tokens, models, keys and up to 20 end users). API: `GET /api/v1/admin/sessions/{id}`.
- **On a phone** (below 768 px) each request is a card that names every column, and the filter form folds into its summary after **Apply**, so the first result is on screen. On a wider screen the default columns fit; long IDs are shortened in the middle (hover for the whole ID, or copy it), and a table wider than its box says so under it and scrolls sideways.
- Team roles only see their own teams' events.
- With [key owners](/docs/features/identity-ownership/) and [tags](/docs/features/usage-tags/), each event also stores the owner and the tags.

### A refused model in the request log

A request for a model the key may not call is refused with `403 model_forbidden` before any model serves it, so its row has no model. The row keeps the name the client asked for as `requested_model`:

- The console's request log shows it in the **Model** column as "Asked for *name*", and the request detail lists it as **Requested model**.
- `GET /api/v1/admin/logs`, the request detail, [request events](/docs/features/request-events/), log destinations and the stdout `request` line carry it too. The CSV export has the column while [`model_aliases`](/docs/features/model-aliases/) is on.
- It is the client's own text, kept without control or invisible characters and cut to 128 characters.

That name tells you which alias to grant, or that a client picked a model name on its own (an agent app's default model, a helper call). Grant the alias to the key, serve an alias under that name, or change the model in the client.

### Request log flags

The flags below record or show request history. The session and end user flags are documented with [sessions and end users](/docs/features/sessions-and-users/#session_tracking-flag), the agent runs flag with [agent runs](/docs/features/agent-recognition/#agent_recognition-flag) and the client address flags with [source IP controls](/docs/security/source-ip-controls/#client_ip_logging-flag).

```yaml
features:
  ui: true
  usage_analytics: true
  request_logs: true
  request_log_columns: true
  request_log_status_code: true
  request_log_export: true
  request_log_live_tail: true
  request_timing: true
  request_attempts: true
```

#### `request_logs` flag

| Field | Value |
| --- | --- |
| What it does | Turns on **Request logs**: the filterable, paged list of persisted request metadata in the console and `GET /api/v1/admin/logs` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each authorized call that `usage_analytics` recorded is listed with key, team, model, provider, status, duration and tokens. A page holds 1–100 rows (`limit`, default 50) at an `offset` of 0–10,000, over a range of at most 90 days; outside those bounds the API answers `400 invalid_limit`, `400 invalid_offset` or `400 invalid_range` |
| When off | `GET /api/v1/admin/logs` answers `404 feature_disabled`; the usage events stay in PostgreSQL, recorded by `usage_analytics` |
| Requires | `ui` and `usage_analytics`; otherwise the configuration is refused with `request_logs requires ui and usage_analytics`. Every other flag of this section except `request_timing` requires `request_logs` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_logs` when `feature_management` is on |

#### `request_log_columns` flag

| Field | Value |
| --- | --- |
| What it does | Selectable columns and server-side sorting in Request logs |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The page offers **Columns**, and `GET /api/v1/admin/logs` accepts one `sort` (`at`, `duration_ms` or `status`) and one `order` (`asc` or `desc`); without them the order is `at` `desc` |
| When off | The default columns, newest first; a `sort` or `order` parameter answers `400 invalid_log_order` |
| Requires | `request_logs`; otherwise the configuration is refused with `request_log_columns requires request_logs` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_log_columns` when `feature_management` is on |

#### `request_log_status_code` flag

| Field | Value |
| --- | --- |
| What it does | Filters request history by one exact HTTP status |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `GET /api/v1/admin/logs` takes `status_code` from 100 to 599; any other value answers `400 invalid_status_code` |
| When off | A `status_code` parameter answers `404 feature_disabled`; the `status` filter (`all`, `success`, `error`) still works |
| Requires | `request_logs`; otherwise the configuration is refused with `request_log_status_code requires request_logs` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_log_status_code` when `feature_management` is on |

#### `request_log_export` flag

| Field | Value |
| --- | --- |
| What it does | CSV export of up to 10,000 filtered request log rows |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Export CSV** on Request logs and `GET /api/v1/admin/logs/export` download the rows of the current filters; the session, end user, timing and attempts columns follow their own flags |
| When off | `GET /api/v1/admin/logs/export` answers `404 feature_disabled` |
| Requires | `request_logs`; otherwise the configuration is refused with `request_log_export requires request_logs` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_log_export` when `feature_management` is on |

#### `request_log_live_tail` flag

| Field | Value |
| --- | --- |
| What it does | Refreshes the first page of Request logs automatically while it is open |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | On the first page of a preset time range (not a custom range), a live switch re-reads the applied filters every 5 seconds while the browser tab is visible. It never changes the filters or the reader's authorization |
| When off | No live switch; the list changes only when you apply filters or reload |
| Requires | `request_logs`; otherwise the configuration is refused with `request_log_live_tail requires request_logs` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_log_live_tail` when `feature_management` is on |

#### `request_timing` flag

| Field | Value |
| --- | --- |
| What it does | Records the time to the first response byte of each inference request (`ttfb_ms`; time to first token for streams) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `ttfb_ms` appears in Request logs, the CSV export, the `ttfb` query field on logs and the `avg_ttfb_ms` analytics metric |
| When off | New requests record no time to first byte; the field and the metric are hidden, and the [request journey](#request-journey) states the gap |
| Requires | `usage_analytics`; otherwise the configuration is refused with `end_user_tracking and request_timing require usage_analytics` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_timing` when `feature_management` is on |

#### `request_attempts` flag

| Field | Value |
| --- | --- |
| What it does | Records how many upstream attempts (retries and fallbacks) each request made |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The **Attempts** column, the attempts field of the CSV export and the `attempts` fact of the request journey |
| When off | New requests record no attempt count; the column is hidden and the journey states the gap |
| Requires | `request_logs`; otherwise the configuration is refused with `request_attempts requires request_logs` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_attempts` when `feature_management` is on |

### Request journey

In **Request logs**, open a row to inspect its upstream attempts and guardrail outcomes. Expand an attempt to see the recorded provider and target, HTTP status, latency, retry or fallback reason, and any available valuation. Guardrail rows show the recorded stage, action and reason or findings. Attempt timing and guardrail checks come from retained spans. The drawer shows which details are missing when only the request record or charge lines are available.

Under **Captured payloads**, choose **Show captured content** to reveal the request and response views that the team's capture policy retained and your role permits. Each revealed view has a **Copy** button. The gateway audits the reveal. See [Content capture](/docs/features/content-capture/).

After a Playground inference request or an inference test of a saved model or provider target, open **Request logs** in the same tab to see **Test call** on the matching request ID. The page briefly refreshes the first page of a rolling time range if the row has yet to arrive. Your active filters still apply. The Providers page's model-listing connection check does not run an inference request.

The journey also lists the request's **budget reservations** (state, reserved and settled amounts when you see the valuation, and `backfill` when the reservation was charged later for a period budgets were off) and its **durable receipts** (`pending`, `completed` or `indeterminate`, with the reason). A request the gateway process died during shows as a `502` row with `error_code` `outcome_indeterminate`, an `unknown` reservation and an `indeterminate` receipt, and can still be replayed: its request was captured before the send.


`request_journey` (off by default; requires `request_logs`) replaces the fixed three-step sketch in the request details with what the gateway actually persisted:

```yaml
features:
  request_logs: true
  request_journey: true
```

- **Stages** of the latest record:
  - client request received (principal, key, team, owner, end user, session, operation);
  - admission and guardrails (`passed`, `refused` with the gateway error code, `blocked` with the guardrail);
  - routing (requested and served model, auto-route alias and baseline, `cache_hit`);
  - upstream provider (provider, attempts, service tier, timeout; `failed`, `skipped` after a cache hit, `not_reached` after a refusal);
  - response (status, duration, time to first byte, tokens);
  - when you may see cost, valuation (`known`, `partial`, `unknown` or `unvalued`, with its basis).
- **Not recorded**: every journey states the storage contract's own limits (per-attempt provider/status/timing, internal stage durations, guardrails that passed, spans, bodies) and the gaps of this record, such as attempts or time to first byte not recorded (the flag was off or the record predates it), token usage not reported (unknown is not zero) or no valuation.
- **Provider sends** (`journey_attempt_lines`, off by default; requires `request_journey` and [`attempt_charge_lines`](/docs/features/usage-valuation/)): a retried or fallen-back request lists sends under **Upstream attempts**, oldest first, from its charge lines.
  - Each send shows provider, upstream model, outcome (`answered`, `provider_error`, `transport_failure`, `unmeasured_answer`), HTTP status and which send was final; with cost visible also each send's valuation, amount and tokens, never its rate.
  - The "per-attempt provider/status/timing" gap then narrows to `attempt_timing_not_persisted`: only the timing of each send is unknown.
  - The flag adds charge-line details only for requests with multiple sends. A retried record from before the lines were on keeps the old gap.
  - The lines are read in the journey's own snapshot, after the team filter.
- **Stored spans** (`span_store`, on in the shipped profile): when the [span store](/docs/features/traces/) has the request's spans, the journey links its trace (`stored_trace` with the trace and request span ID, and an **Open trace** button) and does not list the gaps the spans cover: `stage_timing_not_persisted`, `attempt_detail_not_persisted`, `attempt_timing_not_persisted`, `guardrail_passes_not_persisted` and `spans_in_trace_backend`. A request without stored spans (older, sampled out) keeps them.
- **Records with this request ID**: clients may reuse an ID; up to 20 records are listed (the newest kept) and the stages describe the latest.
- **Same trace**: up to 20 other requests that share the trace ID (the earliest kept), with request ID, operation, model, status and duration only; each opens its own journey.
- **Copy link** gives `https://<console>/ui/#/logs/request/<request-id>`. The link carries only the request ID: opening it signs in as usual and asks the server again with that session. The [Evals](/docs/features/evals/#from-an-evaluation-to-its-request) screens link every request ID they show to this permalink.
- **Reading the drawer:** times are local, like the request table (hover for the exact UTC instant); amounts print as exact decimals (`US$0.00000186`), never rounded or zero-padded; long principals, keys and IDs stay on one line, shortened in the middle, with the whole value on hover and a copy button.

**Who sees a journey.** Authorization is the request log's: `logs:read`, plus live team membership for team roles, applied in SQL before both limits, so another team's records neither appear nor use up a limit. A missing and an out-of-scope request ID give the same `404`, so a link reveals nothing to someone outside its team; removing a membership closes the link on the next request.

**Which fields appear.** Fields follow the same flags as the CSV export. Payloads come from the separate audited capture reveal.

| Field | Shown with |
| --- | --- |
| Tags | `usage_tags` |
| Session | `session_tracking` |
| End user | `end_user_tracking` |
| Owner | `identity_ownership` |
| Requested model | `model_aliases` |
| Savings fields (avoided and cached tokens, auto-route baseline) | `cost_optimization` |
| `cache_saving`: what a [chat cache hit saved](/docs/features/semantic-cache/#what-a-hit-records) | `cache_hit_savings` |
| Cost | `usage_valuation` plus `analytics:read` |

The API is `GET /api/v1/admin/requests/{id}/journey`, answered with `Cache-Control: private, no-store`:

```json
{
  "request_id": "f8a8a2afe721ea6dede1673b4af78962",
  "permalink": "/ui/#/logs/request/f8a8a2afe721ea6dede1673b4af78962",
  "stages": [
    {"id": "upstream", "state": "recorded", "facts": [{"name": "provider", "value": "openai"}, {"name": "attempts", "value": "1"}]}
  ],
  "trace": {"trace_id": "4bf92f3577b34da6a3ce929d0e0e4736", "related": [], "truncated": false},
  "gaps": [{"code": "attempt_detail_not_persisted", "stage": "upstream", "message": "Only the number of upstream attempts is stored; ..."}],
  "valuation_shown": false
}
```

With the flag off the endpoint answers `404 feature_disabled` and the drawer keeps the sketch built from the list row. No migration: the journey reads existing columns and indexes.

#### `request_journey` flag

| Field | Value |
| --- | --- |
| What it does | Replaces the fixed three-step sketch in the request details with the stages, records, related trace requests and recording gaps the gateway persisted, plus a permalink |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The request details show the journey and `GET /api/v1/admin/requests/{id}/journey` answers, under `logs:read` and live team membership; it reads existing columns and indexes, with no migration |
| When off | The endpoint answers `404 feature_disabled` and the drawer keeps the sketch built from the list row |
| Requires | `request_logs`; otherwise the configuration is refused with `request_journey requires request_logs` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_journey` when `feature_management` is on |

#### `journey_attempt_lines` flag

| Field | Value |
| --- | --- |
| What it does | Lists each provider send of a retried or fallen-back request under the journey's upstream stage, from its charge lines |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each send shows provider, upstream model, outcome, HTTP status and whether it was final (with cost visible, its valuation, amount and tokens); the gap narrows to `attempt_timing_not_persisted` |
| When off | The journey shows only the attempt count, with the "per-attempt provider/status/timing" gap |
| Requires | `request_journey` and [`attempt_charge_lines`](/docs/features/usage-valuation/); with either off the lines are not read |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/journey_attempt_lines` when `feature_management` is on |

```yaml
features:
  request_logs: true
  request_journey: true
  attempt_charge_lines: true
  journey_attempt_lines: true
```

### Agent session graph

A coding agent needs none of the headers below: with [`agent_recognition`](/docs/features/agent-recognition/) the gateway reads the agent, the run and its subagents from the client's own requests, and a recognized run appears here as a session (the run ID is the session, the client the agent, the run that spawned it the parent session). The headers are for your own agent code, and they win over what recognition reads.

`agent_sessions` (on in the shipped profile; requires `session_tracking`, which requires `request_logs`) turns a session into a graph of its steps. An agent framework already groups its calls with `X-Gateway-Session-Id`; with the flag on it may also declare, per request:

| Header | Meaning | Rules |
| --- | --- | --- |
| `X-Gateway-Agent-Id` | The agent that made the call (`planner`, `researcher`, ...) | 1–128 printable characters, one value |
| `X-Gateway-Turn-Id` | The turn (one user message and the calls it causes) the call belongs to | Same |
| `X-Gateway-Parent-Session-Id` | The session that spawned this one, for a sub-agent run | Same; ignored when equal to the session ID |

```yaml
features:
  request_logs: true
  session_tracking: true
  agent_sessions: true
```

```bash
curl -s http://gateway/v1/chat/completions -H "Authorization: Bearer $KEY" \
  -H 'X-Gateway-Session-Id: run-42' -H 'X-Gateway-Agent-Id: planner' -H 'X-Gateway-Turn-Id: turn-1' \
  -H "traceparent: $TRACEPARENT_FROM_PREVIOUS_ANSWER" -d @request.json
```

An invalid or repeated header answers `400 invalid_agent_context` before any provider call; with the flag off the headers are ignored. These labels are **asserted**: the client declares them, nothing authenticates them, and they never authorize, route, cache or bill. The graph sets them apart from what the gateway **observed** itself:

- **Steps**:
  - every usage event of the session (model calls, with operation, model, provider, status, duration and provider-reported tokens);
  - every MCP tool execution through the gateway (`tool_call`, by configured tool grant and server, with status and duration, including a call that failed at the MCP server; recorded with `usage_analytics` on, after the complete response).

  A step's finish reasons come from the [GenAI telemetry](#genai-semantic-conventions); `tool_calls`, `tool_use` and `function_call` (Chat Completions and Messages) mark a step that asked for a tool. Responses and Gemini answers report `stop` for a tool request, so their tool requests are not marked.
- **Observed links**: `caused_by_span` when a request's W3C `traceparent` names the server span of an earlier step (the client continued the trace from the gateway's answer, which returns its own `traceparent`); traces group the steps that share a trace ID. Request IDs are never used to infer a link: a client chooses them. The gateway's own helper calls (classification, routing, guardrail moderation) carry no session and are not steps; a [semantic fallback](/docs/features/routing-strategies/#semantic-fallbacks) is a step of its own, with the same session and agent headers.
- **Asserted links**: agents and turns group steps; `same_turn_next` links each step to the previous step of its turn; parent sessions and child sessions (other sessions whose steps name this one as parent) are listed with their own step counts.
- **Totals** add each listed step once (`truncated` says when later steps exist). Token sums are `null` when no model call reported them, with `input_reported_steps` and `output_reported_steps` out of `model_calls`: unknown is not zero. Child sessions are never added: their usage stays in their own graph, so a parent and its sub-agents are not double counted.

The console shows **Show agent graph** under the session summary of a session-filtered Request logs page: one lane per declared turn (and one for steps without a turn), a time ruler from the session's start to its last step, a bar per step on that axis labelled with its duration, each link labelled `observed` or `asserted`, and child/parent sessions that open the same view. API: `GET /api/v1/admin/sessions/{id}/graph?from=&to=` (default the last 24 hours, at most 90 days), answered with `Cache-Control: private, no-store`:

```json
{
  "session_id": "run-42",
  "parent_sessions": [],
  "child_sessions": [{"session_id": "run-42-research", "basis": "asserted", "steps": 3, "first_at": "...", "last_at": "..."}],
  "agents": [{"id": "planner", "basis": "asserted", "steps": [0, 1, 2]}],
  "turns": [{"id": "turn-1", "basis": "asserted", "steps": [0, 1, 2]}],
  "steps": [
    {"index": 0, "kind": "model_call", "request_id": "r1", "span_id": "c8460d20618f472f", "operation": "chat", "model": "agent", "status": 200, "finish_reasons": ["tool_calls"], "tool_requested": true, "agent_id": "planner", "turn_id": "turn-1", "agent_context_recorded": true},
    {"index": 1, "kind": "tool_call", "request_id": "r2", "tool_name": "lookup", "tool_server": "kb", "status": 200, "agent_id": "planner", "turn_id": "turn-1"},
    {"index": 2, "kind": "model_call", "request_id": "r3", "parent_span_id": "c8460d20618f472f", "finish_reasons": ["stop"]}
  ],
  "edges": [
    {"from": 0, "to": 1, "relation": "same_turn_next", "basis": "asserted"},
    {"from": 0, "to": 2, "relation": "caused_by_span", "basis": "observed"}
  ],
  "totals": {"steps": 3, "errors": 0, "input_tokens": 14, "output_tokens": 4, "token_reported_steps": 2, "child_sessions": 1, "includes_child_sessions": false},
  "gaps": [{"code": "bodies_not_recorded", "stage": "", "message": "..."}]
}
```

- **Authorization** is the request journey's: `logs:read`, plus live team membership for team roles, applied in SQL before every limit (200 steps, earliest kept; 50 child sessions; 5 parent declarations).
  - A missing and an out-of-scope session give the same `404`; a parent session is a link only when the reader may see one of its steps in the range.
  - Removing a membership closes the graph on the next request.
  - Session IDs are chosen by clients and not namespaced: two teams may send the same ID, so a global role sees the steps of both (each with its key and principal) and a team role only its own.
- **Partial, late and duplicate data**: the graph is a read of what PostgreSQL holds at `observed_at`; a step written later appears on the next read.
  - Requests made while the flag was off, or whose agent row could not be written, stay as steps with `agent_context_recorded: false` and the `agent_context_missing` gap.
  - Each agent row belongs to exactly one usage event (request, trace, key and the event's start), so a client that reuses a request ID gets one row per request, never another request's labels; a repeated write of the same event keeps the first.
  - Trace sampling (the `traceparent` flags) and exporter loss do not change the graph, which never reads exported spans.
  - A cancelled request is a step with status `499` (`client_closed`).
- **Persistence and retention**: steps are stored in `gateway_agent_steps`, apart from usage events, receipts and the ledger, whose fingerprints they do not change.
  - A model-call row lives as long as its usage event: every replica deletes, each minute, rows older than the oldest remaining usage event, so the table follows [metadata retention](/docs/operate/operations/) and never outlives it.
  - A tool row has no usage event, so with an active metadata retention policy it expires after the same number of days, and while metadata is preserved it follows the oldest usage event, never before 90 days (the longest read range).
  - Rows are written after the usage event, never affect the request and log `agent_step_record_failed` on error.
- **Never recorded**: prompts, answers, tool arguments and tool results; per-attempt spans. Tools are known only from finish reasons and gateway MCP executions.

With the flag off the endpoint answers `404 feature_disabled`, the console shows no graph and existing rows stay until retention removes them.

#### `agent_sessions` flag

| Field | Value |
| --- | --- |
| What it does | Reads the `X-Gateway-Agent-Id`, `X-Gateway-Turn-Id` and `X-Gateway-Parent-Session-Id` headers and turns a session into a graph of its steps, with observed and asserted links |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The headers are validated (an invalid or repeated one answers `400 invalid_agent_context` before any provider call) and written to `gateway_agent_steps` after each usage event; **Show agent graph** and `GET /api/v1/admin/sessions/{id}/graph` answer; [agent usage](/docs/features/agent-usage/) reads the declared agent and its `X-Gateway-Agent-Version` |
| When off | The headers are ignored, the endpoint answers `404 feature_disabled`, the console shows no graph and existing rows stay until retention removes them |
| Requires | `session_tracking` (which requires `request_logs`); otherwise the configuration is refused with `agent_sessions requires session_tracking` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/agent_sessions` when `feature_management` is on |

### Timeout, API and cache fields on records

`timeout_kind` is `first_byte`, `idle`, `max_duration`, `client_stall`, `request` or `attempt` when that timeout ended the operation; absent values remain absent. It is exported as `gateway.timeout_kind` on the root span and retained in usage/log metadata, without payloads. A successful fallback does not inherit the previous attempt’s timeout label. Historical metadata stays readable under existing team/log permissions when the timeout feature is later disabled.

A provider attempt to an `openai` target names the OpenAI API it used in `openai.api.type` (the OpenTelemetry OpenAI attribute: `chat_completions` or `responses`) on its span.

On an [`api: auto`](/docs/features/protocol-translation/#api-auto-the-api-chosen-per-request) target, its `upstream_attempt` log also carries `wire_api` (same values) and `wire_api_reason`, one of `reasoning_effort_object`, `reasoning_effort_max`, `tools_with_reasoning_effort`, `responses_translation_refused` or `chat_completions_sufficient`; the attempt log of any other target keeps its fields unchanged, since its API is the configured one. Each attempt of a fallback or retry has its own value.

An attempt to a Claude target with [`prompt_cache: {mode: auto}`](/docs/features/prompt-caching/) that placed cache points adds `prompt_cache_points` (how many, 1 to 4) to its `upstream_attempt` log; no other attempt gains the field.

## Stored spans

With [`span_store`](/docs/features/traces/#span_store-flag) the gateway also keeps its own spans (request, routing decision, provider attempts with timing and ledger cost, cache lookups, guardrails, MCP tools, helper calls) in PostgreSQL, written off the request path, and the console opens any request as a trace tree. The stored spans use the same trace and span IDs as the OTLP export below, so both views line up. Settings, retention, sampling, the API and the metrics are in [Traces and the span store](/docs/features/traces/).

## Logs and traces (OTLP)

The gateway sends logs and traces over OTLP/HTTP, in binary protobuf by default, to any OTLP receiver: an OpenTelemetry Collector, or directly a pipeline such as Vector ([below](#without-a-collector-vector-and-s3)). The send queue is bounded: if the Collector fails, the request goes on and telemetry may be lost.

### Send telemetry to your collector

OTLP flags default on. Each exporter waits for a receiver URL, and deploy methods start a collector only when you enable its profile. Logs go to stdout as JSON with or without a receiver.

| You run | Turn on | Point at |
| --- | --- | --- |
| An OpenTelemetry Collector, or any OTLP/HTTP receiver | [`otlp_logs`](#otlp_logs-flag), [`otlp_traces`](#otlp_traces-flag), [`otlp_metrics`](#otlp_metrics-flag), each on its own | `telemetry.otlp.*_endpoint`, or `OTEL_EXPORTER_OTLP_*_ENDPOINT` |
| Vector | The same OTLP flags | Vector's `opentelemetry` source ([Vector and S3](#without-a-collector-vector-and-s3)) |
| Prometheus, or anything that scrapes | [`metrics_endpoint`](#metrics_endpoint-flag) and [`metrics_auth`](#metrics_auth-flag) default on | `GET /metrics` on the gateway port with a gateway key scoped to `metrics:read` |
| S3, GCS, Azure Blob, Langfuse, Datadog or an HTTP sink, without a collector | [`log_destinations`](#log_destinations-flag) | Destinations declared in the YAML or the console |

**Turn the OTLP export on.** In your gateway YAML (`config/gateway.yaml` for Compose and the binary, `gateway.config` in the Helm values):

```yaml
features:
  otlp_logs: true
  otlp_traces: true
telemetry:
  otlp:
    logs_endpoint: http://your-collector:4318/v1/logs
    traces_endpoint: http://your-collector:4318/v1/traces
```

Restart the gateway: these are startup flags. **Expected:** the receiver gets the records within a few seconds of the next request, and `gateway_otel_dropped_total` on `/metrics` stays at 0. If the counter grows, the gateway cannot reach the endpoint; requests are never held up by it.

**An example Collector, if you have none yet.** Each deploy method can start one, off by default. It prints what it receives to its own log (the `debug` exporter): a way to see the data flow, not a backend.

| Deploy method | Start the example Collector | The gateway already points at it |
| --- | --- | --- |
| Docker Compose | `docker compose --profile collector ... up` | Yes, `http://collector:4318` |
| Helm | `--set collector.enabled=true` | Yes, when `gateway.otlp*Endpoint` is empty |
| Kustomize | Uncomment `components: [deploy/base/collector]` in `kustomization.yaml` | Yes, `http://otel-collector:4318` |
| Local Kubernetes with Terraform | `terraform apply -var collector=true` | Yes, through the chart |

In every method the gateway sends to it only once you turn the OTLP flags on, as above. Its configuration is `deploy/base/collector/collector.yaml` (the Helm copy is `collector.config`); replace the `debug` exporter with your backend's.

### What every log line and span carries

The structured request and attempt logs have `request_id`, `correlation_id`, `trace_id`, `span_id`, route, status and duration. Every other log written while serving a request (a failure, a stream cut short, a storage error) carries the same `request_id`, `trace_id` and `span_id`, so one search returns the whole journey.

Once the request's key is authenticated, every line also carries the identity hierarchy: `key_id`, `principal`, `team` and, with `organizations` on, `organization_id` (empty when none applies), on stdout and OTLP alike.

- That includes a request refused right after authentication (the source network, an invalid attribution header, a scope the key lacks, organization or team policy storage unavailable).
- A key that is unknown, expired or revoked authenticates nobody, so its `401` names no caller.
- The `request` line adds `traceparent: ignored_malformed` when the client's `traceparent` did not parse and was replaced by a trace of the gateway's own.
- The `request` line of a call to the Code Assist route (`/code-assist/v1internal:{method}`, [Antigravity](/docs/features/subscription-passthrough/#set-up-antigravity)) adds `code_assist_method`, the method the client named (a well-formed name only), also when the call was refused.

Exported OTLP spans carry the same identity as `gateway.key.id`, `gateway.principal`, `gateway.team.id` and `gateway.organization.id`. Model call attempts carry the generation parameters the client sent (`gen_ai.request.temperature`, `gen_ai.request.max_tokens` and the others listed in [traces](/docs/features/traces/#what-a-trace-holds)). None of these are metric labels.

### Destinations and startup

The `otlp_logs` and `otlp_traces` boot flags enable the two exporters independently. With a flag enabled, its destination is selected once at startup, from a nonempty signal-specific environment override or the explicit YAML value. An empty environment override falls back to YAML. Without either, that exporter stays inactive and Settings & sources shows the missing endpoint.

```yaml
telemetry:
  otlp:
    logs_endpoint: http://collector:4318/v1/logs
    traces_endpoint: http://collector:4318/v1/traces
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `telemetry.otlp.logs_endpoint` (environment override `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT`) | Empty | Absolute `http` or `https` URL with a hostname and a valid port if supplied, up to 2,048 bytes; no user info, query or fragment | OTLP/HTTP address the logs exporter sends to, with the signal path |
| `telemetry.otlp.traces_endpoint` (environment override `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`) | Empty | Same as above | OTLP/HTTP address the traces exporter sends to, with the signal path |
| `telemetry.otlp.protocol` (environment override `OTEL_EXPORTER_OTLP_PROTOCOL`) | `http/protobuf` | `http/protobuf`, `http/json` | Encoding of every OTLP signal (logs, traces and metrics); any other value, gRPC included, stops the boot with the setting named |

The shipped YAML and its Helm copy leave the URLs empty. The applied source is `yaml` or `environment` when a receiver is configured.

`telemetry.otlp.protocol` selects the encoding for both signals: `http/protobuf` (the default, `application/x-protobuf`) or `http/json` (`application/json`). Every OTLP receiver must accept protobuf; some accept nothing else (Vector's `opentelemetry` source, measured on 0.61). The standard `OTEL_EXPORTER_OTLP_PROTOCOL` variable overrides the YAML when an exporter is enabled. Any other value, gRPC included, stops the boot with the setting named.

The overrides are `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` and `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`. Each URL is used as supplied: include the signal path yourself.

Use an absolute `http` or `https` URL with a hostname and a valid port if supplied, up to 2,048 bytes; user info, query and fragment are rejected. YAML destinations are validated even when their flag is off; environment overrides for disabled exporters are ignored. No general `OTEL_EXPORTER_OTLP_ENDPOINT`, gRPC or OTLP authentication/header configuration is provided by this setting. Metrics have their own exporter, [below](#otlp-metrics).

#### `otlp_logs` flag

| Field | Value |
| --- | --- |
| What it does | Exports the structured logs over OTLP/HTTP to `telemetry.otlp.logs_endpoint` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Every log record also goes to the receiver through a bounded queue of 1,024 records; a batch that fails to send is not retried, and dropped records are counted in `gateway_otel_dropped_total{signal="logs"}`. Requests never wait for the receiver |
| When off | JSON logs on stdout only; the YAML endpoint is still validated and its environment override is ignored |
| Requires | Nothing else to boot; a reachable OTLP receiver to deliver |
| Change it | YAML (or the Helm values that render it), then a restart: a startup flag, not changeable at run time |

#### `otlp_traces` flag

| Field | Value |
| --- | --- |
| What it does | Exports the request, provider attempt and tool spans over OTLP/HTTP to `telemetry.otlp.traces_endpoint`, with the [GenAI semantic conventions](#genai-semantic-conventions) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Spans go to the receiver through a bounded send queue of 1,024 spans, sent in batches of up to 100 at least once a second (`internal/telemetry/trace.go`); a send times out after 5 s and a batch that fails is not retried. When the receiver fails, requests go on and dropped spans are counted in `gateway_otel_dropped_total{signal="traces"}` |
| When off | No span is exported; the YAML endpoint is still validated and its environment override is ignored. The [span store](/docs/features/traces/#span_store-flag) does not depend on it |
| Requires | Nothing else to boot; a reachable OTLP receiver to deliver |
| Change it | YAML (or the Helm values that render it), then a restart: a startup flag, not changeable at run time |

```yaml
features:
  otlp_logs: true
  otlp_traces: true
telemetry:
  otlp:
    protocol: http/protobuf
    logs_endpoint: http://collector:4318/v1/logs
    traces_endpoint: http://collector:4318/v1/traces
```

### The service every signal names

Every exported log, span and metric carries the same resource attributes, so a backend joins the three signals of one deployment and tells deployments apart:

| Attribute | Value | Set by |
| --- | --- | --- |
| `service.name` | `m7gtw` | Fixed |
| `service.instance.id` | Unique per replica: the pod name on Kubernetes, else the process instance ID (32 random hexadecimal characters drawn at each start) | `service.instance.id` in `OTEL_RESOURCE_ATTRIBUTES`; the pod name from `k8s.pod.name` in `OTEL_RESOURCE_ATTRIBUTES` or `GATEWAY_POD_NAME` |
| `service.version` | The gateway's version (`gateway version` prints it) | `telemetry.otlp.service_version`, or `service.version` in `OTEL_RESOURCE_ATTRIBUTES` |
| `deployment.environment.name` and `deployment.environment` | Your environment, such as `production` or `staging`; left out when not set | `telemetry.otlp.deployment_environment`, or `deployment.environment.name` (or `deployment.environment`) in `OTEL_RESOURCE_ATTRIBUTES` |
| `k8s.pod.name` and `k8s.namespace.name` | The pod and its namespace; left out outside Kubernetes | `k8s.pod.name` and `k8s.namespace.name` in `OTEL_RESOURCE_ATTRIBUTES`, else `GATEWAY_POD_NAME` and `GATEWAY_POD_NAMESPACE` |

```yaml
telemetry:
  otlp:
    deployment_environment: production
    # service_version: 2026.11.2   # only to name a build differently from its version
```

:::tip
Set `deployment_environment` on every installation you export from: it is what most backends use to split production from staging, and the gateway cannot guess it.
:::

The older name `deployment.environment` is written next to `deployment.environment.name` because several backends still read only the older one.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `telemetry.otlp.service_version` | The binary's version | 1 to 128 printable characters | `service.version` on every exported signal |
| `telemetry.otlp.deployment_environment` | Not set (the attributes are left out) | 1 to 128 printable characters | `deployment.environment.name` and `deployment.environment` on every exported signal |

The values are read once at startup and take 1 to 128 printable characters. They come from the standard `OTEL_RESOURCE_ATTRIBUTES` variable first, then the YAML, then the binary's version (for the version only); an override value that is not valid is ignored. Of `OTEL_RESOURCE_ATTRIBUTES`, only the keys in the table are exported.

#### One identity per replica

`service.instance.id` tells replicas apart. Without it, two replicas pushing the same counter send identical resources and attributes, and a backend merges them into one series: values jump between the replicas' totals, `rate()` sees false resets and totals are undercounted. The gateway picks the first of these that is set and valid:

1. `service.instance.id` in `OTEL_RESOURCE_ATTRIBUTES`, for an identity you manage yourself;
2. the pod name: `k8s.pod.name` in `OTEL_RESOURCE_ATTRIBUTES`, else `GATEWAY_POD_NAME`. The Helm chart and the Kustomize base set `GATEWAY_POD_NAME` and `GATEWAY_POD_NAMESPACE` from the Kubernetes downward API, so nothing needs configuring there;
3. the process instance ID, a random value drawn at each start, which the console's status pages show as `process_instance_id`. The host name is not used, since it can carry a private address.

| Variable | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `GATEWAY_POD_NAME` | Not set; the Helm chart and the Kustomize base set it to `metadata.name` | 1 to 128 printable characters | `k8s.pod.name` and, without an override, `service.instance.id` |
| `GATEWAY_POD_NAMESPACE` | Not set; the Helm chart and the Kustomize base set it to `metadata.namespace` | 1 to 128 printable characters | `k8s.namespace.name` |

To set them in your own manifest:

```yaml
env:
  - name: GATEWAY_POD_NAME
    valueFrom: {fieldRef: {fieldPath: metadata.name}}
  - name: GATEWAY_POD_NAMESPACE
    valueFrom: {fieldRef: {fieldPath: metadata.namespace}}
```

A replica restarted under the same pod name keeps its `service.instance.id`; its counters start again from zero, which backends read as a reset, as with a Prometheus target that restarts.

The same attributes go on [log destinations](#log-destinations) that speak OTLP, and **Settings → Infrastructure** shows the values in effect with their source. They are not metric labels on `/metrics`.

### A link back to the console on every span

With `telemetry.otlp.console_url` set to the console's address, every exported span carries `gateway.console.url`, the span in the console's trace view (`<console_url>/#/traces/<trace_id>?span=<span_id>`): from a trace in your APM backend, one click opens the same trace in the gateway with its routing, attempts, cost and evaluations. Unset (the default), no link is exported.

```yaml
telemetry:
  otlp:
    console_url: https://gateway.example.com/ui   # absolute http(s), no query or fragment
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `telemetry.otlp.console_url` | Unset (no link exported) | Absolute `http` or `https` URL, without user info, query or fragment | Adds `gateway.console.url` to every exported span |

The address is read once at startup and shown in **Settings → Infrastructure** (Resource line). It is an attribute of the span, not of the resource, and names no team or key: whoever follows it still signs in and sees only what their role allows. To link the other way, from the console to your APM, use `spans.apm_link_template`.

A reachable Collector is needed to receive telemetry, not to boot or serve inference. Without one, export may fail or drop records from the bounded queues; the gateway continues serving requests. In a container, loopback refers to that container: use the Collector service address when it is a separate service. Disabling both flags keeps structured JSON stdout logs.

### Without a Collector: Vector and S3

A Collector is optional. Any OTLP receiver can take the gateway's logs and traces directly, for example [Vector](https://vector.dev/) writing them to an S3 bucket. Measured on 2026-11-07 with the Quickstart stack, Vector 0.61 and MinIO standing in for S3:

```yaml
# vector.yaml
sources:
  otlp:
    type: opentelemetry
    grpc: {address: 0.0.0.0:4317}
    http: {address: 0.0.0.0:4318}   # OTLP/HTTP: protobuf only, the gateway's default
sinks:
  s3_logs:
    type: aws_s3
    inputs: [otlp.logs]
    bucket: otel
    key_prefix: "logs/%Y-%m-%d/"
    region: us-east-1
    endpoint: http://minio:9000     # omit for AWS S3
    force_path_style: true          # MinIO and other S3-compatible stores
    encoding: {codec: json}
    framing: {method: newline_delimited}
  s3_traces:
    type: aws_s3
    inputs: [otlp.traces]
    bucket: otel
    key_prefix: "traces/%Y-%m-%d/"
    region: us-east-1
    endpoint: http://minio:9000
    force_path_style: true
    encoding: {codec: json}
    framing: {method: newline_delimited}
```

- **Credentials:** give Vector its S3 credentials through `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`, or an IAM role. On 0.61, a `${VAR}` placeholder inside the sink's `auth` block was sent literally.
- **Gateway:** point it at Vector with `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=http://vector:4318/v1/logs` and `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://vector:4318/v1/traces`. With Compose, put both in an override file next to `compose.yaml`; the bundled Collector service can stay stopped.
- **Decoding:** without a `decoding` option, Vector writes one JSON line per record, with hex `trace_id`/`span_id` and the gateway's attributes as fields. `decoding: {codec: otlp}` keeps the raw OTLP structure, but Vector's JSON encoder then prints the binary IDs as unreadable text.
- **Correlation:** a request's log record and its server and provider spans share the request's `trace_id`, and carry `request_id`/`request.id`. Prompts and answers are never exported.
- **When the receiver is down or stalled:** requests are unaffected. Measured, the latency stayed under 1 ms on average with Vector stopped and with it paused. Records that could not be sent are dropped from the bounded queue and counted in `gateway_otel_dropped_total{signal}`; alert on its rate.

### On Kubernetes: Vector to Cloud Storage

The same pattern on GKE, with the logs written to a Cloud Storage bucket. The kit of the multi-region validation ships it as a manifest (kept with the project's qualification records, not in the public repository): a ServiceAccount, the configuration below, a one-replica Deployment, a Service on 4318/4317 and a NetworkPolicy that admits only the gateway Pods.

```yaml
# vector.yaml (Vector 0.61, distroless-libc image pinned by digest)
data_dir: /var/lib/vector
sources:
  otlp:
    type: opentelemetry
    http: {address: "0.0.0.0:4318"}   # protobuf, the gateway's default protocol
    grpc: {address: "0.0.0.0:4317"}
sinks:
  bucket:
    type: gcp_cloud_storage
    inputs: [otlp.logs]
    bucket: my-gateway-logs
    key_prefix: "logs/us-central1/%Y-%m-%d/"
    filename_extension: ndjson
    compression: none
    encoding: {codec: json}
    framing: {method: newline_delimited}
    batch: {timeout_secs: 10}          # one object about every 10 s while logs flow
    healthcheck: {enabled: false}      # it reads bucket metadata, which object creation alone does not grant
```

- **Identity, without a key:** with Workload Identity Federation for GKE, grant `roles/storage.objectCreator` on the bucket to the Kubernetes ServiceAccount itself, `principal://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<project>.svc.id.goog/subject/ns/<namespace>/sa/vector`. Vector takes its token from the GKE metadata server. Create-only is enough: every object name carries a UUID, so nothing is overwritten.
- **Gateway, with Helm:** set `gateway.otlpLogsEndpoint: http://vector:4318/v1/logs` as well as `telemetry.otlp.logs_endpoint` in the YAML. The chart sets `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` whenever its Collector is on, and that environment override wins over the YAML. With `networkPolicy.egress.enabled`, add an `extraRules` entry to the Vector Pods on 4318.
- **What lands:** one JSON line per record, with the gateway's attributes (`request_id`, `trace_id`, route, status, duration) as fields. Prompts, answers, keys and tokens are never in the records.
- **Losing the receiver:** the gateway's log queue holds 1,024 records and a batch that fails to send is not retried, so records produced while Vector is away are dropped (counted in `gateway_otel_dropped_total{signal="logs"}`); inference is unaffected. Run Vector with a persistent buffer, or more than one replica behind the Service, when the logs must survive its restarts.

Measured on GKE (2026-11-21), with this configuration and identity:

| Check | Result |
| --- | --- |
| Turning the logs on (a `helm upgrade` under load) | No failed request of 1,782 |
| Request IDs of 40 requests in the bucket | All of them, within about 27 s |
| Secret values or secret-shaped strings (provider keys, gateway tokens, bearer values) in the 13 objects | None |
| Deleting the Vector Pod under traffic | No request affected; none of its records were lost in that short outage, which the bounded queue does not guarantee |

The rest of the production setup around it is in [run on Kubernetes in production](/docs/operate/kubernetes-production/#shipping-logs-over-otlp).

### What the console shows about the exporters

**Settings & sources → Infrastructure** and the existing administrative configuration summary show only:

- each signal's enabled state;
- whether an active validated destination was captured at boot;
- its source (`default`, `yaml` or `environment`);
- its restart requirement.

They never return the destination URL, host or environment-variable name. A disabled signal shows configured `false` and source `null`, without erasing latent YAML; unavailable metadata is not presented as a configured destination. Endpoints and these flags require a restart/rollout, and subsequent runtime configuration refreshes retain that applied boot snapshot.

:::caution
Configured is not a health check or proof of delivery.
:::

Request and attempt records use typed attributes; context enrichment preserves an explicit or logger-bound request/trace/span ID instead of adding it twice. This changes internal encoding, not the log contract or telemetry controls. The request and attempt field names, order, types and levels remain compatible.

### What to look for when a request fails

- **`request_failed`** (Error for a 5xx): the gateway could not serve the request; `code` is the error code the client received and `error` the cause. Some failures keep an older, specific name (`key_lookup_failed`, `analytics_query_failed`, ...).
- **`upstream transport failure`** (Warn, one per attempt) and **`upstream_transport_failure`** (Error): the provider could not be reached; `provider` names the connection and `error` the cause, with the URL's query and credentials removed.
- **`stream_copy_failed`**: an answer was cut after it started; `side` identifies the provider (Warn), client (Info), or administrative gateway stop (`gateway`, Info). `bytes_sent` records how much was written. An administrative stop uses the bounded `gateway_panic` result where an attempt result is recorded; it is not a provider-health observation.
- **`client_closed_request`** (Info): the client went away before the answer. It is recorded with status **499**, in the request log, the metrics and the usage events, and is not counted as a provider failure nor by the circuit breaker.
- **Administrative emergency stop:** a request interrupted before its headers gets `503 gateway_panic`, rather than the client-disconnection status `499`. If an unfinished answer already started, the connection is interrupted without replay or a new HTTP status. The first cancellation cause wins: a client departure or deadline that happened first retains its own classification. IDs still identify the affected journey; the stop must not count as a provider-health failure. See [operations](/docs/operate/operations/#emergency-stop-panic).
- **`panic in request`** and **`background_panic`** (Error): a defect, with its `stack`. When the answer had already started, the connection is aborted so the client does not take a truncated answer as complete.

MCP tool executions also produce a log and a span, with the tool and the result, without arguments or responses.

## GenAI semantic conventions

Exported spans follow the [OpenTelemetry GenAI semantic conventions](https://github.com/open-telemetry/semantic-conventions-genai) (development status) for every model call, so a tracing backend that understands `gen_ai.*` shows the operation, provider, models, finish reasons and token usage without gateway-specific parsing. They ride on the existing exporters: `otlp_traces` for spans and `logging.request_events: stdout` for the [request event's `gen_ai` member](/docs/features/request-events/). No new flag; the attributes appear as soon as those are on.

Two spans describe each model call:

- **Provider attempt** (span kind `CLIENT`, one per send, retries and fallbacks included): what was sent where. Its name is `{gen_ai.operation.name} {gen_ai.request.model}`, such as `chat gpt-4o-mini`, for `chat`, `text_completion`, `embeddings` and `generate_content`; other operations keep `POST provider.<operation>`, passthrough keeps `<METHOD> provider.passthrough`. The span still ends when the response headers arrive.
- **Request** (span kind `SERVER`, the gateway's root span): what the client asked for and received, ended when the answer is complete. Operations that are not model calls (vector stores, containers, conversations, fine-tuning, token counting, stored-response reads, deletes and cancels) carry no `gen_ai.*`. Token usage is on this span only, so a backend that sums `gen_ai.usage.*` over a trace counts each request once, however many attempts it made.

| Attribute | Type | Attempt span | Request span | Value |
| --- | --- | --- | --- | --- |
| `gen_ai.operation.name` | string | ✓ | ✓ | `chat` (Chat Completions, Messages, Responses), `text_completion`, `embeddings`, `generate_content`; other operations use the gateway's name (`images`, `audio_speech`, `rerank`, `moderations`, `passthrough`, ...), as the convention allows. |
| `gen_ai.provider.name` | string | ✓ | ✓ (not on a cache hit) | Well-known product of the connection: from its preset, then its protocol and endpoint: `openai`, `azure.ai.openai`, `azure.ai.inference`, `anthropic`, `aws.bedrock`, `gcp.gemini`, `gcp.vertex_ai`, `cohere`, `ollama`; another protocol keeps its own name. An OpenAI-compatible endpoint reports `openai`, as the convention prescribes for clients that cannot tell. |
| `gen_ai.request.model` | string | ✓ upstream model (`targets[].model`) | ✓ model the client sent | |
| `gen_ai.request.stream` | boolean | ✓ | ✓ | Present (`true`) only when the client asked for a stream. |
| `gen_ai.response.model`, `gen_ai.response.id` | string | | ✓ | Only what the answer relayed without translation reported. Absent for a translated answer (another protocol, the Responses API behind Chat Completions, Messages/Responses/generateContent ingress), whose body names the alias, and for a cache hit. With `responses_lifecycle` on ([OpenAI Responses](/docs/features/capabilities/#openai-responses)), the ID is the gateway-issued response ID the client received. |
| `gen_ai.response.finish_reasons` | string[] | | ✓ | One per generation in provider order, at most 16 (`stop`, `length`, `tool_calls`, `end_turn`, `MAX_TOKENS`, ...). A Responses answer maps `completed` to `stop`, `incomplete` to its reason and `failed` to `error`. Translated answers carry the canonical reason. Streams are read only with `stream_usage`. Absent on a cache hit. |
| `gen_ai.response.time_to_first_chunk` | double (s) | | ✓ | Successful streams only (not an error answer or a semantic fallback): time to the first byte written to the client. |
| `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens` | int | | ✓ | Provider-reported counters; absent when not reported, never zero by default. |
| `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_write.input_tokens`, `gen_ai.usage.reasoning.output_tokens` | int | | ✓ | Same sources as the request event's `tokens.cache_read`, `cache_write` and `reasoning`. |
| `gen_ai.conversation.id` | string | ✓ | ✓ | `X-Gateway-Session-Id`, under `session_tracking`; caller-declared. With [`agent_recognition`](/docs/features/agent-recognition/), a recognized coding-agent run that declared no session carries its run ID here (the client's own, or a derived one). Otherwise no fallback ID is invented. |
| `gen_ai.agent.name` | string | | ✓ | Under [`agent_recognition`](/docs/features/agent-recognition/): the recognized client (the name of the rule that matched, such as `claude-code`). |
| `gateway.agent_run.class`, `gateway.agent_run.basis`, `gateway.agent_run.turn`, `gateway.agent_run.compacted`, `gateway.agent_run.tool_steps` | string, string, int, boolean, int | | ✓ | Under `agent_recognition`: the request class (`main`, `subagent`, `compaction`, `auxiliary`), how the run ID was known (`client`, `declared`, `derived`), the number of typed messages in the context window, `true` when that window starts from a compaction summary, and the tool steps this request reported. Labels and counts, never text. |
| `gen_ai.conversation.compacted`, `gateway.compaction.input_items`, `gateway.compaction.input_tokens` | boolean, int, int | | ✓ | `true` on a request that compacts a conversation, so a backend can tell compaction spend from answers: a [`/v1/responses/compact`](/docs/features/capabilities/#compaction) call, and, under `agent_recognition`, a coding agent's turn whose window starts from a compaction summary. A `/v1/responses/compact` call also carries the size of the window it was sent: its input items (1 for a string input) and the input tokens the provider counted (absent when not reported). Absent on every other request. |
| `gateway.agent.id`, `gateway.turn.id`, `gateway.conversation.parent_id` | string | | ✓ | The [asserted agent labels](#agent-session-graph), under `agent_sessions`. |
| `server.address`, `server.port` | string, int | ✓ | | Host and port of the connection's base URL (default 443/80); never the path, query or user information. |
| `error.type` | string | ✓ | ✓ | Attempt: the provider's HTTP status (`429`, `500`, ...), or `timeout`, `cancelled`, `transport_error` before any answer; the span status is then error. Request: the status the client received, when 400 or more, or `stream_interrupted` when the provider cut an answer that had already started (the status is then the 200 already sent; the span status is error and `gateway.stream_cut` says `provider`). |
| `gateway.provider.id`, `gateway.model.alias` | string | ✓ | `gateway.provider.id` | The configured connection ID and the alias the request resolved. |

### Tool spans

MCP tool calls are `execute_tool` spans named `execute_tool <tool>` with `gen_ai.tool.name` (the configured tool grant name), `gen_ai.tool.type: extension`, `gen_ai.conversation.id` and `error.type`; a tool listing keeps the `MCP operation` span. An [MCP Apps](/docs/features/mcp-ingress/#records-metrics-and-limits) resource operation is a span named `resources/list` or `resources/read`, with `gen_ai.operation.name` `mcp_resources_list` or `mcp_resources_read`, `gateway.provider.id` and `gateway.mcp.server` (the server), `mcp.method.name`, `gateway.mcp.outcome` (the outcome `gateway_mcp_app_resources_total` counts) and `gateway.mcp.resource.count` (resources listed) or `gateway.mcp.resource.bytes` (document bytes read); never the resource's address or its document. The `X-Request-Id` and a child `traceparent` already reach the MCP server.

With [`agent_recognition`](/docs/features/agent-recognition/#tool-steps), each tool a coding agent ran itself and reported in its next request is also an `execute_tool <tool>` span, a child of that request's span. It carries:

- `gen_ai.tool.name`, `gen_ai.tool.type: function`, `gen_ai.tool.call.id` and `gen_ai.conversation.id`;
- `gateway.tool.reported_by: client`;
- when the client reported a failure, `gateway.tool.reported_error: true`.

The gateway did not see that tool run, so the span has no duration, and it never carries arguments or results. The span the gateway stores for it is named `client tool` and keeps the tool's name in an attribute shown only with `content_structure:read`; the exported span keeps the convention's name.

### Content is never exported

The conventions' opt-in content attributes (`gen_ai.input.messages`, `gen_ai.output.messages`, `gen_ai.system_instructions`, `gen_ai.tool.definitions`) are not emitted at all; request and response bodies are retained only by [encrypted content capture](/docs/features/content-capture/), under its own policy.

Every string is checked before export; anything else is left out rather than sent:

- identifiers (models, response IDs, provider names, tools) must be 1–256 characters of letters, digits and `_ . : / @ + = -`;
- finish reasons must be 1–64 characters of letters, digits and `_ . -`.

No request or response ID enters a metric label.

Spans that are not model calls (provider health checks, video task polls, containers, conversations, skipped attempts) name their connection `gateway.provider.id` and their model `gateway.model`, and carry no `gen_ai.*` attribute.

## Inspect the startup minimum log level

`logging.level` selects the minimum severity of the shipped JSON logging pipeline. The default is `info`; the other accepted values are `warn` and `error`.

The three `logging` settings, all read at startup (change them with a rollout):

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `logging.level` | `info` | `info`, `warn`, `error` | Minimum severity of the JSON stdout log and the OTLP log export; [changeable at run time](#change-the-minimum-severity-without-restarting) with `logging_management` |
| `logging.write_mode` | `async` | `async`, `sync` | Where log records are encoded and written ([asynchronous log writes](#asynchronous-log-writes)) |
| `logging.request_events` | `off` | `off`, `stdout` | One versioned JSON line per finished inference request on stdout ([request audit events](#request-audit-events)) |

```yaml
logging:
  level: warn
  write_mode: async
  request_events: stdout
```

- The existing OTLP log wrapper delegates its enabled check to the same handler, so this selection also filters that pipeline's exported records.
- JSON is the fixed shipped stdout format, not another configurable format field.
- Log content still excludes request payloads and credentials at every supported level.

With `boot_settings_view` and the existing global configuration-read permissions, `GET /api/v1/admin/config` adds optional `infrastructure.logging_settings`: one read-only `logging.level` row with its captured value, default `info`, source and rollout requirement. **Settings & sources → Infrastructure → Structured logs** shows the same information inline, alongside the unchanged per-signal OTLP status. This remains the startup inspector; the optional runtime editor below is separate.

**Where the value comes from.** Omitted, null or empty YAML level uses **Default**; an explicit valid value, including `info`, retains **YAML** provenance. There is no log-level environment override.

- Capture follows successful construction/installation of the owned logger; an uncaptured or arbitrary injected logger is **Unavailable**, and the view does not infer its filter from configuration.
- The existing normalized summary remains compatible when the visibility flag is off.
- Configuration refresh preserves the startup capture; changing YAML requires a rollout.

**What the threshold filters.** The threshold continues to filter existing Info events, including `config_applied`, at `warn` or `error`. The view does not force an announcement through the chosen filter, prove Collector delivery or report every producer's custom logger.

Persisted **Request logs** and usage analytics have their own recording flags and permissions; this stdout/OTLP threshold does not disable that database history.

When an existing refresh observes lost view/access, the page clears the captured data; a later authorized refresh can reload it. The startup inspector adds no polling or writer. Optional runtime management below retains this immutable capture.

## Change the minimum severity without restarting

Enable `features.logging_management` (default `false`) with `ui` and PostgreSQL configured. The YAML `logging.level` remains the baseline (`info` by default; `warn` and `error` are also accepted).

**Who can change it.** In **Settings & sources → Runtime logging**, a global admin can save an override or revert it to YAML; a global viewer can inspect current state.

- `logging:read` and `logging:manage` are separate permissions.
- Inference keys, operators and team-scoped roles cannot use this control.
- The flag grants no permission and does not depend on the startup-view flag.

### `logging_management` flag

| Field | Value |
| --- | --- |
| What it does | A versioned, audited runtime minimum severity for the owned JSON and OTLP logger, over the YAML `logging.level` baseline |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Settings & sources → Runtime logging** and `GET`, `PUT`, `DELETE /api/v1/admin/logging` read, save and revert the override; each replica applies it after its configuration refresh |
| When off | That replica's YAML or default minimum applies again; a saved override stays dormant and applies again when the flag comes back |
| Requires | `ui` and PostgreSQL (a URL in the variable `storage.database_url_env` names, `GATEWAY_DATABASE_URL` by default); otherwise the configuration is refused with `logging_management requires ui and storage` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/logging_management` when `feature_management` is on |

```yaml
features:
  ui: true
  logging_management: true
logging:
  level: info # the baseline a revert returns to
```

### The logging API

The canonical API is `GET`, `PUT` and `DELETE /api/v1/admin/logging`. GET supplies the current global configuration version, saved override, effective policy/source and separately observed applied level/source.

PUT accepts exactly this body, using the version just read; DELETE accepts only that current version:

```json
{"version":4,"level":"warn"}
```

- Mutation requires the authenticated same-origin session and CSRF token. The API reference includes runnable session-based examples.
- Unknown members, duplicate/case-fold names, nulls, noncanonical levels and trailing payloads are rejected.
- There is no debug/payload logging switch.

### How a change reaches the replicas

Changes are persisted with the shared optimistic configuration version and actor/request-ID audit in one PostgreSQL transaction. Each current replica validates the complete snapshot before applying its owned logging controller. Synchronization uses the existing refresh loop; it is not instantaneous cluster-wide application.

JSON, bound/context/stdlog handlers and the OTLP log wrapper share the current minimum. An in-flight request uses the threshold in effect for each log record; its authorization, response and billing are unchanged.

Filtering occurs at the handler enabled check; already accepted or queued records can arrive after a change, without retroactive deletion. Info records, including request/startup announcements, can be suppressed; persisted Request logs, audit history, metrics and trace export retain their own controls.

**Startup values stay as they were.** The **startup** `logging_settings` row, YAML source and V1–V11 parameter metadata remain immutable and require rollout for changes to their baseline. They do not pretend a runtime edit happened at boot.

The view distinguishes effective policy from an unavailable custom logger: unknown applied values/sources are paired null, and a process without an owned controller refuses mutations with `503 logging_controller_unavailable`. Main installs its owned controller before the first refresh. A successful refresh reasserts the accepted minimum even when the stored version has not changed.

### Turning it off, reverting and failures

- Turning `logging_management` off restores that replica's YAML/default minimum and retains the dormant saved override. Re-enabling applies it again after refresh.
- Revert deletes an existing override; a missing override returns 404.
- Invalid/corrupted configuration or database failure leaves the last valid local threshold and snapshot in service.
- If persistence succeeds but local refresh fails, the mutation reports `configuration_sync_pending`: reload before retrying, since the write may already be committed.

**Conflicts in the console.** A conflict preserves the authorized console draft and its original version. Reloading shows the latest state without silently rebasing the draft; the admin explicitly adopts that version after review.

Losing access or disabling the feature removes the draft and ignores late replies. After a known denial, the console refreshes parent authorization; a successful viewer read of logging alone cannot restore a management form. The console never echoes untrusted diagnostic bodies.

### Rollout and recovery

1. Back up the database and preserve external secrets.
2. After enabling runtime control, read `/api/v1/admin/logging` on the actual replicas and compare applied/source with effective policy.
3. Test a bounded local request and correlate its request ID with the mutation audit and the records permitted by the chosen severity.

A missing Info log after selecting `warn` is not proof of missing request execution. Restore the baseline with the versioned revert action rather than changing the controller outside configuration ownership.

## Asynchronous log writes

```yaml
logging:
  write_mode: async # default; or sync
```

`logging.write_mode` (default `async`, read at startup; change it with a rollout) selects where the JSON log records are encoded and written to stdout:

- **`async`**: one worker goroutine encodes and writes the records, taken from a bounded queue of 1,024 records, and writes whole lines in batches of up to 32 KiB (a batch is flushed as soon as the queue is empty). The request goroutine only hands its request line over.
  - **Order:** records reach stdout in the order they were logged, one queue and one worker; the lines of one request stay in order.
  - **Backpressure, no loss:** when the queue is full the caller waits for room; no record is dropped. Waits are counted in `gateway_log_queue_waits_total`.
  - **Records written before the caller goes on:** a record at Error level or above, and any record carrying a value other than a string, number, boolean, duration or time (an error, a map, a structure, a group), waits until everything queued before it is on stdout and is then written by the caller itself before the log call returns. So error lines are never left in the queue, and no value the caller may change later is read by another goroutine.
  - **Shutdown:** a graceful shutdown or a startup failure writes every queued record before the process exits (bounded by a 2-second window; if stdout is stuck past it, the count left is written to stderr). A record logged after that is written directly.
  - **Limit:** a crash that skips shutdown (an unrecovered panic, `SIGKILL`, an out-of-memory kill) loses the Info and Warn records still queued, at most 1,024 records. Choose `sync` when every line must be on stdout before the next line of code runs.
- **`sync`**: every record is encoded and written on the goroutine that logs it.

Both modes write the same records with the same fields; the level filter (`logging.level` and the runtime override), the request, trace and span IDs and the OTLP log export are applied before the queue and do not change. With `logging.request_events: stdout` the log and the events still share stdout through one serialized writer, and no record is ever split between two writes.

On the rig in [how performance is measured](/docs/performance/method/#per-request-cpu-cuts-2026-11-18), `async` measured higher throughput and a lower median latency than `sync`, with CPU per request within the noise of it; that measurement is why it is the default.

With `boot_settings_view`, `GET /api/v1/admin/config` returns `infrastructure.logging.write_mode` (`mode`, `source` `default` or `yaml`, `default`, `restart_required`, `active`: whether this process writes through the queue, `queue_capacity`), and **Settings & sources → Infrastructure → Log writes** shows it, read-only. This is an operator control, not a feature flag.

## Request audit events

With `logging.request_events: stdout` (default `off`, read at startup), every finished inference request also writes one JSON line to stdout, next to the log:

```json
{"event":"gateway.request","schema_version":1,...}
```

It is a stable, versioned record for an audit or billing pipeline, with IDs, timings, routing, attempts, tokens, cost, key, team, organization, end user, tags, guardrail outcomes and parameter policy names, never content or credentials. A collector tells events from log records by the `event` member. The queue is bounded and never delays a request; losses are counted in `gateway_request_events_dropped_total`. Schema, Vector example and limits: [request audit events](/docs/features/request-events/).

## Log destinations

With `log_destinations`, each request becomes a metadata record (the request log row's fields, including `feedback_key` when the request carried [`X-Gateway-Feedback-Key`](/docs/features/evaluation-results/#feedback-keys)) delivered in batches to:

- S3, GCS or Azure Blob, as JSON Lines;
- Langfuse, as a `generation` span over OTLP (v3 and v4) with the gateway's own cost and token buckets ([below](#what-langfuse-receives));
- Datadog;
- an HTTP endpoint.

Beside the request log row's fields, a record carries what the usage ledger knows of the request. Each field is left out when it is not known, never sent as zero:

| Field | Present when | Value |
| --- | --- | --- |
| `cost_usd` | The request has a [valuation](/docs/features/usage-valuation/) with an amount | The cost the ledger records, as an exact decimal |
| `cost_state`, `cost_basis` | The amount is estimated | `estimated` and the evidence or assumptions used to calculate it |
| `input_cost_usd`, `output_cost_usd` | The input and output parts add up to the recorded cost | The two parts, as exact decimals |
| `price_source` | The valuation identifies a price source | `catalog` (an automatic catalog price), `price_book` or `price_book_override` (a price book entry, the latter replacing an available catalog price) |
| `prompt_tokens`, `cache_read_tokens`, `cache_write_tokens` | The answer's usage proved the split the valuation prices | The whole prompt, prompt-cache reads and writes included; the cache reads; the cache writes (five-minute and one-hour) |
| `reasoning_tokens` | The provider reported a reasoning count | That count, as reported: inside the output tokens on some providers, beside them on others |

An indeterminate HTTP request with a durable receipt can carry its estimated amount and basis even with detailed valuation off. Realtime sessions record costs per response in the usage ledger.

```yaml
features:
  log_destinations: true
log_destinations:
  - id: archive
    type: s3              # s3, gcs, azure_blob, langfuse, datadog or http
    bucket: gateway-logs
    region: us-east-1
    prefix: requests/
  - id: dd
    type: datadog
    api_key_env: DD_API_KEY
```

At most 10 destinations; the block is YAML only (restart to change). With none declared, **Settings & sources → Log destinations** lets you pick a type and copy its `log_destinations:` block, to add at the top level of the YAML, with the names of the variables its credentials go in; `features.log_destinations` is set on its own (YAML or **Feature flags**).

| Parameter | Types | Default | Allowed values | Effect |
| --- | --- | --- | --- | --- |
| `log_destinations[].id` | all | required | A lower-case letter, then up to 63 lower-case letters, digits, `_` or `-`; unique | Identifier shown in **Settings & sources** and the status API |
| `log_destinations[].type` | all | required | `s3`, `gcs`, `azure_blob`, `langfuse`, `datadog`, `http` | Where the records go |
| `log_destinations[].bucket` | `s3`, `gcs` | required | 3–63 lower-case letters, digits, `.`, `_` or `-`, starting and ending with a letter or digit | Bucket the JSON Lines files are written to |
| `log_destinations[].region` | `s3` | required | An AWS region name | AWS region of the bucket |
| `log_destinations[].prefix` | object stores | empty | A relative path of up to 200 letters, digits, `.`, `-`, `_`, `/` | Path of the objects inside the bucket or container |
| `log_destinations[].credential` | `s3`, `azure_blob` | `auto` | S3: `auto`, `env`, `web_identity`, `container`, `cli`; Azure: `auto`, `client_secret`, `workload_identity`, `managed_identity` | Where the cloud credential comes from |
| `log_destinations[].profile` | `s3` | empty | A plain AWS profile name | AWS profile of the shared configuration, for `cli` or `auto` |
| `log_destinations[].account_url` | `azure_blob` | required | `https://<account>.blob.core.windows.net` | Storage account the files go to |
| `log_destinations[].container` | `azure_blob` | required | Same rule as `bucket` | Blob container the files go to |
| `log_destinations[].endpoint` | `langfuse`, `http` | required | Absolute `https` URL without credentials (`http` only to a loopback address with `allow_insecure_http`) | Address of the Langfuse instance or the HTTP receiver |
| `log_destinations[].public_key_env` | `langfuse` | required | An environment variable name | Variable holding the Langfuse public key |
| `log_destinations[].secret_key_env` | `langfuse` | required | An environment variable name | Variable holding the Langfuse secret key |
| `log_destinations[].api_key_env` | `datadog` | required | An environment variable name | Variable holding the Datadog API key |
| `log_destinations[].site` | `datadog` | `datadoghq.com` | `datadoghq.com` or `datadoghq.eu`, optionally with a subdomain (such as `us5.datadoghq.com`), or `ddog-gov.com` | Datadog site the logs are sent to |
| `log_destinations[].service` | `datadog` | `m7gtw` | Text; at most 256 UTF-8 bytes in a [managed policy](#manage-approved-destination-instances) | `service` attribute of each log |
| `log_destinations[].auth_header_env` | `http` | empty | An environment variable name | Variable holding the whole `Authorization` header value sent to the receiver |
| `log_destinations[].flush_seconds` | all | `10` | 1–300 seconds | How often a batch is sent |
| `log_destinations[].max_batch` | all | `500` | 1–5,000 records | Records per batch |
| `log_destinations[].allow_insecure_http` | all | `false` | `true`, `false` | Allows `http://` to a loopback address, for local testing only |

An environment variable name is a letter or `_` followed by up to 127 letters, digits or `_`. A value outside these rules stops the boot naming the field, for example `log_destinations.archive.flush_seconds must be 1 to 300`.

Each destination has its own bounded in-memory queue:

- Full intake drops records instead of delaying inference.
- Ordinary delivery failures can drop a batch after bounded retries; a missing cloud credential retains a bounded batch with backoff until recovery or retirement.
- Retries may duplicate delivery.

**Settings & sources** shows current worker-generation status and can send a correlated synthetic test record.

### What Langfuse receives

Each request becomes one `generation` observation. Its usage and cost are the gateway's, so Langfuse shows what the usage ledger recorded instead of repricing the tokens from its own model table (which differs for cache reads and writes, service tiers and negotiated prices):

| Attribute | Value |
| --- | --- |
| `langfuse.observation.usage_details` | A JSON object, one bucket per token: `input`, `output`, `total`; with the measured split, `input` leaves out the cache, which goes to `cache_read_input_tokens` and `cache_creation_input_tokens`. `reasoning_tokens` is added when known and is not counted in `total` |
| `langfuse.observation.cost_details` | `{"total": <cost_usd>}`, with `input` and `output` when the parts add up to it; only when the cost is known |
| `langfuse.observation.metadata.price_source` | The record's `price_source`; only when the cost is known |
| `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens` | The provider's counts, for Langfuse versions that do not read `usage_details` |

Without a known cost, `cost_details` is left out and Langfuse falls back to its own price for the model, if it has one; it never records a cost of zero for an unpriced request.

:::caution
This is best-effort export, not durable or exactly-once delivery.
:::

### `log_destinations` flag

| Field | Value |
| --- | --- |
| What it does | Delivers a metadata record of every request (never prompt or answer) to the destinations of the `log_destinations` block |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each declared destination gets its own worker and bounded queue; a full queue drops records instead of delaying inference. Status, and the synthetic test of `POST /api/v1/admin/log-destinations/{id}/test`, are in **Settings & sources** |
| When off | Nothing is delivered and the workers retire; the destination status and test routes answer `404 feature_disabled`. The YAML block stays and is still validated |
| Requires | Nothing else; each destination needs its credential in the variables it names |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/log_destinations` when `feature_management` is on. The `log_destinations` block itself is read at startup; [managed instances](#manage-approved-destination-instances) change at run time |

## Metrics (Prometheus)

The feature flag `metrics_endpoint` turns on `GET /metrics`, in the Prometheus text format. With it off, `/metrics` answers 404 `feature_disabled`. It is an operator control, set in either place:

- the `features` block of the gateway YAML (`metrics_endpoint: true`, as the bundled configuration does);
- at runtime, from **Settings & sources → Feature flags** or `PUT /api/v1/admin/features/metrics_endpoint`.

The flag is named by what it serves, not by the format.

:::note
Do not confuse it with `telemetry.otlp.metrics_endpoint`, the OTLP receiver address of the `otlp_metrics` push below.
:::

With `metrics_endpoint`, `/metrics` exposes:

- requests by route and status, with a duration histogram;
- attempts by provider, model and outcome;
- `gateway_provider_errors_total{provider,model,class}`: failed provider attempts, `class` one of `transport` (connection error or timeout), `invalid_response`, `status_5xx`, `status_429`, `stream_interrupted` (the provider cut an answer that had already started: a stream after its first byte, or a body on the buffered relay; that attempt is also in `gateway_upstream_attempts_total` as `result="response"`, because its headers arrived). Client cancellations and administrator stops are not provider errors;
- `gateway_usage_write_failures_total`: usage records whose first write failed (the request was served); the record is retried in the background ([usage records the database did not take in time](/docs/operate/managed-postgres/#usage-records-the-database-did-not-take-in-time));
- `gateway_deferred_writes_dropped_total{record,reason}`: records the gateway gave up after their first write failed. Every pair is exported from the start at 0; alert on any increase.
  - `record` is `usage`, `code_mode_audit` or `extension_audit`.
  - `reason` is `queue_full` (the retry queue was full: the oldest record without a charge), `retry_window` (a record without a charge still failing after 5 minutes), `rejected` (the database refused it for good and nothing of it could be kept), `refused_kept` (the database refused the full usage record for good; the request was kept with an unknown cost, as an accounting-only row or by its durable receipt) or `shutdown` (the gateway stopped first).
  - A usage record that carries a charge is never dropped for `queue_full` or `retry_window`.
- with a database, `gateway_database_up` and `gateway_database_ping_seconds` (see [high availability](/docs/operate/kubernetes-availability/#process-drain)); with `secret_manager`, `gateway_secret_manager_secrets` and `gateway_secret_manager_failing_secrets`;
- in-flight requests, heap, goroutines and dropped OTLP records;
- `gateway_request_events_written_total` and `gateway_request_events_dropped_total{reason}` (`queue_full`, `write_error`), with [request audit events](/docs/features/request-events/) on;
- `gateway_log_queue_waits_total` (log records whose caller waited because the queue was full) and `gateway_log_queue_failed_total` (queued records whose handler failed while being written), with [asynchronous log writes](#asynchronous-log-writes) (`logging.write_mode: async`, the default);
- With `inference_request_metrics` (operator flag, off by default): `gateway_inference_requests_total{provider,model,streaming,outcome}` and the `gateway_inference_request_duration_seconds` histogram with the same labels, one count per finished inference request ([below](#inference-series));
- With `pricing_coverage` (operator flag, off by default; requires `usage_valuation`): `gateway_pricing_coverage_total{provider,model,status}`, every answered model call by whether its cost could be computed ([below](#inference-series));
- With [`rate_limit_observe_mode`](/docs/features/rate-limits/#observe-only-policies): `gateway_rate_limit_would_limit_total{policy}`, the requests an observe-only rate policy admitted past its limit;
- With [budgets or token limits](/docs/features/budgets-and-tpm/#responses): `gateway_quota_refusals_total{dimension,reason}`, the requests a quota policy refused, by dimension (`tokens`, `tokens_day`, `day` … `lifetime`) and reason: `quota_exceeded` (does not fit the window now) or `quota_request_exceeds_limit` (the reservation alone is larger than the whole limit of the caller's own ceiling, so it is not admitted at that limit; lower the output limit). The series appears with the first refusal;
- With [`evaluation_metrics`](/docs/features/evaluation-metrics/): `gateway_evaluations_total`, `gateway_evaluation_score`, `gateway_evaluation_runs_total`, `gateway_evaluation_judge_cost_usd_total`, `gateway_evaluation_pending` and `gateway_evaluation_label_overflow_total`, with bounded evaluation, value and team labels. With [`evaluation_monitors`](/docs/features/evaluation-monitors/#metrics-and-logs): `gateway_evaluation_monitor_evaluations_total{type,outcome}` and `gateway_evaluation_monitor_transitions_total{type,kind}`.
- `gateway_topics_units_total{facet,topic,origin}` and `gateway_topics_fits_total{kind,status}` ([Topics](/docs/features/topics/#telemetry)): units assigned by a fit (`initial`) or as they arrive (`online`), and fits by kind and status. `topic` is `assigned` or `outlier`; with `topics.metric_topic_labels: N` it names the N largest topics of each facet and folds the rest into `other`.
- guardrails, alerts, MCP health and sign-in failures:
  - `gateway_guardrail_findings_total{guardrail,outcome}` (`masked`, `blocked`, and `would_block`/`would_mask` for [monitor guardrails](/docs/features/guardrails/#monitor-mode-try-a-guardrail-before-enforcing-it); `misconfigured` counts the checks of a [judge guardrail](/docs/features/judge-guardrails/#keeping-it-working) that cannot decide for a reason of configuration);
  - `gateway_alert_deliveries_total{channel,outcome}`, `gateway_alert_rule_alerts_total{transition,severity,scope,source}` and `gateway_alert_rule_scans_total{outcome}` (the [alert rules](/docs/features/alert-rules/#alerts-as-telemetry));
  - `gateway_mcp_health_checks_total{server,outcome}`;
  - `gateway_admin_bearer_failures_total{reason}` (rejected admin API Bearer calls with the shared token: `invalid`, `too_short`, `rate_limited`; see [the console](/docs/features/console/#automation-with-token_bearer));
  - `gateway_console_login_rejections_total{reason}` (refused console token sign-ins: `invalid`, `locked_out`) and `gateway_console_login_lockouts_total` (client addresses locked out; see [lockout after failed sign-ins](/docs/features/console/#lockout-after-failed-sign-ins));
- `gateway_caller_concurrency_in_flight{subject}` (`key`, `team`, `organization`) and `gateway_caller_concurrency_admission_total{result}` (`admitted`, `refused`), with [concurrency caps per key, team and organization](/docs/features/access-control/#concurrent-requests-per-key-team-and-organization) on;
- per-target capacity and semantic cache, described in the [routing](/docs/features/routing-and-admission/#how-to-monitor-it) and [cache](/docs/features/semantic-cache/) guides;
- the [exact cache series](#exact-cache-series): lookups, stores, shared-backend calls and the cache in use;
- with `span_store`, the span writer's series: `gateway_span_store_spans_total{kind,result}`, `gateway_span_store_queued_requests_total`, `gateway_span_store_queue_depth`, `gateway_span_store_batches_total{result}`, `gateway_span_store_ledger_reads_total` and the `gateway_span_store_write_seconds` histogram ([span store metrics](/docs/features/traces/#metrics));
- the inference series below: tokens, cost, time to first token, provider latency, circuit state, fallbacks and remaining budget.

Labels come only from configuration (route, status, provider, model, guardrail or channel IDs); never a request ID, user or content. Protect `/metrics` with a network or ingress policy, or require a credential with [`metrics_auth`](#metrics-authentication).

### `metrics_endpoint` flag

| Field | Value |
| --- | --- |
| What it does | Serves `GET /metrics` in the Prometheus text format |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `/metrics` answers with the series listed above, without authentication unless [`metrics_auth`](#metrics_auth-flag) is on: restrict who reaches it with a network or ingress policy |
| When off | `/metrics` answers `404 feature_disabled`; the [`otlp_metrics`](#otlp_metrics-flag) push works without it |
| Requires | Nothing else. The former ID `prometheus_metrics` is refused at load naming `metrics_endpoint` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/metrics_endpoint` when `feature_management` is on |

```yaml
features:
  metrics_endpoint: true
```

### Metrics authentication

`/metrics` answers anyone who reaches it by default. Turn `metrics_auth` on and it answers only a bearer **gateway key that holds the `metrics:read` scope**. Use it when the network cannot keep `/metrics` private: an Ingress that routes `/`, a shared cluster, a scrape across networks.

Why a key and not the admin token: the scrape credential is stored in a Prometheus Secret. A key with `metrics:read` reads the metrics and nothing else, and it can be revoked or rotated like any key. The shared admin token is refused here.

#### `metrics_auth` flag

| Field | Value |
| --- | --- |
| What it does | Requires a bearer gateway key with the `metrics:read` scope on `GET /metrics` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `/metrics` answers `200` only to a static or managed key holding `metrics:read` (or `*`). No bearer, or one that is no usable key: `401` with `WWW-Authenticate: Bearer realm="metrics"`. A valid key without the scope: `403 scope_forbidden`. A failed key lookup (database down): `503` with `Retry-After: 1`, never the series. Each scrape costs one key lookup (static keys are compared in memory) |
| When off | `/metrics` needs no credential; protect it with a network or ingress policy |
| Requires | `metrics_endpoint`; operator control |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/metrics_auth` when `feature_management` is on; applies to the next scrape |

```yaml
features:
  metrics_endpoint: true
  metrics_auth: true      # default false; operator control
keys:
  - id: prometheus
    principal: prometheus
    team: platform
    kind: service_account
    sha256_env: PROMETHEUS_KEY_SHA256   # SHA-256 of the scrape key, hex
    scopes: [metrics:read]
```

#### Set it up

1. Create the scrape key. In the console, **Virtual keys → Create key**, tick **Metrics scrape (metrics:read)**; only a global administrator sees it, since the series cover every team and organization. Team and organization administrators get `403 scope_forbidden` from `POST /api/v1/admin/keys` with that scope. Or declare a static key in the YAML as above.
2. Turn `metrics_auth` on.
3. Point Prometheus at the key:

   ```yaml
   scrape_configs:
     - job_name: m7gtw
       metrics_path: /metrics
       authorization:
         type: Bearer
         credentials_file: /etc/prometheus/m7gtw-key
       static_configs:
         - targets: ["gateway:8080"]
   ```

   With the Helm chart's ServiceMonitor, put the key in a Secret and set `serviceMonitor.authorization.secretName` (and `key`, default `token`); see [Helm](#helm-servicemonitor-with-authentication).
4. Check it: `curl -s -o /dev/null -w '%{http_code}' http://gateway:8080/metrics` answers `401`, and the same with `-H "Authorization: Bearer $KEY"` answers `200`.

Common failures: the target shows `401` (the Secret holds another value, or the key was revoked or expired), `403` (the key lacks `metrics:read`: create a key that has it) or `404` (`metrics_endpoint` is off).

The team policy ceiling does not narrow `metrics:read`: it is not a route of the team's traffic. The key's team and model list do not matter for the scrape.

#### Helm: ServiceMonitor with authentication

```yaml
serviceMonitor:
  enabled: true
  authorization:
    secretName: prometheus-m7gtw   # a Secret in the release namespace
    key: token                     # the data key holding the scrape key
```

The ServiceMonitor then carries `authorization: {type: Bearer, credentials: {name, key}}`; Prometheus reads the value from the Secret and it never appears in the rendered manifest. The install notes print a warning when `ingress.enabled` routes `/metrics` (a `/` prefix or a `/metrics` path) while the gateway YAML the chart renders leaves `metrics_auth` off; with `gateway.existingConfigMap` the chart cannot read the flag and says so.

### Inference series

| Series | Type | Labels | Measured |
| --- | --- | --- | --- |
| `gateway_tokens_total` | counter | `provider`, `model`, `type` (`input`, `output`, `cached`, `cache_write`, `reasoning`) | Tokens the provider reported for a finished request, the same values the usage ledger records. A count the provider did not report is not added (unknown is not zero). Streams count only when their usage is known ([usage in streams](/docs/features/stream-usage/)). With OpenAI-style usage, `cached` is part of `input` (the prompt tokens read from the provider's cache), so do not add the two. `cache_write` is what the provider wrote to its prompt cache (Anthropic's cache creation tokens) and `reasoning` the output spent reasoning, which providers count within `output`. |
| `gateway_cost_usd_total` | counter | `provider`, `model`, and `price_source` with `cost_price_source_label` | The request cost in USD when its valuation is known (`usage_valuation`, a price, proven usage, a successful answer); the value is the one sent in the cost header. An unknown cost is never counted. Prometheus stores a float: the ledger stays the exact record. With the operator flag `cost_price_source_label` (off by default) each series also says where the price came from: `catalog` (an automatic price catalog), `price_book` (an operator's [price book](/docs/features/automatic-pricing/) entry where no automatic price existed) or `price_book_override` (a price book entry that replaced an available automatic price). Turning the flag on starts new series with the label beside the old unlabelled ones, which stop growing; sum by `provider, model` to read both. |
| `gateway_inference_requests_total` | counter | `provider`, `model`, `streaming` (`true`, `false`), `outcome` (`ok`, `error`, `canceled`) | With `inference_request_metrics`: every finished inference request once, by the configured provider and model that served it. `canceled` is a client that went away (`499`, or a stream it stopped reading) and is not an error; `error` is any other failure, an error status or an answer the provider or the gateway cut short. A retry or fallback inside the request is one request here (attempts are in `gateway_upstream_attempts_total`). |
| `gateway_pricing_coverage_total` | counter | `provider`, `model`, `status` (`complete`, `partial`, `inconsistent`, `unavailable`, `covered`) | With `pricing_coverage`: every answered call (a 2xx answer) once, by whether its cost could be computed from the same valuation the ledger records. `complete`: a known cost, a valid zero included (an exact-cache hit). `partial`: the final usage did not arrive whole, or a cached-token category has no published price (`partial_counters`, `usage_unreported`, `cache_usage_unreported`, `cache_price_unavailable`, `image_output_split_unreported`, `service_tier_unreported`), or the durable outcome of the call is not settled yet. `inconsistent`: the reported counters are negative or do not add up (cached tokens above the input), or a known amount does not equal its parts. `unavailable`: no price applies (no rate, an unsupported rate, a model the rate does not name). The status never changes the cost: it describes it. A failed call is not counted. The same status of each stored call is the `pricing_status` dimension of [`/analytics/query`](/docs/features/usage-valuation/#pricing-coverage). Coverage of a window is `sum by (status) (increase(gateway_pricing_coverage_total[1h]))`; a window without samples is unknown coverage, not full coverage. |
| `gateway_inference_request_duration_seconds` | histogram | as above | With `inference_request_metrics`: the end-to-end duration of the same requests, so a streamed answer's latency is read apart from a buffered one's. |
| `gateway_time_to_first_token_seconds` | histogram | `provider`, `model` | Streamed answers with status below 400: from the request start to the first body byte the client received. |
| `gateway_provider_latency_seconds` | histogram | `provider`, `model`, `result` | Each provider attempt, like the attempt span: from the attempt start (destination admission included) until the response headers or a transport failure. `result` is the attempt outcome of `gateway_upstream_attempts_total`. |
| `gateway_circuit_breaker_state` | gauge | `provider`, `model` (upstream model), `state` (`closed`, `open`, `half_open`) | Number of circuit-breaker destinations of this replica in each state, read at collection. Present with `circuit_breaker`; destinations appear after their first attempt and reset when the configuration changes. |
| `gateway_fallbacks_total` | counter | `model`, `kind` (`target`, `context_window`, `content_policy`) | `target`: each move to another target of the same model during a request. `context_window`/`content_policy`: each time a [semantic fallback](/docs/features/routing-strategies/#semantic-fallbacks) is dispatched. |
| `gateway_budget_remaining_usd` | gauge | `policy` | Remaining USD of each configured budget policy (`budget_usd`) in its current period, with `budget_limits` and a database. Per-end-user policies are not exported. Read from the shared ledger once per collection, bounded by `storage.database.acquire_timeout`; a failed read emits no series. Every replica reports the same value: aggregate with `max`, not `sum`. |

**Cardinality bound.** `provider` and `model` are configured IDs: the provider ID and the model ID that served the request (the canonical model, not a client-sent alias). Any other value, such as a name that is not in the current configuration, is recorded as `other`. `type`, `result`, `state` and `kind` are fixed words, `policy` a configured policy ID.

`gateway_tokens_total`, `gateway_cost_usd_total`, `gateway_time_to_first_token_seconds`, `gateway_provider_latency_seconds`, `gateway_provider_errors_total` and `gateway_fallbacks_total` also hold at most 2,048 label sets each per process. Past that, new label sets are recorded with `provider` and `model` set to `other`, so a configuration that changes many times cannot grow a family without bound. The breaker gauge is bounded by the breaker's own 4,096 destinations, the budget gauge by the configured policies.

A series for a provider or model you remove stays until the process restarts, like the other Prometheus counters. No key ID, user, team, request ID, end user, tag or other client-controlled value is a label.

Examples:

```promql
# Output tokens per second by model, the autoscaling signal
sum by (model) (rate(gateway_tokens_total{type="output"}[2m]))
# p95 time to first token
histogram_quantile(0.95, sum by (le, model) (rate(gateway_time_to_first_token_seconds_bucket[5m])))
# Spend per hour by provider
sum by (provider) (increase(gateway_cost_usd_total[1h]))
# Share of spend valued at a price book entry (cost_price_source_label)
sum(increase(gateway_cost_usd_total{price_source=~"price_book.*"}[1h])) / sum(increase(gateway_cost_usd_total{price_source!=""}[1h]))
# Error rate without the clients that gave up (inference_request_metrics)
sum(rate(gateway_inference_requests_total{outcome="error"}[5m])) / sum(rate(gateway_inference_requests_total{outcome!="canceled"}[5m]))
# p95 of streamed requests
histogram_quantile(0.95, sum by (le) (rate(gateway_inference_request_duration_seconds_bucket{streaming="true"}[5m])))
# Open circuits
sum by (provider, model) (gateway_circuit_breaker_state{state="open"}) > 0
# Remaining budget (same value on every replica)
max by (policy) (gateway_budget_remaining_usd)
```

#### `inference_request_metrics` flag

| Field | Value |
| --- | --- |
| What it does | Adds `gateway_inference_requests_total` and the `gateway_inference_request_duration_seconds` histogram, by `provider`, `model`, `streaming` and `outcome` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Every finished inference request is counted once, a retry or fallback inside it included, on `/metrics` and the OTLP metrics push |
| When off | The two families are not written |
| Requires | Nothing else; `metrics_endpoint` or `otlp_metrics` to read them |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/inference_request_metrics` when `feature_management` is on |

#### `pricing_coverage` flag

The flag that counts each answered model call by whether its cost could be computed (`gateway_pricing_coverage_total{provider,model,status}`) is documented with pricing coverage: see [the `pricing_coverage` flag](/docs/features/usage-valuation/#pricing_coverage-flag).

#### `cost_price_source_label` flag

| Field | Value |
| --- | --- |
| What it does | Adds `price_source` (`catalog`, `price_book`, `price_book_override`) to `gateway_cost_usd_total` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | New series carry the label beside the old unlabelled ones, which stop growing; sum by `provider, model` to read both |
| When off | Cost series carry `provider` and `model` only |
| Requires | `usage_valuation` (an unknown cost is never counted) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/cost_price_source_label` when `feature_management` is on |

```yaml
features:
  usage_valuation: true
  inference_request_metrics: true
  pricing_coverage: true
  cost_price_source_label: true
```

### Exact cache series

The [exact cache](/docs/features/exact-cache/) of embeddings and moderations. Each family appears once the first matching event happens, except the gauge, which is always there. No alias, key, team or backend address is a label: every label value is one of the fixed words below.

| Series | Type | Labels | Measured |
| --- | --- | --- | --- |
| `gateway_exact_cache_lookups_total` | counter | `result` (`hit`, `miss`, `bypass`), `reason` | Each embeddings or moderations request, once. `hit` and `miss` carry `reason="none"`; a `bypass` (the cache was not consulted, no `X-Gateway-Cache` header on the answer) carries why, below. Other operations are not counted. |
| `gateway_exact_cache_stores_total` | counter | `result` (`stored`, `skipped`, `failed`), `reason` | What became of each `miss`'s answer: kept (`stored`, `reason="none"`), not kept by rule (`skipped`, with the reason) or refused by the shared backend (`failed`, `reason="backend_error"`). A miss whose provider call failed before any answer adds nothing. |
| `gateway_cache_backend_operation_duration_seconds` | histogram | `operation` (`validate`, `generation`, `purge`, `get`, `set`), `result` (`ok`, `error`) | Each call to the shared cache backend (Redis or Memcached, `distributed_exact_cache`): the boot and console checks (`validate`), reading or moving the shared generation marker (`generation`, `purge`), the lookup (`get`) and the write (`set`). Buckets from 0.5 ms to 2.5 s; `_count` is the number of calls. |
| `gateway_cache_backend_errors_total` | counter | `operation` | The calls above that failed (timeout, refused connection, TLS, protocol). A failed lookup is a `bypass` with `reason="backend_error"`: the request goes to the provider, never fails because of the cache. |
| `gateway_exact_cache_backend` | gauge | `backend` (`memory`, `distributed`) | 1 for the cache that serves: `memory` (per replica) or `distributed` (the shared backend). Both 0 when `exact_cache` is off, the backend configuration is invalid, or a shared backend is configured while `distributed_exact_cache` is off, which bypasses every lookup. |

Bypass reasons (`gateway_exact_cache_lookups_total{result="bypass"}`):

| `reason` | Meaning |
| --- | --- |
| `feature_disabled` | `exact_cache` is off. |
| `distributed_disabled` | A shared backend is configured and `distributed_exact_cache` is off: the gateway does not fall back to memory, so nothing is cached. The boot log warns with `exact_cache_bypassed` (`reason: distributed_disabled`). |
| `backend_unavailable` | The cache backend configuration is invalid (the boot check refused it). |
| `provider_network` | The alias's provider network policy is not ready (`provider_network`). |
| `alias_disabled` | The alias has no `cache` policy, or `cache.enabled: false`. |
| `not_requested` | The request did not send exactly one `X-Gateway-Cache: allow`. |
| `client_directive` | The request sent `Cache-Control`, `Pragma`, `Cookie` or `Range`. |
| `uncacheable_request` | The alias has more than one target, the body is not a JSON object, asks for a stream, or (moderations) names a remote image. |
| `no_key` | No authenticated key (the cache key needs one). |
| `canceled` | The client left before the lookup finished. |
| `config_changed` | A new configuration was published during the lookup. |
| `backend_error` | A shared-backend call failed; see `gateway_cache_backend_errors_total`. |
| `invalid_entry` | The shared backend returned an entry the gateway does not trust (another provider, an invalid body): it is not served. |

Skipped-store reasons (`gateway_exact_cache_stores_total{result="skipped"}`): `response_status` (not a `200`), `too_large` (over `cache_backend.max_response_bytes`, or the entry over the byte budget), `response_vary` (`Vary: *` or a `Vary` naming a header the key does not cover; see [what is stored](/docs/features/exact-cache/#what-is-stored)), `response_headers` (`Cache-Control`, `Pragma`, an authentication challenge, `Authorization`, `Cookie`, `Set-Cookie2`, `Content-Encoding`, `Content-Range` or trailers), `content_type` (not JSON), `incomplete` (cut short, a length mismatch, the client left), `invalid_body` (no `data` or `results`, or an `error` field) and `config_changed`.

```promql
# Hit ratio of the exact cache over the fleet
sum(rate(gateway_exact_cache_lookups_total{result="hit"}[15m]))
  / sum(rate(gateway_exact_cache_lookups_total{result=~"hit|miss"}[15m]))
# Why answers are not kept
sum by (reason) (increase(gateway_exact_cache_stores_total{result="skipped"}[1h]))
# p99 of the shared backend's lookups
histogram_quantile(0.99, sum by (le) (rate(gateway_cache_backend_operation_duration_seconds_bucket{operation="get"}[5m])))
```

A cache whose answers are all `miss` while `stores_total{result="skipped"}` grows is refusing what the provider returns; the `GatewayExactCacheNotStoring` [alert](#alert-rules) fires on it.

### Control snapshot freshness

With `control_snapshot_metrics` (off by default), each replica also exports how current its control configuration is:

| Series | Type | Meaning |
| --- | --- | --- |
| `gateway_control_version` | gauge | The control configuration version this replica applies |
| `gateway_control_refresh_age_seconds` | gauge | Seconds since its last successful refresh; absent until the first one |
| `gateway_control_refresh_failures_total` | counter | Refreshes that failed; the replica keeps serving its last valid snapshot. A refresh cut short by its own request's cancellation or deadline is not counted |
| `gateway_control_sync_trips_total` | counter | Syncs that did not finish within their bound (4 s for a tick, `startup_timeout` for a full read): a slow database, or a refresh waiting for the control lock to apply what it read |
| `gateway_control_stale` | gauge | `1` while this replica has not heard from the database for 30 s and answers its data plane with `503 stale_config` (readiness stays up), `0` otherwise |
| `gateway_control_refresh_rejected` | gauge | `1` while the last refresh the database answered was refused by this replica (a value a newer release saved, say): it keeps serving the last valid configuration and still reads the emergency stop; `0` otherwise |
| `gateway_emergency_stop_check_age_seconds` | gauge | Seconds since this replica last read the emergency stop; a stop engaged elsewhere reaches it within this plus 5 s |
| `gateway_emergency_stop_propagation_seconds` | gauge | How long the last emergency stop this replica applied took to arrive, from the moment it was recorded; absent until one arrives. Measured against this replica's clock, so clock skew with the database adds to it |

Replicas normally converge within one refresh interval (5 s). Useful queries:

```promql
# Divergence across replicas
max(gateway_control_version) - min(gateway_control_version)
# The most stale replica
max(gateway_control_refresh_age_seconds)
# Failed refreshes
increase(gateway_control_refresh_failures_total[10m])
# Replicas refusing their data plane for a stale configuration
sum(gateway_control_stale)
# Replicas that refuse what the database stores (mixed releases, a rollback)
sum(gateway_control_refresh_rejected)
```

The values describe what this replica applied, not what others did; no label carries request or tenant data.

#### `control_snapshot_metrics` flag

| Field | Value |
| --- | --- |
| What it does | Exports `gateway_control_version`, `gateway_control_refresh_age_seconds`, `gateway_control_refresh_failures_total`, `gateway_control_sync_trips_total`, `gateway_control_stale`, `gateway_control_refresh_rejected`, `gateway_emergency_stop_check_age_seconds` and `gateway_emergency_stop_propagation_seconds` per replica |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The series appear on `/metrics` and the OTLP metrics push |
| When off | The series are not written |
| Requires | A database holding the control configuration; without one the series are absent |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/control_snapshot_metrics` when `feature_management` is on |

```yaml
features:
  control_snapshot_metrics: true
```

### Model server metrics

A self-hosted model server knows things the gateway cannot see from outside: how many requests wait in its queue, how full its cache is, how long its own first token takes. vLLM and llama.cpp publish them as Prometheus metrics. With `provider_metrics_scrape` on, the gateway reads them from each connection you opt in and shows them in `/metrics`, and through it in [OTLP metrics](#otlp-metrics), next to its own series for the same connection.

The replicas of a [local inference](/docs/features/local-inference/) pool need no setting here: llama.cpp and vLLM replicas declare `/metrics` themselves, and the pool screen reads their running and waiting requests from the scrape.

Turn it on in this order:

1. Give each model server its own connection (`providers[]`). Two replicas of one model are two connections, and the connection ID is how you tell their series apart.
2. Set `metrics_path` on each one, in the YAML or in the console's provider form (**Model server metrics path**). For vLLM and llama.cpp it is `/metrics`.
3. Turn the flag on. It is an operator flag, off by default, and applies without a restart.

```yaml
features:
  provider_metrics_scrape: true
providers:
  - {id: vr1, protocol: openai, base_url: http://10.0.0.5:8001/v1, api_key_env: LOCAL_PROVIDER_KEY, metrics_path: /metrics}
  - {id: vr2, protocol: openai, base_url: http://10.0.0.5:8002/v1, api_key_env: LOCAL_PROVIDER_KEY, metrics_path: /metrics}
provider_metrics:           # every field optional; read on each cycle, no restart
  interval: 15s
  timeout: 2s
  max_series: 500
  allow: ["vllm:", "llamacpp:"]
```

What you get in `/metrics`, with the server's own names and the connection as the `provider` label:

```text
# TYPE vllm:num_requests_running gauge
vllm:num_requests_running{provider="vr1",model_name="qwen05"} 3
vllm:num_requests_running{provider="vr2",model_name="qwen05"} 5
gateway_provider_metrics_up{provider="vr1"} 1
gateway_provider_metrics_series{provider="vr1"} 349
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `providers[].metrics_path` | empty (not scraped) | an absolute path of at most 256 letters, digits and `._~/-`; no `.` or `..` segment, no `//` | The path of the server's metrics. It is read on the host of `base_url` (scheme, host and port; the `/v1` of `base_url` is left out) and never on another host. At most 64 connections may set it |
| `providers[].metrics_credential` | `false` | needs `metrics_path`, bearer authentication with one static secret and no credential pool | Sends the connection's bearer secret with the scrape. Use it only for a server that protects its metrics with its key (llama.cpp started with an API key does; vLLM does not) |
| `provider_metrics.interval` | `15s` | 5s to 5m | How often each connection is scraped |
| `provider_metrics.timeout` | `2s` | 100ms to 30s, at most `interval` | The bound of one scrape |
| `provider_metrics.max_series` | `500` | 50 to 5,000 | The most series kept from one connection. A family that does not fit is dropped whole, so a histogram never loses some of its buckets |
| `provider_metrics.allow` | `["vllm:", "llamacpp:"]` | 1 to 16 prefixes of 1 to 64 metric name characters; a prefix of `gateway_` is refused | Only families whose name starts with one of these are kept; the rest of what the server publishes (runtime and process metrics) is ignored |

The gateway's own series about the scrape, one per connection:

| Series | Type | Meaning |
| --- | --- | --- |
| `gateway_provider_metrics_up{provider}` | gauge | 1 while the last scrape succeeded, 0 after a failed one |
| `gateway_provider_metrics_series{provider}` | gauge | Series kept from the last scrape |
| `gateway_provider_metrics_scrapes_total{provider,result}` | counter | Scrapes by `result`: `ok` or `failed` |
| `gateway_provider_metrics_dropped_series_total{provider}` | counter | Series left out for a bound: the series limit, more than 16 labels, an invalid label name, a label value over 128 bytes or with a control character, a repeated series or a value that is not a number |

How it behaves:

- **A failed scrape drops that connection's series.** A queue length from a minute ago is worse than none: alert on `gateway_provider_metrics_up == 0` instead. The gateway logs `provider_metrics_scrape_failed` once when a connection starts failing, with a fixed `reason` (`transport`, `timeout`, `status`, `too_large`, `redirect`, `credential`, `invalid_answer` or `empty_answer`), and the provider card in the console shows the same state.
- **`empty_answer` means the path answered but nothing matched `allow`:** most often the wrong path or a server with another metric prefix. Add the prefix to `allow`.
- **Only counters, gauges and histograms are kept.** A label called `provider` on the server's side becomes `exported_provider`. A series with a label value over 128 bytes or with a control character, and a series the server repeats, is dropped and counted, never altered. The answer is read up to 1 MiB; a larger one fails the scrape.
- **The scrape sends nothing of a client's request,** follows no redirect and goes through the connection's [network profile](/docs/features/provider-network/) (proxy, CA, mutual TLS). The scraped values are never logged and are not used for routing, health checks, usage or cost.
- **Each gateway replica scrapes on its own.** With three replicas, Prometheus sees each model server series three times, told apart by the gateway instance; aggregate with `max by (provider)` for gauges. Scale the extra series as connections × `max_series` × replicas.
- **Where to see the settings:** the provider card shows the last scrape (`Metrics /metrics · 349 series`), the Providers page shows the effective `provider_metrics` values, and `GET /api/v1/admin/config` returns them as `provider_metrics` and, per connection, `metrics_path`, `metrics_credential` and `metrics_scrape`. The settings are changed in the YAML; the path and the credential choice also in the console.

Useful queries:

```promql
# The queue behind each replica
sum by (provider) (vllm:num_requests_waiting)
# How full each replica's cache is
vllm:kv_cache_usage_perc
# Tokens per second while generating
rate(vllm:generation_tokens_total[2m]) / rate(vllm:request_decode_time_seconds_sum[2m])
```

#### `provider_metrics_scrape` flag

| Field | Value |
| --- | --- |
| What it does | Scrapes the own Prometheus metrics of the connections that set `providers[].metrics_path` and re-exports them through `/metrics` and OTLP metrics, with the connection as the `provider` label |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each replica scrapes every opted-in connection each `provider_metrics.interval` (default `15s`), keeping at most `provider_metrics.max_series` series (default 500) per connection; extra series scale as connections × `max_series` × replicas |
| When off | Nothing is scraped, the kept series are dropped, `/metrics` carries none of them and the provider cards show no scrape state |
| Requires | Nothing else; at least one connection with `metrics_path` for it to read anything |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/provider_metrics_scrape` when `feature_management` is on. The `provider_metrics` block is read on each cycle, with no restart |

## Alert rules

`deploy/observability/alert-rules.yml` holds Prometheus alert rules for the operational failures the gateway can see. The bundled Prometheus (`kubectl apply -k deploy/observability`) loads them. With the Prometheus Operator, the Helm chart ships the same file as a `PrometheusRule` when you set `serviceMonitor.enabled` and `serviceMonitor.alertRules` (both off by default):

```yaml
serviceMonitor:
  enabled: true
  alertRules: true
  labels: {release: prometheus}  # must match your Prometheus's serviceMonitorSelector and ruleSelector
```

Every threshold and `for` below is a **default to tune** to your traffic, not a measured recommendation. Edit the file (and the chart copy `deploy/helm/gateway/files/alert-rules.yml`, which the chart check compares byte for byte), then validate it:

```sh
docker run --rm --entrypoint promtool -v "$PWD/deploy/observability:/rules:ro" -w /rules \
  prom/prometheus:v3.1.0@sha256:6559acbd5d770b15bb3c954629ce190ac3cbbdb2b7f1c30f0385c4e05104e218 \
  check rules alert-rules.yml
docker run --rm --entrypoint promtool -v "$PWD/deploy/observability:/rules:ro" -w /rules \
  prom/prometheus:v3.1.0@sha256:6559acbd5d770b15bb3c954629ce190ac3cbbdb2b7f1c30f0385c4e05104e218 \
  test rules alert-rules-test.yml
```

`alert-rules-test.yml` checks that each rule fires after its `for` and not on a short blip or at low traffic.

| Alert | Expression (summary) | `for` | Severity |
| --- | --- | --- | --- |
| `GatewayCircuitOpen` | `gateway_circuit_breaker_state{state="open"}` above 0 by provider and model | 1m | critical |
| `GatewayProviderErrorRateHigh` | provider errors / attempts (without client cancellations) above **0.2** over 5m, with at least **20** attempts in the window | 10m | critical |
| `GatewayProviderSlow` | p95 of `gateway_provider_latency_seconds{result="response"}` above **30 s** over 10m, with at least 20 answers | 15m | warning |
| `GatewayDatabaseDown` | `gateway_database_up == 0` on a replica | 2m | critical |
| `GatewayUsageWriteFailures` | any `gateway_usage_write_failures_total` increase in 10m | 0m | critical |
| `GatewaySecretManagerFailing` | `gateway_secret_manager_failing_secrets > 0` | 15m | warning |
| `GatewayTelemetryDropping` | `gateway_otel_dropped_total` rising in every 5m window, by signal | 15m | warning |
| `GatewayExactCacheNotStoring` | at least **20** answers of a miss skipped or failed to store over 30m (provider errors left out), and none stored | 15m | warning |

Notes on reading them:

- **Circuit open** sums the replicas that report the destination open. A provider that keeps failing passes through `half_open`, which resets `for`; the error-rate alert covers that case.
- **Provider slow** measures until the response headers. A non-streaming answer arrives whole, so long generations raise it: raise the threshold for reasoning models or watch [time to first token](#inference-series) instead.
- **Usage write failures** fire on a single failure: the request was served and its usage row (spend, quota, analytics) is missing.
- **Secret manager**: a failing secret keeps serving its last good value, so requests show nothing until the credential rotates.
- **Exact cache not storing** means every lookup is a `miss`: the answers come back but a rule refuses them. The `reason` of `gateway_exact_cache_stores_total` names the rule. Distinct inputs do not fire it (their answers are still stored), and neither does a provider outage (`response_status` is left out).

### SLO rules

`deploy/observability/slo-rules.yml` adds an availability objective and alerts on how fast its error budget burns. It is optional and off by default: with the Helm chart set `serviceMonitor.sloRules: true` (next to `serviceMonitor.enabled`) for a second `PrometheusRule`; with the bundled Prometheus, uncomment `/etc/prometheus/slo-rules.yml` in `deploy/observability/prometheus.yml` (the file is already in its ConfigMap).

```yaml
serviceMonitor:
  enabled: true
  sloRules: true
  labels: {release: prometheus}
```

- **SLI:** the share of inference requests answered without a 5xx, from `gateway_http_requests_total` summed over every replica.
  - Inference routes are Chat and text completions, Responses, Messages, embeddings, moderations, rerank, images, audio, video generations, OCR, Decisions, System One and Gemini `/v1beta/models/...`.
  - Catalogs, files, batches, vector stores, MCP and administrative routes are left out, so cheap reads cannot dilute the ratio.
  - A `429` or another 4xx counts as a request, not an error: it is the gateway applying a limit, not failing.
  - The `504` of a [cache-only miss](/docs/features/semantic-cache/#a-miss-does-not-count-against-availability) counts as a request, not an error: `gateway_semantic_cache_total{result="only_if_cached_miss"}` is subtracted from the 5xx rate, never below zero.
- **Objective:** 99.5% (error budget 0.005). To change it, replace `0.005` in the two alerts; the recording rules do not depend on it.
- **Recording rules:** `gateway:inference_requests:rate<w>`, `gateway:inference_errors:rate<w>` and `gateway:inference_error_ratio:rate<w>` for the windows 5m, 30m, 1h and 6h. With no traffic in a window the ratio has no value, so an idle gateway neither fires nor counts as healthy.

| Alert | Fires when | `for` | Severity |
| --- | --- | --- | --- |
| `GatewayInferenceErrorBudgetFastBurn` | the 5m and the 1h error ratios are both above 14.4 × 0.005 (7.2%): a 30-day budget gone in about two days | 2m | critical |
| `GatewayInferenceErrorBudgetSlowBurn` | the 30m and the 6h error ratios are both above 6 × 0.005 (3%): the budget gone in five days | 15m | warning |

The long window proves the burn is sustained; the short one clears the alert soon after recovery, and its ratio is the value the alert reports. Both alerts carry `slo: inference_availability`.

Validate after editing, the same way as the alert rules (`check rules slo-rules.yml`, `test rules slo-rules-test.yml`); the chart copy `deploy/helm/gateway/files/slo-rules.yml` is compared byte for byte. These rules measure what the gateway answered; they do not certify an objective for a deployment, which stays the operator's to set and review.

### Alert events without Prometheus

With [`features.operational_alerts`](/docs/features/alerting/#operational_alerts-flag) (off by default; requires `alert_channels`), each replica also sends the same conditions to the [alert channels](/docs/features/alerting/#operational-events) that subscribe to them, on state transitions only. See [operational events](/docs/features/alerting/#operational-events).

## OTLP metrics

The `otlp_metrics` boot flag (on by default, operator control, restart required) pushes the same series `/metrics` serves to an OTLP/HTTP receiver, such as an OpenTelemetry Collector. It needs an OTLP destination and works independently of the `metrics_endpoint` feature flag.

```yaml
features:
  otlp_metrics: true
telemetry:
  otlp:
    protocol: http/protobuf # shared with logs and traces
    metrics_endpoint: http://collector:4318/v1/metrics
    metrics_interval: 60s
    metrics_timeout: 10s
```

| Parameter | Default | Allowed values | Environment override | Effect |
| --- | --- | --- | --- | --- |
| `telemetry.otlp.metrics_endpoint` | Empty | Same rules as the other endpoints: absolute `http`/`https`, valid host and port, no user info, query or fragment, up to 2,048 bytes | `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | OTLP/HTTP address the metrics are pushed to, with the signal path |
| `telemetry.otlp.metrics_interval` | `60s` | `1s` to `1h` | `OTEL_METRIC_EXPORT_INTERVAL` (milliseconds) | Time between two snapshots |
| `telemetry.otlp.metrics_timeout` | `10s`, or the interval when that is shorter | `100ms` to `1m`; an explicit value must not exceed the interval | `OTEL_METRIC_EXPORT_TIMEOUT` (milliseconds) | Bound of one send; a send past it is abandoned and counted as dropped |
| `telemetry.otlp.protocol` | `http/protobuf` | `http/protobuf` or `http/json` | `OTEL_EXPORTER_OTLP_PROTOCOL` | Encoding, shared with logs and traces |

The values are captured once at startup; the source of the endpoint (`default`, `yaml`, `environment`) appears in the `telemetry_boot` log and in the infrastructure view of the console, never the URL. YAML values are validated even with the flag off; an invalid value with the flag on stops the boot with the setting named.

What the receiver gets: one `ExportMetricsServiceRequest` per interval with the [resource](#the-service-every-signal-names) of the replica (`service.name=m7gtw` and its own `service.instance.id`) and scope `m7gtw`. Each Prometheus family keeps its name and labels (as attributes): counters become cumulative monotonic sums, gauges stay gauges and histograms become cumulative explicit-bucket histograms with the same bounds. Units come from the name (`s`, `By`, `{token}`, `USD`). Start time is the process start.

Behavior and failure:

- One background worker collects a snapshot and sends it; nothing waits on it in the request path. There is no queue: every value is cumulative, so a send still running when the next interval comes skips that interval, and a failed send loses only that snapshot (the next carries the totals).
- A Collector that is down, slow or rejecting costs only telemetry: the send is abandoned after `metrics_timeout`, its data points are added to `gateway_otel_dropped_total{signal="metrics"}`, and one `otlp_metrics_export_failed` warning (with a fixed reason: `unreachable`, `timeout`, `status_<code>`, never the endpoint) is logged per failure streak, then `otlp_metrics_export_recovered` when sends succeed again.
- On shutdown the exporter abandons a send in progress (the final snapshot carries its totals) and sends one last snapshot, bounded by `metrics_timeout` and at most 2 seconds, before the database closes. The shipped grace (180s) and the Helm cleanup allowance already include those 2 seconds; add them to a [shutdown grace period](/docs/operate/shutdown/#size-the-external-grace-period) you size yourself.
- Every replica pushes its own series, told apart by `service.instance.id` as Prometheus tells scrape targets apart by `instance`. Counters and histograms add up across replicas with `sum`. Gauges read from shared state (`gateway_budget_remaining_usd`, `gateway_evaluation_pending` and the [model server series](#model-server-metrics) the gateway re-exports) report the same value on every replica: aggregate them with `max`, not `sum`, over OTLP as on `/metrics`. Gauges whose help text says "in this process" are per replica and add up.
- Collection takes the same locks as a `/metrics` scrape and, like a scrape, pings the database and, with `budget_limits`, reads budget remainders in one short transaction, each bounded by `storage.database.acquire_timeout`. Both hold a pool connection while they run, so a very frequent scrape or interval competes with requests for the pool.

The example Collector configuration (`deploy/base/collector/collector.yaml` and the Helm copy) has a `metrics` pipeline to the `debug` exporter. Helm sets `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` to its Collector (or `gateway.otlpMetricsEndpoint`); it is used only when `features.otlp_metrics` is on in the gateway YAML. Do not scrape `/metrics` and receive OTLP metrics into the same backend for the same replicas, or every series is counted twice.

On Kubernetes with the Prometheus Operator, the Helm chart can render a ServiceMonitor for `/metrics` (`serviceMonitor.enabled`), and its optional NetworkPolicy limits who reaches the port that serves it (`networkPolicy.ingressFrom`); see [operations](/docs/operate/operations/#servicemonitor).

### `otlp_metrics` flag

| Field | Value |
| --- | --- |
| What it does | Pushes the series `/metrics` serves to `telemetry.otlp.metrics_endpoint` every `telemetry.otlp.metrics_interval` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | One background worker sends one cumulative snapshot per interval; a failed send loses only that snapshot and is counted in `gateway_otel_dropped_total{signal="metrics"}`. Collection holds a database pool connection while it runs, like a scrape |
| When off | Nothing is pushed; the YAML values are still validated. `/metrics` is unchanged |
| Requires | Nothing else (not `metrics_endpoint`); a reachable OTLP receiver to deliver |
| Change it | YAML (or the Helm values that render it), then a restart: a startup flag, not changeable at run time |

## Grafana (optional)

The repository ships a provisioned Grafana dashboard (`deploy/observability/gateway.json`), a Prometheus that scrapes `/metrics` every 15 s and a Kustomize overlay to install them. The dashboard follows an SRE investigation: volume → success and p95 → slow route → attempts per provider → heap and goroutines → telemetry losses. You can also point your own Prometheus and Grafana at it.

In the overlay, Prometheus and Grafana use `emptyDir`: the data is lost when the pod is recreated. The example Collector uses the `debug` exporter; connect a real backend for historical search.

## Limits

- No payload capture: a call cannot be reproduced exactly.
- The duration in stream metrics is measured at the end of the request; for attempts, up to the provider's headers.
- PostgreSQL backup and retention are an operations responsibility; see [metadata retention](/docs/features/metadata-retention/).
- Queue, circuit, cache, caller concurrency and the inference counters are per replica; sum them across replicas, except `gateway_budget_remaining_usd` (shared, use `max`).

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/agent-runs` | Lists the coding-agent runs recognized in a time range, most recent first; `agent_recognition`, `logs:read` ([agent runs](/docs/features/agent-recognition/#api)) |
| `GET /api/v1/admin/agent-runs/{id}` | One run as a thread: its model calls, reported tool steps, subagent branches and compaction dividers |
| `GET /api/v1/admin/agent-runs/settings` | The effective `agent_recognition` block and the client rules in the order they are tried; `config:read` |
| `POST /api/v1/admin/log-destinations/{id}/test` | Queues one synthetic record and flushes the destination now, to see the object written or the failure |

## See also

- [Observability](/docs/features/feature-observability/): overview.
- [Analytics](/docs/features/analytics-experience/), [analytics export](/docs/features/analytics-export/) and [alerts](/docs/features/alerting/).
- [Usage in streams](/docs/features/stream-usage/) and [durable receipts](/docs/features/durable-usage/).

## Inspect external integration boot policies

The read-only **Settings & sources → Inspect session, vector and integration policies** section and `GET /api/v1/admin/config` expose `infrastructure.integration_settings` to authorized global readers when `boot_settings_view` is enabled. Existing `secret_manager` and `log_destinations` flags still control operational behavior. The summary does not fetch a secret, contact a destination, activate an integration or replace the privileged status/test interfaces.

For the secret manager, the view reports whether a manager was declared, an allowlisted manager kind and the existing `secret_manager.refresh_seconds` policy (default `300`, valid 10–86,400 seconds). It never reports credential names, addresses, namespace/path prefixes, authentication references, or fetched values. “Declared” does not mean authenticated, resolved or healthy.

For log destinations, it reports the declaration count (at most ten) and declaration-ordered entries containing only a known destination type and two existing policies:

| YAML parameter per destination | Default | Existing bound |
| --- | --- | --- |
| `flush_seconds` | `10` | 1–300 seconds |
| `max_batch` | `500` | 1–5,000 records |

Destination numbers are positions in the loaded list, not IDs or delivery-worker identities. No bucket, endpoint, host, path, credential/environment reference, object name or delivery-health data enters this safe projection. Use the existing authorized destination status for actual delivery counters.

Every scalar includes its default, decoded `default`/`yaml` source and rollout requirement. Explicit default or zero values retain YAML origin while zero selects the existing fallback. Programmatic factories without decoded provenance report nullable declaration/value/source fields; they do not invent a configuration source.

This metadata inspection preserves existing adapters and network behavior; it is not a new external-service or managed-cloud compatibility certification.

## Shared policy constraints

The existing minimum-severity enum, integration refresh and destination batching limits use [shared parameter definitions](/docs/reference/parameter-registry/) with their actual Go and console consumers. The JSON/OTLP filtering and captured startup sources retain their existing behavior. Per-signal OTLP destinations, secret references and provider-specific connection schemas stay private; a definition or configured summary does not prove delivery. Boot changes require rollout, and the existing view and authorization controls still apply.

## Manage approved destination instances

Enable `features.log_destination_management` (default `false`) with `log_destinations`, `ui` and PostgreSQL. **Settings & sources → Destination configuration** and `GET`, `PUT`, `DELETE /api/v1/admin/log-destination-policy` share a versioned full-list policy and actor/request-ID audit.

- `destinations:read` belongs to global admin/viewer; `destinations:manage` belongs only to global admin.
- Neither flag nor template grants permission.
- Existing status and synthetic-test permissions remain separate.

### `log_destination_management` flag

| Field | Value |
| --- | --- |
| What it does | A versioned, audited runtime list of destination instances, each bound to a connection template the YAML `log_destinations` block declares |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Settings & sources → Destination configuration** and `GET`, `PUT`, `DELETE /api/v1/admin/log-destination-policy` replace the effective list for new completions; at most the current and one retired generation are kept, and a handoff may drop metadata (counted in `dropped_during_reconfiguration`) |
| When off | The YAML list applies again, with the historical lock and drain behaviour; a saved policy stays dormant for a later re-enable |
| Requires | `log_destinations`, `ui` and PostgreSQL; otherwise the configuration is refused with `log_destination_management requires log_destinations, ui and storage` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/log_destination_management` when `feature_management` is on |

**Connection trust stays in YAML.** Connection trust belongs to the operator's YAML declarations. A template binds type, target, bucket/account, cloud identity/profile and credential environment references. Runtime requests cannot select another endpoint, reference a new environment variable, or rebind infrastructure identity.

The API returns only template ID, one of the six existing types and a sanitized target label; credential references, query strings and secret values remain private.

:::note[Restart boundary]
Declare new connection trust in YAML and roll out the gateway before it can be selected in this editor. This restart boundary is explicit; the editor does not provision infrastructure or offer arbitrary secret/endpoint CRUD.
:::

For example, declare an approved connection:

```yaml
features:
  ui: true
  log_destinations: true
  log_destination_management: true
log_destinations:
  - id: approved_http
    type: http
    endpoint: https://logs.example/ingest
    auth_header_env: LOG_DESTINATION_AUTH
    flush_seconds: 10
    max_batch: 500
```

The operator supplies `LOG_DESTINATION_AUTH` through the deployment's Secret/environment. The web interface never receives its value or variable name. S3, GCS, Azure Blob, Langfuse and Datadog use their existing YAML connection contracts in the same way. An instance can select any approved template, including a second instance of one template; doing so intentionally exports an additional copy.

PUT replaces the whole list, with exactly six fields per row:

```json
{"version":4,"destinations":[{"id":"audit_copy","template_id":"approved_http","flush_seconds":10,"max_batch":500,"prefix":"runtime/","service":"m7gtw"}]}
```

Use the current version and an ID from GET's template list. The rules for each row:

- Up to ten distinct destination IDs are allowed.
- Batching zero chooses compiled defaults (`10` seconds and `500` records), not a template's custom batching.
- Prefix and service are exact replacements, including empty strings.
- Prefix follows the existing relative-path contract (up to 200 allowed characters, no leading slash or `..`).
- Managed service labels are at most 256 UTF-8 bytes. Longer YAML labels remain readable and unchanged, but must be shortened before a managed save.
- Unknown fields—including endpoint, type, profile, credential and `*_env`—are refused. Duplicate fields, nulls, aliases and invalid types are also refused.

**Disabling, reverting and reading back.** `[]` is an explicit policy disabling every destination. DELETE accepts only `{"version":4}` and restores the YAML list; a missing override returns 404.

GET separates raw override from normalized effective rows, `source`, `applies_to:"new_completions"`, `restart_required:false` and `trust_requires_restart:true`. The startup inspector remains immutable and count/type/tuning-only.

**Conflicts and failures.** A 409 preserves the draft; reload, review and explicitly adopt the current version before saving. A known access denial cannot be undone by a viewer-only reload. Database/corrupt-snapshot failures retain the previous valid policy; `503 configuration_sync_pending` requires reading current state before retrying a possibly committed write.

### Generations, loss and recovery

**Reconciliation.** Each replica reconciles after validating/publishing its snapshot. The global configuration lock is released before any worker cancellation/reap wait. A management refresh can wait for bounded cancellation of an older retired generation while holding only the generation mutex; request intake does not wait for that mutex or network delivery.

New completions use the newest available generation, including requests that started before delivery was enabled. A batch accepted by an older worker drains to its old target/credential; removing an instance cannot recall accepted work. Unchanged declarations keep their workers/counters. Replicas converge asynchronously.

**Where records can be lost.** While `log_destination_management` is enabled, at most the current and one retired generation are retained (at most twenty workers for ten destinations).

- If another replacement overtakes draining workers, older retired work can be cancelled and lost.
- In this managed mode, intake never waits for replacement or delivery during a handoff and may drop metadata; the status API's `dropped_during_reconfiguration` counter and console report that process-local loss.
- Queue limits count records, not a guaranteed memory/RSS ceiling.
- Each generation has its own counters; replacing one does not produce a durable lifetime total.
- Missing credentials hold a bounded batch with backoff; shutdown/retirement still has a finite owner and can lose pending work.

**Disabling and restarting.** Disabling management restores the YAML list and the unmanaged lock/drain behavior, without the opt-in handoff-drop/obsolete-cancellation policy, but retains the dormant override for re-enable. Disabling delivery retires workers; re-enable creates the current effective generation.

Restart reuses the persisted policy and starts new workers; memory queues are not recovered. A failed or slow destination does not delay inference or another destination.

**IDs in delivered batches.** Per-record request/trace IDs remain intact. Synthetic tests use the triggering action's IDs. Batch calls propagate a derived request ID and W3C context anchored to the first available request span in the batch, before cloud signing; other records keep their own IDs in the batch. Unknown parentage is not fabricated. No prompt, response or credential is exported by this metadata path.

:::caution[Saved policies name templates]
The saved policy stores only nonsecret template IDs and tuning. A saved policy referring to a template removed in a later YAML rollout is invalid: update/revert that policy before removing its template.
:::

## Optional client-source recording

[`client_ip_logging`](/docs/security/source-ip-controls/#client_ip_logging-flag) defaults off and requires the boot `source_ip_controls` profile. It adds only a verified canonical `client_ip` to structured stdout request records and `client.address` to OTLP; raw forwarding chains and IP metric labels are excluded.

- Private source remains available for authorization after collection opt-out, while a fresh request/internal boundary does not inherit old recording consent.
- Existing peer diagnostics and configured CIDRs are distinct.
- This does not add an IP field/filter to SQL log history, UsageEvent, receipts or the financial ledger; external collectors own retention.

Persisted addresses with their own retention are the separate [`client_source_metadata`](/docs/security/source-ip-controls/#persisted-client-addresses) profile. See [configuration and privacy](/docs/security/source-ip-controls/).

## Credential selection diagnostics

Qualified weighted Chat dispatch may report finite configured provider/credential IDs with the existing request/trace context for selection and cooldown transitions. Do not record values, refs, ciphertext, fingerprints or provider payloads. Cooldown signals come only from qualified weighted dispatch response headers; primary/native/catalog calls are outside that monitor. An exhausted pool is not-sent availability, not a provider breaker failure or a paid attempt. The configured console policy is distinct from local observation and fleet health; [scope and recovery](/docs/features/provider-credentials/) describe cold restarts and generation fencing.
