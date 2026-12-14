---
title: "Manage the gateway from your MCP client."
description: "With management_mcp on, a key bound to your console user reads models, keys, usage and logs as MCP tools, and proposes changes you confirm in the console."
date: 2026-12-14
author: team
category: article
tags: [mcp, security, feature-flags]
docs:
  - title: Management MCP
    href: /docs/features/management-mcp/
  - title: Proposed changes
    href: /docs/features/management-mcp/#proposed-changes
  - title: MCP ingress
    href: /docs/features/mcp-ingress/
draft: false
---

Your coding agent already talks to the gateway for its model calls. Now it can also answer questions about the gateway itself: which models are configured, which keys a team has, what a team spent this week, why a request failed.

The new flag `management_mcp` serves the gateway's admin API as MCP tools. It is off by default and in the Community edition.

```yaml
features:
  mcp_registry: true
  mcp_execution: true
  mcp_ingress: true
  console_users: true
  identity_ownership: true
  management_mcp: true
```

## It acts as you, never more

The tools are offered only to a key bound to a console user that also holds the scope `mcp:management`, which a global administrator grants: owning a key is not enough. Each tool runs one of the console's own read routes, in process, with the session your sign-in would have: your role, your teams, your organization. A tool is listed only where your role passes that route, and the route applies its own scope. A team viewer reads its team's keys and requests, never another organization's.

Connect any MCP client to `/v1/mcp/servers/m7gtw/mcp` with your key:

```sh
claude mcp add --transport http m7gtw https://gateway.example.com/v1/mcp/servers/m7gtw/mcp \
  --header "Authorization: Bearer $M7GTW_KEY"
```

Thirteen read tools cover models, providers, flags, keys, teams, usage reports and queries, request logs, MCP servers, guardrails and provider health. No result carries a provider credential, a header value or a key's value.

## Writes wait for you

With `management_mcp.writes: propose`, an agent can also propose a change: create or revoke a key, create a team, set a budget, add or remove a team member. A proposal changes nothing. It appears in the console under **Changes your agents proposed**, with each field's current and new value, and runs only when you confirm it, through its admin route, with your permissions as they are then.

A retried call returns the proposal already waiting, so a flaky connection never queues the same change twice. Proposals expire, and every proposal, confirmation and cancellation is audited.

## Counted like any call

A management tool call is a request of the key: it counts in its rate and concurrency limits and in `management_mcp.calls_per_minute`, it is a request log row, an execution record, a span and a metric. With MCP Apps on, the usage report even renders as a small app the gateway serves itself.

See [Management MCP](https://m7gtw.com/docs/features/management-mcp/) for the tools, the settings and how to connect a client.

Shipped in [m7gtw 0.1.8](https://github.com/m7gtw/gateway/releases/tag/v0.1.8).
