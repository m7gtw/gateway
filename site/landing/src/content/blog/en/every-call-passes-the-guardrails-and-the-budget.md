---
title: "Every call passes the guardrails and the budget."
description: "Guardrails now read agent calls, MCP tools and every route that carries text, and agents, tools, fine-tuning and containers spend the key's budget at a rate you approve."
date: 2026-12-11
author: team
category: article
tags: [agents, mcp, security, budgets]
docs:
  - title: Guardrails
    href: /docs/features/guardrails/
  - title: Budgets and TPM
    href: /docs/features/budgets-and-tpm/
  - title: Passthrough
    href: /docs/features/passthrough/
draft: false
---

The last release made every call of a key count in its request and concurrency limits. Two controls were still missing on part of that traffic: the guardrails, which read only chat-shaped requests, and the budget, which saw only what a provider bills in tokens or media units. Both now cover everything a key can call, and where a control cannot apply, the gateway refuses the call or says why in writing.

## Guardrails read every route that carries text

A mask or block rule an operator wrote used to be silently void on most routes. It now applies to:

- **Agents.** A2A messages (text and data parts) and AG-UI runs (`messages` and `context`) are read before the agent is called, and a non-streamed A2A answer is read before the client gets it. Name an agent in a guardrail's `models` as `agent:<id>`.
- **MCP tools.** Every string of a tool call's `arguments` is read before the server runs it, and the tool's text result, embedded resources and `structuredContent` before it comes back, on the REST route, the MCP endpoint, composition and code mode. Name a server as `mcp:<server_id>`.
- **Inference beyond chat.** Embeddings input, image, video and transcription prompts, speech input and instructions, rerank query and documents, decisions, token counting and native Gemini GenerateContent on the way in; transcripts, OCR text and GenerateContent answers on the way out.

A guardrail with no `models` list covers all of these, so this is a change in default behavior.

## Where nothing can be read, the call is refused

Some traffic cannot be inspected by a text guardrail. Under an enforcing guardrail (mask or block; a monitor alone never refuses), the gateway refuses it before anything is sent, with the reason in the error:

| Call | Why it is refused instead of read |
| --- | --- |
| A realtime session | It carries audio and incremental events the guardrails do not read |
| An A2A stream or an AG-UI run, under an output guardrail | The agent's events are relayed without being reassembled into text |
| A native GenerateContent stream or a streamed transcription, under an output guardrail | The stream guard reads Chat Completions, Messages and Responses events only |
| Embeddings sent as token IDs | Token IDs are not text |

Moderation stays exempt: it is the guardrail.

## Agents, tools, fine-tuning and containers spend the budget

A call to an agent, an MCP tool call, a fine-tuning job and a container cost money that no token count measures. Under a budget, each is now priced per call at a rate you approve in `quotas.rates` (units `agent_call`, `tool_call`, `fine_tuning_job` and `container`), reserved before the upstream is called and settled once after: one call on success, a known zero on a refusal before any work, and held as unknown when the outcome cannot be proven.

A budgeted key that calls something with no approved rate gets `422 quota_profile_unsupported` and nothing is sent. An unknown cost is not zero. To declare a tool or an agent free, approve a rate of `"0"`.

## Smaller changes

- Control requests (files, batch control, vector stores, prompts, evaluations, scores and the rest) now write a usage row, so they show up in usage reads next to the requests they belong with.
- A passthrough alias can opt in to the SSE keepalive comments other streams already get, for a provider stream behind a proxy with an idle timeout. Passthrough still sends the provider's bytes unchanged otherwise.

## If you are upgrading

- Guardrails without a `models` list now apply to agents, tools and the routes above. Scope them with `models` if they were meant for chat only.
- Keys under a budget policy that call agents, tools, fine-tuning or containers need an approved per-call rate for each, or those calls are refused. Approve them before you upgrade, at `"0"` for those that cost nothing.

:::reproduce
Add a block guardrail with the `email` detector and no `models`, then call an MCP tool with an e-mail address in its arguments: the call answers `400 guardrail_blocked` and the MCP server never sees it. Put a key under a budget and call the same tool without a `tool_call` rate: it answers `422 quota_profile_unsupported` with reason `approved_tool_call_rate_required`.
:::

Shipped in [m7gtw 0.1.4](https://github.com/m7gtw/gateway/releases/tag/v0.1.4).
