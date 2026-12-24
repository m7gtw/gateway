---
title: "Advisory cost calculator"
description: "Estimate the base model rate for a stated quantity before sending a request. The calculator performs no inference, reserves no budget, writes no ledger and n..."
---

Estimate the base model rate for a stated quantity before sending a request. The calculator performs no inference, reserves no budget, writes no ledger and never changes historical spend. It identifies the rate and coverage behind the result; an estimate is not an invoice.

When published prices are missing for a supported quote, the calculator uses the [conservative pricing ladder](/docs/features/automatic-pricing/#price-and-token-estimates). It returns `status: estimated`, a USD total and the estimate basis.

## Enable and open

```yaml
features:
  external_model_catalog: true
  advisory_cost_calculator: true
  # Also needed only for configured-target quotes:
  automatic_price_catalog: true
```

The new flag defaults to false and is runtime-mutable through the normal feature API and Settings & sources. It is a global operator/catalog surface; global readers with `catalog:read` can calculate, while scoped team roles cannot see private global pricing. Flags do not grant permissions. Open **Model catalog**, choose a discovered model or an exact configured target, and select **Estimate cost**. The anonymous Hub remains metadata-only.

### `advisory_cost_calculator` flag

| Field | Value |
| --- | --- |
| What it does | Calculates exact advisory costs for a stated quantity, without billing or inference |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Model catalog → Estimate cost** and `POST /api/v1/admin/pricing/estimate` return a quote; no budget is reserved, no ledger is written and no provider is called with inference |
| When off | `POST /api/v1/admin/pricing/estimate` answers `404 feature_disabled` ("Advisory cost calculator is disabled") |
| Requires | `external_model_catalog` (otherwise the configuration is refused with `advisory_cost_calculator requires external_model_catalog`); `catalog:read` to calculate; for `source: configured` quotes also [`automatic_price_catalog`](/docs/features/automatic-pricing/#automatic_price_catalog-flag), without which those answer `404 feature_disabled` ("Configured quotes require the automatic price catalog") |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/advisory_cost_calculator` when `feature_management` is on |

```yaml
features:
  external_model_catalog: true
  advisory_cost_calculator: true
```

## Quantities and units

Choose one profile; the API rejects mixed fields rather than guessing conversions.

| Profile | Request fields | Published unit |
| --- | --- | --- |
| Text | `input_tokens`, `output_tokens` as canonical integer strings; at least one supplied, omitted other defaults to0 | USD per million text tokens |
| Media | Decimal-string `quantity` plus matching explicit `unit` | Per image, character, audio second or video second only when the source publishes that supported unit |

Counts accept up to18 integer digits; media quantity additionally accepts up to9 fractional digits. No signs, exponents, whitespace, nulls or JavaScript numeric coercion. Optional `requests_per_day` is an integer string defaulting to1. Daily and **30-day** planning amounts are exact server-derived values, not a calendar-month bill.

The server uses rational arithmetic and renders exact decimal USD strings. For an illustrative rate of1.50/6.00 USD per million input/output tokens, 1,000,000 input and250,000 output tokens cost3 USD at the base rate; ten such requests/day give30 USD/day and900 USD/30days. These are worked arithmetic values, not a claim about any provider's current price.

## Source identity and review

POST `/api/v1/admin/pricing/estimate` selects one exact public source (`openrouter`, `deepinfra`, `cost_map`, `modelsdev`) plus its exact `model_id`, or `source:configured` plus `alias`, `provider_id` and `model_id`. The latter reuses automatic resolution/voting and the enabled manual price book, whose entry in effect wins (`manual_fallback: true`, plus `override: true` when it replaced an available automatic price).

Identifiers are bounded to 4096 UTF-8 bytes inside a 16 KiB JSON body. The server accepts no client price or URL and uses only approved catalog origins.

| Request field | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `source` | none: required | `openrouter`, `deepinfra`, `cost_map`, `modelsdev`, `configured` | The one source whose rate is quoted |
| `model_id` | none: required | 1–4096 UTF-8 bytes | The exact model ID at that source, or the configured target's upstream model |
| `alias`, `provider_id` | none | 1–4096 UTF-8 bytes; required with `source: configured`, refused otherwise | The configured alias and provider connection to quote |
| `input_tokens`, `output_tokens` | omitted one is `0` | Canonical integer strings, up to 18 digits; at least one for a text quote | Text quantities |
| `quantity`, `unit` | none | `quantity`: decimal string, up to 18 integer and 9 fractional digits; `unit`: `per_image`, `per_character`, `per_audio_second` or `per_video_second`; both together, never with token counts | Media quantity |
| `requests_per_day` | `"1"` | Canonical integer string | Multiplier for the daily and 30-day projections |
| `service_tier` | `default` (standard rate) | `default`, `priority`, `flex`, `batch`, `provisioned`; `fast` is read as `priority`; text quotes only | The tier whose published rate is quoted (`provisioned` is priced only by a manual price book entry) |
| `expected_basis_id` | none | 64 lowercase hex characters | Answers `409` when the reviewed rate basis has changed |

The response echoes selection `source`, identifies actual `rate_source` when relevant, preserves source URL/time/staleness/confidence, and provides `basis_id`. An optional `expected_basis_id` returns409 when that reviewed rate basis changes; it does not authenticate a payment or approve budget admission. Quantities and projections do not change rate identity. A new quote can be reviewed explicitly after a conflict.

Use API access for the complete session-authenticated curl example. With an existing private cookie jar and an exact selected published model:

```sh
BASE_URL='http://localhost:8080'
: "${COOKIE_JAR:?Use the existing administrative session cookie jar}"
: "${MODEL_ID:?Choose the exact model ID from the selected source}"
jq -n --arg id "$MODEL_ID" '{source:"openrouter",model_id:$id,input_tokens:"1000000",output_tokens:"250000",requests_per_day:"10"}' |
  curl --fail-with-body -sS -b "$COOKIE_JAR" -H 'Content-Type: application/json' \
  --data-binary @- "$BASE_URL/api/v1/admin/pricing/estimate"
```

No provider API key is needed for these public-source reads. Existing snapshots retain the bounded cache policy; the calculator does not bypass TTL or fetch from arbitrary input URLs. For a direct public source with no usable snapshot, 503 is an error rather than a zero quote.

Configured targets use the resolved price, including an effective manual price. An unresolved configured rate returns HTTP 200 with an unknown result and no total.

## Coverage and unknowns

- **Available:** all applicable requested quantities have supported rates; exact totals and projections are shown. This describes numeric quote coverage, not provider/account/model availability.
- **Partial:** known components have an explicit known subtotal; missing coverage never becomes a grand total.
- **Unknown:** missing/unsupported rates remain unknown, including uncorroborated all-zero community rows under the existing policy.
- **Catalog disagreement.** The quote warns when enabled community rates disagree by more than 1%. A quote priced by the higher-rate rule records `confidence: higher_of_disagreeing`.

First-party published zero and corroborated/manual rates retain their existing provenance rules. A stale snapshot may support a clearly labeled reference quote; it never proves the current charge. Public single-source quotes are not a voting/corroboration guarantee.

Text quotes accept optional `service_tier` (`default`, `priority`, `flex`, `batch`; `fast` is read as `priority`): the quote then prices that tier's published rate with its own source, echoes `service_tier`, and stays unknown (`service_tier_unpriced`) when no source publishes the tier. Warnings name the tier covered (`standard_service_tier_only` or `service_tier_<tier>_only`); see [service-tier pricing](/docs/features/service-tier-pricing/).

Use the full input token count, including cached tokens, to select the published context tier. Above the threshold the quote applies that tier to both input and output. A missing price in the applicable tier leaves the quote unknown.

Coverage excludes separate cache pricing, image-token dimensions, hosted tools, contract discounts, taxes and provider minimum billable durations and rounding. Enter the quantities yourself. Use measured usage, approved enforcement prices and [billing reconciliation](/docs/features/native-billing-imports/) for their separate financial purposes.

The console clears the quote when the selection, identity or permissions change. It displays the amount returned by the API.

See [registry](/docs/features/model-registry/), [automatic pricing](/docs/features/automatic-pricing/), [manual price book](/docs/features/pricing/) and [valuation](/docs/features/usage-valuation/).

## Public same-workload planning

The separate [public workload calculator](/docs/features/workload-comparison/) uses original source offers under `model_registry_cost_comparison` (needs `model_registry`), independently of this protected interface. It reuses exact arithmetic but has no configured/manual source input, private alias or price-book disclosure. Public all-known-zero text sets remain uncorroborated/unknown, and published bounds/partial coverage control ranking. This page's private configured/manual normalization and authority are unchanged.
