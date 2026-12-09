---
title: "Maritaca AI"
description: "Maritaca AI serves the Sabiá models S5, S5 Nano, Sabiá 4, Sabiá 4 Thinking and Sabiazinho 4 through an OpenAI-compatible API. The gateway connects to it with..."
---

Maritaca AI serves the Sabiá models S5, S5 Nano, Sabiá 4, Sabiá 4 Thinking and Sabiazinho 4 through an OpenAI-compatible API. The gateway connects to it with the `maritaca` preset, serves Chat Completions, the Responses API and the Batch API, and prices each call from Maritaca AI's own price list, in BRL and in USD.

- Connect with `preset: maritaca` and the key in `MARITACA_API_KEY`.
- Turn on [`price_source_maritaca`](#price_source_maritaca-flag) to price calls; set [`fx.price_rates.BRL`](#conversion-rate) to your own exchange rate.
- Embeddings and the image endpoint are refused: Maritaca AI has neither.

[Providers](/docs/features/providers/) · [Automatic pricing](/docs/features/automatic-pricing/) · [Service-tier pricing](/docs/features/service-tier-pricing/) · [Display currency](/docs/features/display-currency/)

## Connect the provider

1. Create a key in Maritaca AI's console and export it where the gateway runs:

   ```sh
   export MARITACA_API_KEY=...
   ```

2. Add the connection and an alias:

   ```yaml
   providers:
     - id: maritaca
       preset: maritaca              # https://chat.maritaca.ai/api, MARITACA_API_KEY, Bearer auth
   models:
     - id: sabia
       capabilities: [chat]
       targets:
         - provider: maritaca
           model: sabia-4
   ```

3. Restart (or save from the console) and call the alias:

   ```sh
   curl -s http://localhost:8080/v1/chat/completions \
     -H "Authorization: Bearer $GATEWAY_KEY" -H "Content-Type: application/json" \
     -d '{"model":"sabia","messages":[{"role":"user","content":"Quanto é 25 + 27?"}]}'
   ```

   You should see an answer with `"content"` and a `usage` block. A `401` from the provider means the key is missing or wrong; `invalid or duplicate model` means the alias ID is taken.

The preset proves origin only while `base_url` stays `https://chat.maritaca.ai/api`. A connection with another base URL is a custom OpenAI-compatible endpoint: it is not priced from Maritaca AI's list.

## What the gateway serves

| Endpoint | Gateway route | State |
| --- | --- | --- |
| Chat Completions, streaming included | `/v1/chat/completions` → `POST /api/chat/completions` | Served |
| Responses API, streaming included | `/v1/responses` → `POST /api/responses` (alias `capabilities: [responses]`) | Served natively |
| Function calling | `tools` on Chat Completions, `function` tools on Responses | Served, passed through |
| Structured outputs | `response_format` on Chat Completions, `text.format` on Responses | Served, passed through |
| Reasoning | `reasoning_effort` (chat), `reasoning` (Responses); `reasoning_content` in S5 Nano answers | Served, passed through |
| Flex tier | `service_tier: "flex"` in the request; the answer reports the tier | Served, priced at the Flex prices |
| Batch API | `/v1/batches` with `batch: provider` on the alias (OpenAI Batch API at `/api/files` and `/api/batches`) | Served, priced at the Batch prices |
| Anthropic Messages, Gemini GenerateContent | Translated through Chat Completions | Served |
| Built-in tools (`web_search`, `code_execution`, `data_ocean`, `image_generation`) | Body flags or Responses tool types | Passed through, never valued |
| Embeddings | — | Refused: Maritaca AI has no embeddings model |
| Image endpoint (`/v1/images/generations`) | — | Refused: images come only from the built-in `image_generation` tool |
| Audio, rerank, moderation, OCR, video | — | Refused: not documented by Maritaca AI |

An alias that asks for a refused capability stops the configuration from loading, with the reason, for example: `model "e" target "maritaca" cannot serve embeddings: Maritaca AI has no embeddings model or endpoint`.

A Responses alias sends Maritaca AI's own Responses API (`api: responses`, the default for a `responses` alias). With `api: chat_completions` the gateway translates the Responses request to Chat Completions instead.

:::note[Flex waits up to five minutes]
Maritaca AI queues a Flex request for up to five minutes when capacity is short, then answers `429`. Give a Flex alias a `request_timeout` longer than that wait, or the gateway gives up first.
:::

### Batch API

Maritaca AI's Batch API is OpenAI's: a JSONL file of `/v1/chat/completions` lines, a 24-hour window and one model per file. An alias with `batch: provider` and one Maritaca AI target sends a `/v1/batches` request to it as one job; see [batches](/docs/features/batches/). Files are limited to 50,000 requests and 200 MB.

### Built-in tools

Maritaca AI bills each web search, page read, gigabyte of Data Ocean, minute of code execution and generated image apart from the tokens, in `usage.tool_execution_details`. The gateway does not price those charges, so a request that turns a tool on, or an answer that reports tool charges, is recorded with an unknown cost (`built_in_tool_unpriced`), never as a token-only cost.

Under a budget, the gateway admits only the Chat Completions fields that change the token count, so a request with a tool flag is refused with `422 quota_profile_unsupported (unsupported_parameter)` before it reaches the provider.

## Models

From Maritaca AI's models page and its `GET /api/models` list, read on 2026-11-29 (context window and maximum output from the API). The `-br-sp` variants run entirely in Brazil and cost 30% more.

| Model ID | Other IDs | Context window | Max output | Capabilities documented |
| --- | --- | --- | --- | --- |
| `S5` | `s5` | 1,000,000 | 65,536 | reasoning, web search, image generation |
| `S5-br-sp` | `s5-br-sp` | 1,000,000 | 65,536 | reasoning |
| `S5-nano` | `s5-nano` | 256,000 | 32,768 | function calling, reasoning, web search, image generation |
| `sabia-4-thinking` | — | 1,000,000 | 32,768 | reasoning, web search, code execution, Data Ocean, image generation |
| `sabia-4-thinking-br-sp` | — | 1,000,000 | 32,768 | reasoning |
| `sabia-4` | `sabia-4-2026-01-06` | 128,000 | 32,768 | function calling, structured outputs, web search, code execution, Data Ocean, image generation |
| `sabia-4-br-sp` | — | 128,000 | 32,768 | unknown |
| `sabiazinho-4` | `sabiazinho-4-2026-01-06`, `sabia-4-small`, `sabiazim-4` | 128,000 | 32,768 | web search |
| `sabiazinho-4-br-sp` | — | 128,000 | 32,768 | unknown |

A capability missing from the table is unknown, not refused: Maritaca AI's pages document function calling and structured outputs with `sabia-4` only, and say the `-br-sp` variants match their base model. S5 Nano has no `-br-sp` variant. With `price_source_maritaca` on, the context window, the maximum output and the capabilities appear in **Model catalog** and `GET /api/v1/admin/pricing`.

An answer that names another ID of the same model (`sabiazinho-4` for a request to `sabia-4-small`) is priced as the requested one.

## Pricing

Maritaca AI publishes its prices in BRL per million tokens, and no public catalog lists them. The gateway carries the list and converts it to USD, the currency of the ledger and budgets.

### `price_source_maritaca` flag

| Field | Value |
| --- | --- |
| What it does | Prices Maritaca AI models from the provider's published list: BRL per million tokens, converted to USD at `fx.price_rates.BRL`, with the cached-input price, the night prices, and the Flex and Batch tiers |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Each target of a `maritaca` connection on the official base URL gets a price (`source: provider_docs`, `confidence: provider_published`); valuation records the USD amount and the BRL amount; context window and maximum output appear in the model catalog |
| When off | Maritaca AI targets have no price unless the [manual price book](/docs/features/pricing/) has one; their cost stays unknown |
| Requires | Nothing else; operator control. Valuation needs `usage_valuation`; the pricing view needs `automatic_price_catalog` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/price_source_maritaca` when `feature_management` is on; applies to the next request |

```yaml
features:
  price_source_maritaca: true
  usage_valuation: true
fx:
  price_rates:
    BRL: "5.4984"                  # your BRL per USD; this is the default
```

A manual price book entry for the same provider and model wins over the list, and is the whole price, in USD.

### How a call is priced

1. **Standard prices** apply by default.
2. **Night prices** apply when the request is sent from 22:00 to 06:00 Brasília time (UTC-3): about 30% less on uncached input and output. The gateway takes the time when it sends the request.
3. **Flex and Batch** apply when the answer reports `service_tier: "flex"` or the request ran in a provider batch: 50% less on uncached input and output, at any hour.
4. **Cached input** (`prompt_tokens_details.cached_tokens`) keeps its own price in every window and tier: 90% off on S5 and S5 Nano, 75% off on the other models.

The discounts never combine: night, Flex and Batch exclude each other, and none of them applies to cached input. An answer without a cache counter is priced as all uncached input, which never understates the cost.

| Model | Input | Cached input | Output | Night input / output | Flex and Batch input / output |
| --- | --- | --- | --- | --- | --- |
| `S5` | 0.50 | 0.05 | 2.50 | 0.35 / 1.75 | 0.25 / 1.25 |
| `S5-nano` | 0.10 | 0.01 | 0.60 | 0.07 / 0.42 | 0.05 / 0.30 |
| `sabia-4-thinking` | 5.00 | 1.25 | 40.00 | 3.50 / 28.00 | 2.50 / 20.00 |
| `sabia-4` | 5.00 | 1.25 | 20.00 | 3.50 / 14.00 | 2.50 / 10.00 |
| `sabiazinho-4` | 1.00 | 0.25 | 4.00 | 0.70 / 2.80 | 0.50 / 2.00 |

BRL per million tokens, from Maritaca AI's prices page, read on 2026-11-29. The `-br-sp` variants carry their own published prices, 30% higher (for example `S5-br-sp` 0.65 / 0.065 / 3.25).

### Example

A `sabia-4` call at 14:00 Brasília time with 1,000 input tokens (400 of them cached) and 100 output tokens:

- BRL: (600 × 5.00 + 400 × 1.25 + 100 × 20.00) ÷ 1,000,000 = **R$ 0.005500**.
- USD at 5.4984: **US$ 0.001000291**.

The same call at 23:00 costs (600 × 3.50 + 400 × 1.25 + 100 × 14.00) ÷ 1,000,000 = **R$ 0.004000** (US$ 0.000727484).

The valuation reports `amount_usd`, `native_currency: BRL` and `native_amount`; the frozen rate keeps `native_per_usd` and, at night, `price_window: night`. A later change of the rate never revalues a recorded call.

### Conversion rate

| Parameter | Default | Allowed values | Effect | Where |
| --- | --- | --- | --- | --- |
| `fx.price_rates.<CODE>` | `BRL: "5.4984"` (ECB reference rates of 2026-11-27) | A positive decimal string, up to 6 integer and 6 decimal places; `<CODE>` is EUR or an ECB reference currency, not USD | Units of that currency per USD used to convert a provider's published prices to USD | YAML; read-only in **Display currency** and `GET /api/v1/admin/fx` (`price_rates`) |

The gateway never fetches this rate: it stays the one you set, so recorded costs are reproducible. Use the rate your card or bank charges for Maritaca AI's invoices. The [display currency](/docs/features/display-currency/) layer is separate: it shows USD amounts in another currency at the day's ECB rate.

### Budgets

Budgets reserve and settle with the [approved rates](/docs/features/budgets-and-tpm/#approved-rates) in `quotas.rates`, in USD. For a Maritaca AI model, approve the standard prices converted at your rate (the USD values shown in **Model catalog**), with `service_tiers` for `flex` and `batch`. A reservation at the standard price is never below a night or Flex charge.

## Limits

- The price list is the one read on 2026-11-29; when Maritaca AI changes its prices, add a [manual price book](/docs/features/pricing/) entry until the gateway's list is updated.
- Built-in tool charges are not priced; such calls keep an unknown cost.
- Maritaca AI's `GET /api/models` lists the nine base and `-br-sp` IDs, not the older names (`sabia-4-small`, `sabiazim-4`) nor the dated snapshots.

## See also

- [Providers](/docs/features/providers/)
- [Service-tier pricing](/docs/features/service-tier-pricing/)
- [Manual price book](/docs/features/pricing/)
- [Display currency](/docs/features/display-currency/)
- [Batches](/docs/features/batches/)
