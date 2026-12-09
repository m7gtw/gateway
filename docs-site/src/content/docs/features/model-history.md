---
title: "Model lifecycle, source history and RSS"
description: "The public registry can show source-declared deprecations/replacements and changes between original catalog revisions, with an RSS feed of those changes."
---

The public registry can show source-declared deprecations/replacements and changes between original catalog revisions, with an RSS feed of those changes.

- A catalog edit can be a correction, a newly indexed listing or a changed claim. It does not prove a model launch, effective provider price change or service shutdown.
- Research never changes private routing, keys, approved prices, budgets or billing.

## Enable the independent views

```yaml
features:
  ui: true
  model_registry: true
  model_registry_lifecycle: true
  model_registry_history: true
  model_registry_rss: true
model_registry:
  fetch_timeout: 30s
  cache_ttl: 15m
```

Each new operator disclosure flag defaults to false. Lifecycle and history independently require the registry; RSS additionally requires history. Private catalog, rankings, workload planning and benchmark flags are independent. Existing typed registry policy provides YAML/API/console management with provenance, versioning, permissions and audit; no new database or runtime executable is required.

### `model_registry_lifecycle` flag

| Field | Value |
| --- | --- |
| What it does | Publishes source-declared model lifecycle dates and replacements (the `declared` and `replacement` views of `/registry/updates`) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Any visitor reads `GET /v1/registry/lifecycle`, built from the `model_registry` sources |
| When off | `GET /v1/registry/lifecycle` answers `404 feature_disabled` (`Model lifecycle publication is disabled`), and its tabs are hidden |
| Requires | `model_registry`, checked on each request: with it off the route answers `404` too |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_registry_lifecycle` when `feature_management` is on |

### `model_registry_history` flag

| Field | Value |
| --- | --- |
| What it does | Publishes the original source's model change history (the `history` and `new` views of `/registry/updates`) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Any visitor reads `GET /v1/registry/history`, a bounded window of captured source revisions |
| When off | `GET /v1/registry/history` and the RSS feed answer `404 feature_disabled` (`Model source history publication is disabled`) |
| Requires | `model_registry`, checked on each request. Turning it off while `model_registry_rss` is on is refused (`model_registry_rss requires model_registry_history`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_registry_history` when `feature_management` is on |

### `model_registry_rss` flag

| Field | Value |
| --- | --- |
| What it does | Publishes a filtered RSS subscription of the source change history at `/v1/registry/history.rss` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Feed readers poll the read-only feed; the gateway sends no email, webhook or other proactive message |
| When off | `GET /v1/registry/history.rss` answers `404 feature_disabled` (`Model source history publication is disabled`); the JSON history follows its own flag |
| Requires | `model_registry_history` (otherwise the configuration is refused with `model_registry_rss requires model_registry_history`) and `model_registry` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_registry_rss` when `feature_management` is on |

Open `/registry/updates` for the research views. Canonical `view=history` shows catalog history, `view=new` selects actual listing additions, `view=declared` shows published deprecations, and `view=replacement` shows published successors. Public navigation uses safe availability metadata, never an administrative session. The same-origin RSS link subscribes to a read-only feed; the gateway sends no email, webhook or other proactive message.

## Declared lifecycle

GET `/v1/registry/lifecycle` accepts `state=all` (default), `declared` or `replacement`. `declared` selects a published deprecation date or reference; `replacement` requires a published successor. `all` is their union. Missing replacement or date remains unpublished; a model name or listing removal cannot supply it.

Each row retains the exact original offer and source. `as_of` is the original catalog capture timestamp. A declared date after that UTC day is `scheduled`; one on or before that day is `effective_date_passed`; an absent date is `date_unpublished`. These describe the source's date relative to its capture, **not verified provider availability**. A stale capture keeps its original date and explicit stale state. Current lifecycle viewing does not fetch repository history, and it is not a lifetime archive of removed listings.

## Historical revision changes

GET `/v1/registry/history` reads the original public cost-map repository's file commits. `page` defaults to1 (1–1000). Each source page contains up to8 commits, each compared to its **declared first parent**, not the preceding item in a path-filtered result list. Use older/newer source-page navigation separately from the event pagination inside a source page.

The window lists captured commits, oldest/newest committer timestamps, source page, count, `has_more` and `complete:false`. This is bounded revision coverage, not complete lifetime history or a promise that every change over a date interval is present. An exhausted page returns 200 with no commits/events and no fabricated timestamp. The first appearance in a captured diff is a **listing addition within that transition**, not proof of the model's first publication anywhere.

Events identify the original offer key, exact commit/parent, original source link/date, changed typed fields and safe before/after facts. The same admitted parser processes both revisions, including canonical exact decimal/unit values; a numeric spelling change alone does not invent a price change. Model grouping IDs can change after metadata edits, so historical event identity uses original listing keys instead.

Filter categories are `listing_added`, `listing_removed`, `provider_added`, `provider_changed`, `price_changed`, `capability_changed`, `lifecycle_changed`, `metadata_changed` or `all`. One event can have multiple kinds. New provider appearance describes catalog coverage, not a company's founding or an available configured connection. Listing removal alone is not deprecation.

Only the admitted safe published fields participate: unsupported/raw source fields are not secretly exported or claimed as covered history. Source rates retain their original native currency/unit/conditions; before/after values are not a combined quote, provider invoice or announcement of an effective rate change.

## Filters, pagination and examples

Both JSON APIs accept exact `provider`, original `offer_id`, normalized published `model_id`, bounded `q` (256 UTF-8 bytes), `limit` (default 50, 1–200) and `offset` (default 0, 0–10000). Exact identity filters are bounded to 4096 UTF-8 bytes. Historical identity filters match either before or after so an identity change remains discoverable; the displayed event uses after, or before for a removed listing. Source `page` applies only to history/RSS. Unknown, duplicate and malformed parameters are refused with 400.

```sh
BASE_URL='http://localhost:8080'
curl --fail-with-body -sS --get "$BASE_URL/v1/registry/history" \
  --data-urlencode 'page=1' \
  --data-urlencode 'kind=price_changed' \
  --data-urlencode 'limit=50'

curl --fail-with-body -sS --get "$BASE_URL/v1/registry/lifecycle" \
  --data-urlencode 'state=declared' \
  --data-urlencode 'limit=50'
```

Filtering and counts precede result pagination. Empty selection is not a source failure. Disabled required flags return 404; unavailable required initial data or a failed bounded operation returns 503. See [OpenAPI](/docs/api/) for exact shapes and defaults.

## RSS subscription and source integrity

GET `/v1/registry/history.rss` accepts the same history filters and source/event pagination. Copy its URL into your RSS reader.

- The UI retains source filters/page and starts the feed at result offset 0.
- For ongoing new changes use source page 1; older source pages are browsing windows whose membership can shift when new commits arrive.
- Feed items retain deterministic opaque GUIDs and original source commit dates.
- Channel/item links are fixed absolute original source URLs; request `Host` or proxy headers never invent a publication authority.
- Source text is XML-escaped and descriptions contain trusted fixed prose, not active upstream HTML.

This feed grants no access to private administrative audit or tenant usage.

Source attribution, full MIT notice, original license link, aggregate capture hash/time, captured revisions and stale/coverage warnings remain visible. The accepted MIT notice is checked for every distinct referenced commit and first parent, not inferred from the newest revision.

A required immutable blob/license or parse failure prevents publishing a truncated window. The process retains only a bounded projected window keyed to its source page; a different page is never served as that page's stale fallback. The shared operation budget covers admission and required fetches; caller cancellation wins over cached success. Restart clears process-local research caches.

Disable the dependent RSS flag before history; lifecycle can remain independent. Visitor copies cannot be recalled. The feature provisions no infrastructure and migrates no provider data.

See [public research](/docs/features/public-model-research/), [provider research](/docs/features/provider-research/), [third-party notices](/docs/security/third-party/), [model registry](/docs/features/model-registry/) and [operations](/docs/operate/operations/).
