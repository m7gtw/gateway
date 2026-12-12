---
title: "Attributed model rankings"
description: "The Model catalog contains a separate external benchmark view. Its implemented source profile is the Epoch Capabilities Index (ECI), a composite general-capa..."
---

The **Model catalog** contains a separate external benchmark view. Its implemented source profile is the [Epoch Capabilities Index (ECI)](https://epoch.ai/eci), a composite general-capability scale.

- It is not a percentage, a usage/popularity chart, a local gateway experiment or a guarantee that a model fits your workload.
- Published names are source identities, not routable gateway aliases.

## Enable and read

The operator flag `model_rankings` defaults to false and requires `external_model_catalog` (and its `ui` prerequisite). Global `catalog:read` permission is required. Tenant roles and inference credentials cannot read this administrative catalog. Flags never grant permissions or change a model's actual availability.

### `model_rankings` flag

| Field | Value |
| --- | --- |
| What it does | Shows attributed general-capability rankings from Epoch AI in the console and at `GET /api/v1/admin/model-rankings` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Global readers with `catalog:read` read the snapshot; the responding replica fetches the source within `model_rankings.fetch_timeout` (30 seconds by default) and caches it for `model_rankings.cache_ttl` (15 minutes by default) |
| When off | `GET /api/v1/admin/model-rankings` answers `404 feature_disabled` (`Model rankings are disabled`); no ranking changes routing, prices or the Hub either way |
| Requires | `external_model_catalog` (otherwise the configuration is refused with `model_rankings requires external_model_catalog`), which requires `ui` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_rankings` when `feature_management` is on |

```yaml
features:
  ui: true
  external_model_catalog: true
  model_rankings: true
model_rankings:
  fetch_timeout: 30s
  cache_ttl: 15m
```

Supply ordinary installation configuration separately. With an authenticated same-origin admin cookie jar:

```sh
BASE_URL='http://localhost:8080'
COOKIE_JAR='./gateway-session.cookies'
curl --fail-with-body -sS --cookie "$COOKIE_JAR" \
  "$BASE_URL/api/v1/admin/model-rankings?source=epoch_eci"
```

The source selector is optional and only `epoch_eci` is supported. Unknown, duplicate or malformed parameters are refused. The API returns the bounded complete source snapshot; the console provides search, organization filtering and pagination while retaining original source ranks.

## Provenance, method and coverage

The gateway fetches the fixed original [Epoch download](https://epoch.ai/data/benchmark_data.zip) and reads only `epoch_capabilities_index/eci_scores.csv`. It does not scrape a competitor, send your provider credentials, query your private usage, map names to aliases or run evaluations. Source links and [ECI methodology](https://epoch.ai/data/eci-documentation) remain visible.

Each result includes the exact source model identity, display name, decimal ECI score, source date and published interval where available. An absent organization or interval remains unknown. `source_date` is the source row's date, not the gateway fetch time or proof of a recent evaluation. Scores are ordered numerically descending, with exact source identity breaking ties. ECI has no percentage denominator or maximum of 100. Interval overlap prevents interpreting a small rank difference as a proven superiority claim.

This is a cumulative source snapshot, with **no local usage window or local sample count**. The gateway does not invent trial counts, recency, statistical confidence levels or a combined intelligence/coding/value score. Coverage is selected by the source and inherits benchmark selection, reporting/training bias and uneven model coverage. Read the source methodology before drawing conclusions; a missing model does not mean a low score. Separate coding or value-for-money cohorts are not part of this profile.

API/UI provenance includes creator, original source/data URLs, license, attribution, transformation/method statement, content SHA-256, successful capture timestamp, freshness and limitations. Data is attributed to Epoch AI under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/); the gateway parses, sorts and presents it without claiming authorship or endorsement. Local request analytics and your private evaluation datasets remain distinct.

## Refresh and failure behavior

The successful snapshot is cached only in the responding process. After its TTL, one bounded refresh is admitted for this source. A failed refresh serves the last successful snapshot with `stale:true`, `Warning:110` and its original capture timestamp/hash. An unavailable initial feed returns 503 instead of fabricated results. Fetch freshness is not evaluation recency; different replicas may hold different successful snapshots. Restart clears this cache.

Redirects are refused. No client URL or uploaded archive is accepted. The parser bounds the compressed download to 16MiB, the exact CSV to 2MiB and rows to 5000; it does not extract files to disk. Ambiguous members, duplicate identities or invalid scores/dates/intervals fail the refresh without publishing a truncated leaderboard.

## Configure fetch policy

| Parameter | Default | Allowed values (inclusive) | Effect |
| --- | --- | --- | --- |
| `model_rankings.fetch_timeout` | `30s` | `1s`–`2m` | Deadline of one source fetch |
| `model_rankings.cache_ttl` | `15m` | `1m`–`24h` | How long a successful snapshot is reused |

Each is set in the YAML (read at startup) or, with `model_rankings_management`, in the console and `PUT /api/v1/admin/model-rankings/settings`.

The typed API and console show the effective policy, source and version. A separate default-off `model_rankings_management` switch enables management with the required global permissions and PostgreSQL; the viewing flag alone never permits writes.

### `model_rankings_management` flag

| Field | Value |
| --- | --- |
| What it does | Lets global administrators manage the rankings fetch and cache settings as a versioned override |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `PUT` and `DELETE /api/v1/admin/model-rankings/settings` save and revert the override, with CSRF and audit; new fetches use it |
| When off | The settings routes answer `404 feature_disabled` (`ModelRankings policy management is disabled`); a saved override stays dormant and the YAML or default policy applies |
| Requires | `model_rankings` and `ui` (otherwise `model_rankings_management requires model_rankings and ui`), and PostgreSQL (without it the routes answer `503 storage_unavailable`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_rankings_management` when `feature_management` is on |

```yaml
features:
  ui: true
  external_model_catalog: true
  model_rankings: true
  model_rankings_management: true
```

**Settings API.** GET `/api/v1/admin/model-rankings/settings` requires global `config:read`; PUT and DELETE require global `models:manage`.

- PUT sends `{version,model_rankings:{fetch_timeout,cache_ttl}}`; DELETE sends only `{version}`.
- Saves and revert use the current version, CSRF and audit, returning 204 on success. A stale version is 409.
- New operations use the refreshed policy; an in-flight fetch keeps its captured budget.

**Revert and dormancy.** Reverting removes the override and restores the YAML/default policy. Disabling only management makes a saved override dormant and restores the baseline; re-enabling restores the saved policy. YAML file changes still require the normal rollout.

The global `boot_settings_view` infrastructure summary also exposes these safe effective/default/source/bounds fields; it is metadata, not a generic writer.

Source fetches propagate the request and W3C trace context and export a correlated non-model HTTP client span when tracing is configured. No ranking changes routing, inference authorization, budgets, billing, prices or public Hub publication. Disable `model_rankings` to hide its read surface. Operational feature controls, RBAC and any applicable license controls remain independent.

## Tiers of an auto route

The editor of a complexity or trajectory [auto route](/docs/features/auto-routing/#build-tiers-from-rankings) can order aliases by this index and fill the tiers from it. The gateway still maps no source name to an alias: the operator names the published model each alias stands for, and only an upstream model ID that is literally a published identity is prefilled. The result is an ordinary `tiers` map in the draft; no ranking is read at run time.

See [Model registry](/docs/features/model-registry/), [calculator](/docs/features/cost-calculator/), [analytics](/docs/features/analytics-experience/), [configuration parity](/docs/reference/configuration-parity/) and the [OpenAPI](/docs/api/).

## Public comparison reuse

The independent public [model comparison](/docs/features/model-comparison/) can explicitly opt into this original general ECI profile under `model_registry_compare`. It shares typed fetch/cache policy and original parser/provenance, but is separately authorized public-source publication: private catalog/rankings flags and roles remain prerequisites only for their private interfaces. Comparison matches literal eligible source IDs, retains full-snapshot position and original point/interval/date values, and has explicit unavailable/unmatched/not-applicable states. It never queries local quality or usage. Internal budget/admission expiry may use retained marked-stale data for a live caller; actual caller cancellation wins.

## Separate original coding and value profiles

The public [coding and reported value](/docs/features/coding-value-benchmarks/) views preserve original model-agent-setting runs and same-run successes/costs under their own operator flags. They do not normalize ECI points into success percentages, map private aliases or infer value from token list prices. Cost/time completeness stays unknown when the original summary does not report it.

## Complete anonymous general snapshot

The independent default-off [public general research](/docs/features/general-quality/) surface publishes the complete original ECI snapshot with filters, full-source facets/ranks and explicit source uncertainty. It uses public registry policy and never grants private catalog access. Its disclosure flag, private rankings and optional selected comparison remain separate consumers; none infers a private alias mapping.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/model-rankings` | The read-only external capability index snapshot, for global catalog readers |
| `PUT /api/v1/admin/model-rankings/settings` | Saves a versioned override of the rankings fetch and cache settings |
| `DELETE /api/v1/admin/model-rankings/settings` | Removes that override and restores the YAML or default settings |
