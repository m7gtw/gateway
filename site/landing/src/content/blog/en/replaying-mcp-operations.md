---
title: "Replaying MCP operations, read-only tools only."
description: "With mcp_request_replay on, an operator replays a recorded MCP read or a call of a read-only tool. Everything else is refused before the server sees it."
date: 2026-12-14
author: team
category: article
tags: [mcp, observability, feature-flags]
docs:
  - title: Replay an MCP operation
    href: /docs/features/trace-explorer/#replay-an-mcp-operation
  - title: MCP operations in content capture
    href: /docs/features/content-capture/#mcp-operations
draft: false
---

Replay already sends a recorded Chat Completions, Messages or Responses request again, as the operator's own request. MCP operations were left out, for a good reason: a tool call can change something on the other side. Sending it twice can mean two refunds, two emails or two deleted rows.

The new Enterprise flag `mcp_request_replay` adds MCP operations, with one rule: replay what only reads, and nothing else.

```yaml
features:
  request_replay: true
  mcp_execution: true
  mcp_request_replay: true
```

## What replays

A listing of tools, a listing of app resources and a read of an app resource replay always. A tool call replays only when the server declares the tool read-only, with the MCP tool annotation `readOnlyHint: true`, and does not declare it destructive.

The gateway checks that twice before it sends anything: against the annotations recorded with the call, and against the tool as the server lists it now. For a server added from the console, the snapshot its review approved pins the annotations too, so a change since the review is drift. If any check fails, the replay answers `409 content_not_replayable` with the reason, and the server sees no call. There is no override.

## What is recorded

With the flag on, an MCP operation is recorded under the team's content capture policy, like an inference request: the operation as it was sent, with the called tool's annotations. The answer is not kept, and an app's HTML never is.

The replay goes through the normal MCP path, as the operator: today's grants, guardrails, the execution trail and the operator's own limits. It is a new request with `origin=replay`, linked both ways to the one it replays. A replay that sends an `Idempotency-Key` never runs twice within 24 hours, and the console sends one with each replay dialog.

This ships with [MCP Apps through the gateway](https://m7gtw.com/blog/mcp-apps-through-the-gateway/): an app's resource reads replay like any other read.

Shipped in [m7gtw 0.1.8](https://github.com/m7gtw/gateway/releases/tag/v0.1.8).
