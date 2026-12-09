---
title: "Batches on the provider's own batch API"
description: "A batch file whose aliases are marked batch: provider goes to the provider's batch API at its batch price, still checked, held and settled line by line."
date: 2026-12-04
author: team
category: article
tags: [providers, budgets, feature-flags]
docs:
  - title: Provider batches
    href: /docs/features/batches/#provider-batches
  - title: Cancel, expiry and failures
    href: /docs/features/batches/#cancel-expiry-and-failures
  - title: Limits
    href: /docs/features/batches/#limits
  - title: Vertex AI partner and open models
    href: /docs/features/batches/#vertex-ai-partner-and-open-models
draft: false
---

Until now the gateway ran a batch file itself, one line at a time, at the standard price. With `provider_batches` on, a file whose lines all name aliases marked `batch: provider` of one provider goes to that provider's own batch API, at the provider's batch price. Clients change nothing: they use `/v1/batches` and `/v1/messages/batches` and get the same result file.

It covers the OpenAI Batch API, Anthropic Message Batches, the Gemini API's batch mode, Vertex AI batch prediction (input and output in Cloud Storage) and Bedrock batch inference (S3, Converse format).

## Turn it on

```yaml
features:
  batches: true
  provider_batches: true
provider_batches:
  poll_seconds: 60      # how often an open provider batch is asked about
  on_failure: none      # none, or gateway: a job that fails as a whole runs line by line
models:
  - id: nightly-summaries
    batch: provider     # gateway (default) runs each line itself
    targets: [{provider: openai, model: gpt-5.4-mini}]
```

The alias needs exactly one target and no fallbacks: a provider batch has no routing choice. Vertex AI and Bedrock connections also need their storage in `providers[].batch` (`input_uri`, `output_uri`, and `role_arn` on Bedrock). With budgets on, the approved rate needs a `batch` tier. The console has the same settings in the model editor (**Batches**) and the provider editor (**Batch storage**).

## What happens to a file

Each line runs through the gateway's pipeline before upload: the key and its scopes, the mandatory system prompt, guardrails, overrides and translation. A line a guardrail blocks is never sent, and a mask changes what is uploaded. Each line's worst case is held on the budget at the batch tier. If the budget cannot hold the whole file, the batch ends `failed` before upload, with every hold released.

A leased job then polls the provider. If the replica polling it stops, another takes over and keeps polling the same provider batch; nothing is uploaded twice.

When the batch ends, each result is passed back through the pipeline: output guardrails, translation, the usage ledger and its valuation at the `batch` tier. The line's hold settles on its measured usage.

Cancel answers `cancelling`, cancels at the provider, collects the lines that already ran and releases the rest.

## Result files of any size

Result files from OpenAI, Anthropic, Vertex AI and Bedrock are read as a stream, a line at a time, and each line is replayed as it is read. In `TestProviderBatchStreamsLargeResultsWithPostgres`, a 650 MiB result file grew the gateway's heap by about 40 MiB.

Bedrock takes at least 100 records per job. A smaller file is refused before upload, with a message naming the minimum, and `on_failure` decides what happens next.

## Vertex AI partner and open models

Model Garden models such as `openai/gpt-oss-120b-maas` run as provider batches on a `vertex_openai` connection in a region, with the OpenAI-shaped lines Google documents and results read by `custom_id`. On 2026-11-29 a 2-line batch of that model in `us-central1` completed and settled at the `batch` tier.

We ran the same checks on the real OpenAI, Gemini API and Vertex AI batch APIs. Anthropic and Bedrock are checked on stand-ins only so far.

The flag is off by default, requires `batches`, is an operator control and is in the Community edition.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
