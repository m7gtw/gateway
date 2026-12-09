---
title: "A budget for each AI coding tool"
description: "Limit what a team or a member spends through Claude Code, Codex or Copilot, each tool on its own counter, and see requests and cost per tool."
date: 2026-12-04
author: team
category: article
tags: [budgets, configuration, feature-flags]
docs:
  - title: Budgets per AI coding tool
    href: /docs/features/budgets-and-tpm/#budgets-per-ai-coding-tool
  - title: Agent runs recognized from traffic
    href: /docs/features/agent-recognition/
draft: false
---

Platform teams hand out coding agents and IDE assistants through the gateway, and then get asked what each one costs. With `ai_tool_budgets` on, a quota policy can name the tools it counts: Engineering gets $120 a month for Claude Code and $90 for Copilot, and Alex gets $50 of Copilot.

## How a policy names a tool

The gateway already names the client of a request from its User-Agent and headers, with rules shipped for `claude-code`, `codex`, `gemini-cli`, `opencode`, `pi` and `grok-cli`. A tool the shipped rules do not name, such as Copilot, needs a rule you add under `agent_recognition.clients`. A quota policy now takes a `clients` list with those names.

```yaml
quotas:
  policies:
    - id: engineering-claude
      subject: team
      subject_id: engineering
      budget_usd: "120"
      budget_period: month
      clients: [claude-code]
```

Each listed client has its own counter under the policy's subject. A team subject makes it the team's budget for the tool. A `user` or `membership` subject makes it one member's.

Past the limit, that tool's requests answer `429 quota_exceeded` with the policy ID in `X-Gateway-Quota-Policy` and `X-Gateway-Quota-Scope: client`. The team's other tools keep working. Alert thresholds work as on any budget.

## A tool budget only narrows

The client name comes from headers the caller writes, so it can be changed. The gateway treats it that way: a request that names another client, or none, leaves the tool's policy and stays under every policy without `clients`.

Keep a team or member policy for the total you will not exceed, and use tool budgets to split it. A forged User-Agent then moves spend between counters and never past the total.

## Spend per tool

Each request stores its client. The usage query and the dashboards group by it:

```text
GET /api/v1/admin/analytics/query?group_by=client&metrics=requests,cost_usd
```

Add `team` or `principal` to the grouping for a view per team or per member. `cost_usd` needs `usage_valuation`.

The flag is in the Community edition, is off by default and requires `agent_recognition` and `budget_limits` or `tpm_limits`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
