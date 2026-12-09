---
title: "Routing that follows the tool loop"
description: "An auto-routed alias can now move a coding agent's session between a small and a large model from what its tools return, on Chat, Messages and Responses."
date: 2026-12-04
author: team
category: article
tags: [routing, agents, feature-flags]
docs:
  - title: Trajectory strategy
    href: /docs/features/auto-routing/#trajectory-strategy
  - title: Which APIs an auto alias serves
    href: /docs/features/auto-routing/#which-apis-an-auto-alias-serves
  - title: What the decision costs
    href: /docs/performance/trajectory-routing/
  - title: Shared routing state
    href: /docs/features/routing-and-admission/
draft: false
---

A coding agent sends its task once and then works for dozens of turns. What tells you whether the small model is coping is what the tools return, not the first prompt. With `tool_aware_routing` on, an auto-routed alias takes a new strategy, `trajectory`: it reads the newest tool results of each request and moves the session one tier up or down across the alias's tiers.

## How it decides

The router reads the last tool results with the calls that produced them: the tool name, the shell command inside a shell call, the error flag and the result text where it is the tool's own verdict.

- The same failure twice or a critical error moves the session one tier up. So do a conversation the client just compacted, once you set `compaction_markers`, and an agent that repeats the same call, once you set `stall_escalation`.
- Writes and passing checks move it one tier down.
- A turn nothing decides is served by `default`, where a session also starts.

The decision is made locally from the request, with no model call. An optional judge can decide the undecided turns; it gets only the last user message and the kind and outcome of the recent results. In the recorded measurement, a typical agent turn of about 50 messages costs about a tenth of a millisecond.

## A complete configuration

```yaml
features:
  auto_routing: true
  tool_aware_routing: true
models:
  - id: agent
    capabilities: [chat, messages, responses]
    auto_route:
      strategy: trajectory
      default: small
      tiers: {simple: small, complex: big}
```

Every other setting has a default. Have the client send one session value per agent run in `X-Gateway-Session-Id`; without it each request is judged alone.

## Holds keep the prompt cache

A provider's prompt cache is per model, so every switch leaves it behind. Holds keep a session still: after moving up it stays for `hold.escalation_turns` requests (2 by default), and after coming down for `hold.min_cheaper_turns` (0 by default). A retried turn counts once.

The response says what happened in `X-Gateway-Auto-Route-Reason` and `X-Gateway-Auto-Route-Transition` (`first`, `kept`, `switched`, `back`). The `gateway_auto_route_*` metrics count cache hits, tokens and cost per transition, with the cost of the most expensive candidate as the baseline. None of them carries tool output, arguments, tool names or the session value. The gateway publishes no saving figure for this strategy: measure it on your own traffic.

## Messages and Responses too

An auto-routed alias now serves `/v1/messages` and `/v1/responses` as well as Chat Completions, for the `semantic` and `complexity` strategies too. It serves the capabilities it declares, and every alias it routes to must serve them all, checked at boot and by the API. A Responses request with `previous_response_id` or `conversation` answers `422 stateful_route_unsupported`: send the conversation in `input`.

`tool_aware_routing` is off by default, requires `auto_routing` and is a Community flag. [Automatic routing](https://m7gtw.com/docs/features/auto-routing/#trajectory-strategy) has every setting.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
