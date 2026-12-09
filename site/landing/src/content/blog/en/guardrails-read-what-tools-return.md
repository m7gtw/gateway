---
title: "Guardrails read what tools return, and the OWASP LLM Top 10 mapped to tests"
description: "Input guardrails now inspect tool results in the Chat, Messages and Responses shapes, and a new page maps each OWASP LLM risk to a defense and the test that proves it."
date: 2026-12-06
author: team
category: article
tags: [security, agents]
docs:
  - title: How guardrails behave
    href: /docs/features/guardrails/#how-guardrails-behave
  - title: OWASP Top 10 for LLM applications
    href: /docs/security/owasp-llm-top-10/
  - title: Secure development
    href: /docs/security/secure-development/
draft: true
---

A prompt injection does not have to be typed by the user. It can sit in a web page, a file or a ticket that a tool fetches, and reach the model inside the tool's result. That is the indirect form, and it is the one an agent meets most.

## Tool results are inspected in every API shape

The gateway's input guardrails already read a Chat Completions `tool` message. They now read the other two shapes as well:

| API | Where third-party text travels | Inspected |
|---|---|---|
| Chat Completions | a message with `role: "tool"` | yes, as before |
| Anthropic Messages | `tool_result` and the hosted tools' `*_tool_result` blocks, `search_result`, `document` | yes, new |
| OpenAI Responses | the output of function, shell and MCP calls, code interpreter logs, file search passages | yes, new |

What is not text is left exactly as sent: images, base64 data, signatures, identifiers, and the model's own function arguments.

A `block` guardrail refuses the request with `400 guardrail_blocked` before any provider is called. A `mask` guardrail rewrites the text in place and keeps the rest of the result: its id, its images, the item's other fields. External safety services and extension guardrails receive the same texts.

Nothing changes in the configuration. A guardrail that already covers an alias covers its tool results:

```yaml
features:
  guardrails: true
guardrails:
  - id: injection
    name: Prompt injection
    mode: block
    detectors: [prompt_injection]
```

The local detector matches common phrasings in English and Portuguese and misses paraphrases. Treat it as one layer, and give a model only the tools its task needs.

## Each OWASP LLM risk, with its proof

The OWASP Top 10 for LLM Applications lists the risks that are specific to these systems. A new documentation page takes them one by one and says three things for each:

1. **The defense:** the feature, its flag, and whether the shipped configuration turns it on.
2. **The proof:** the automated tests that show the defense holding. A check in the gate fails when a test named on the page no longer exists.
3. **What stays with you:** what a gateway cannot do for your application.

Some rows are short on purpose. Misinformation, for example, has no default protection: the gateway offers evaluators and judge guardrails, and the page says so.

## The build is checked the same way

Four checks joined the gate that builds the gateway itself:

- **Malicious packages.** Every Go module and npm package is matched against the OpenSSF malicious-packages records, which cover typosquats and hijacked releases that have no CVE, for Go, npm and Python. npm install scripts are off in every package.
- **Dependency health.** Each direct dependency's OpenSSF Scorecard result is read from a pinned snapshot. An archived or unknown repository fails until someone reviews it and writes down why it is safe. The first run found the YAML parser's upstream archived, and the gateway moved to its maintained successor.
- **Dependency capabilities.** When a Go dependency changes, an analysis of its code fails the gate if the module gained network, file, exec or unsafe access that nobody reviewed.
- **A dynamic scan.** The OWASP ZAP API scan attacks the built gateway through its own OpenAPI contract, authenticated, in the full and release gates: once with the shipped configuration and once with every feature flag on. It fails when it finds something, and also when it reached too little.
