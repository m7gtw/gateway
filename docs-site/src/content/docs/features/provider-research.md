---
title: "Public provider research"
description: "Use /registry/providers to browse original public providers, published model endpoints and their model/service rate listings. Open a provider for its origina..."
---

Use `/registry/providers` to browse original public providers, published model endpoints and their model/service rate listings. Open a provider for its original offers, limits, features and native cache/batch/context/service-rate parameters.

- This is source-backed research, separate from [configuring provider connections](/docs/features/providers/).
- A listing, endpoint or documentation link is not proof of adapter support, credentials, account availability, health or permission to run inference.

## Enable and navigate

### `model_registry_providers` flag

| Field | Value |
| --- | --- |
| What it does | Publishes source-attributed provider research and comparable offer statistics at `/registry/providers` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Any visitor reads `GET /v1/registry/providers` and `GET /v1/registry/providers/{id}`, built from the captured public sources; no provider is called |
| When off | Provider pages and APIs answer `404 feature_disabled` (`Public provider research disabled`); model research and the private provider editor keep their own flags |
| Requires | `model_registry` (otherwise the configuration is refused with `model_registry_providers requires model_registry`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_registry_providers` when `feature_management` is on |

```yaml
features:
  ui: true
  model_registry: true
  model_registry_providers: true
```

`model_registry_providers` is a default-off operator disclosure control, requiring `model_registry`; advanced research filters are independent. Normal YAML/API/console feature management applies. No new persistence migration or parameter root is introduced. Public model list/detail metadata exposes only `providers_enabled`, allowing navigation without administration/session requests. Flag-off returns 404 for provider pages/APIs; ordinary model research and the private provider editor retain their own flags/contracts.

The directory supports public text search, an exact published-endpoint selector, sortable provider/model/offer/price-coverage counts and bounded pagination. Provider detail supports offer search and endpoint filtering, paging, links to original model details, published documentation/API metadata and expandable native rate details. Apply/reset and back/forward preserve shareable validated URLs. Endpoint metadata is displayed literally; there is no network probe or provider call.

## Read the versioned API

```sh
BASE_URL='http://localhost:8080'
curl --fail-with-body -sS --get "$BASE_URL/v1/registry/providers"   --data-urlencode 'endpoint=/v1/chat/completions'   --data-urlencode 'sort=input_lowest' --data-urlencode 'direction=desc'   --data-urlencode 'limit=50' --data-urlencode 'offset=0'
```

A provider has a stable opaque `p_` plus 64-hex identifier derived from its exact source provider ID. Case, region and protocol variants remain separate; names are not normalized into one presumed account. GET `/v1/registry/providers/{id}` returns the selected provider and its flat original offer rows, each with `model_group_id`, source `model_id`, optional published `mode` and the complete safe `offer`.

| Query | Directory | Provider detail |
| --- | --- | --- |
| `q` | Case-insensitive provider ID/name search, at most 256 UTF-8 bytes | Source offer/model search with the same bound |
| `endpoint` | Exact published path; matches providers with an original listing for that path | Same-offer path match |
| `limit`, `offset` | Canonical integers: 1–200 (default 50), 0–10000 (default 0) | Same bounds |
| `sort` | `provider` (default), `models`, `offers`, `input_lowest`, `output_lowest`, `cache_read_lowest`, `cache_write_lowest` | Not accepted |
| `direction` | `asc` (default), `desc` | Not accepted |

Endpoint selectors are at most 2048 ASCII bytes, start with `/`, use the published path character profile and reject double slashes, dot segments, query strings and fragments. They are endpoint identifiers, not arbitrary URLs. Valid absent labels/paths return an empty result; unknown query fields, duplicates, malformed or noncanonical selectors are 400. Invalid or unknown provider IDs are 404. See [OpenAPI](/docs/api/) for exact schemas.

Both responses preserve original `sources`, `method`, `warnings`, `providers_enabled:true` and filtered/page `total`, `limit`, `offset`. Directory `facets.supported_endpoints` is the full-source set before filtering. Provider counts/coverage always describe its full captured source inventory, not only the search page. Search/pagination never silently changes a comparison denominator. Public requests carry request/trace IDs and no-store responses; they do not authenticate a gateway model call.

## Published facts and unknowns

The primary original cost map supplies exact provider IDs, model/service offers, declared modes, `supported_endpoints` and allowlisted native rate parameters.

- **Endpoints.** Empty endpoint arrays mean not published, not unsupported. Paths are publisher model metadata, not our adapter coverage or a protocol translation promise.
- **Modes.** Safely identified decision/evaluation, search, guardrail and vector-store listings retain their published mode; only specification/fallback control records or invalid identities are excluded. The catalog does not classify an unfamiliar mode as a non-model and silently discard it.
- **Unknowns.** Unknown limits, features and rates remain unknown.
- **Rates.** Each native rate keeps its original amount, currency, unit, parameter and condition, including the explicitly published guardrail per-unit condition profile; cache/batch/context/service variants are not silently converted into standard rates or totals.

If exact public metadata enrichment is enabled in [source policy](/docs/features/public-model-research/#enable-and-configure), an exact models.dev provider match may supply a display name, documentation URL and published API base URL. Each is captured with the same immutable source snapshot/hash/freshness as the response.

No cross-provider alias mapping, configured account URL, environment variable list, SDK execution, secret or credential is projected. URLs require the safe HTTPS profile; unsafe or absent facts stay unknown. URLs with template placeholders are omitted as unknown. A published ordinary API base URL still needs operator configuration and compatible protocol/capabilities before use.

The optional source failure/disable policy remains the [catalog contract](/docs/features/public-model-research/#rates-and-source-coverage): a valid previous optional snapshot remains available only with its original hash/time and explicit stale status after refresh failure. With no valid optional snapshot or enrichment disabled, no enriched fields or successful optional-source claim is retained; a valid primary catalog can remain available with an explicit warning. Sources retain full original licensing notices. No new external source or arbitrary egress selection is added.

## Understand lowest-listed-price coverage

Each of the four price columns is independent: base input, output, cache read and cache creation. Comparisons use only the exact corresponding **USD per-token base parameter**, with no condition. DBU, media-token, batch, long-context, service-tier and other native dimensions are retained in details but excluded from these incomparable summaries.

For each exact nonempty published mode and source model-label group, take each provider's minimum eligible original offer rate once. A group is comparable only if at least two distinct providers have that column's known rate. Duplicate offers from one provider do not create competitors. Label grouping is not proof of equivalent weights/deployments.

| Coverage field | Meaning |
| --- | --- |
| `priced_models` | Distinct label/mode groups where this provider publishes a comparable-unit base rate, including single-seller or mode-unknown groups |
| `eligible_models` | Groups with a nonempty published mode, this provider's rate and at least one other distinct priced provider |
| `lowest_models` | Eligible groups where this provider ties or achieves the minimum published rate |
| `tied_models` | Subset of lowest groups where at least one other provider has that same minimum |

The `*_lowest` sorts order the **raw lowest-model count**, not a percentage, average request cost or universal cheapest-provider score. The eligible denominator stays visible. No eligible groups means unknown comparative coverage and stays last in either direction; a known eligible provider with zero wins is a real zero count. Stable original provider identity breaks ties. Each column can select a different offer; combining its minima does not produce a valid request price.

This methodology describes source listing coverage, not model quality, availability, measured spend, free requests, discounts, invoices or routing recommendations. Use explicit original offers and the applicable workload estimator for planning; configure [routes and access](/docs/features/model-registry/) separately.
