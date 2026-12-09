---
title: "A trace explorer and request replay"
description: "A Traces screen over the stored spans, a detail with tree, waterfall and agent graph, the configuration that served each request, and replay."
date: 2026-12-04
author: team
category: article
tags: [observability, feature-flags]
docs:
  - title: Trace explorer
    href: /docs/features/trace-explorer/
  - title: Configuration at the time
    href: /docs/features/trace-explorer/#configuration-at-the-time
  - title: Replay a request
    href: /docs/features/trace-explorer/#replay-a-request
  - title: Trace explorer reads on both engines
    href: /docs/performance/trace-explorer/
  - title: Traces and the span store
    href: /docs/features/traces/
draft: false
---

Once the gateway [stores its own spans](https://m7gtw.com/docs/features/traces/), the `trace_explorer` flag adds a **Traces** screen under **Observability**: a list of traces and spans over one query bar, and a detail page for each trace.

## Turn it on

```yaml
features:
  usage_analytics: true
  span_store: true
  trace_explorer: true
```

Every role with `logs:read` sees the screen. A team role reads only its teams' traces; the team filter runs in the query, before any count or page, and a field a reader may not see cannot be used as a filter.

## The list

The query bar takes terms such as:

```text
status:error model:chat* duration>2s
```

Around it sit a facet rail, a time range, a count-over-time strip, and a chart with a choice of metric (count, errors, mean duration, tokens, cost) and breakdown (status, origin, team, model). A selection or the whole query exports as CSV, JSON or JSONL, and rows can be added in bulk to a dataset or a review queue.

## The detail

A trace opens in three views: a tree that carries errors up to the ancestors, a time-ruled waterfall, and an agent graph with one box per agent. Each span has the tabs Span, Evaluations, Feedback, Logs and Annotations. The Logs tab lists the gateway's own records of the span: the request log row, charge lines, the quota reservation, guardrail outcomes and audit entries. The drawer names the trace type (single request, request chain, agent run, judge trace or application trace).

Captured input and output appear through the content permissions, with images and audio inline for readers who hold `content_media:read`.

## Configuration at the time

Every request span carries `config_fingerprint`, `config_version` and the `policy_revisions` of the team policy, model and provider it read. The Span tab compares them with the configuration in force now and says whether each policy changed; a reader with `config:read` also sees the names of the sections that differ. The gateway keeps names and hashes only, never a value. The fingerprint is computed once per configuration load, not per request. Two requests on either side of a change show different fingerprints, which tells a repointed model apart from a slow provider.

## Replay

With `request_replay`, an operator sends a captured request again as a new request:

```text
POST /api/v1/admin/requests/{id}/replay
```

The replay runs under the operator's own identity and limits in the request's team, never the original caller's key. It is recorded with origin `replay` and a link both ways on the two traces, and both the content read and the replay are audited. It covers Chat Completions, Messages and Responses. When there is no captured sent view, it is refused with `409 content_not_captured` or `409 content_not_replayable`; the gateway never replays invented input.

## Which engine

Both span engines serve the explorer. The [measured reads](https://m7gtw.com/docs/performance/trace-explorer/) record 1 to 5 ms for a page of traces on PostgreSQL at a million traces and 15 to 60 ms on the analytics store; the facet counts take 20 to 100 ms on the analytics store whatever the range.

`trace_explorer` is off by default, is a Community flag and requires `span_store`. `request_replay` is off by default, is an Enterprise flag and requires `content_capture`, `span_store` and `evaluation_tracing`, plus the permissions `requests:replay` and `content_sent:read` of the request's team.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
