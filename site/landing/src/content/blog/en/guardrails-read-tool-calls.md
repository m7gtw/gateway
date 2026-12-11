---
title: "Guardrails read the tool calls a model writes"
description: "A description written longer than the blog schema allows, on purpose, to prove that the pull request now builds the site and refuses it before any merge happens. A description written longer than the blog schema allows, on purpose, to prove that the pull request now builds the site and refuses it before any merge happens."
date: 2026-12-11
author: team
category: article
tags: [security, agents, feature-flags]
docs:
  - title: Tool calls
    href: /docs/features/guardrails/#tool-calls
  - title: Held rewrites
    href: /docs/features/guardrails/#held-rewrites
  - title: The guardrail_tool_calls flag
    href: /docs/features/guardrails/#guardrail_tool_calls-flag
draft: false
---

A model can put a secret or someone's personal data into a tool call as easily as into its reply. In a coding agent that call runs: `Write` saves the value to disk, `Bash` hands it to a shell. Until now the gateway's local guardrails read the reply and left tool calls to provider guardrails. They now read tool calls too.

## What changes

With the new flag `guardrail_tool_calls`, on by default, the local `block` and `mask` guardrails read tool-call arguments on every answer:

| API | Arguments read |
|---|---|
| Chat Completions | `tool_calls[].function.arguments`, a custom tool's input, the legacy `function_call` |
| Anthropic Messages | the `input` of `tool_use` blocks |
| OpenAI Responses | `function_call.arguments`, `custom_tool_call.input` |
| Gemini Interactions | the `arguments` of `function_call` steps |

- A **block** blocks the answer, as a finding in the reply would.
- A **mask** decodes the arguments, masks each string value and writes it back in place. Member names, numbers, spacing and member order are unchanged, so the tool still receives valid JSON: `{"content": "key [REDACTED:secret_key] here"}`.
- When a mask cannot rewrite a value in place, for example a card number written as a JSON number, or arguments cut off before they are valid JSON, the answer is **held** instead. It never goes out with the value, and never with broken arguments.

Before, a finding only in a tool call passed, and the guardrail was recorded as `passed`. When the reply had a finding too, the whole answer was held. The same secret was blocked or let through depending on what else the answer said.

## Streams, history and errors

- **Streams.** Tool-call deltas now stay in the holdback window like visible text. Each call is read with its JSON escapes decoded, so a value split across deltas or written as `@` is still found. A finding ends the stream before any of the value is sent: partial JSON is never rewritten in flight.
- **History.** A guardrail can read the arguments of the assistant's earlier tool calls when they come back in the next request. The new per-guardrail setting `tool_calls: read | ignore` decides. A block reads them by default. A mask leaves them as sent by default, since it would rewrite the record of a call the client already ran.
- **Error bodies.** A provider can echo what it was sent in an error. Upstream error bodies now pass the local output guardrails: a mask rewrites them, a block withholds them and keeps the status.

## Upgrading

This is a breaking change for agents. A tool call that used to pass with a secret or an email in it is now blocked or masked, and an agent may see `[REDACTED:email]` in its own file writes. To keep the earlier behavior while you review your guardrails, turn the flag off:

```yaml
features:
  guardrail_tool_calls: false
```

Shipped in [m7gtw 0.1.4](https://github.com/m7gtw/gateway/releases/tag/v0.1.4).
