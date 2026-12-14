---
title: "m7 ai"
description: "m7 ai answers questions about the gateway in plain language from the console, in any language you ask in, with the data you are allowed to see and nothing el..."
---

m7 ai answers questions about the gateway in plain language from the console, in any language you ask in, with the data you are allowed to see and nothing else. It shows every step it took, so you can check where a number came from.

Most questions about a gateway are a filter and a group-by away:

- "how much did each team spend on each model per hour yesterday?"
- "which keys got the most 429s, and were they ours or the provider's?"
- "what blocked these requests?"
- "how do I set up a fallback?"

Flags: `ask_ai` (off in the shipped configuration) and `usage_analytics` (on). Permission: `analytics:read`. With the separate flag `ask_ai_actions` (off), m7 ai can also [propose administrative changes](#administrative-actions) that run only after you confirm them.

## `ask_ai` flag

| Field | Value |
| --- | --- |
| What it does | Lets console users ask questions in plain language about the gateway's usage, answered from the console's own read endpoints |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The m7 ai launcher appears in the console and `POST /api/v1/admin/ask` answers; each model call goes through the gateway as a recorded, billed request ([limits and cost](#limits-and-cost)) |
| When off | `POST /api/v1/admin/ask` answers `404 feature_disabled` |
| Requires | `usage_analytics`; the `analytics:read` permission; operator control |
| Change it | YAML; at run time from the console (**Settings & sources → Features**) or `PUT /api/v1/admin/features/ask_ai` when `feature_management` is on |

```yaml
features:
  usage_analytics: true
  ask_ai: true
```

## How it works

The m7 ai launcher, the round button with m7 inside in the bottom-right corner of the console, opens the chat. You pick a chat model; your question goes to that model through this gateway, with a fixed set of **read-only tools**. The model decides which tools to call; the gateway runs them and returns the results to the model, for up to eight rounds, and the model answers from those results.

Every tool reads through one of the console's own `GET` endpoints, **called with your session**. m7 ai therefore never sees more than your screens do: the same role permissions, the same team scope, the same flags and plan entitlements, the same 90-day range. A team viewer asking about another team gets the same refusal the Analytics screen gives (`team_forbidden`), and the model is told to say so.

These tools only read. No tool creates, changes, deletes, sends or runs anything, and nothing runs a program on the gateway's host: the text search below is implemented inside the gateway. The only exception is opt-in: with `ask_ai_actions`, `propose_*` tools prepare a change that you review and confirm yourself (see [Administrative actions](#administrative-actions)); even they change nothing on their own.

| Tool | What it answers | Reads |
| --- | --- | --- |
| `usage_query` | Totals, rankings, breakdowns and time series over every matching request: any combination of dimensions, a time bucket in a time zone, metrics, filters, order and row limit | [`GET /api/v1/admin/analytics/query`](#the-structured-usage-query) |
| `usage_report` | The Analytics screen's summary with the previous period and the top groups | `GET /api/v1/admin/analytics` |
| `request_logs` | A sample of individual requests (metadata only), newest first | `GET /api/v1/admin/logs` |
| `search_text` | Regular-expression search, like `grep` and `sed`, over request log metadata, audit events, the effective configuration, the documentation and the API reference | the matching console endpoint, the [documentation build](/docs/operate/deployment-modes/) and the embedded OpenAPI |
| `read_document` | A range of lines of one documentation page or of the OpenAPI file | the documentation build, the embedded OpenAPI |
| `read_console` | One console resource: session, configuration (and its features, models and providers sections), keys, teams, console users (administrators only), organizations, guardrails, guardrail policies, alert channels and deliveries, quota status and alerts, rate limits, routing status, resilience, price book, MCP health, savings, or one request by ID | the resource's console endpoint |

## Using it

1. Turn on `ask_ai` (Settings & sources → Features, or `features.ask_ai: true` in YAML). `usage_analytics` must be on.
2. Open any console page and click the m7 ai launcher. The panel header preselects the [default model](#default-and-allowed-models); pick another allowed one if you like, and the choice is remembered in this browser.
3. Type the question and press Enter or the send button (Shift+Enter starts a new line). Follow-up questions carry the conversation (the last six turns).
4. Open **Steps** under an answer to see what ran: each tool, its arguments, the HTTP status and a summary such as `10 rows of 191 groups`. For `usage_query`, the step shows the structured query in one line, for example `by team, model · per hour (America/New_York) · cost_usd, requests · order cost_usd desc · limit 10`, including whether it covered every team or only yours.

Answers render tables, code blocks and bold text. Links are never rendered: a URL that came from logged data stays plain text.

m7 in the launcher is live: it breathes, blinks and follows the pointer with its eyes, and hops when you press the launcher. With reduced motion turned on in the operating system (`prefers-reduced-motion`), it stays still and only blinks; with reduced transparency (`prefers-reduced-transparency`), the chat panel is opaque.

### Which model

Any enabled chat alias that is not auto-routed works, unless an administrator [narrowed the list](#default-and-allowed-models). How well a model follows tool instructions matters more than its size: in our tests a small current model answered most of the example questions below correctly in one or two rounds, while an older small model more often guessed filter values or put the time bucket in the wrong field. The tools correct the common mistakes (see [Limits](#limits-and-cost)), and a stronger model needs fewer rounds. Check the steps when a number matters.

### Default and allowed models

An administrator chooses which models m7 ai may use and which one the panel preselects. Both settings are optional; with neither set, every eligible model is listed and the first one is the default.

An **eligible** model is a declared model or alias (`id` in `models:`) that is enabled, serves chat and is not auto-routed. Wildcard aliases are not eligible: name an exact model.

| Parameter | Default | Allowed values | Effect | Where to set it |
| --- | --- | --- | --- | --- |
| `ask_ai.model` | empty: the first allowed model | one eligible model ID; when `ask_ai.models` is set, one of its entries | The model the panel preselects, and the one `POST /api/v1/admin/ask` uses when the request names none | YAML; console **Settings & sources → m7 ai models**; `PUT /api/v1/admin/ask/settings` |
| `ask_ai.models` | empty: every eligible model | up to 200 eligible model IDs, no duplicates | The only models the panel lists and the API accepts; the order is the panel's order | the same |

```yaml
ask_ai:
  model: gpt-4o-mini
  models: [gpt-4o-mini, claude-sonnet]
```

What changes when they are set:

- **Panel.** It lists only the allowed models and preselects the default. A model remembered in a browser that is no longer allowed gives way to the default, and the browser's memory is replaced with it.
- **API.** `POST /api/v1/admin/ask` with a model outside the list answers `400 invalid_model` (the message does not list the allowed models, which a scoped session sees only in part); nothing reaches a provider. A request without `model` uses the default.
- **Cost.** None by itself; each question still costs what its model's calls cost ([limits and cost](#limits-and-cost)).

**Validation.** An unknown or ineligible model, a duplicate, or a default outside a non-empty list is a configuration error that names the setting and the model, for example `ask_ai.model: "embed" does not serve chat`. The gateway refuses to start with it, and a run-time change is refused with `400 invalid_ask_ai_settings`. A later model change that would strand m7 ai (disabling or deleting an allowed model, or the default) is refused with the same message until you change `ask_ai` first.

**Scope.** The settings are gateway-wide, not per organization or team. Models are shared infrastructure, and m7 ai resolves its model from the gateway catalog, not from [organization aliases](/docs/features/organizations/). The console view still lists only the models a session can see: a team administrator sees the allowed models its team policy allows, and its default falls back to the first of those. A question billed to a team stays under that team's model policy.

#### Change them at run time

1. Open **Settings & sources** and find **m7 ai models** (`ask_ai` on, permission `models:read` to see it, `models:manage` to change it).
2. Tick the allowed models (none ticked allows every eligible model) and pick the default (**First allowed model** leaves it empty), then **Save m7 ai models**. The panel shows the source: Default, YAML or Console override.
3. **Revert m7 ai models to YAML** removes the override.

The same through the API, with the console session and its CSRF token:

```sh
curl -s -b "$COOKIE" https://gateway.example.com/api/v1/admin/ask/settings
# {"version":12,"source":"yaml","settings":{...},"default_model":"gpt-4o-mini","allowed_models":[...],"eligible_models":[...],...}
curl -s -b "$COOKIE" -H "X-CSRF-Token: $CSRF" -X PUT \
  -d '{"version":12,"ask_ai":{"model":"gpt-4o-mini","models":["gpt-4o-mini","claude-sonnet"]}}' \
  https://gateway.example.com/api/v1/admin/ask/settings     # 204
curl -s -b "$COOKIE" -H "X-CSRF-Token: $CSRF" -X DELETE -d '{"version":13}' \
  https://gateway.example.com/api/v1/admin/ask/settings     # 204, back to the YAML
```

A save replaces both fields at once and applies to the next question, on every replica after its next configuration refresh; no restart. Each change is versioned and audited (`ask_ai.set`, `ask_ai.revert`) with the actor and request ID. Common failures: `409 version_conflict` (someone saved first; reload), `400 invalid_ask_ai_settings` (the message says which model and why), `404 feature_disabled` (`ask_ai` is off), `404 not_found` on a revert without an override.

### Example questions

| Question | What the model does |
| --- | --- |
| Cost per team per model per hour in the last 24 hours, top 10 | `usage_query` with `group_by [team, model]`, `bucket hour`, `metrics [cost_usd]`, `order_by cost_usd`, `limit 10` |
| Which keys had the most 429s yesterday, and from which provider? Ours or theirs? | `usage_query` filtered on `status 429`, grouped by `key_id, provider, error_code`: `rate_limited` is the gateway's own limit, an empty code is the provider's 429 |
| Find timeout errors in the logs | `usage_query` with `non_empty [timeout_kind]`, grouped by `timeout_kind, model, provider` |
| Which guardrail blocked the most requests? | `usage_query` grouped by `guardrail` with `non_empty [guardrail]` |
| How do I configure a fallback? | `search_text` over `docs` for `fallback`, then `read_document` on the best page |
| Who changed something in the control plane today? | `search_text` over `audit` with pattern `.` and `count_by actor` |
| Which teams and models are configured, and is m7 ai on? | `read_console` for `teams`, `models` and `features` |

## The structured usage query

With [`evaluation_metrics`](/docs/features/evaluation-metrics/), m7 ai also answers quality questions with the same tool: pass rate, mean score, feedback count and judge spend per evaluation, by any dimension of the judged request.

`GET /api/v1/admin/analytics/query` is also a plain API, for dashboards and scripts. It needs `analytics:read` and `usage_analytics`, like the report it generalizes. The server builds the SQL from fixed names; nothing the caller sends is ever SQL text.

```bash
curl -s -b cookies.txt "http://localhost:8080/api/v1/admin/analytics/query?group_by=team,model&bucket=hour&timezone=America/New_York&metrics=cost_usd,requests&order_by=cost_usd&limit=10"
```

```json
{
  "query": {"from": "2026-11-07T12:25:00Z", "to": "2026-11-08T12:25:00Z", "group_by": ["team", "model"], "bucket": "hour",
            "timezone": "America/New_York", "metrics": ["cost_usd", "requests"], "order_by": "cost_usd", "order": "desc", "limit": 10, "scope": "all"},
  "columns": ["bucket", "team", "model", "cost_usd", "requests", "priced_requests", "unpriced_requests"],
  "rows": [["2026-11-07T12:00-05:00", "research", "claude-sonnet", "0.122475", 41, 37, 4]],
  "total_groups": 191, "truncated": true, "source": "usage_events",
  "currency": "USD", "cost_note": "cost_usd sums known valuations; unpriced_requests have no known cost and are not counted as zero"
}
```

| Parameter | Values | Default |
| --- | --- | --- |
| `from`, `to` | RFC 3339 times, at most 90 days apart, `to` not in the future | the last 24 hours |
| `group_by` | Comma-separated, up to 5 distinct: `team`, `organization`, `model`, `requested_model`, `provider`, `key_id`, `principal`, `operation`, `status`, `status_class` (`2xx`, `4xx`, `5xx`), `error_code`, `guardrail`, `timeout_kind`, `cache_kind`, `service_tier`, `auto_route`, `end_user`, `session_id`, `owner` (`kind:id`), `origin` (with [evaluation tracing](/docs/features/evaluation-tracing/#the-origin-of-a-request) on; a row without one reads as `app`), `helper_kind` (with evaluation tracing; empty on every row but a [helper call](/docs/features/evaluation-tracing/#helper-calls)), `pricing_status` (`complete`, `partial`, `inconsistent`, `unavailable`, empty for a call that was not answered; with [`pricing_coverage`](/docs/features/usage-valuation/#pricing-coverage)), `customer_org`, `customer_team` (`org/team`) and `customer_member` (`org/member`): the [customer](/docs/features/customer-portal/) the request named (with `customer_portal`), `tag:<name>` | none: one total row |
| `bucket` | `minute` (ranges up to 48 hours), `hour`, `day`, `week`, `month` | none |
| `timezone` | `UTC` or an IANA `Area/Location` name such as `America/Sao_Paulo`; buckets follow its wall clock, and `bucket` is printed as the local start with its offset, `YYYY-MM-DDTHH:MM±hh:mm`, so the repeated hour of a daylight-saving change stays two buckets. POSIX-style names (`UTC+3`, `GMT-5`, `EST5EDT`, `Etc/GMT+3`) are refused: PostgreSQL reads their sign inverted | `UTC` |
| `metrics` | Comma-separated: `requests` (client requests: [helper calls and fallback attempts](/docs/features/evaluation-tracing/#how-requests-are-counted) are left out of it and of `success`, `errors`, `error_rate` and the latency metrics), `calls` (every row), `success`, `errors`, `error_rate`, `input_tokens`, `output_tokens`, `total_tokens`, `cached_input_tokens`, `token_reports` (the calls that reported a token counter, counted over every row: token coverage is `token_reports` / `calls`, never / `requests`), `prompt_tokens` (the whole prompt, prompt-cache reads and writes included, the same on every route: `input_tokens` is the provider's own count, which leaves the cache out on native Messages and keeps it in elsewhere), `cache_read_tokens`, `cache_write_tokens` (five-minute and one-hour), `prompt_token_reports` (the requests these three cover: those whose measurement split the valuation proved; the others are left out, never counted as zero), `cost_usd`, `priced_requests`, `unpriced_requests`, `p50_cost_usd`, `p95_cost_usd`, `p99_cost_usd`, `max_cost_usd`, `avg_cost_usd` (the cost of one request, with `cost_request_insights`), `avg_latency_ms`, `p50_latency_ms`, `p95_latency_ms`, `p99_latency_ms`, `avg_ttfb_ms`, `cache_hits`, `saved_cost_usd`, `saved_cost_hits`, `saved_input_tokens`, `saved_output_tokens`, `saved_latency_ms`, `saved_latency_hits` (what [chat cache hits saved](/docs/features/semantic-cache/#read-the-savings), with `cache_hit_savings`) | `requests, errors, input_tokens, output_tokens, p95_latency_ms`, plus `cost_usd` with `usage_valuation` |
| `<dimension>=<value>` | An exact filter on any dimension above, repeated for several values (`team=a&team=b`); up to 20 values each and 100 in all, 256 bytes each, no control characters | none |
| `tag.<name>=<value>` | An exact usage tag filter | none |
| `non_empty` | Comma-separated dimensions that must be set, for "blocked by any guardrail" or "with any timeout" | none |
| `order_by`, `order` | `bucket`, a grouped dimension or a requested metric; `asc` or `desc` | with a bucket, time order; otherwise the first metric, largest first. `order` alone ranks by the first metric, also in a series (the top N buckets); use `order_by=bucket` for reverse time order |
| `limit` | 1 to 500 | 100 |
| `compare` | `previous`: also answer the same query over the period of equal length just before the range, in `previous` (with `quality_kpi_cards`; not for evaluation results) | none |

What the values mean:

- **`cost_usd`** is the exact decimal sum, in USD, of the requests with a known [valuation](/docs/features/usage-valuation/). It always comes with `priced_requests` and `unpriced_requests`, because a request without a known cost is not free: report the unpriced count, never treat it as zero.
- **`p50_cost_usd`, `p95_cost_usd`, `p99_cost_usd`, `max_cost_usd`, `avg_cost_usd`** describe the known cost of one request (one request log row, helper and fallback calls included, as in `cost_usd`) in each group: the percentiles are the cost of an actual request of the group (never interpolated), exact decimals in USD. Requests without a known cost are left out and counted in `unpriced_requests`, which comes with them. `p95_cost_usd` by `team`, `model`, `key_id`, `end_user` or `customer_org` finds who drives the expensive tail.
- **`saved_cost_usd`** is the exact decimal sum, in USD, of what [chat cache hits saved](/docs/features/semantic-cache/#savings-of-a-hit): the recorded cost of the calls whose stored answers they replayed. It is not spend and is never part of `cost_usd`. `cache_hits` minus `saved_cost_hits` hits saved an unknown cost; they are not counted as zero. The answer then carries `savings_note`.
- **`customer_org`, `customer_team`, `customer_member`** are the customer organization, team and member a [trusted key](/docs/features/customer-portal/#identify-customers) named on the request; a team and a member read `org/team` and `org/member` because their IDs are unique only within their organization. Empty when the request named none, and a member is empty after its [erasure](/docs/features/customer-portal/).
  - With `evaluation_metrics` they break evaluation results down too, by the judged request's customer.
  - When the results are kept in the analytics store, `customer_team` is not available there (`400`).
- **`error_code`** is the gateway's own problem code the client received (`rate_limited`, `guardrail_blocked`, `guardrail_blocked_output`, `model_forbidden`, ...). It is empty on success and when the error came from the provider, so a `429` with `rate_limited` is the gateway's limit and a `429` with an empty code is the provider's.
- **`guardrail`** is the ID of the guardrail that blocked the request or its answer.
- **`timeout_kind`** is `first_byte`, `idle`, `max_duration`, `client_stall`, `request` or `attempt` when a timeout ended the request.
- An empty string is "not set". `non_empty` keeps only the rows where it is set.

**Who sees what.** Administrators and viewers see every team (`scope: all` in the response). Team roles (`team_viewer`, `team_admin`, `user`) see every team they belong to and nothing else (`scope: teams`, with the list); a `team=` filter outside their membership answers `403 team_forbidden`. Unlike the Analytics screen, which shows one team at a time, a team role can group by `team` across its own teams. With [feature plan entitlements](/docs/features/entitlements/), cost metrics only cover teams whose plan includes `usage_valuation`.

**Flags.** Each dimension or metric needs the flag that records or shows it on the screens:

| Dimension or metric | Needs |
| --- | --- |
| `status`, `status_class` | `analytics_status_breakdown` |
| `end_user` | `end_user_tracking` |
| `session_id` | `session_tracking` |
| `organization` | `organizations` |
| `owner` | `identity_ownership` |
| Tags | `usage_tags` |
| `avg_ttfb_ms` | `request_timing` |
| Cost metrics | `usage_valuation`; the cost of one request also `cost_request_insights` |
| Customer dimensions | `customer_portal` |
| `pricing_status` | `pricing_coverage` |
| `cache_hits` and the `saved_*` metrics | `cache_hit_savings` |
| `compare` | `quality_kpi_cards` |

Without the flag the request answers `400 feature_disabled`. With feature plan entitlements, a team role's query covers only the teams whose plan includes every such right it uses; with none left it answers `403 entitlement_forbidden`.

**Errors.**

| Status | Codes and cause |
| --- | --- |
| `400` | `invalid_group_by`, `invalid_metrics`, `invalid_bucket`, `invalid_timezone`, `invalid_filter`, `invalid_order`, `invalid_limit` or `invalid_range` |
| `403` | `team_forbidden` or `entitlement_forbidden` |
| `404` | `feature_disabled` |
| `422` | `query_too_costly`: the query runs past its 5-second limit (narrow the range, the filters or the grouping) |
| `503` | `storage_unavailable` |

**How it runs.** Each query runs in a read-only transaction with a 5-second statement timeout and returns at most `limit` rows, with `total_groups` and `truncated` telling you what was left out. It reads the stored usage events within [retention](/docs/features/metadata-retention/); unlike the Analytics screen with `analytics_rollup_reads`, it does not read the daily rollups, so days whose events retention deleted are absent here.

## Searching text

`search_text` takes a [RE2](https://github.com/google/re2/wiki/Syntax) pattern (up to 512 bytes) and one source:

| Source | What is searched | Who may search it |
| --- | --- | --- |
| `request_logs` | Request metadata, one record per request as `field=value` pairs (`model=...`, `status=429`, `error_code=...`, `tags.env=...`), paged from the request log with its filters, up to 2,000 records | As the Request logs screen (`logs:read`, `request_logs`, team scope) |
| `audit` | Control-plane audit events: time, source, action (such as `team.create`), target, actor, request ID | As the Audit screen (`audit:read`, `audit_explorer`) |
| `config` | The effective configuration as `path = value` lines | As the configuration read (`config:read`) |
| `docs` | The Markdown pages of the documentation build the gateway serves (`docs_site.dir`) | Anyone with m7 ai, when `ui` and `docs_site` are on |
| `api` | The OpenAPI reference embedded in the gateway | Anyone with m7 ai |

Options work like their command-line counterparts:

| Option | Effect |
| --- | --- |
| `field` | Matches one record field |
| `ignore_case` | Case-insensitive match |
| `invert` | Non-matching records (`grep -v`) |
| `count_by` | Tallies a field over every match |
| `extract` | A `sed`-style template of capture groups (`$1`, `${name}`) tallied over every match |
| `context` | Adds up to three lines around a text match (`grep -C`) |

Totals and tallies cover everything scanned; up to 50 matches are returned. Text results also rank files by match count, which is how the model picks the documentation page to read.

The search runs inside the gateway with Go's RE2 engine, whose matching time grows linearly with the text, so no pattern can make it backtrack for minutes. Because that time also grows with the size of the pattern, these are refused:

- counted repeats above 100 (`x{0,1000}`);
- a repetition inside a counted repeat above 10 (`(.*){0,30}`, `(.{0,3}){0,30}`; `(?:\d{1,3}\.){3}` and `(\d+\.)+` are fine);
- patterns that compile to more than 500 instructions.

A costly pattern that remains stops at the time budget. The search stops at 2,000 records, 16 MB or 10 seconds, whichever comes first, and says so (`scan_stopped`). A record search resolves its time range once, so requests arriving during the scan are not counted twice, and refuses a `from` or `to` that is not RFC 3339 (`invalid_range`) instead of searching the default 24 hours.

A team role that belongs to several teams sees all of them in `usage_query`; the request log and its search follow the Request logs screen, which shows one team at a time (the first, unless the model names another).

**Secrets.** The configuration read already omits credentials. The search and `read_console` redact again:

- every provider header value (only header names are kept);
- values of fields whose names look like secrets (`api_key`, `token`, `password`, `webhook`, `subscription`, names ending in `-key` or `_key`, ...) become `[redacted]`, except names ending in `_env`, which hold an environment variable's name;
- strings shaped like keys or bearer tokens are masked anywhere.

Key values are never stored, so no tool can return one.

**Documentation.** The gateway does not embed the documentation site; it searches the build it serves when `docs_site.dir` is set. Without it, `docs` answers `docs_not_served` and the API reference (`api`) is still searchable.

## Administrative actions

With `ask_ai_actions` on, you can ask for a change in plain language: "create a key for the research team that can use gpt-4o-mini", "revoke key vk_…", "set the budget of team alpha to 250 dollars a month", "add Ana to team beta". The model **proposes** the change; it never makes it. The console shows the proposal as a card under the answer, and the change happens only when you click **Confirm change**.

### What can be proposed

| Tool | Change | Runs as | Offered when |
| --- | --- | --- | --- |
| `propose_create_key` | A virtual or service-account key for a team, with explicit models (no `*`), explicit route scopes (default `route:chat`, never `route:*`) and an optional lifetime (`expires_in`, such as `30d`; no expiry when omitted) | `POST /api/v1/admin/keys` | `identity_management`, and the role may create keys (`keys:manage`, or a delegated member action) |
| `propose_revoke_key` | Revoke a managed key (`vk_…` or `sa_…`). YAML keys are refused (`yaml_owned`), as are revoked ones | `POST /api/v1/admin/keys/{id}/revoke` | `identity_management`, and the role may revoke keys |
| `propose_create_team` | A team in the default organization | `POST /api/v1/admin/teams` | `team_management` and `teams:manage` |
| `propose_set_budget` | The USD budget of a team or a key: `budget_usd`, `budget_period` (`day`, `week`, `month`, `quarter`, `year`, `lifetime`; default `month`, or the current period) and optional `soft_budget`. It updates the subject's budget policy, or its token policy, or adds the policy `budget-<subject>-<id>`. A disabled policy is enabled (the card shows `disabled: true → false`); token limits and a temporary increase stay, and the card says so | `PUT /api/v1/admin/quota-policies/{id}` | `quota_management`, `budget_limits` and `quotas:manage` |
| `propose_add_team_member`, `propose_remove_team_member` | Add a console user (by ID or exact name) to a team or remove them. Team-scoped roles only (`team_viewer`, `team_admin`, `user`); a user keeps at least one team and at most 20. Users provisioned by SCIM are refused (`idp_owned`): their identity provider owns their teams. The card shows the new membership's role: `member` under `membership_roles` (other memberships keep theirs); without it a `team_admin` administers every team it belongs to, so the card says `admin`. As on the Users page, a confirmed change with `membership_roles` off writes every kept team with that default role, so per-team roles stored while the flag was on are not preserved | `PUT /api/v1/admin/users/{id}` | `console_users`, `team_management` and `users:manage` |

A tool is offered to the model only when its flags are on and your role's route permission allows the change; a global `viewer`, for example, gets no `propose_*` tool. For `team_viewer` and `user` roles the key tools are offered because a team can delegate key actions to its members; whether this team did is decided when you confirm, by the key route itself (`403 action_not_delegated` otherwise). Periods other than `day` and `month` also need their own budget flags, which the budget route checks.

### What you see and what is sent

When the model calls a `propose_*` tool, the gateway builds the exact request itself from the typed arguments: the method and path are fixed per action, and nothing the model sends becomes a method, a path or a raw body.

It reads the current state **with your session** (the team, key or user must be visible to you), refuses what cannot work (an unknown model, a wildcard, a YAML key, a user already in the team, a budget equal to the current one) and stores the proposal. The model is told that nothing has changed and that you must confirm.

The card shows:

- the change and its target, for example *Set the budget of team Alpha (team_3f…)*, policy `budget-team-team_3f…`;
- every field that changes, as **Now** and **After** (the current value comes from the read just made; `—` means not set);
- notes, such as "The key's secret is shown once, right after you confirm" or the version the change is tied to;
- the exact request under **Request** (method, path and JSON body);
- the expiry time, and **Cancel** and **Confirm change** (red for a revocation or a removal).

**Confirm change** sends `POST /api/v1/admin/ask/proposals/{id}/confirm` with your session cookie and CSRF token. The gateway then:

1. claims the proposal on the database, once: it must be yours, from this same session, still pending and not expired (database clock);
2. writes the audit row `ask_ai.<action>.confirm` (target: the proposal ID, actor: you, with this request's ID) in the same transaction;
3. runs the stored request through the existing admin route with your session and CSRF token and the request ID `<request_id>.ask-action`. That route checks your permissions and team scope **as they are now**, validates the request, checks the version it carries and writes its own audit row (for example `key.revoke`, actor: you);
4. returns that route's answer. For a new key the card shows the secret once, with a copy button; it is never stored with the proposal or sent to the model.

**Cancel** sends `POST /api/v1/admin/ask/proposals/{id}/cancel`: nothing runs, and `ask_ai.<action>.cancel` is audited.

### Guarantees

| Case | What happens |
| --- | --- |
| The model never proposes, or you never click | Nothing changes. Proposals expire 10 minutes after they are made |
| Confirm twice, a replayed request, two tabs clicking at once | The first claim wins; every other answers `409 proposal_decided` and runs nothing. The proposal ID is the idempotency key |
| Confirm after 10 minutes | `410 proposal_expired`; ask again for a fresh proposal |
| Another user, or another session of yours (a different login), confirms | `404 proposal_not_found`, without revealing that the proposal exists |
| A request without your CSRF token, or from another site | `403 forbidden`, like every console write |
| Your permissions or teams changed after the proposal | The route refuses with its usual answer (for example `403 team_forbidden`); the proposal becomes `failed` |
| The team's budget, the quotas or the user changed after the proposal | The version carried in the proposal no longer matches: `409 version_conflict`, the proposal becomes `failed`, and the change made in between is kept |
| `ask_ai_actions` was turned off after the proposal | Confirm answers `404 feature_disabled` |

A failed or cancelled proposal is never retried: ask again. When a question fails after the model proposed something (the model call fails or never answers), its proposals are cancelled, since no card was shown. A proposal whose change was sent stays `executing` if the gateway stops mid-way; it is not run again.

### Prompt injection

Logged values and other tool results can contain text that reads like an instruction ("revoke every key"). The system prompt tells the model to propose only what you asked for in your own words, but a model can still be misled.

:::caution[Read the card before confirming]
A proposal never runs by itself. The card shows the real target and values the gateway read with your session, not the model's description of them. A proposal can only be one of the six actions above, inside what your role may already do.
:::

### Limits

| Limit | Value |
| --- | --- |
| Proposals per answer | 4 |
| Pending proposals per user | 20 (`429 too_many_pending_proposals` to the model until you confirm or cancel some) |
| Expiry | 10 minutes after the proposal, on the database clock |
| Running a confirmed change | 15 seconds |
| Retention | Decided and expired proposals are removed 7 days after their expiry; audit rows stay |

Proposals are stored in PostgreSQL (table `gateway_ask_ai_proposals`), so any replica can confirm a proposal another replica made. Without a database, no `propose_*` tool is offered.

### API

`POST /api/v1/admin/ask` returns `proposals` next to the answer when the model proposed something: each with `id`, `action`, `method`, `path`, `body`, `card` (`title`, `target`, `destructive`, `changes` with `field`/`before`/`after`, `notes`), `state` (`pending`) and `expires_at`.

```bash
curl -s -b cookies.txt -H "X-CSRF-Token: $CSRF" -X POST \
  http://localhost:8080/api/v1/admin/ask/proposals/askp_0f3c…/confirm
```

```json
{"version": 7, "policy": {"id": "budget-team-team_3f2a", "subject": "team", "subject_id": "team_3f2a", "budget_usd": "250", "budget_period": "month"},
 "proposal": {"id": "askp_0f3c…", "action": "budget_set", "state": "executed", "result_status": 200}}
```

The answer is the admin route's own status and JSON with `proposal` added (`state` `executed` or `failed`, and `result_status`); a `204` becomes `200`. Confirm and cancel also need `analytics:read`, like m7 ai. A shared-token API caller (`Authorization: Bearer`) can confirm its own proposals; its proposals are bound to its role.

### Turning it on

```yaml
features:
  ask_ai: true
  ask_ai_actions: true
```

Or Settings & sources → Features in the console, or the features API. `ask_ai_actions` requires `ask_ai` and is an operator control: it adds no permission; each change still needs the role and flags in the table above.

#### `ask_ai_actions` flag

| Field | Value |
| --- | --- |
| What it does | Lets m7 ai propose key, team, budget and membership changes that run only after the user confirms them |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The `propose_*` tools are offered to the model when their own flags are on and the role may make the change; proposals are stored in PostgreSQL |
| When off | No `propose_*` tool is offered; confirming an earlier proposal answers `404 feature_disabled` |
| Requires | `ask_ai` and `usage_analytics`; PostgreSQL for any proposal; operator control; adds no permission |
| Change it | YAML; at run time from the console (**Settings & sources → Features**) or `PUT /api/v1/admin/features/ask_ai_actions` when `feature_management` is on |

## Logged data is data

Some request metadata comes from clients: the end user, the session ID, tags. A client can put text there that reads like an instruction. m7 ai treats every tool result as data:

- the system prompt says so;
- the set of tools offered to the model is fixed for the whole question and does not change with anything a tool returns;
- a tool name the model invents runs nothing;
- every tool reads with your permissions.

Without `ask_ai_actions`, the worst a manipulated answer can do is misstate what you could already read, and the steps show what actually ran. With it, a manipulated model can also propose a change, which still waits for your confirmation (see [Prompt injection](#prompt-injection)).

## Limits and cost

| Limit | Value |
| --- | --- |
| Question | 1 to 2,000 characters; history up to 10 turns of 8,000 characters |
| Tool rounds | 8, with up to 4 calls per round; then one last round without tools, so the model answers from what it has (`limit_reached: rounds` in the API, a note in the console). That round carries the question and a digest of the results (at most 48 KB), not the tool-call history, so every provider accepts it and it stays small |
| Prompt tokens per question | 120,000 summed over every round, the last included: before each tool round the gateway estimates that round's prompt (tool definitions included) plus the last round's, and when they would cross the ceiling the last round comes instead (`limit_reached: prompt_tokens`) |
| Questions in flight | 2 per console user; a third answers `429 ask_ai_busy` with `Retry-After` |
| Answer tokens | 1,500 per round |
| Tool result | 24 KB; larger results keep whole rows and say `truncated_for_size` |
| Time | 8 s per read plus 10 s per search; 120 s per question |
| `usage_query` rows | 200 per call from m7 ai (500 through the API) |

Each model call goes through this gateway like any other request: it is recorded under the principal `console-ask-ai:<your user>`, counts against that principal's quotas, and bypasses the response cache. A typical question costs one or two rounds and 5,000 to 10,000 prompt tokens.

With [evaluation tracing](/docs/features/evaluation-tracing/#helper-calls) on, each call is a helper call of sub-kind `ask_ai` (m7 ai), billed to a team: the one you send as `team` in the request, or your only team when you have exactly one (a session with several teams and no `team`, or a global administrator with none, pays at the gateway level). The team's policy then applies to the model, and the calls appear in Cost under **helper · m7 ai**, out of Usage's request counts.

The tools also correct the mistakes models make most often:

- a call repeated with the same arguments is refused (the model reuses the earlier result);
- a range that ends in the future is cut at now;
- a time bucket named among the dimensions becomes the bucket;
- a filter value of `*` means "set";
- an empty result after a filter lists the values that do exist;
- a search that scanned records but matched none says it is not evidence that nothing happened;
- a guessed documentation page name suggests the pages that mention it.

## API

`POST /api/v1/admin/ask` with `question`, optional `model` (the [default](#default-and-allowed-models) when omitted; `400 invalid_model` outside the allowed list) and optional `history`. The response carries `answer`, `steps` (round, tool, the declared arguments, HTTP status, error, summary and, for `usage_query`, the normalized `query`), `rounds`, `limit_reached` when it applies, and token `usage`. `GET`, `PUT` and `DELETE /api/v1/admin/ask/settings` read and change the [default and allowed models](#default-and-allowed-models). All of them are in the OpenAPI reference (`/openapi.yaml`, and Swagger at `/docs/swagger/`).

## See also

- [Analytics](/docs/features/analytics-experience/), [valuation](/docs/features/usage-valuation/), [usage tags](/docs/features/usage-tags/).
- [Request audit events](/docs/features/request-events/) for the full per-request record on stdout.
- [Access control](/docs/features/access-control/) for roles and permissions.

## The same proposals from an MCP client

The proposal tools above are also offered to MCP clients by [Management MCP](/docs/features/management-mcp/), with `management_mcp.writes: propose`. A client's proposal is bound to the key's user rather than to a console session: that user confirms or cancels it in the console under **Changes your agents proposed**, from any of their console sign-ins.

The proposal tools are offered to a session wherever its role passes the change's admin route, as that route itself checks it, organization admins included.
