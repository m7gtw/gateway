---
title: "Sessions, end users and agent usage"
description: "Three console pages group stored traces by conversation, by customer and by agent, with cost, errors, evaluation results and agent versions."
date: 2026-12-04
author: team
category: article
tags: [observability, agents]
docs:
  - title: Sessions and end users
    href: /docs/features/sessions-and-users/
  - title: Agent usage
    href: /docs/features/agent-usage/
  - title: Sessions and end users, measured on each span engine
    href: /docs/performance/sessions-and-users/
  - title: Traces and the span store
    href: /docs/features/traces/
draft: false
---

A trace shows one request. Product questions are usually about a conversation, a customer or an agent. Three pages now answer them from the spans the gateway already stores: **Traces → Sessions**, **Traces → Users** and **Observability → Agent usage**. None of them is a second store or a second ID.

## What your application sends

Send the same headers on every request of a conversation:

```text
POST /v1/chat/completions
Authorization: Bearer <key>
X-Gateway-Session-Id: support-4812
X-Gateway-End-User: customer-77
X-Gateway-Agent-Id: planner
X-Gateway-Agent-Version: 2026-11-26.1
```

Each value is 1 to 128 printable characters (64 are kept of a version). The end user is whatever your application says it is: the gateway does not authenticate it, and the console marks it client-declared.

## Sessions

The Sessions list shows the sessions active in a time range with their traces, requests, duration, cost, tokens, end user, agents and evaluation results, one column per session evaluator. A session opens as a transcript, one turn per trace. Readers who hold `content_sent:read` also see each turn's last user message and answer, and each turn shown is an audited read. From the page you can add the session to a review queue or evaluate it.

Session evaluators normally wait for an idle window. A key with `scores:write` can end the wait:

```text
POST /v1/sessions/support-4812/close
```

## End users

The Users list shows, per team, each end user's sessions, traces, traces in error, cost, tokens and evaluation results, with first and last seen. The figures equal the sum of the trace summaries of the range, and an erased end user leaves the list and the page as soon as the erasure completes.

On PostgreSQL the list reads an hourly rollup the span writer keeps. At a million traces, the first page of a 30-day range takes 76 ms at the median, down from 2,068 ms. The [performance page](https://m7gtw.com/docs/performance/sessions-and-users/) has the figures for both span engines.

## Agent usage

Agent usage lists each team's agents with usage over time, last seen, p95 latency, tokens, cost, spans and error rate, and names the most expensive and the slowest. An agent has versions: the one the client declares, or a fingerprint of its instructions, tool names and model. Two versions compare side by side, with links to their spans and sessions.

## Turn it on

```yaml
features:
  span_store: true
  trace_explorer: true
  session_tracking: true
  end_user_tracking: true
  agent_sessions: true
  session_explorer: true   # Traces -> Sessions
  end_user_pages: true     # Traces -> Users
  agent_insights: true     # Observability -> Agent usage
```

The three page flags are off by default and belong to the Community edition. `session_explorer` requires `trace_explorer` and `session_tracking`, `end_user_pages` requires `trace_explorer` and `end_user_tracking`, and `agent_insights` requires `trace_explorer`, with `agent_sessions` to read declared agents. All three work on both span engines.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
