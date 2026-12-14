---
title: "Analytics"
description: "Analytics shows who consumed what, how much, how it changed and what needs investigating, right in the console, without Grafana. It reads the usage events re..."
---

Analytics shows who consumed what, how much, how it changed and what needs investigating, right in the console, without Grafana. It reads the usage events recorded in PostgreSQL and separates demand, performance, consumers and cost. Flag: `usage_analytics`.

## The screens

**Usage** is the console's home page: a summary at the top; the latest requests are in **Logs**.

**Analytics** has these tabs (Quality, Tools, Cost estimates and Savings appear with their flags):

| Tab | What it shows |
| --- | --- |
| **Usage** | Requests, reported tokens, average per event, coverage, demand and input/output series, comparison across models, providers and operations |
| **Performance** | End-to-end average and p95, error and success rates over time and, with `analytics_status_breakdown`, the distribution by HTTP status |
| **Consumers** | Usage by team, principal (the application) and key ID |
| **Cost estimates** | Estimated cost by model, team and provider, with coverage; with `cost_request_insights`, the [cost of one request](/docs/features/usage-valuation/#api) (median, p95, p99, largest, mean) and the most expensive requests, each opening its trace; with `customer_portal`, the spend by customer organization; with `pricing_coverage`, the [pricing coverage](/docs/features/usage-valuation/#pricing-coverage) of the calls. Requires [valuation](/docs/features/usage-valuation/) |
| **Tools** | With `tool_call_analytics` and the trace explorer: per tool, the calls, failed calls, success and error rate and average latency, and the calls over time ([below](#tool-calls)) |

| Flag | What it adds |
| --- | --- |
| `analytics_comparison` | Comparison with the previous period of the same length |
| `analytics_status_breakdown` | Distribution by HTTP status |
| `analytics_export` | [CSV export](/docs/features/analytics-export/) |
| `analytics_rollups` | Daily aggregates, rebuilt every five minutes for today and yesterday |
| `analytics_rollup_reads` | Periods longer than seven days read the closed days from the aggregates (p95 becomes unavailable) |
| `stage_denominators` | [Coverage per stage](#coverage-per-stage): how many inference requests reached each stage, refusals before persistence included |
| `analytics_saved_views` | [Saved views and dashboards](/docs/features/analytics-saved-views/): your filters, time range and widgets, private or shared read-only with one team |

## Analytics flags

Every flag below changes at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/<flag>` when `feature_management` is on. [`analytics_export`](/docs/features/analytics-export/#analytics_export-flag) and [`analytics_saved_views`](/docs/features/analytics-saved-views/#analytics_saved_views-flag) are documented on their own pages; `stage_denominators` and `tool_call_analytics` in their sections below.

### `usage_analytics` flag

| Field | Value |
| --- | --- |
| What it does | Persisted usage and aggregate analytics |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted without a database (compiled default); `true` when omitted and a PostgreSQL database is configured, its data-integrity value; the shipped `config/gateway.yaml` sets `true` |
| When on | Every usage event is recorded in PostgreSQL (best effort) and the **Usage** and **Analytics** screens and the analytics API read them |
| When off | No usage history is recorded or shown; every flag that requires it is refused by configuration validation |
| Requires | PostgreSQL (`storage.database_url_env`). Tenant read: with plan entitlements, the team's plan must include it |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/usage_analytics` when `feature_management` is on |

:::caution[Data integrity]
Turned off, the gateway records no usage row for the requests it serves: no tokens, cost or request log entry, and budgets cannot settle them. Keep it on whenever the gateway has a database. The gateway logs a warning naming this flag when it starts, or when the flag is changed at run time, with the flag off. See [feature flags and data integrity](/docs/reference/feature-flag-integrity/).
:::

### `analytics_comparison` flag

| Field | Value |
| --- | --- |
| What it does | Compares usage with the preceding period of the same length |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The screens and the [CSV export](/docs/features/analytics-export/) add the previous period |
| When off | Only the selected period is shown |
| Requires | `usage_analytics` |
| Change it | YAML; at run time from the console or `PUT /api/v1/admin/features/analytics_comparison` when `feature_management` is on |

### `analytics_status_breakdown` flag

| Field | Value |
| --- | --- |
| What it does | Breaks down inference requests by HTTP status |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Performance** shows the distribution by HTTP status |
| When off | The distribution is not shown |
| Requires | `usage_analytics` |
| Change it | YAML; at run time from the console or `PUT /api/v1/admin/features/analytics_status_breakdown` when `feature_management` is on |

### `analytics_rollups` flag

| Field | Value |
| --- | --- |
| What it does | Daily usage rollups rebuilt every five minutes for today and yesterday, readable by API with explicit missing days |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `GET /api/v1/admin/analytics/rollups` and `POST /api/v1/admin/analytics/rollups/rebuild` work ([routes below](#admin-api-routes)) |
| When off | No rollup is built |
| Requires | `usage_analytics` and storage; operator control |
| Change it | YAML; at run time from the console or `PUT /api/v1/admin/features/analytics_rollups` when `feature_management` is on |

### `analytics_rollup_reads` flag

| Field | Value |
| --- | --- |
| What it does | Analytics over more than seven days reads complete, settled days from the rollups and only the edges from raw events |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Long periods read the closed days from the aggregates; P95 is then shown as unavailable |
| When off | Every period reads the raw events |
| Requires | `analytics_rollups`; operator control |
| Change it | YAML; at run time from the console or `PUT /api/v1/admin/features/analytics_rollup_reads` when `feature_management` is on |

```yaml
features:
  usage_analytics: true
  analytics_comparison: true
  analytics_status_breakdown: true
  analytics_rollups: true
  analytics_rollup_reads: true
```

## How to use it

1. Choose the period (15 min to 90 days, or custom) and the filters: principal, model, team, provider, key and operation.
2. Click **Apply analytics filters**: the draft does not change the query until then.
3. **Inspect requests** opens Request logs with the same filters and times, so you can see the requests behind a number. With the [trace explorer](/docs/features/trace-explorer/) on, **View traces** opens Traces on the same slice and time window, and a row's error count opens its traces in error.

The CSV export and the estimates use exactly the same slice. Team roles pick one of their own teams; there is no global view for them.

### An organization administrator's view

An [organization administrator](/docs/features/organization-admins/) opens Usage on **All teams**: the total of its own organization, then each team's part of it.

- **The total.** Requests, tokens, latency and errors of every team of the organization, for the period and filters chosen. The line under the tabs says "all teams of your organization".
- **Each team.** The **Your organization** table on the Usage tab lists the teams with their requests, share of the organization, tokens and error rate. It lists the 20 teams with the most requests; the total counts every team. A team that moved away is listed with what it recorded while it was there.
- **One team.** **Show this team**, or the **Team** selector, narrows every tab to that team. **Reset analytics filters** goes back to all teams.
- **The same slice elsewhere.** Daily rollups, the CSV export and **Cost estimates** read the whole organization too.

The view needs no flag of its own: it is part of [`organization_admins`](/docs/features/organization-admins/#organization_admins-flag) with `usage_analytics`. It reads `?organization=<its organization>` on the routes below, and the server answers only for the session's own organization: another organization's ID answers `403 organization_forbidden`. A team role is never offered the view.

What stays per team in this view:

| Where | What happens | What to do |
|---|---|---|
| **Savings** tab | Savings are computed for one team; the tab says so and reads nothing | Choose a team |
| **Inspect requests** | The request log reads one team at a time, so the view has no drill-down of the whole selection | Use **Inspect requests** on a team's row |
| Saved views | A view saved with no team opens on all teams | Choose the team before saving a view meant for one team |

With [feature plans](/docs/features/entitlements/#feature_plan_entitlements-flag), a tab whose feature is missing from a team's plan leaves that team out, and the screen says so. When the plan of the organization, or of one of its teams, leaves usage analytics out, the organization total is refused (`403 entitlement_forbidden`). The screen says so and shows the first team whose plan includes usage analytics, by name. When no team's plan includes it, the screen says that instead and shows no figures.

**Teams and organizations.** A request counts for the organization it ran in:

- `team` selects a team's requests of the organization it is in now;
- `organization` selects what was recorded in that organization, by the teams it has now and by teams that have since moved away.

So when a team moves, its earlier spend stays in the former organization's totals and never enters the new one's; the readers on each side are listed in [when a team moves](/docs/features/organizations/#when-a-team-moves). The by-team ranking of a view with no team or organization filter (a global administrator's) adds a team up across the organizations it has been in.

## How to read the numbers

- **Buckets:** hourly up to 7 days, daily beyond that, in UTC, displayed in the browser's time zone.
- **Not measured ≠ zero.** Latency and price that were not measured appear as missing; unknown cost never becomes zero.
- **Tokens:** only those reported by the provider. Token sums cover every call, helper calls and fallback attempts included.
- **Token coverage** is the share of those calls that reported at least one counter: `token_reports` divided by `calls`, shown as "43 of 46 calls". It is at most 100%. It is not divided by **Requests**, which counts each client request once and leaves helper calls and fallback attempts out: [how requests are counted](/docs/features/evaluation-tracing/#how-requests-are-counted).
- **Top 20:** each dimension shows the 20 groups with the most events; a notice indicates when there is a cutoff. Search and sorting on screen act only on those 20.
- **Narrow screens:** below 600 px each group of the breakdown is a card with every metric labelled; between that and a wide screen the group column stays in place while the metrics scroll sideways, with a hint under the table.
- **P95** is calculated from the events; it is not TTFT or the gateway's isolated overhead.
- **Principal** is the application that owns the key, not a console person.
- **Retention:** if a [retention policy](/docs/features/metadata-retention/) deleted old events, Analytics says so, instead of showing an empty period as "no traffic".

The charts have values accessible by pointer and keyboard, and wide tables scroll internally on phones.

## Coverage per stage

Analytics reads persisted usage events, so a request refused before its event was written (no credential, a quota refusal, a provider failure before any answer) is not in it. With the operator flag `stage_denominators` (off by default; requires `usage_analytics` and PostgreSQL), the gateway also counts every model call at each stage it reaches.

A model call is a `POST` to a `/v1` or `/v1beta` inference route, or the realtime upgrade. It is not the file, batch, vector store, container, fine-tuning, video job, stored-response lifecycle, conversation, evaluation, passthrough or model-list routes, the console, health or internal calls.

### `stage_denominators` flag

| Field | Value |
| --- | --- |
| What it does | Counts inference requests at each stage, refusals before persistence included |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | One in-memory atomic add per stage reached, flushed to PostgreSQL every 15 seconds; **Coverage per stage** on **Usage** and `GET /api/v1/admin/analytics/stages` |
| When off | Counting stops at once; stored minutes are kept for their 90 days |
| Requires | `usage_analytics` and PostgreSQL; operator control |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/stage_denominators` when `feature_management` is on |

### Stages counted

| Stage | Counted when |
| --- | --- |
| `received` | The request reached the gateway |
| `authenticated` | Its credential identified a key |
| `admitted` | Every admission check passed and a provider send started, or the cache answered |
| `responded` | An admitted request answered 2xx |
| `persisted` | Its usage event was written |
| `valued` | That event carries a priced [valuation](/docs/features/usage-valuation/) |
| `reconciled` | Its [budget reservation](/docs/features/budgets-and-tpm/#how-the-reservation-works) settled from a proven measurement |

- **Cost on the request path:** one atomic add in memory per stage reached; no database write. Each replica adds its counts to the current minute in PostgreSQL every 15 seconds (`gateway_stage_counts`), and once more on shutdown; a failed write keeps the counts for the next flush. A count lands in the minute it was flushed, so the latest minute is still filling. Minutes are kept 90 days. The overhead is within noise (measured below).
- **Where:** the **Usage** page shows **Coverage per stage · last 24 hours** with each stage's count and its share of `received`. `GET /api/v1/admin/analytics/stages?from=&to=` (RFC 3339, whole minutes, at most 31 days; default the last 24 hours) answers the same with `analytics:read`.
- **Scope:** the counts are installation-wide, across every replica and team; a team-scoped role cannot read them (`403`), and they carry no team, key or model.
- **Accuracy:** a replica that crashes loses at most the counts of its last 15 seconds; turning the flag off stops counting at once. A request still running when a flush happens is counted at its later stages in a later minute. A flush whose write committed but whose answer timed out is added again on the next flush (at least once). `reconciled` is the gateway's settlement decision; a background response (settled later, from its terminal response) is not counted there.

Measured with `gwbench -mock` (same binary, flag off and on, alternating rounds, three rounds each), the difference is within noise:

| Concurrency | Median p50, flag off | Median p50, flag on | Throughput |
| --- | --- | --- | --- |
| 1 | 2.96 ms | 2.98 ms | — |
| 16 | 9.26 ms | 9.17 ms | About 1,700 requests/s both |

## Any grouping: the structured query

The screens show fixed breakdowns. For any other combination (cost per team per model per hour, 429s per key, provider and error code, blocks per guardrail and team), `GET /api/v1/admin/analytics/query` groups the same events, under the same permission, flag and team scope:

- by up to five dimensions (its `organization` dimension and filter are the organization a request ran in);
- with an optional `minute`, `hour`, `day`, `week` or `month` bucket in a time zone;
- with chosen metrics, exact filters, an order and a row limit.

m7 ai uses it to answer questions in plain language. Parameters, examples and limits: [m7 ai](/docs/features/ask-ai/#the-structured-usage-query).

With [`evaluation_metrics`](/docs/features/evaluation-metrics/#evaluation-results-in-the-analytics-query) the same endpoint also answers over evaluation results: metrics such as `pass_rate`, `mean_score`, `feedback_count` and `judge_cost_usd`, dimensions such as `evaluation`, `assessment` and `evaluation_value`, joined with the dimensions of the judged request. The **Quality** tab of this screen is built on it, and the tab and range of the screen are kept in the address (`#/analytics?tab=Quality&range=7d`).

## Tool calls

**Usage → Tools** answers "which tools do my agents call, how often do they fail and how long do they take". Turn it on with:

```yaml
features:
  span_store: true
  trace_explorer: true
  tool_call_analytics: true
```

### `tool_call_analytics` flag

| Field | Value |
| --- | --- |
| What it does | **Usage → Tools** and `GET /api/v1/admin/traces/tools`: per tool, the calls, errors, success and error rate and average latency, with calls over time |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The tab reads the tool spans the span store already keeps, on either span engine, within the reader's teams |
| When off | The **Tools** tab is not shown |
| Requires | `trace_explorer` (which needs `span_store` and `ui`). Tenant read: with plan entitlements, the team's plan must include it |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/tool_call_analytics` when `feature_management` is on |

### What counts as a tool call

The tab reads the tool spans the [span store](/docs/features/traces/) already keeps:

- an MCP tool the gateway ran for a request (`execute_tool <tool>`, with its MCP server, status and duration);
- a tool a client reported running (`client tool`: its name is conversation structure and stays in the span's attributes, so these are one row).

An MCP listing (`MCP operation`) and an MCP Apps resource operation (`resources/list`, `resources/read`) are tool spans but not tool calls, and are left out. It shows, for the Usage screen's range and team:

- **Tiles:** tool calls and how many tools, the average latency of the calls with a duration (a client-reported tool has none), the success rate (calls whose span is not an error) and the failed calls with the error rate.
- **Tool performance:** one row per tool and server, most called first: calls (failed in brackets), success rate, error rate and average latency. A tool name opens the Traces screen on that tool's spans of the range.
- **Tool usage over time:** calls per hour (ranges up to 48 hours) or per day, the failed part stacked on top; an empty bucket is a gap.

### The tools API

The same figures come from `GET /api/v1/admin/traces/tools`, with `logs:read`:

| Parameter | Default | Meaning |
| --- | --- | --- |
| `from`, `to` | The last 24 hours | RFC 3339, up to 92 days apart |
| `q` | none | Optional, in the [query language](/docs/features/query-language/) (spans scope, for example `team:payments` or `status:error`) |

It answers:

| Member | Contents |
| --- | --- |
| `totals` | `calls`, `errors`, `success_rate`, `error_rate`, `avg_latency_ms`, `tools` |
| `tools` | Each with `tool`, `name`, `server`, `calls`, `errors`, `success_rate`, `error_rate`, `avg_latency_ms`, `timed_calls` |
| `series` | The 8 most called tools and `(other tools)` with `folded: true`, each with `points` of `at`, `calls` and `errors` at `step_seconds` |
| `read_store` | `database` or `analytics_store` |
| `truncated` | The range held more than 5,000 tool and step cells: narrow it. The rows and totals are read over the whole range apart from the series, so they stay exact up to 5,000 tools |

Rates are fractions rounded to four decimals, latency in milliseconds to one decimal. It reads your teams only, of each what it recorded in its current organization, from the span engine the Traces screen reads.

## Limits

- Window of up to 90 days, 5 s per query and top 20 per dimension.
- The panels are separate queries: under continuous writes, they may not reflect exactly the same instant.
- Events are recorded best effort: failures before authentication and events lost to a database outage do not appear (count them with [coverage per stage](#coverage-per-stage)). For guaranteed recording, see [durable receipts](/docs/features/durable-usage/).
- It is not a financial ledger.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/analytics/rollups` | Daily usage aggregates, rebuilt every five minutes for today and yesterday (`analytics_rollups`), for `team` or for an `organization`, which takes the same values and refusals as on `GET /api/v1/admin/analytics`. A rollup row is kept per organization the requests ran in; a day not built yet, or waiting for the one-time rebuild after an upgrade, is listed in `missing_days` |
| `POST /api/v1/admin/analytics/rollups/rebuild` | Rebuilds whole UTC days from the stored events, for late events or after a retention deletion. `204`: every day of the range was rebuilt by the call. `202` with `{"queued": true, "from": "…", "to": "…", "days": N}`: `N` days were left to the background rebuild, because a day is too large for one statement and is built in slices, or because the range did not fit the two minutes of the call. Nothing else is needed: each queued day keeps its earlier rollup until its rebuild is done, and `built_at` of the listing moves when it is. `400`: a range that is not 1 to 90 whole days. `503`: the rebuild failed and nothing was queued |

## See also

- [Logs, traces and metrics](/docs/features/observability/).
- [Valuation](/docs/features/usage-valuation/) and [usage tags](/docs/features/usage-tags/).
- [m7 ai](/docs/features/ask-ai/) and the structured usage query.
