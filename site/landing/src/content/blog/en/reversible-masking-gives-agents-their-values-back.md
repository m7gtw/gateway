---
title: "A mask that gives the value back in the answer."
description: "A reversible mask sends [EMAIL_1] to the provider and returns the real address to the client, in text and tool calls. The values live in memory for one request."
date: 2026-12-12
author: team
category: article
tags: [security]
docs:
  - title: Reversible masking
    href: /docs/features/guardrails/#reversible-masking
  - title: Tool calls
    href: /docs/features/guardrails/#tool-calls
draft: false
---

A mask guardrail replaces an email address with `[REDACTED:email]` before the request leaves. The provider never reads the address. Neither can the model use it: an agent asked to write to that address has nothing to put in the tool call.

## The provider reads a placeholder, the client reads the value

With the flag `guardrail_reversible_masking` on, a mask guardrail accepts `reversible: true`:

```yaml
features:
  guardrails: true
  guardrail_reversible_masking: true
guardrails:
  - id: pii
    name: Personal data
    mode: mask
    detectors: [email, phone, cpf]
    reversible: true
```

Each finding leaves as a numbered placeholder. When the model writes that placeholder in its answer, the gateway puts the value back before the answer reaches the client.

| Step | What it carries |
|---|---|
| The client sends | `Write to ana@example.com` |
| The provider receives | `Write to [EMAIL_1]` |
| The provider answers | a tool call with `{"to": "[EMAIL_1]"}` |
| The client receives | the tool call with `{"to": "ana@example.com"}` |

The same value always gets the same placeholder, and the numbers follow the order of the conversation, so they stay the same on every turn. It works with the local detectors, your own patterns and a Presidio guardrail in mask mode, on Chat Completions, Messages and Responses.

## Where the values live

They live in memory, attached to one request, and are discarded when it ends. They are not written to the database, a log, a span, the cache or a content capture. Everything the gateway keeps about the request holds the placeholder, because the values are put back at the last step, on the bytes that leave for the client.

One request cannot read another's values. Each request numbers its own.

## Streams and tool calls

A stream can cut a placeholder in two: `[EMA` at the end of one chunk and `IL_1]` at the start of the next. The gateway holds the first chunk's cut piece and joins it to the next delta of the same text. It adds no event and drops none. The same happens inside the partial JSON of a streamed tool call, where the value is written JSON-escaped so the arguments stay valid.

When the client sends the conversation back, the values it received are masked again, in the assistant's text, in its tool calls and in the tool's result.

## What the gateway does not guess

A placeholder is restored only when it is exactly one the request issued. If the model writes `[email_1]`, invents `[EMAIL_7]`, or the stream is cut in the middle of one, the client gets the text as it came. Reasoning keeps its placeholders too, because nothing masks reasoning again on the next turn.

In a few cases the mask stays irreversible and writes `[REDACTED:email]`: on other routes such as embeddings, when the provider keeps the conversation (`previous_response_id`), and for calls the gateway makes to itself.

## What it does not protect

Reversible masking limits what the provider reads. The client still receives the real values, and its tools run with them. A prompt injection that makes the model call a tool with a placeholder gets the real value in that call, as it would with no mask at all. A value no detector finds is not replaced.

The flag is off by default and is part of the Community edition.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
