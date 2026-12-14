---
title: "Agents publish pages your team opens safely."
description: "With artifacts on, an agent publishes an HTML report or a Markdown note through the gateway, and your organization opens it in a sandboxed viewer."
date: 2026-12-14
author: team
category: article
tags: [mcp, security, feature-flags]
docs:
  - title: Artifacts
    href: /docs/features/artifacts/
  - title: The viewer
    href: /docs/features/artifacts/#the-viewer
  - title: Management MCP
    href: /docs/features/management-mcp/
draft: false
---

Agents are good at turning a long investigation into one page: a cost report with charts, a release checklist, a summary of an incident. Until now that page ended up in a chat window or a file nobody else could open.

The new Enterprise flag `artifacts` gives agents a place to publish it. The agent calls `artifact_publish` on the gateway's own MCP server, the gateway stores the page and answers with a link, and people open the link behind the console sign-in.

```yaml
features:
  mcp_ingress: true
  console_users: true
  identity_ownership: true
  artifacts: true
```

## Shared inside your organization, never beyond it

A page belongs to the console user the agent's key acts as, and to that key's team and organization. Its owner keeps it private, invites colleagues by e-mail, or shares it with the team or the whole organization. Nobody outside the organization ever lists, finds or opens it: a page someone may not open answers exactly like a page that does not exist.

Administrators keep the last word. `max_audience` and per-organization or per-team caps refuse a share that is too wide, and a cap set later closes pages that exceed it. Public links exist for the pages meant for everyone, and they are off until an administrator turns on `artifacts.public_links`.

## A page cannot reach anything

An agent's HTML runs scripts, so the viewer treats every page as untrusted. The page never loads as a document of the gateway. A shell with no script of its own frames it twice: a frame that carries a strict content policy, and inside it a sandboxed frame with an opaque origin.

The page cannot call the network, read a cookie, reach the console, submit a form, open a window or navigate away. Markdown is rendered as text.

## Counted like any call

Publishing passes your guardrails, so a masking policy cleans what an agent publishes. Every call counts in the key's limits, and leaves a request log row, an execution record, an audit row, a span and a metric, never the content itself. Pages live in the database, or in a private bucket only the gateway reads.

Connect Claude Code, Codex, Cursor or OpenCode with a key that holds `mcp:artifacts`; the console's **Artifacts** page shows the line for each, with your gateway's address. See [Artifacts](https://m7gtw.com/docs/features/artifacts/) for the tools, the settings and the viewer.

Shipped in [m7gtw 0.1.8](https://github.com/m7gtw/gateway/releases/tag/v0.1.8).
