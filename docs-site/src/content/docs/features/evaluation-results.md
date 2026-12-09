---
title: "Evaluation results on spans, traces and sessions"
description: "With evaluation results on, every score the gateway stores becomes an evaluation result attached to what it judged: a span, a whole trace or a session. It do..."
---

With **evaluation results** on, every score the gateway stores becomes an **evaluation result** attached to what it judged: a span, a whole trace or a session. It does not matter who wrote the score: an LLM judge, a code evaluator, a reviewer, your application through the API or your end users as feedback.

- **What a result carries:** a normalized verdict (`pass`, `fail` or `none`), a typed value, a run status, the evaluator and the exact version that produced it, and who submitted it.
- **Whose it is:** the same key, principal, team and organization as the traffic it judged.
- **Where it shows:** on the request log, in the trace drawer and on the session, and as events on the trace's spans.
- **Where it goes:** over OTLP with the trace and span IDs of what it judged, so your tracing backend joins it to the request too.

:::note[The request path does not change]
Results are written by the judge workers, the review screens and the API, never while a request is served.
:::

## Turn it on

```yaml
storage:
  provider_encryption_key_env: GATEWAY_PROVIDER_ENCRYPTION_KEY   # judge reasoning is stored encrypted
features:
  evals: true
  evaluation_results: true
  span_store: true          # recommended: results attach to the exact span
```

### `evaluation_results` flag

| Field | Value |
| --- | --- |
| What it does | Turns every score into an evaluation result on the span, trace or session it judged |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The result fields on every score, the `/evaluations` API, span, trace, session and feedback targets on `POST /v1/scores`, results on the request log, the trace drawer and sessions, OTLP export, and the background migration of scores written with the flag off. Judge reasoning is stored encrypted |
| When off | The gateway stores plain scores without the result fields, `POST /v1/scores` accepts no span, trace, session or feedback target, the `/evaluations` routes answer `404 feature_disabled` and the `X-Gateway-Feedback-Key` header is ignored |
| Requires | `evals` and `storage.provider_encryption_key_env`. A tenant action: with `feature_plan_entitlements` a team's plan must include it. `span_store` is recommended, so results attach to the exact span |
| Change it | YAML; at run time from the console (**Settings & sources**, under **Feature flags**) or `PUT /api/v1/admin/features/evaluation_results` when `feature_management` is on |

```yaml
features:
  evaluation_results: true
```

:::caution[The encryption key is required]
The gateway refuses to start with `evaluation_results` on and no `storage.provider_encryption_key_env`: a judge's reasoning is content and is never stored in clear.
:::

**Plan entitlements.** With `feature_plan_entitlements`, a write whose team plan cannot be read fails (503 `entitlement_unavailable`, or a judge retries) rather than guessing.

**A team whose plan does not include `evaluation_results`** behaves, with the flag on, as with the flag off for its scores, judges and reviews, and the migration leaves its scores alone.

### What happens when you turn it on

1. New results are written with all the fields below.
2. The gateway builds the result indexes on the score table without blocking writes (`CREATE INDEX CONCURRENTLY`).
3. A background migration converts the scores written with the flag off, 500 every two seconds, until none is left. It is resumable (a restart continues where it stopped) and safe with several replicas.

Follow the migration with `GET /api/v1/admin/evaluations/backfill` (global roles: it counts every team):

```json
{"started_at":"2026-11-23T14:00:02Z","finished_at":"2026-11-23T14:00:09Z","migrated":1840,"batches":4,"remaining":0}
```

To migrate a batch at once instead of waiting for the next pass, send `POST /api/v1/admin/evaluations/backfill` (a global role with `evals:manage`). `?limit=` sets the batch, 1 to 500; 500 when omitted.

```bash
curl -X POST "$GATEWAY/api/v1/admin/evaluations/backfill?limit=200" -H "Authorization: Bearer $GATEWAY_ADMIN_TOKEN"
```

```json
{"migrated":200,"backfill":{"migrated":2040,"batches":5,"remaining":1640}}
```

It is the worker's own step, so rows already migrated are left alone and calling it again only goes on; `migrated` is 0 when none is left. Each call is written to the audit log as `eval.backfill.run`.

### What the migration gives each converted score

| Field | Where it comes from |
| --- | --- |
| Scope | The score's target |
| Trace ID | The latest request log row of the same request ID and team (a reused request ID names its latest request, as the request journey does) |
| Span | The span store, when it holds the request |
| Evaluator and version | The score's metadata |
| Assessment | The evaluator's **current** pass criteria (`none` without them) |

Every migrated row is marked `assessment_backfilled: true`, so you can tell a derived verdict from one recorded when it was judged. A judge's explanation moves from the clear-text comment to encrypted reasoning; human comments stay where they are. Sources change from `eval` and `annotation` to `llm`/`code` and `human`; filters by either name return both.

## What a result holds

| Field | Values | Meaning |
| --- | --- | --- |
| `scope` | `span`, `trace`, `session`, `run_item`, `run` | What was judged. A request is its own span (`scope: span`). |
| `trace_id`, `span_id` | W3C hex | The judged span; a trace result has only the trace (it judges the whole trace and shows on its root span) |
| `request_id`, `session_id` | | The judged request and its session |
| `assessment` | `pass`, `fail`, `none` | The verdict. From the evaluator's pass criteria, or what the API or a reviewer said |
| `metric_type` | `boolean`, `score`, `categorical`, `json`, `text` | The kind of value |
| `value`, `string_value`, `value_json` | | A number (boolean as 0 or 1), a label (with its mapped number when the label defines one), a JSON value of at most 8 KiB, or a text |
| `status` | `ok`, `error`, `skipped` | Whether the evaluator could judge. Only `ok` results are counted, averaged or included in a pass rate |
| `status_reason`, `error` | lowercase code; `{type, message}` | Why a result is `error` or `skipped`: `judge_failed`, `judge_refused`, `output_unparseable`, `content_not_captured` (the request's capture expired, or [the team keeps it for audit alone](/docs/features/content-capture/#one-policy-for-audit-and-evaluation-content_capture_evaluation)), `content_truncated` (the request or its answer is longer than the capture policy's `max_bytes`), `content_unreadable`, or your own code from the API |
| `source` | `llm`, `code`, `human`, `api`, `feedback` | Who produced it |
| `evaluator_id`, `evaluator_version` | | The evaluator and the exact version that produced it |
| `submitter`, `join_key` | | For feedback: who gave it, and the external key it was joined on |
| `origin` | `app`, `experiment` | Tells experiment results apart from results on production traffic |
| `judge_trace_id`, `judge_request_id`, `judge_cost_usd`, `judge_cost_state` | | The judge run that produced the result and what it cost, filled with [evaluation tracing](/docs/features/evaluation-tracing/#the-judge-fields-of-a-result) |
| `key_id`, `principal`, `team_id`, `organization_id`, `model` | | The judged traffic's identity, from its request log row |
| `valid`, `revision`, `edited`, `updated_at`, `updated_by` | | Edit state; see [Edit a result](#edit-a-result) |
| `reasoning`, `reasoning_state` | `shown`, `reader_grant_required`, `expired` | The judge's reasoning. A judge writes it from the sent view of what it judged, so it is shown to readers with `content_sent:read` of the result's team ([the content ladder](/docs/features/content-capture/#who-can-read)): administrators, organization admins and team administrators by role, anyone else with a `content:read` grant. `reader_grant_required` means the session lacks that permission. Showing explanations writes one audit row per team and answer (`evaluation.reasoning.read`) before any is decrypted; if it cannot be written, none is shown |

**A failed judgement is recorded.** The request gets an `error` or `skipped` result with the reason, visible next to the others and left out of every count, when an evaluator's judge:

- fails for good;
- is refused (budget, quota, model);
- finds the request's capture expired.

A later successful judgement of the same rule replaces it and keeps it as an earlier revision.

### Pass criteria on an evaluator

Give an evaluator's output a `pass` rule and each of its results gets `pass` or `fail`:

```json
{"data_type": "numeric", "min": 0, "max": 1, "pass": {"op": "gte", "value": 0.7}}
{"data_type": "boolean", "pass": {"op": "eq", "value": 1}}
{"data_type": "categorical", "categories": ["good", "neutral", "bad"], "pass": {"labels": ["good"]}}
```

`op` is `gte`, `gt`, `lte`, `lt` or `eq`. Without `pass` the assessment is `none`.

## Send results from your application

`POST /v1/scores` with a key of scope `scores:write` keeps accepting the payloads it always did. With the flag on it also accepts:

```bash
curl -s https://gateway.example.com/v1/scores \
  -H "Authorization: Bearer $GATEWAY_KEY" -H "Content-Type: application/json" \
  -d '{"name":"thumbs","metric_type":"boolean","value":0,"assessment":"fail",
       "trace_id":"5bf92f3577b34da6a3ce929d0e0e4736","span_id":"00f067aa0ba902b7",
       "source":"feedback","submitter":"user-123"}'
```

Name exactly one target:

| Target | Fields | Notes |
| --- | --- | --- |
| A span | `span_id` with `trace_id` | W3C hex, exactly as the gateway returns them in `traceparent` and OTLP (no decimal conversion; uppercase is read as lowercase). The span must be one of the team's; a span the span store does not hold (an application's own span) is accepted when its trace contains a request of the team, and a span another team's request holds never is |
| A trace | `trace_id` | The trace must contain a request of the team |
| A request | `request_id`, or `target: {"type":"request","id":…}` | The request's own span |
| A session | `session_id`, or `target: {"type":"session","id":…}` | The team must have requests in the session |
| An external entity | `join_key` | Every request of the team that carried `X-Gateway-Feedback-Key` with that value (see [Feedback keys](#feedback-keys)), the 100 newest: one result on each. Only when no request carried the header, the requests tagged with the usage tag `feedback_key` (compatibility, same bound). A key on no request is refused (400) |
| An experiment item or run | `target` with type `run_item` or `run` | |

An unknown target, or another team's, is refused with 400: results never attach to traffic the key cannot see.

### Feedback keys

To attach feedback to requests by your own ID (a support ticket, an incident, an order), send it on the requests:

```bash
curl -s https://gateway.example.com/v1/chat/completions \
  -H "Authorization: Bearer $GATEWAY_KEY" -H "X-Gateway-Feedback-Key: INC-2026/42" \
  -d '{"model":"chat-default","messages":[{"role":"user","content":"My order is late"}]}'
```

Later, send the feedback with the same value as `join_key`:

```bash
curl -s https://gateway.example.com/v1/scores -H "Authorization: Bearer $GATEWAY_KEY" \
  -d '{"id":"csat-INC-2026-42","name":"csat","metric_type":"score","value":2,"join_key":"INC-2026/42","source":"feedback","submitter":"support-bot"}'
```

**The header.**

- `X-Gateway-Feedback-Key` takes one value of 1–200 printable ASCII characters without spaces; anything else answers 400 `invalid_feedback_key` before the request is sent.
- It is read whenever `evaluation_results` is on for the gateway, whatever the team's plan (with the flag off the header is ignored).
- A request answered by a semantic fallback alias keeps it.
- Browser apps may send it: it is in the built-in CORS request headers.

**Where the key is stored.**

- On the request log row (`feedback_key`, also sent with the record to [log destinations](/docs/features/observability/)).
- On the request span (attribute `feedback_key`, in the database or the analytics store, whichever holds spans).
- It is never a usage tag, a metric label or an analytics dimension, and needs no entry in `usage_tags.allowed_values`.

**What a `join_key` matches.**

- Only requests of the writer's team (and so of its organization): the same key in another team or organization is never joined. A key joins only rows of the team's current organization.
- When several requests carried it, the result is written on each of the 100 newest and the answer is `{"data":[...]}`, one result per request.
- With a client `id`, each result gets `<id>-<10 hex>` derived from its request (the first 117 characters of the `id` are kept), however many requests match, so a replay never duplicates.

### Other fields of a result

| Field | Allowed values and limits |
| --- | --- |
| `metric_type` (or its alias `data_type`) | The kind of value, as in [What a result holds](#what-a-result-holds) |
| `value`, `string_value`, `value_json` | The value, by type |
| `assessment` | The verdict, as in [What a result holds](#what-a-result-holds) |
| `status` | `ok`, `error`, `skipped`; an `error` needs `error: {"type", "message"}` |
| `status_reason` | Why a result is `error` or `skipped` |
| `source` | `api` by default, or `feedback`, which needs `submitter` |
| `evaluator_id`, `evaluator_version` | The evaluator and its version |
| `comment` | ≤2000 characters, stored in clear |
| `reasoning` | ≤8000 characters, stored encrypted and never echoed |
| `metadata` | ≤4 KiB |
| `id` | A client ID makes retries safe |

A name that has a label (score configuration) is validated against it: its type, range or categories.

### Send a batch

Send up to 1000 results in one call as `{"scores": [ … ]}`. The batch is validated whole before anything is stored; an invalid item answers 400 naming it (`scores[3]: …`).

## Read and edit results

The console session API, with `evals:read` to read and `evals:manage` to write, always within the session's teams:

| Method and path | Purpose |
| --- | --- |
| `GET /api/v1/admin/evaluations` | Results, newest first. Filters: `scope`, `trace_id`, `span_id`, `request_id` (up to 200, comma-separated), `session_id`, `name`, `source`, `assessment`, `status`, `evaluator_id`, `metric_type`, `join_key`, `run_id`, `ids`, `team_id`, `lens=feedback`, `include_invalid=true`. A value outside the set of `scope`, `source`, `assessment`, `status` or `metric_type` answers `400 invalid_request` with the set. `limit` 1–200 (50); page with the returned `next_cursor` |
| `GET /api/v1/admin/evaluations/{id}` | One result |
| `POST /api/v1/admin/evaluations` | A reviewer's result (`source: human`), with `team_id` and a target as above |
| `PATCH /api/v1/admin/evaluations/{id}` | Edit a result |
| `GET /api/v1/admin/evaluations/{id}/revisions` | The earlier values of an edited result |
| `GET /api/v1/admin/evaluations/backfill` | Progress of the migration of scores written with the flag off |
| `POST /api/v1/admin/evaluations/backfill` | Migrate one batch of those scores now (`?limit=`, 1 to 500) |

Two score routes change with the flag on:

- `GET /api/v1/admin/evals/scores` keeps answering for one minor version with the same rows, a `Deprecation: true` header and a link to `/evaluations`.
- `GET /api/v1/admin/evals/evaluators` also lists, under `external`, the result names your applications send without an evaluator, with their scopes, sources and pass rate (`pass / (pass + fail)` over `ok` results).

### Edit a result

`GET` and `PATCH /api/v1/admin/evaluations/{id}` read and edit one result of the session's teams; another team's result answers 404.

```http
PATCH /api/v1/admin/evaluations/score_6e00c3cc62819318f4ae5895

{"value": 0.5, "assessment": "fail", "reason": "too generous", "revision": 0}
```

Send any of `value`, `string_value`, `value_json`, `assessment`, `comment` and `valid`, with an optional `reason` (≤500 characters).

- **History.** The earlier values are kept as a revision, the result reads `edited: true` and the console marks it **edited** with its history.
- **Audit.** The edit is in the audit log (`eval.result_edit`).
- **Concurrent edits.** Pass the `revision` you read to refuse an edit that raced another one (409 `revision_conflict`).
- **Withdraw.** `"valid": false` withdraws a result: it leaves lists and counts (read it with `include_invalid=true`) and its values stay in the history.

**A result produced again** by the same evaluator on the same target (a resumed run, a rule judging again) replaces its value the same way and keeps the previous one as a revision. So a target never has two results of the same evaluator; a withdrawn result stays withdrawn.

## In the console

- **Request log:** each request shows chips for its results (name, value, pass in green, fail and **ERROR** in red, **SKIPPED** in amber, *edited*).
- **Trace drawer:** a span with results has an eval count in the tree; the span's panel lists its results with their source, scope, evaluator version, reason, reasoning (for readers with `content_sent:read`) and, for an edited result, its history.
- **Session:** filtering the request log by a session shows the session's results, on the session itself and on its requests.

Every view works at phone width: chips wrap under the request ID and lists stack.

## On spans and over OTLP

**When you read a trace**, each result appears as a `gen_ai.evaluation.result` event on the span it judged (its own span, else its request's span, else the trace's root). The span gains `gateway.evaluation.count` and `gateway.evaluation.fail_count`.

**With an [OTLP trace exporter](/docs/features/observability/#logs-and-traces-otlp) configured**, every stored or edited result with a trace is also exported as a short `evaluation <name>` span carrying the same event. It is a child of the span it judged; a trace result is a span of the trace without a parent.

Both use one bounded set of attributes:

| Attribute | Notes |
| --- | --- |
| `gen_ai.evaluation.name` | The result's name |
| `gen_ai.evaluation.score.value` | Numbers and booleans |
| `gen_ai.evaluation.score.label` | Labels, at most 128 characters |
| `gateway.evaluation.id` | The result's ID |
| `gateway.evaluation.assessment`, `gateway.evaluation.status`, `gateway.evaluation.status_reason` | Verdict, run status and its reason |
| `gateway.evaluation.source`, `gateway.evaluation.scope`, `gateway.evaluation.metric_type` | Who produced it, what it judged, the kind of value |
| `gateway.evaluation.evaluator.id`, `gateway.evaluation.evaluator.version` | The evaluator and its version |
| `gateway.evaluation.revision` | The edit revision |
| `gateway.evaluation.valid` | Only when false |
| `request.id` | Empty for a trace result |
| `gateway.key.id`, `gateway.principal`, `gateway.team.id`, `gateway.organization.id` | The identity attributes |

What is not exported, and how the exporter behaves:

- Text and JSON values, comments and reasoning never become attributes: they may hold what a person wrote.
- A session result has no trace and is not exported as a span.
- An edit exports the result again with its new `revision`.
- The exporter is bounded and never waits: a full queue drops and counts (`gateway_otel_dropped_total{signal="traces"}`).

## Where results are stored

Results follow the [span store engine](/docs/features/traces/#where-spans-are-stored):

- `spans.engine: database` (and whenever no analytics store is configured): every result is in PostgreSQL, in `gateway_eval_scores`, with its revisions in `gateway_eval_score_revisions`.
- `spans.engine: analytics_store`: results from judges, code evaluators, the API and feedback on a span, trace or session are written straight to the analytics store (`gateway_evaluation_results_v1`, a versioned ReplacingMergeTree, with `gateway_evaluation_revisions_v1`). Human results and experiment results stay in PostgreSQL.

### With the analytics store engine

- **Why human and experiment results stay in PostgreSQL:** annotated-trace retention, review queues, corrections and experiment runs read them there.
- **After the switch:** a result in the database before the switch stays there and is still read and edited there, and an ID the analytics store holds stays in the analytics store. Every read answers from both, each result once.
- **An unreadable analytics store:** results answer `503 analytics_store_unavailable`, never an empty list.

:::caution[Switching back hides results]
Switching back to `spans.engine: database` stops reading the analytics store: results written there are no longer shown (as for spans). Move back only after exporting them if you need them.
:::

**Concurrent edits.** With the analytics store engine, edits of one result are serialized within a replica. Two replicas editing the same result at the same instant can both succeed: the later edit wins, and the history keeps the value both edits replaced, not the first edit's value. Pass `revision` and edit from one place when that matters.

### Reasoning and erasure, in both engines

Judge reasoning stays in PostgreSQL (`gateway_eval_reasoning`), encrypted with the provider encryption key and included in key re-encryption. An end-user or customer erasure removes their results and reasoning in both engines.

## Limits

| Limit | Value |
| --- | --- |
| `value_json` | 8 KiB |
| `comment` / `reasoning` | 2000 / 8000 characters |
| `submitter`, `join_key` | 200 characters |
| Batch | 1000 results |
| List page | 200 results; `request_id` and `ids` filters 200 values |
| Results shown on one trace | 500; events on one span 20 (more are counted in `gateway.evaluation.events_dropped`) |
| Encrypted reasoning | the capture's retention for live judgements, 90 days otherwise (also for reasoning the migration moved); deleted with its result |
