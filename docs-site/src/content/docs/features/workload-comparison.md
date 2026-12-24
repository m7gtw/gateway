---
title: "Compare workload base costs"
description: "Use /registry/calculator to compare the same billable-unit workload across original public offers. This does not run a model, tokenize a prompt, reserve budg..."
---

Use `/registry/calculator` to compare the same billable-unit workload across original public offers. This does not run a model, tokenize a prompt, reserve budget, change prices or produce an invoice.

- **Scope:** the complete applicable source catalog, or one to six model/service groups you choose.
- **Results:** exact per-request, daily and thirty-day base costs, with source/rate identity and qualification.

## Enable and enter a workload

### `model_registry_cost_comparison` flag

| Field | Value |
| --- | --- |
| What it does | Publishes a same-workload advisory comparison of exact public base-unit costs at `/registry/calculator` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Any visitor posts a workload to `POST /v1/registry/cost-comparison` and gets per-request, per-day and 30-day projections from the public sources; no usage, budget or billing event is created |
| When off | `POST /v1/registry/cost-comparison` answers `404 feature_disabled` (`Public workload comparison disabled`), and `cost_comparison_enabled` hides the navigation |
| Requires | `model_registry` (otherwise the configuration is refused with `model_registry_cost_comparison requires model_registry`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_registry_cost_comparison` when `feature_management` is on |

```yaml
features:
  ui: true
  model_registry: true
  model_registry_cost_comparison: true
```

The operator flag defaults to false, requires the public registry and is independent of the private calculator, comparison, provider-directory and advanced-filter switches. Normal YAML/API/console flag management applies. There is no new migration/Config root. Safe `cost_comparison_enabled` public navigation metadata avoids administration/session requests.

Enter either text input/output counts or a scalar-media quantity/unit, plus requests per day:

| Input | Rule |
| --- | --- |
| Text input/output counts | Text strings with at most 18 integer digits; an omitted text side becomes zero |
| Media quantity | Up to 9 fractional digits |
| Media unit | `per_image`, `per_character`, `per_audio_second`, `per_video_second` |
| Requests per day | Defaults to 1 |

No exponent, sign, leading zero, whitespace, JSON numeric quantity or null is accepted. These are hypothetical billable-unit profiles, not provider request bodies or an inference-support guarantee.

The browser submits a read-only POST and renders server amounts/order without financial floating arithmetic. It supports profile/scope/selection changes, pagination, shareable workload URLs, source details and explicit review when a held rate basis changes. Shared URLs contain your selected public IDs and entered planning quantities, not keys, prompts or observed private usage.

## Versioned read-only API

```sh
BASE_URL='http://localhost:8080'
curl --fail-with-body -sS -X POST "$BASE_URL/v1/registry/cost-comparison"   -H 'Content-Type: application/json'   --data-raw '{"all_models":true,"input_tokens":"1000","output_tokens":"500","requests_per_day":"10000","limit":50,"offset":0}'
```

The strict body is at most 16KiB:

- Select `models:[returned-source-ids]` with 1–6 unique ordered opaque IDs, or `all_models:true`. `all_models:false` may accompany selected models; true cannot.
- Text counts and media quantity/unit are mutually exclusive.
- `limit` is a canonical JSON integer 1–200 (default 50), `offset` 0–10000 (default 0).
- Optional `expected_basis_id` is a 64-hex current rate/scope basis.

Unknown/duplicate/malformed fields are 400; a missing selected source ID is 404. The request never accepts client rates, source URLs, private aliases, configured/manual sources or credentials. See [OpenAPI](/docs/api/).

The response includes original `sources`, `method`, `warnings`, `cost_comparison_enabled:true`, global `basis_id`, applied `scope`, full-source `coverage`, normalized `workload`, page metadata and per-offer `rows`. Each row identifies `model_group_id`, original `model_id`, `offer_id`, `provider`, declared mode, compatibility/reasons and an exact advisory quote. Source/profile coverage counters are independent of your quantities/page; they are not competitive-rank counts.

All-source scope includes applicable declared profiles with at least one actual native USD base rate, retaining incomplete/uncorroborated-zero rows and explicitly counting excluded models/offers. Selected scope retains all selected offers, including unknown or non-applicable ones. The original public listing identity and declared mode are preserved; decision/evaluation/rerank services are not blanket-excluded when they publish applicable base-token fields.

## Arithmetic and coverage

Text uses exact corresponding input/output base USD token rates from the **same original offer**. Scalar media uses the supported flat base profile for that native unit; ambiguous/conflicting rates are not chosen opportunistically.

Daily amount is exact per-request base amount × entered daily count; thirty-day projection is daily × 30, not a calendar-month invoice. Canonical decimal strings and server rational arithmetic preserve tiny rates and large quantities without rounding or overflow into a browser float.

No input minimum from provider A is combined with an output minimum from provider B. A published long-context tier applies to both input and output when the full input count exceeds its threshold. An incomplete applicable tier leaves the cost unknown. No DBU conversion, estimated cache or nonstandard service tier, image-token formula, hosted tool fee, discount/margin/tax/minimum/rounding or other unimplemented dimension is added. Those exclusions stay explicit. Existing protected [single-target configured/manual estimates](/docs/features/cost-calculator/) retain their own permissions/provenance; private values never enter this anonymous table.

Literal zero rates remain visible source facts, but an uncorroborated all-known-zero community text rate set is an **unknown quote**, including a one-sided zero with the other rate unpublished. A synthetic embedding output zero is not rate evidence. Even a zero requested workload needs a valid actual rate/profile before it can become a known base amount. A supported zero arithmetic result still does not imply a complete free request or fixed-fee waiver.

## Qualification and ordering

| Row state | Meaning |
| --- | --- |
| Complete base quote + `compatible` | Declared base profile and requested published numeric bounds qualify; receives competitive rank by exact per-request amount |
| Complete base quote + `unknown` | Known base amount, but relevant requested bounds are not published; shown unranked, after qualified rows, in exact price order |
| Partial/unknown/conflict quote | Missing or ambiguous requested rate dimensions; known subtotal is explicitly incomplete, never a cheaper complete price |
| `incompatible` | Known requested input/output limits exceeded or an input-only profile is asked for output; no complete total/rank |
| `not_applicable` | Selected source offer does not implement this declared base-unit profile; no complete total/rank |

Named token limits are compared only with their corresponding positive requested count; `max_tokens` is not a substitute. Embedding/rerank positive output is incompatible. Positive scalar-media quantity has no typed media-quantity bounds in this base profile and therefore remains unknown/unranked, even when its native base amount is known; token limits are never converted into characters, images or seconds. Compatibility describes this published profile/bounds check, not provider health, availability, full request semantics or routing authorization.

Qualified complete amounts sort cheapest first, with stable source group/offer identity ties. Unranked complete unknown-bound rows remain a separate group; partial/unknown/incompatible/non-applicable rows never win by being treated as zero. The server calculates the whole admitted scope before pagination. `rank` is omitted for every row that does not meet the complete/compatible rule.

## Rate basis and changed prices

Global basis identifies the source content hash, finite pricing profile/unit and selected/all-source scope; per-offer quote basis additionally preserves original rate/limit identity. Quantities, daily count, page and capture time do not pretend the rate changed. A new source/profile/scope basis causes 409 **before totals** when `expected_basis_id` is supplied. The UI retains the held basis while quantities/period/pages change and requires explicit review/fresh calculation after 409; changing profile/selection starts a new basis.

Basis IDs are content fingerprints, not signatures, payment authority or reservations. A quote cannot authorize a later paid call or freeze a provider's future prices. Sources preserve successful hash/time and explicit stale state. The public source policy remains the existing typed [registry policy](/docs/features/public-model-research/#enable-and-configure).

## Bounds, privacy and failure

Planning admission uses the existing shared heavy-operation bound (four active heavy operations per process), before source projection/cloning/math. It is shared with existing heavy operations, not four dedicated planner workers. Saturation returns 503 without fetching sources. One existing registry operation budget covers admission, source lookup and computation; original caller cancellation takes precedence and every success/failure/drift/cancel path releases its slot. Budget/source failures return 503 instead of a falsely complete truncated ranking. No new arbitrary timer or concurrent background worker is introduced.

All responses are no-store and carry request/trace IDs. Source spans retain existing privacy/OTLP rules; planned quantities are not reported as model usage, and no identity, ledger, budget or billing event is created. No prompt/provider request, cookie, key or private configured price is sent to public feeds. A flag-disabled endpoint is 404; existing stale-source fallback remains explicit.
