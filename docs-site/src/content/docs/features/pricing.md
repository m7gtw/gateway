---
title: "Manual price book"
description: "The manual price book records by hand the prices that automatic pricing does not cover. A manual entry is an explicit value, so it wins over the automatic pr..."
---

The manual price book records by hand the prices that [automatic pricing](/docs/features/automatic-pricing/) does not cover. A manual entry is an explicit value, so it wins over the automatic price for the model it names. Flag: `manual_price_catalog`.

Typical cases:

- An open source model on a provider that does not publish a price.
- A contract with its own rate.

## How to use it

### `manual_price_catalog` flag

| Field | Value |
| --- | --- |
| What it does | Prices exact provider/model pairs with operator-reviewed USD text-token rates, or one media unit price |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | An entry in effect wins over every automatic price for what it prices, and the answer says `source: manual`; global admins and viewers see the book in **Settings & sources** (an operator sees no prices) |
| When off | No entry prices anything and none is listed; models keep their automatic price or stay unknown. The `price_book:` YAML is still validated |
| Requires | Nothing else. [Price book management](/docs/features/price-book-management/#price_book_management-flag) requires this flag |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/manual_price_catalog` when `feature_management` is on |

:::caution[Data integrity]
Turned off, models priced only by your `price_book` get an unknown cost. Keep it on. The gateway logs a warning naming this flag when it starts, or when the flag is changed at run time, with the flag off. See [feature flags and data integrity](/docs/reference/feature-flag-integrity/).
:::

### Text-rate entries in `price_book`

```yaml
features:
  manual_price_catalog: true
price_book:
  - provider_id: deepinfra
    model_id: lab/open-model
    input_per_million: "0.10"
    output_per_million: "0.35"
    effective_from: "2026-10-23T00:00:00Z"
    source_url: https://deepinfra.com/models/lab/open-model
```

The numbers are only an example: use the values verified on the provider's page.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `provider_id` + `model_id` | required | `provider_id`: up to 128 letters, digits, `.`, `_` or `-`, starting with a letter or digit; `model_id`: 1 to 200 characters with no whitespace; one entry per pair | The provider connection and the exact upstream ID. The same model on DeepInfra, OpenRouter and Groq has different entries |
| `input_per_million`, `output_per_million` | required for a text entry | A non-negative decimal as a string, up to 9 integer digits and 9 decimal places | USD per million text tokens |
| `effective_from` | required | An RFC3339 date | The date from which the rate applies; a future rate does not apply before then |
| `source_url` | required | Public HTTPS, without credentials, query or fragment | Where the rate was verified |
| `service_tiers` | none | `priority`, `flex`, `batch` | Tier prices, described below |

An entry may add `service_tiers` (`priority`, `flex`, `batch`), each with `input_per_million` and `output_per_million` and optional `cache_read_per_million` and `cache_write_per_million`. A tier price wins over the catalog's price for that tier; a tier the entry leaves out keeps the catalog's price. See [service-tier pricing](/docs/features/service-tier-pricing/).

## Media models no catalog prices

Some media models are in no catalog. The community cost map lists only Replicate's chat models, for example, and none of the Replicate image models the gateway serves on `/v1/images/generations`. For such a model, an entry may carry one media unit price instead of text rates:

```yaml
price_book:
  - provider_id: replicate
    model_id: black-forest-labs/flux-schnell
    unit: per_image
    unit_price: "0.003"
    effective_from: "2026-01-01T00:00:00Z"
    source_url: https://replicate.com/black-forest-labs/flux-schnell
```

The price is only an example: check it on the model's page.

The Seedream image models on Volcengine Ark and BytePlus ModelArk are priced this way too; [their section](/docs/features/providers/#seedream-images-on-volcengine-ark-and-byteplus-modelark) lists the per-image prices.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `unit` | none (the entry is text rates) | `per_image` (images returned), `per_character` (characters spoken), `per_audio_second` (seconds transcribed) or `per_video_second` (seconds rendered) | Makes the entry a media price in that unit |
| `unit_price` | required with `unit` | A non-negative decimal as a string, up to 9 integer digits and at most 9 decimal places | USD per unit |

A media entry has no `input_per_million`, `output_per_million` or `service_tiers`; the gateway rejects an entry that mixes them, a `unit_price` without a `unit` and any other unit. The entry prices only an alias that serves that media capability alone (`capabilities: [images]` for `per_image`), never a text alias of the same model, and never in another unit. It wins over a catalog that publishes the unit, or token prices, for that model.

Valuation counts the units from the answer, as for a catalog price: the images in `data[]` and the seconds a transcription reports. Without a count the cost stays unknown, never zero.

An explicit `unit_price: "0"` is accepted, as for text rates, and values the model at zero: write it only when the provider publishes the model as free. Price only a model billed per unit: a Replicate model billed by hardware time has no per-image price, so leave it without an entry and its cost stays unknown.

The gateway rejects negative or non-numeric rates, duplicate entries and more than 10,000 rows. An entry can exist before the connection, but it creates neither a provider nor an alias. The YAML is validated even with the flag off.

In the console, global admin and viewer see the list in **Settings & sources**. To edit from the console, with history, turn on [price book management](/docs/features/price-book-management/).

## When the manual price is used

- **Whenever an entry is in effect** for that connection and model (`effective_from` reached, `manual_price_catalog` on). It wins over every automatic price for what it prices:
  - the catalogs;
  - an approved [catalog review](/docs/features/catalog-review/) rate;
  - a provider's documented free tier.

  Without an entry, the automatic price applies.
- What it prices, it prices whole: text-token rates (with the tiers it names), or one media unit. The catalog's cache, media-token and long-context prices for that model are not mixed into a manual text rate, so cached or media tokens it does not price stay unknown.
- The response identifies `source: manual` and `manual_fallback: true`. When an automatic price was available and the entry replaced it, it also says `override: true`, and the catalogs' votes stay listed. A manual rate replacing the higher automatic rate also reports `override: true` and retains the catalog disagreement warning.
- With [valuation](/docs/features/usage-valuation/) on, the manual price goes into the per-event estimate, frozen at the time of the call, with the same `source`, `manual_fallback` and `override`; with the [span store](/docs/features/traces/), the request and attempt spans carry `price.source: manual` and, for an override, `price.override: true`. Changing the YAML later does not reprice the past.
- To go back to the automatic price for a model, remove its entry. An entry effective in the future changes nothing until its date.
- The manual price is a reference: the `cost` [routing strategy](/docs/features/routing-strategies/) ranks targets by the price that wins, but [budgets](/docs/features/budgets-and-tpm/) use separate approved rates.

## Good practices

1. Check the upstream ID, unit, currency and effective period on the provider's official page.
2. Record the link and the rate in a code review.
3. Run `gateway validate` before applying.
4. Do not copy one provider's rate to another: the same model costs differently at each intermediary.

If `gateway validate` refuses the book, the message names the entry:

| Message | Cause |
| --- | --- |
| `price_book exceeds 10000 entries` | More than 10,000 rows |
| `invalid or duplicate price_book entry for "<provider>"/"<model>"` | A malformed `provider_id` or `model_id`, or a second entry for the same pair |
| `... requires nonnegative decimal USD rates per million text tokens` | A text entry without valid `input_per_million` and `output_per_million` |
| `...: unit_price requires a media unit` | `unit_price` without `unit` |
| `...: unit must be one of per_image, per_character, per_audio_second or per_video_second` | Another unit |
| `...: a media unit price takes no text rates or service tiers` | A media entry that mixes text rates or tiers |
| `... requires effective_from RFC3339` | A date that is not RFC3339 |
| `... requires a public HTTPS source_url without credentials or query` | A `source_url` that is not public HTTPS |

The community cost map helps you discover prices, but it does not prove the rate contracted for your account.

## Limits

- One unit per entry: text-token rates, or one media unit price. Token-priced image models such as GPT Image are priced by the [automatic catalog](/docs/features/automatic-pricing/#media).
- It is neither an invoice nor a ledger. The real invoice comes in through [billing imports](/docs/features/native-billing-imports/).

## See also

- [Automatic pricing](/docs/features/automatic-pricing/).
- [Price book management](/docs/features/price-book-management/).
