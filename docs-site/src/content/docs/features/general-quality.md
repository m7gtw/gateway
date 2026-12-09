---
title: "Public general capability research"
description: "The public page /registry/quality presents the complete original general Epoch Capabilities Index (ECI) snapshot without an administrative login."
---

The public page `/registry/quality` presents the complete original general Epoch Capabilities Index (ECI) snapshot without an administrative login.

- It is a separately authorized public-source projection, independent of private catalog/rankings roles and the selected-model comparison.
- Source model names are original research identities, never private gateway aliases or an inference grant.

## Enable and query

```yaml
features:
  ui: true
  model_registry: true
  model_registry_general_benchmarks: true
model_registry:
  fetch_timeout: 30s
  cache_ttl: 15m
```

The new operator flag defaults to false and requires `model_registry`/`ui`. It does not enable private rankings, coding/value, publication of local aliases or actual model calls. The public registry's existing typed fetch/cache policy supplies YAML/API/console provenance and versioned management; no new policy parameter or database migration is introduced.

### `model_registry_general_benchmarks` flag

| Field | Value |
| --- | --- |
| What it does | Publishes the complete original general ECI leaderboard at `/registry/quality` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Any visitor reads `GET /v1/registry/quality`, fetched and cached under the `model_registry` fetch and cache policy |
| When off | `GET /v1/registry/quality` answers `404 feature_disabled` (`Public general benchmarks are disabled`), and its navigation is hidden |
| Requires | `model_registry` and `ui`, checked on each request: with `model_registry` off the route answers `404` too |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_registry_general_benchmarks` when `feature_management` is on |

```sh
BASE_URL='http://localhost:8080'
curl --fail-with-body -sS --get "$BASE_URL/v1/registry/quality" \
  --data-urlencode 'limit=50' \
  --data-urlencode 'offset=0'
```

| Query | Default | Bounds | Meaning |
| --- | --- | --- | --- |
| `q` | none | 256 UTF-8 bytes | Searches original source names/identifiers/organizations |
| `organization` | none | 4096 UTF-8 bytes | Optional exact nonempty published source label; it does not select a private tenant |
| `limit` | 50 | 1–200 | Page size |
| `offset` | 0 | 0–10000 | Page start |

Integers are canonical and unknown/duplicate/malformed fields return 400. Disabled publication is 404; absent required source or unavailable bounded capacity is 503.

Full-source sorted organization facets remain independent of the current filter/page. Returned rows keep their **original full-source positions**; filtering does not create a new first-place score. URLs preserve the research filters and pagination. Public responses are no-store, carry request/trace IDs and never fetch an administrative session.

## Scores, dates and uncertainty

ECI is the original general-capability **point scale**, with no percentage denominator or fixed 100 ceiling. Exact decimal scores, including negative values, and published paired source intervals survive unchanged. A missing interval/organization stays unknown. Published interval overlap limits rank interpretations; a small difference is not proof a model will outperform another on your tasks.

The row's source date is retained as reported; it is not the gateway capture time or independently verified evaluation recency. The source is a cumulative snapshot with source-selected coverage and reporting/training bias. Trial/sample counts are not supplied by this profile and are not invented. No popularity, local quality, success-rate or composite dollar score is calculated.

[Separate coding and reported value](/docs/features/coding-value-benchmarks/) preserve task-run agents/settings, successes and same-run aggregate cost with their own coverage limitations. Those units never normalize or substitute for ECI points. [Selected comparison](/docs/features/model-comparison/) can retain exact source joins where supported; general browsing does not infer that a provider deployment or private alias matches a benchmarked model.

## Provenance and failure behavior

The gateway reuses its existing fixed original Epoch archive parser, safe member selection and source bounds. Source/data/license URLs, attribution, textual method/transformation statement, original score/date/interval and successful capture hash/time remain visible. Data is attributed to Epoch AI under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/); no authorship or endorsement is claimed.

The public route uses registry fetch/cache policy, while the private rankings and optional selected-comparison consumers retain their own documented policy. They may reuse the same successful original source cache; each caller keeps its admitted operation budget.

A refresh failure can serve a retained source snapshot explicitly marked stale with its original timestamp/hash. Actual caller cancellation wins over a cached success. Heavy-operation admission precedes source cloning/fetch/projection; overload fails promptly. No provider evaluation, inference, usage, ledger or price mutation occurs.

Navigation advertises Hub, general benchmarks and product documentation only when their safe publication metadata says they are enabled. Missing metadata is conservative, not a grant. Public metadata never exposes private configuration values. Disable the general flag to hide this surface without changing the other research or inference controls. Remove unsupported new flag keys before a compatible older-binary rollback; setting an unknown key to false is insufficient.

See [public research](/docs/features/public-model-research/), [model registry](/docs/features/model-registry/), [private original rankings](/docs/features/model-rankings/), [source notices](/docs/security/third-party/) and [OpenAPI](/docs/api/).
