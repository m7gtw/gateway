---
title: "Captured content: media, reasoning and permissions"
description: "One capture policy for audit and evaluation, a store for images and audio, the model's reasoning as its own part, and five permissions for who reads what."
date: 2026-12-04
author: team
category: article
tags: [observability, security, feature-flags]
docs:
  - title: Content capture
    href: /docs/features/content-capture/
  - title: One policy for audit and evaluation
    href: /docs/features/content-capture/#one-policy-for-audit-and-evaluation-content_capture_evaluation
  - title: Captured images and audio
    href: /docs/features/content-capture/#captured-images-and-audio-content_capture_media
  - title: The model's reasoning
    href: /docs/features/content-capture/#the-models-reasoning-content_capture_reasoning
  - title: Structural items on the span
    href: /docs/features/content-capture/#structural-items-on-the-span-span_structural_items
  - title: Who can read
    href: /docs/features/content-capture/#who-can-read
draft: false
---

Content capture keeps the request and the answer of a team's traffic, encrypted. Four flags, each off by default, extend what a record holds, and five permissions say who reads each part.

## One policy for audit and evaluation

An auditor needs what the user submitted. A judge model must not see a secret that an input guardrail masked. With `content_capture_evaluation`, a team's policy says which copies a record keeps and who may use them:

```yaml
features:
  content_capture: true
  content_capture_evaluation: true
content_capture:
  policies:
    - team: support
      capture: both
      purposes: [audit, evaluation]
      request_view: both
      evaluation:
        sample_rate: 0.1
        retention_days: 14
```

`request_view` is `received` (the request as the client sent it), `sent` (after the input guardrails) or `both`. Judges, review queues, session transcripts and dataset imports read the sent view and the answer, never the received view. The `evaluation` block narrows the evaluation purpose, so a team can audit everything while evaluation reads a tenth of it for 14 days.

## Images and audio

Without `content_capture_media`, inline images and audio stay in the body as base64, up to `max_bytes`, and a multimodal request is usually cut. With it, each one leaves the body and becomes an attachment of the record, sealed under the record's own data key and deleted with it. The body keeps a `gateway-media:` reference in its place.

The defaults per team policy are 4 attachments per record, 2 MiB each and 1 GiB per team. An attachment over the size limit is named and not stored. It is never cut.

## Reasoning as its own part

With `content_capture_reasoning`, the reasoning of a streamed or buffered answer is kept apart from the answer, in the Chat Completions, Messages, Responses and generateContent shapes. A judge reads it only when its evaluator sets `include_reasoning`.

## The shape, without the content

A team that captures nothing can still record the shape of each conversation. With `span_structural_items`, the request span and the exported OTLP span get the number of messages, their roles in order, declared tools and tool calls by name, attachment counts by type and the token split. The attribute stays under 4 KiB. Tool names leave the gateway with an exported span, so leave the flag off if they are confidential.

## Who reads what

| Permission | What it reads |
| --- | --- |
| `content_structure:read` | Record metadata and the structural items of a span |
| `content_sent:read` | The sent view and the answer, as text |
| `content_reasoning:read` | The model's reasoning |
| `content_media:read` | Captured images and audio |
| `content_received:read` | The request exactly as the client sent it |

The built-in roles bundle them from the top down, and a custom role ceiling can withhold any of them. A reader without the reasoning or media permission gets a `withheld` mark in place of that part. To see what a session reads per team:

```text
GET /api/v1/admin/content-access
```

All four flags are off by default. `content_capture_media`, `content_capture_reasoning` and `span_structural_items` are Community; `content_capture_evaluation` is Enterprise. `content_capture_evaluation`, `content_capture_media` and `content_capture_reasoning` require `content_capture`; `span_structural_items` needs only a reader, the span store or the OTLP trace export.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
