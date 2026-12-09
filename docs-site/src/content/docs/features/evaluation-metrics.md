---
title: "Evaluation metrics and the Quality view"
description: "With features.evaluation_metrics on, every evaluation result is also a metric."
---

With `features.evaluation_metrics` on, every [evaluation result](/docs/features/evaluation-results/) is also a metric.

- **Metrics:** the gateway counts each result on `/metrics` and in the OTLP metrics push.
- **Queries:** the analytics query answers questions such as "pass rate per evaluator per model".
- **Console:** the **Usage** screen gains a **Quality** tab.
- **The flag** is an operator control, off by default, and requires `evaluation_results`.

To be told when a number crosses a threshold, see [evaluation monitors](/docs/features/evaluation-monitors/).

## Turn it on

```yaml
features:
  evaluation_results: true
  evaluation_metrics: true
evaluation:
  metrics:
    max_evaluations: 200
    max_value_labels: 32
    team_label: false
    max_teams: 50
```

### `evaluation_metrics` flag

| Field | Value |
| --- | --- |
| What it does | Makes every evaluation result a metric and adds the Quality tab |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The evaluation series on `/metrics` and the OTLP metrics push, with label values bounded by `evaluation.metrics`; evaluation metrics and dimensions in the analytics query; the **Quality** tab of the Usage screen |
| When off | No evaluation series is counted, the Quality tab is absent, and an analytics query that names an evaluation metric or dimension answers 400 `feature_disabled` |
| Requires | `evaluation_results`. An operator control: it is not part of a team's plan |
| Change it | YAML; at run time from the console (**Settings & sources**, under **Feature flags**) or `PUT /api/v1/admin/features/evaluation_metrics` when `feature_management` is on. The `evaluation.metrics` bounds are set in YAML only |

```yaml
features:
  evaluation_metrics: true
```

### The `evaluation.metrics` bounds

The `evaluation.metrics` block is optional and is read at startup: restart the gateway to apply a change. `GET /api/v1/admin/evaluation/settings` and the Settings line of the Quality tab show the values in effect.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `evaluation.metrics.max_evaluations` | 200 | 1 to 2000 | How many evaluation names one replica gives their own `evaluation` label value. Any further name is counted as `evaluation="other"`. |
| `evaluation.metrics.max_value_labels` | 32 | 0 to 64 | The most labels a boolean or categorical evaluation may have and still carry the `value` label. An evaluation that declares or shows more gets no `value` label. 0 never adds it. |
| `evaluation.metrics.team_label` | false | `true`, `false` | Adds the `team` label to the evaluation series. Meant for small deployments. |
| `evaluation.metrics.max_teams` | 50 | 1 to 500 | With `team_label`, how many teams get their own label value. Any further team is `team="other"`. |

## The series

The replica that first writes a result counts it, so each result is counted once across replicas. `/metrics` and the OTLP metrics push (`features.otlp_metrics`) carry the same series.

| Series | Type | Labels |
|---|---|---|
| `gateway_evaluations_total` | counter | `evaluation`, `assessment`, `value`, `source`, `version`, `metric_type`, `is_feedback`, `scope`, `model`, and `team` with `team_label` |
| `gateway_evaluation_score` | histogram | `evaluation`, `source`, `version`, `model`; buckets 0.1 to 1.0 |
| `gateway_evaluation_runs_total` | counter | `evaluation`, `status` (`ok`, `error`, `skipped`), `reason`, `origin` (`app`, `experiment`) |
| `gateway_evaluation_judge_cost_usd_total` | counter | `evaluation`, `model` (the judge's model alias) |
| `gateway_evaluation_pending` | gauge | `scope` |
| `gateway_evaluation_label_overflow_total` | counter | `label` (`evaluation`, `team`, `value`, `reason`, `series`) |

What each label holds:

- **`evaluation`** is the result's name: an evaluator's name, or the name an API client or end-user feedback sent.
- **`assessment`** is the normalized verdict. A result with no pass criteria is `none` and stays out of every pass rate.
- **`value`** exists only for boolean and categorical results. It is lower case with every run of other characters turned into one underscore: `FAIL(OFF_TOPIC)` is `fail_off_topic` and `Excellent - All Goals Complete` is `excellent_all_goals_complete`. Score, JSON and text results have no `value` label.
- **`version`** is the evaluator version that produced the result. The published version and the one before keep their number; any older one is `older`. Results with no evaluator version have no `version` label.
- **`model`** is the model alias of the request that was judged, never the judge's. Like every other series, it holds configured aliases only; anything else is `other`.
- **`is_feedback`** is `true` for results whose source is `feedback`.

The closed label values of `gateway_evaluations_total`:

| Label | Values |
| --- | --- |
| `assessment` | `pass`, `fail`, `none` |
| `source` | `llm`, `code`, `human`, `api`, `feedback` |
| `metric_type` | `boolean`, `score`, `categorical`, `json`, `text` |
| `is_feedback` | `true`, `false` |
| `scope` | `span`, `trace`, `session` |

What is counted where:

- `gateway_evaluations_total` and `gateway_evaluation_score` count **production results with status `ok`**. Results of experiment runs and failed or skipped runs are left out.
- `gateway_evaluation_runs_total` counts every run, experiments and failures included, with the reason code of a failure.
- `gateway_evaluation_score` holds score results normalized to 0–1 with the evaluator's range (or the score config's range for a result without an evaluator). A score with no known range is counted in `gateway_evaluations_total` only.
- `gateway_evaluation_judge_cost_usd_total` adds the judge cost the ledger knows. A run whose cost is unknown adds nothing: unknown is never zero. The cost of a run whose evaluator no longer exists is counted under `model="unknown"`.
- `gateway_evaluation_pending` is the number of evaluation jobs waiting to run. It is read from the database, so it is the same on every replica: aggregate it with `max`, not `sum`.
- A result is counted when it is first written, or when a failed or skipped run of the same ID first succeeds. Any other replay of the same ID and a later edit or withdrawal are not counted again. The counters say what was judged; the analytics query, which reads the rows, says what the results are now.

:::note[Identifiers are never labels]
No request, trace, session, key or end user is ever a label.
:::

`gateway_evaluation_label_overflow_total` counts the results whose label value was past a bound, so you can tell when to raise one.

### Two teams with the same evaluation name

The `evaluation` label is the name alone. Two teams, or two organizations, that both call an evaluator `helpfulness` share one label value unless `team_label` is on. `/metrics` is the operator's endpoint; a tenant never reads it. A tenant reads its own numbers through the analytics query and the Quality tab, which are bound to its teams.

## Pass rate

`pass_rate = pass / (pass + fail)`, over results with status `ok`, production only. Results with assessment `none` are in neither side.

```promql
sum by (evaluation) (increase(gateway_evaluations_total{assessment="pass"}[1h]))
/
sum by (evaluation) (increase(gateway_evaluations_total{assessment=~"pass|fail"}[1h]))
```

The analytics query's `pass_rate` and the monitors use the same formula over the rows. For one replica's counters and the rows written in the same period, the two agree.

Use `increase` over a range, as above.

:::caution[Do not fill gaps]
Where no result was written the division has no value and a panel shows a gap. Do not fill gaps with a previous value or with zero, because a window with no results has no pass rate.
:::

An evaluator that samples its traffic gives the pass rate of its sample. Read every rate beside the count it stands on.

### More queries

```promql
# Results per label of a categorical evaluation
sum by (value) (increase(gateway_evaluations_total{evaluation="tone"}[1d]))

# Thumbs-up rate from end-user feedback
sum(increase(gateway_evaluations_total{is_feedback="true",assessment="pass"}[1d]))
/
sum(increase(gateway_evaluations_total{is_feedback="true",assessment=~"pass|fail"}[1d]))

# Feedback count, and results without feedback
sum(increase(gateway_evaluations_total{is_feedback="true"}[1d]))
sum(increase(gateway_evaluations_total{is_feedback="false"}[1d]))

# 90th percentile of a score, on the 0-1 scale
histogram_quantile(0.9, sum by (le) (rate(gateway_evaluation_score_bucket{evaluation="quality"}[1h])))

# Share of runs that failed, per evaluator
sum by (evaluation) (increase(gateway_evaluation_runs_total{status="error"}[1h]))
/
sum by (evaluation) (increase(gateway_evaluation_runs_total[1h]))

# Judge spend per evaluator per day
sum by (evaluation) (increase(gateway_evaluation_judge_cost_usd_total[1d]))
```

The `model` label is the same alias the traffic series use (`gateway_upstream_attempts_total`, `gateway_provider_latency_seconds`), so a pass rate and a latency can share a panel by model.

### Retention

The series live in your metrics backend and follow its retention. Stored spans follow `spans.retention_days` and results follow the gateway's own retention. A dashboard can therefore show the pass rate of last year for traffic whose traces are long gone.

### Renamed and removed series

A series or label that is renamed keeps its old name beside the new one for one minor version, marked deprecated on this page. None is deprecated today.

## Evaluation results in the analytics query

`GET /api/v1/admin/analytics/query` answers over evaluation results when the query names an evaluation metric or an evaluation dimension.

Authorization, team scope, range and parameters are those of the [usage query](/docs/features/analytics-experience/). It needs `analytics:read`, and for a team-scoped session the team's plan must include `evaluation_results`.

### Evaluation metrics

| Metric | Meaning |
|---|---|
| `evaluations` | Results with status `ok` |
| `evaluation_pass`, `evaluation_fail` | Those with assessment pass, or fail |
| `pass_rate` | `pass / (pass + fail)`, a fraction from 0 to 1; `null` when no result has a pass or fail assessment |
| `mean_score` | Mean of the numeric values, on the evaluator's own scale; `null` without one |
| `feedback_count` | Results whose source is `feedback` |
| `judge_cost_usd` | The judge cost the ledger knows, an exact decimal string; `judge_cost_incomplete` in the answer counts the runs it does not cover |
| `evaluation_errors`, `evaluation_skipped` | Results with status error, or skipped |

### Evaluation dimensions

| Dimension | Values |
|---|---|
| `evaluation` | The result's name |
| `evaluator_id` | The evaluator that produced it; empty for API results and feedback |
| `assessment` | `pass`, `fail`, `none` |
| `evaluation_value` | The label of a boolean or categorical result; empty for a score |
| `evaluation_source` | `llm`, `code`, `human`, `api`, `feedback` |
| `evaluator_version` | The evaluator version |
| `evaluation_scope` | `span`, `trace`, `session`, `run_item`, `run` |
| `metric_type` | `boolean`, `score`, `categorical`, `json`, `text` |
| `origin` | `app` or `experiment`: the result's own origin |
| `experiment_run` | The experiment run a result belongs to; empty for a result of live traffic. Grouping or filtering by it keeps experiment results in the query, as `origin` does |

### Dimensions of the judged request

Every dimension of the usage query also works, and then means **the judged request's**: `team`, `organization`, `model`, `requested_model` (the route the client asked for), `provider`, `key_id`, `principal`, `operation`, `status`, `error_code`, `guardrail`, `end_user`, `session_id`, `owner` and `tag:<name>`.

The join is made in the store, so one call answers "pass rate by route and by customer tag":

```bash
curl -sG "$GATEWAY/api/v1/admin/analytics/query" -b "$COOKIE" \
  --data-urlencode "metrics=pass_rate,mean_score,judge_cost_usd" \
  --data-urlencode "group_by=evaluation,model,requested_model" \
  --data-urlencode "from=2026-11-18T00:00:00Z" --data-urlencode "to=2026-11-25T00:00:00Z"
```

### Rules of the answer

- Experiment results are left out unless the query groups or filters by `origin`.
- A withdrawn result is not counted.
- `evaluations` is always returned beside `pass_rate` and `mean_score`.
- With `bucket`, a series ordered by bucket has **every bucket of its range**: an empty one has zero counts and a `null` rate (`zero_filled: true`). `units` in the answer says what each column holds.
- Evaluation metrics and usage metrics cannot be mixed in one query (400): results and requests are counted from different rows.
- A usage dimension is empty for a result whose request has no log row. For a team-scoped reader it is also empty when the request was recorded under another organization (the team has moved since).
- The `organization` dimension is the organization the result was recorded in; a result written before organizations were on falls back to its team's current organization in the database and is empty in the analytics store.

### With the analytics store span engine

With `spans.engine: analytics_store`, the results the analytics store holds are added to those in the database before a rate is divided (`read_store` says `database+analytics_store`). Where the judged request is read from depends on `analytics_store_usage`:

| `analytics_store_usage` | Where the judged request is read | Limits |
| --- | --- | --- |
| On | The copied request log | The copy does not keep `cache_kind` and `auto_route`: grouping by those answers 400 |
| Off | There is no copy to read: the gateway lists the requests the selected results judged, reads their rows from the request log in PostgreSQL and sends them with the query, so the answer is the one the copy would give. Nothing else needs to be turned on | The read is bounded: past 200,000 judged requests in the selection the query answers 422 `query_too_costly` (narrow the range or filters, or turn the copy on), and a failed request log read answers 503 `storage_unavailable` |

[m7 ai](/docs/features/ask-ai/) uses the same query, so "what is the pass rate of helpfulness per model this week?" is answered with the same numbers.

## The Quality tab

**Usage → Quality** shows, for the range and filters of the Usage screen:

- **Traffic and the previous period** (with `quality_kpi_cards`): requests, average duration, error rate and, with `usage_valuation`, cost of the selection, each beside its value in the period of equal length just before the range and how it moved ([below](#kpi-cards-with-the-previous-period)).
- **Tiles:** the overall pass rate with the counts it stands on, the number of results, the feedback count and the evaluation spend (with the number of runs whose cost is not complete).
- **Pass rate per evaluator:** one row per evaluation with its pass rate and `n`, results, mean score, feedback, errors and judge spend. An evaluator that was renamed is one row under its current name. A score evaluation shows its mean; a rate nothing stands on is a dash, never 0%.
- **One evaluation in detail:** its pass rate over time (a bucket without assessed results is a gap), or the mean over time for a score evaluation that has no pass criteria; by model, by route, and the label distribution of a boolean or categorical evaluation. The full distribution of a score is on Evals → Analytics.
- **Spend by origin:** a link to the Cost estimates tab, where evaluation, experiment and playground traffic are their own lines.
- **Monitors:** with [evaluation monitors](/docs/features/evaluation-monitors/), how many are in alert, in warning and OK.

The tab and the range are in the address (`#/analytics?tab=Quality&range=7d`, or `from=` and `to=` for a custom range), so a link reproduces the view. At phone width the tables become cards.

Every figure on the tab is an answer of the analytics query above, so the screen, the API and m7 ai never disagree.

### KPI cards with the previous period

`quality_kpi_cards` (an operator flag, off by default; requires `evaluation_metrics`) adds four cards at the top of the tab: **Requests**, **Average duration**, **Error rate** and **Cost**, the last with `usage_valuation`.

Each card shows three things:

- the selection's figure;
- the figure of the period of equal length just before it (a 7-day range is compared with the 7 days before);
- the change in percent, with *(worse)* or *(better)* for duration, error rate and cost.

How the cards handle missing data:

- **No requests.** A period without requests shows a dash rather than a zero, and a change from zero is not computed.
- **Unknown cost.** Cost sums the requests with a known cost. When a period has requests without one, its cost reads *at least* that amount, the card says how many were left out, and no change is computed for cost.
- **What counts.** The cards count client requests as the Usage screen does (helper calls and fallback attempts left out) under the screen's filters.

#### `quality_kpi_cards` flag

| Field | Value |
| --- | --- |
| What it does | Shows requests, average duration, error rate and cost of the selection beside the same figures for the previous period |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The four cards at the top of the Quality tab, and `compare=previous` on `GET /api/v1/admin/analytics/query`, which computes the same query over the earlier period |
| When off | The cards are absent and `compare=previous` answers 400 `feature_disabled` |
| Requires | `evaluation_metrics` and `usage_analytics` (otherwise the configuration is refused at load); `usage_valuation` for the Cost card. An operator control: it is not part of a team's plan |
| Change it | YAML; at run time from the console (**Settings & sources**, under **Feature flags**) or `PUT /api/v1/admin/features/quality_kpi_cards` when `feature_management` is on |

```yaml
features:
  quality_kpi_cards: true
```

#### The `compare=previous` query

The cards are one call of the analytics query with `compare=previous`:

```http
GET /api/v1/admin/analytics/query?from=2026-11-18T00:00:00Z&to=2026-11-25T00:00:00Z&metrics=requests,avg_latency_ms,error_rate,cost_usd&compare=previous
```

The answer has the usual `columns` and `rows`, and `previous` with `from`, `to`, `columns`, `rows`, `total_groups` and `truncated` for the earlier period, computed by the same query over it, grouping and filters included.

- With `group_by` and `limit`, each period is ranked on its own, so its rows need not be the same groups in the same order: match them by their dimension values.
- `compare` takes `previous` only; it needs the flag (`feature_disabled` otherwise) and answers a query over requests, not over evaluation results (`invalid_compare`).

## Correlation with traces

With `otlp_traces` on, each result is also exported as a span event on the span it judged ([evaluation results](/docs/features/evaluation-results/)), with the trace and span IDs. Gateway spans, logs and metrics carry the same `service.name` resource attribute (`m7gtw`), and the evaluation series carry the same `model` label as the traffic series.
