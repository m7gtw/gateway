---
title: "One query language for traces, logs and rules"
description: "The same query filters the Traces screen, the request log, evaluator rules and alert rules, and a saved view keeps it for a person, a team or an organization."
date: 2026-12-04
author: team
category: article
tags: [observability, configuration, feature-flags]
docs:
  - title: The query language
    href: /docs/features/query-language/
  - title: Write a query
    href: /docs/features/query-language/#write-a-query
  - title: Saved views
    href: /docs/features/query-language/#saved-views
  - title: Search the captured text
    href: /docs/features/query-language/#search-the-captured-text
  - title: Query language read times
    href: /docs/performance/query-language/
draft: false
---

With `trace_query` on, one query language filters the **Traces** screen, the **request log**, the filter of an **evaluator rule** and an **alert rule**. A question written on one screen works on the others, and a saved view keeps it.

## Write a query

Terms side by side must all hold. `OR`, `NOT` (or a leading `-`), parentheses, lists and ranges do the rest:

```text
status:error model:(chat OR fast*) duration:[1s TO 5s]
fell_back:true -session:*
evaluation.any.assessment:fail cost>0.05
```

A trailing `*` is a prefix, and `field:*` means "has a value". Comparisons work on numbers, durations (`250ms`, `2s`, `1m`) and cost in US dollars. Time is never part of the query: every screen has its own time range.

Fields cover a request, a span and a trace, plus the gateway's own facts: fallback, canary arm, cache hit, each guardrail's outcome, team, key, prompt and its revision, provider, HTTP status and error code. Evaluation results and feedback are fields too (`evaluation.<name>.assessment`, `feedback.<name>.value`, `trace.failed_evaluations`).

A bare word or a quoted phrase searches the captured content. That search needs `content_capture`, is only for readers who hold `content_sent:read` of the team, reads at most the newest `trace_query.text_search_max_records` captured records of the time range (500 by default) and is audited.

## Limits a query cannot pass

A query is at most 4,096 bytes, 64 terms and 8 levels of nesting. One over a limit is refused before anything is read. A refusal says what is wrong and lists the fields you may use; it never shows a statement. Values reach the storage engine as bound values.

The list of fields depends on who asks:

```text
GET /api/v1/admin/query/fields?scope=logs
```

A field your rows do not show is neither listed nor accepted.

## Saved views

A saved view keeps what the screen shows: the query, scope, time range, lens, columns, sort and facets. It is private, a team's or an organization's, has a link, and can be your default or the shared default of a team or an organization.

A view holds no data. Opening one runs its query as you, so a shared view never shows anyone more than the screen would. Three permissions govern it: `saved_views:read`, `saved_views:save` and `saved_views:share`. A custom role can withhold them and never adds one.

Built-in views write ready-made questions into the bar: errors, slow, costly, fell back, guardrail flagged and failed evaluations on Traces.

## Settings

```yaml
features:
  request_logs: true
  trace_query: true
trace_query:
  text_search_max_records: 500
  saved_views_per_owner: 50
  saved_views_total: 10000
```

PostgreSQL and the analytics store answer the same rows for the same query, checked by a suite of over 200 queries; the [read times](https://m7gtw.com/docs/performance/query-language/) are recorded for each.

With the flag off, nothing changes: the Traces bar keeps its AND-only terms and the request log its form. `trace_query` is off by default, is a Community flag and requires `request_logs`; traces, spans and span fields also need `span_store`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
