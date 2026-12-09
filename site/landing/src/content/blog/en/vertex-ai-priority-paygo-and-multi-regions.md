---
title: "Vertex AI Priority PayGo and the us and eu multi-regions"
description: "A Gemini on Vertex AI connection can ask for Priority PayGo, each answer is valued at the tier Google reports, and the us and eu hosts are accepted."
date: 2026-12-04
author: team
category: article
tags: [providers, configuration, feature-flags]
docs:
  - title: Vertex AI Priority PayGo
    href: /docs/features/providers/#vertex-ai-priority-paygo
  - title: Gemini and Vertex AI
    href: /docs/features/providers/#gemini-and-vertex-ai
  - title: Budgets and TPM
    href: /docs/features/budgets-and-tpm/
draft: false
---

Priority PayGo is Google's pay-as-you-go tier with higher priority than standard traffic, at a higher price. Google asks for it with two request headers, not a body field. With the `vertex_priority_paygo` flag on, a Gemini on Vertex AI connection asks for it with one setting, `priority_paygo`.

## Turn it on for a connection

```yaml
features:
  vertex_priority_paygo: true
providers:
  - id: vertex-us
    protocol: gemini
    base_url: https://aiplatform.us.rep.googleapis.com/v1/projects/my-project/locations/us/publishers/google
    auth: {type: gcp_adc}
    priority_paygo: on           # off (default), on or provisioned_first
models:
  - id: chat-priority
    targets: [{provider: vertex-us, model: gemini-3.5-flash-lite}]
```

| `priority_paygo` | Effect |
| --- | --- |
| `off` (default) | Standard pay-as-you-go; no header is sent |
| `on` | Priority PayGo only, never the project's Provisioned Throughput |
| `provisioned_first` | Provisioned Throughput first, then Priority PayGo for the overflow |

The headers go on every `generateContent` and `streamGenerateContent` call of the connection, translated or native, and never on embeddings. The same setting is in the admin API (`provider.priority_paygo`) and in the console's provider editor.

To serve some traffic at priority and the rest at standard, declare two connections to the same location and point each alias at the one it needs.

## What is billed

Google names how it served each answer in `usageMetadata.trafficType`. The gateway values the answer at that tier: `ON_DEMAND_PRIORITY` at the priority price, and `ON_DEMAND`, when Google downgraded the call, at the standard price. The request log records `service_tier: priority` for the first.

Downgrades happen when traffic is above the organization's limit or comes in bursts. In our run of 2026-11-29, 2 of 6 calls sent one after another were served at priority.

:::caution[Under a budget]
For a budget to settle priority answers, its approved rate needs a `priority` tier (`quotas.rates[].service_tiers.priority`). Without it, such an answer stays held as unknown.
:::

## The us and eu multi-regions

Priority PayGo is served at the `global` location and at the `us` and `eu` multi-regions; a connection at another location with `priority_paygo` set is refused when the configuration loads.

The multi-regions have their own hosts, `aiplatform.us.rep.googleapis.com` and `aiplatform.eu.rep.googleapis.com`. Gemini on Vertex AI connections now accept them, with or without Priority PayGo, and price them like any other Vertex AI location.

The flag is off by default, is an operator control and is in the Community edition. The multi-region hosts need no flag.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
