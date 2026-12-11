---
title: "Guardrails"
description: "Guardrails inspect text before it goes to the provider and, if you want, the response before it goes back to the app, and they mask what is sensitive or bloc..."
---

Guardrails inspect text before it goes to the provider and, if you want, the response before it goes back to the app, and they mask what is sensitive or block the request. A prompt with a customer's CPF, an API key pasted by mistake or a toxic response should not go out, or come back, unchecked.

This page is the overview; every setting, flag and limit is on [Guardrails](/docs/features/guardrails/).

## What is available

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **Local detectors** | Email, CPF, CNPJ, card (with Luhn), phone, IPv4, API keys and your own RE2 patterns, with no external call | `guardrails` | [How to turn it on](/docs/features/guardrails/#how-to-turn-it-on) |
| **Mask or block** | `mask` replaces the match with a placeholder; `block` refuses the request | `guardrails` | [Guardrails](/docs/features/guardrails/) |
| **Monitor mode** | Records what a guardrail would do on real traffic without acting on it | `guardrails` | [Monitor mode](/docs/features/guardrails/#monitor-mode-try-a-guardrail-before-enforcing-it) |
| **Input and output** | On input for Chat, Messages, Responses and Conversations; on output for non-stream answers, where a blocked answer becomes a refusal in the route's own shape | `guardrails` | [Inspecting the answer](/docs/features/guardrails/#inspecting-the-answer-output-stage) |
| **Streamed answers** | Output guardrails inspect streamed answers in bounded windows | `guardrail_streaming` | [Inspecting streamed answers](/docs/features/guardrails/#inspecting-streamed-answers) |
| **Agents and MCP tools** | A2A and AG-UI agent calls and MCP tool calls pass the same guardrails, named `agent:<id>` and `mcp:<server_id>` in `models` | `guardrails` | [Agents and MCP tools](/docs/features/guardrails/#agents-and-mcp-tools) |
| **Per-team policies** | Sets of guardrails applied per team or model, with ready-made templates | `guardrail_policies` | [Policies](/docs/features/guardrails/#policies-per-team-key-or-model) |
| **Guardrails a request adds** | A key adds selectable guardrails to one request with a header | `request_guardrails` | [Guardrails a request adds](/docs/features/guardrails/#guardrails-a-request-adds) |
| **Simulator** | Tests a policy against a text before you turn it on | `guardrail_management` | [Guardrails](/docs/features/guardrails/) |
| **Integrations** | Azure AI Content Safety, Presidio, Lakera Guard, Bedrock Guardrails, model-based moderation and any service that speaks the generic guardrail API, on the request, the answer or both | `guardrails` | [External services](/docs/features/guardrails/#external-services) |
| **Judge guardrails** | One of your evaluators decides, at input or output | `judge_guardrails` | [Judge guardrails](/docs/features/judge-guardrails/) |
| **Catalog with metrics** | Precision and recall of each detector, measured against datasets | `guardrail_management` | [Catalog with metrics](/docs/features/guardrails/#catalog-with-metrics) |
| **Compliance** | Runs the guardrail stack against a dataset with the expected result and shows where it fails | `guardrail_compliance` | [Compliance testing](/docs/features/guardrails/#compliance-testing) |

## Limits

- The output of **streams** goes through the guardrails only with `guardrail_streaming`. Without it, while an external service checks an alias's answers, its streamed requests are refused instead of passing unchecked.
- Agent streams (A2A streams, every AG-UI run) are never inspected: while a `mask` or `block` output guardrail covers the agent, they are refused before the agent is called.
- The evaluated text never goes to logs or telemetry; only the counts of findings do.
