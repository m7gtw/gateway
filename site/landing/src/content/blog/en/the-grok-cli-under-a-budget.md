---
title: "The Grok CLI under a budget"
description: "The gateway recognizes the Grok CLI from its requests and serves it under a budget on its three backends. The console now edits the two output limits."
date: 2026-12-04
author: team
category: article
tags: [agents, budgets, configuration]
docs:
  - title: Grok CLI rule
    href: /docs/features/agent-recognition/#grok-cli-rule-grok-cli
  - title: Coding agents under a budget, Grok CLI
    href: /docs/features/quota-protocols/#grok-cli
  - title: Quota settings
    href: /docs/features/budgets-and-tpm/#quota-settings
  - title: Request parameter policy
    href: /docs/features/request-parameter-policy/
draft: false
---

The Grok CLI takes custom models with a `base_url`, so it can run through the gateway. m7gtw now ships a recognition rule for it, `grok-cli`, and admits its requests under a budget on its three backends: `messages`, `responses` and `chat_completions`. Every fact below was observed on version 1.0.92.

## Point the client at the gateway

```toml
# ~/.grok/config.toml
[model.gateway]
model = "claude-haiku-5-5"
base_url = "https://gateway.example.com/v1"
name = "Gateway"
env_key = "GATEWAY_KEY"
api_backend = "messages"          # or "responses", "chat_completions"
max_completion_tokens = 8192
```

## What the rule reads

With `agent_recognition` on, the gateway names the client and groups its calls into runs with nothing installed on the client:

| Signal | What it gives |
| --- | --- |
| `User-Agent: grok-shell/<version>` | The client |
| Header `x-grok-session-id` | The run |
| The session title and turn-summary system prompts | Helper calls |
| A task inside `<user_query>` tags | The typed text, without the tags |

The helper calls go to the client's own helper model name on the same endpoint. Without an alias of that name they are refused and the task still runs.

## Under a budget

One field needed a rule. On Chat Completions the assistant message the client hands back carries `model_id`, the model that wrote it. It is admitted as a string on an assistant message and refused on any other role. Everything else the client sends was already in the budget profiles.

Without `max_completion_tokens` on its custom model, the client asks for 128,000 output tokens on every call, and the reservation holds that limit as asked. To reserve less per call, set `max_completion_tokens` in the client as above, or lower the limit in the gateway with the target's `max_output_tokens` in the [request parameter policy](https://m7gtw.com/docs/features/request-parameter-policy/).

## The two output limits in the console

Two settings bound the output a reservation may hold, and the console now edits both:

- **Quota settings → Max output tokens per reservation** is `quotas.settings.max_output_tokens`, 1,000,000 by default.
- The approved rates editor accepts and shows a rate's `max_output_tokens`, the model's own maximum as its provider documents it.

A request that asks for more than either is refused with `output_limit` before the provider call.

The `grok-cli` rule needs `agent_recognition`, off by default and in the Community edition. The budget rule has no flag of its own. The target's `max_output_tokens` needs `request_parameter_policy`, and the console editors come with `quota_management`; both are off by default and in the Community edition.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
