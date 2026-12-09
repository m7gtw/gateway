---
title: "Compare public model listings"
description: "Open /registry/compare to select up to six original public model/service groups and inspect their offers side by side. Selection order is preserved in a shar..."
---

Open `/registry/compare` to select up to six original public model/service groups and inspect their offers side by side. Selection order is preserved in a shareable URL.

- Named limits, native base/cache prices, source modalities/features and lifecycle facts retain unknowns and provider variation.
- This is research, not a gateway model call, private account inventory, combined provider deployment, workload price or quality guarantee.

## Enable and select

### `model_registry_compare` flag

| Field | Value |
| --- | --- |
| What it does | Publishes a comparison of one to six selected public models at `/registry/compare`, with optional attributed general ECI |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Any visitor reads `GET /v1/registry/compare`; with `include_general_eci=true` the gateway also fetches the Epoch ECI profile under the `model_rankings` fetch and cache policy. No model is invoked |
| When off | `GET /v1/registry/compare` answers `404 feature_disabled` (`Public model comparison disabled`), and `compare_enabled` hides the navigation |
| Requires | `model_registry` (otherwise the configuration is refused with `model_registry_compare requires model_registry`); not `model_rankings` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_registry_compare` when `feature_management` is on |

```yaml
features:
  ui: true
  model_registry: true
  model_registry_compare: true
```

`model_registry_compare` defaults to false and is an operator disclosure control. It requires the public registry only; private catalog/rankings, provider research and advanced filter flags are independent. Normal YAML/API/console feature management applies. There is no new migration or Config parameter root. Source model/provider list/detail responses include only safe `compare_enabled` navigation availability; anonymous pages never query sessions or administration.

Search the public source catalog, add one to six models, remove or reorder them, and copy the resulting URL. Exact opaque model-group IDs are used, never private aliases or arbitrary endpoint URLs. Duplicate/malformed selections are rejected; a valid ID missing from the current source returns 404 without silently dropping a column. The empty page offers selection controls and makes no comparison or benchmark request until a model is chosen. No provider invocation occurs on page load or selection.

## Read the API

GET `/v1/registry/compare` accepts required `models`, a comma-separated ordered list of 1–6 unique `m_` plus 64-hex IDs, and optional exact lowercase `include_general_eci=true|false` (default `false`). IDs/commas are at most 401 ASCII bytes. Repeated or unknown query fields are 400. Discover actual IDs from the public model list, rather than constructing them from a model name.

```sh
BASE_URL='http://localhost:8080'
MODELS="$(curl --fail-with-body -sS "$BASE_URL/v1/registry/models?limit=2"   | jq -er '[.models[].id] | select(length > 0) | join(",")')"
curl --fail-with-body -sS --get "$BASE_URL/v1/registry/compare"   --data-urlencode "models=$MODELS"   --data-urlencode 'include_general_eci=false'
```

The response has `sources`, `method`, `warnings`, `compare_enabled:true`, `general_eci_requested`, optional shared `general_eci_source` and ordered `models`. Each item contains the complete safe original `model` (all offers, all matching offer IDs and independently attributed columns) and `general_eci` status/result. Responses are no-store and return request/trace IDs. Flag-off is 404; no valid required source snapshot is 503. See [OpenAPI](/docs/api/).

## Read comparisons correctly

A price column uses only its exact comparable base USD/text-token parameter; each selected minimum identifies its original offer/provider. Named input/output limit columns select their corresponding largest published value, with no `max_tokens` fallback. Release dates require an exact published source fact. Column extrema may come from different offers: they cannot be combined into one real deployment or request price.

Feature cells preserve published yes/no/unknown counts and source-offer identities. A feature present on one provider is not automatically true for every offer. Modalities and lifecycle also retain per-offer differences. Native media/DBU/batch/context/service/guardrail rates remain original offer details and do not silently enter base USD/token columns. A zero listed rate is not a complete free-call promise. Mixed modes/units/profiles are not an apples-to-apples quality or workload comparison. See [research columns](/docs/features/public-model-research/#filter-and-sort-research-offers) and [provider rate coverage](/docs/features/provider-research/).

## Optional original general ECI

General ECI is **off by default per request**. Select the explicit checkbox or set `include_general_eci=true` to request the original [Epoch Capabilities Index](https://epoch.ai/eci) profile. The public comparison flag itself authorizes this public-source publication. It does not require or bypass the private rankings API, roles or flags; those interfaces keep their own authorization. No private usage, model alias or credential is sent to Epoch.

Only an exact literal source model ID in published `chat`/`completion` mode can match. Similar names, reasoning settings, dates, provider prefixes and casing are not guessed or fuzzily joined. A matching label is not proof of identical deployed weights/settings. The result preserves original source identity/name, exact decimal ECI points, published interval/date and its position in the full captured profile's deterministic score-descending/source-ID order. It is not re-ranked within your selection. ECI is neither a percentage nor a scale capped at 100.

| Status | Meaning |
| --- | --- |
| `not_requested` | Include is false; no Epoch request was made |
| `not_applicable` | Published mode is not eligible; an all-ineligible selection does not fetch Epoch |
| `unavailable` | No valid optional source capture can be served; the model comparison remains available with a warning |
| `unmatched` | Valid optional capture, no exact eligible source ID match; not a low-quality verdict |
| `matched` | Original result preserved with the shared source metadata |

A successfully served shared `general_eci_source` preserves original source/data URL, CC BY4.0 license and attribution, method/window/unit, archive SHA256, successful capture time, explicit stale state and warnings. Capture time is not evaluation recency. Source interval/sample/coverage limitations and benchmark selection/reporting/training bias remain relevant; no unknown trial count, confidence level or model quality is invented. Unmatched rows do not inherit another model's score. The source is fetched only once for the selection, not once per column.

Coding and same-run cost/value profiles are separate ([coding value benchmarks](/docs/features/coding-value-benchmarks/)). This general profile does not claim those dimensions, combine unrelated scales or derive value from a token list price. See [source methodology](/docs/features/model-rankings/#provenance-method-and-coverage).

## Source policy, deadlines and failure

Public model capture uses the existing typed `model_registry` source policy. Optional ECI reuses the existing typed `model_rankings` fetch/cache policy (defaults 30s/15m); YAML and the explicitly flagged global [rankings settings editor/API](/docs/features/model-rankings/#configure-fetch-policy) remain its management boundary. Enabling private management prerequisites is needed only to use that writer, not to read public comparison.

One outer registry operation budget covers required primary, optional metadata and ECI lookup; Epoch is additionally capped by its own fetch policy. Lookup/admission waiting consumes this common budget, rather than resetting the clock for another source.

**When a source fails or the budget runs out:**

- Internal budget expiry may serve a retained valid original source only as marked stale, preserving its original hash/time.
- Original caller cancellation always wins, including warm-cache and admission paths.
- Missing optional ECI is explicit partial coverage; it never becomes zero or erases valid model facts.
- A required-source outage with no accepted snapshot remains 503.

Existing source licensing, fixed origins, bounded parsers, ID propagation and telemetry privacy apply.

Disable the comparison switch to stop new public comparison reads. This does not unpublish local aliases, mutate provider routing/prices, change budgets or stop inference. Copies visitors already made cannot be recalled. The whole registry's remaining workload/coding/value/change workflows and final integration acceptance remain separate deliveries.
