---
title: "Send Gemini only the pages a request needs"
description: "File parts with a page range, sheet or resolution reach Gemini from Chat Completions and Responses, an alias sets a default slice, and the cost is known."
date: 2026-12-04
author: team
category: article
tags: [providers, budgets, feature-flags]
docs:
  - title: File inputs and file slicing
    href: /docs/features/file-inputs/
  - title: Give an alias a default slice
    href: /docs/features/file-inputs/#give-an-alias-a-default-slice
  - title: What a file request costs
    href: /docs/features/file-inputs/#what-a-file-request-costs
  - title: Budgets and token ceilings
    href: /docs/features/file-inputs/#budgets-and-token-ceilings
  - title: The Interactions API
    href: /docs/features/file-inputs/#the-interactions-api
draft: false
---

Gemini bills only the part of a file a request tells it to read: a page range of a PDF, one sheet of a workbook, a lower resolution. In a measured call through the gateway (`gemini-3.5-flash-lite`, 2026-11-25), sending pages 3 and 4 of a six-page PDF instead of the whole file cut the prompt from 3,133 to 1,053 tokens. Three flags carry that slice end to end.

## A file part on Chat Completions and Responses

With `gemini_file_inputs`, a Chat Completions `file` part and a Responses `input_file` reach a Gemini target as its own part, in a user message or a tool result. Until now such a part was refused with `422`.

```json
{
  "model": "docs",
  "messages": [{
    "role": "user",
    "content": [
      {"type": "text", "text": "Summarize the chart on pages 3 and 4."},
      {"type": "file", "file": {
        "file_data": "data:application/pdf;base64,JVBERi0xLjQK...",
        "document_metadata": {"start_page": 3, "end_page": 4},
        "resolution": "low"
      }}
    ]
  }]
}
```

The file goes inline or by an approved reference (`file_inputs.reference_prefixes`). A malformed or unapproved part is refused by name before any provider call. No other provider slices a file, so on another target the slice fields follow the alias's `unsupported_parameters`: refused by name, or dropped and listed in `X-Gateway-Dropped-Parameters`.

## A default slice per alias

With `gemini_file_defaults`, `models[].file_defaults` fills the file parts that name no slice. A caller that attaches a 300-page PDF without thinking pays for the first 20 pages at low resolution.

```yaml
models:
  - id: docs
    file_defaults:
      resolution: low
      start_page: 1
      end_page: 20
    targets:
      - provider: gemini
        model: gemini-3.5-flash-lite
```

What the request names always wins. When a default changed a part, the answer carries `X-Gateway-File-Defaults: applied`.

## A known cost, and budgets

With `gemini_file_inputs` and usage valuation on, a request with a typed file part is valued by modality instead of `unknown`: page images and images as image tokens, text layers as text, audio and video at their own price. An untyped file or a modality without a published price stays `unknown`, never a guess.

Under a budget or token ceiling, one case is admitted: an inline PDF with a closed page range that names the `page_image` layer alone. It is reserved per page (`file_inputs.page_tokens`, default 560) and settled on the usage the answer reports. Every other file is refused there with `422 quota_profile_unsupported`.

## The Interactions API

With `gemini_interactions`, the gateway serves Gemini's Interactions API natively at `POST /v1beta/interactions` and `/v1/interactions`, in JSON and SSE, the file slice included. A stored interaction answers with a gateway ID signed to the key that created it, and only that key reads, cancels, deletes or continues it. Guardrails check its input and its answers. Agent interactions and remote environments stay refused unless `gemini_interactions_agents` is on.

`GET /api/v1/admin/file-inputs` and **Routing status → File inputs** in the console show the flags, the effective `file_inputs` block and the aliases with defaults.

All the flags are off by default, change without a restart and are in the Community edition. Slicing works on Gemini 3 and later models.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
