---
title: "Catalog review and price archive"
description: "Use catalog_review to import a catalog as a draft, review new, changed and removed entries, and approve changes in an append-only archive. Effective approval..."
---

Use `catalog_review` to import a catalog as a **draft**, review new, changed and removed entries, and approve changes in an append-only archive. Effective approvals take precedence over published prices. Once a connection has an effective model decision, its [wildcard aliases](/docs/features/access-control/) serve only approved targets. The archive keeps each price and its effective window.

## How to turn it on

### `catalog_review` flag

| Field | Value |
| --- | --- |
| What it does | Reviews imported catalog changes and archives approved prices and wildcard model decisions with effective dates |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Effective archive prices override published rates. Reviewed connections serve approved wildcard targets. The `/api/v1/admin/catalog/` routes and **Settings & sources → Catalog review** are available |
| When off | The catalog routes answer `404 feature_disabled`. Automatic pricing uses the manual price book and published catalogs. Drafts and decisions stay in the database |
| Requires | [`automatic_price_catalog`](/docs/features/automatic-pricing/#automatic_price_catalog-flag) and PostgreSQL; otherwise validation refuses the configuration with `catalog_review requires automatic_price_catalog`, and without a database the routes answer `503 storage_unavailable` ("Catalog review storage unavailable") |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/catalog_review` when `feature_management` is on |

### Minimal configuration

```yaml
features:
  external_model_catalog: true
  automatic_price_catalog: true
  price_source_modelsdev: true   # or price_source_cost_map, for those sources
  catalog_review: true          # requires PostgreSQL
```

`catalog_review` requires `automatic_price_catalog` and a database. It is an operator flag and can be switched in the console under **Settings & sources**.

What changes when it is on:

- A target with an approved price shows `source: catalog_review`, `confidence: approved` and its `effective_from`. A retirement removes that exact price. The [manual price book](/docs/features/pricing/) has the highest precedence.
- [Automatic pricing](/docs/features/automatic-pricing/) uses published rates before a price decision takes effect. Drafts carry text rates in USD per million input and output tokens. Media aliases use published media rates or an applicable manual entry.
- The first effective model decision begins review for its connection. From then on, a wildcard such as `groq/*` serves and lists only approved targets for that connection. Exact aliases keep their declared targets.

## Review a draft in the console

**Settings & sources → Catalog review**:

1. Choose a source: models.dev, the community cost map, OpenRouter, DeepInfra, or **Model list of** a connection.
2. **Import as draft**. The draft shows every change against the latest approved row: the previous and new USD per million input/output tokens, `removed` (the price becomes unpriced, or the model stops being routable) and `new`.
3. Select entries and **Approve selected** or **Reject selected**, or decide all at once. Leave **Effective from** empty to apply now, or choose a later date to schedule the price.
4. **Price archive** lists every approved row, newest first, with its window and state: `current`, `scheduled` or `archived`.

A viewer (`prices:read`) can read drafts and the archive; only a global admin (`prices:manage`) imports and decides. Catalog approval is gateway-wide: an organization admin cannot import or approve.

## API

| Endpoint | What it does |
| --- | --- |
| `POST /api/v1/admin/catalog/drafts` | `{"source": "modelsdev"}`, `cost_map`, `openrouter`, `deepinfra` or `provider:<connection id>`. Reads the source now and stores the diff. `201` with the draft; a draft with nothing to change is closed at once |
| `GET /api/v1/admin/catalog/drafts` | Drafts, newest first (`limit` 1 to 100, `before` a draft ID) |
| `GET /api/v1/admin/catalog/drafts/{id}` | One draft with every entry and its decision |
| `POST /api/v1/admin/catalog/drafts/{id}/decisions` | `{"approve": [1, 3], "reject": [2], "effective_from": "2026-12-01T00:00:00Z"}`, or `{"approve_all": true}` / `{"reject_all": true}` |
| `GET /api/v1/admin/catalog/archive` | The archive, newest first, with `effective_to` and `state` (`provider_id`, `model_id`, `before`, `limit` 1 to 200) |

Writes need a same-origin session and CSRF. A decision is atomic: if one entry fails, nothing applies.

| Answer | Meaning |
| --- | --- |
| `409 draft_closed` | The draft is closed, or a newer import of the same source superseded it |
| `409 entry_decided` | The entry was already approved, rejected or superseded |
| `409 entry_stale` | The archive row the diff was compared against has changed since; import again |
| `422 invalid_effective_from` | The date is in the past (more than one minute), or before a scheduled row of the same target |
| `422 source_not_used` | No connection reads that catalog; turn on its price source first |
| `422 draft_too_large` | More than 5,000 changes in one import |

A draft entry looks like this:

```json
{
  "entry": 1, "kind": "price", "change": "changed",
  "provider_id": "openai", "model_id": "gpt-4.1-mini",
  "previous_input_per_million": "0.4", "previous_output_per_million": "1.6",
  "input_per_million": "0.6", "output_per_million": "2.4",
  "decision": "pending"
}
```

## What a draft contains

- **A catalog source** compares its text rates for every exact target that reads it (the connection's [price sources](/docs/features/automatic-pricing/#where-the-price-comes-from)), plus the models approved behind a wildcard on that connection. `new` is a target without an approved price, `changed` a different rate (compared exactly as decimals), `removed` a target whose approved price came from this source and that the source no longer prices.
- **A connection's model list** (`provider:<id>`) compares the active models the provider lists with the models approved for that connection. Identifiers must be valid wildcard suffixes; no pattern is ever approved, only exact models.

Importing a source again while one of its drafts is open supersedes the older draft: its pending entries can no longer be approved, so an old diff never lands over a newer one.

## The archive

- Rows are append-only. A database trigger refuses `UPDATE` and `DELETE` on `gateway_catalog_archive`; there is no API to edit or delete a row.
- A row is in effect from its `effective_from` until the next row of the same connection and model, which archives it with that window. Retiring a price appends a `price_retired` row: the target is unpriced from then on, never free.
- No backdating: an approval takes effect now or later, so a past event keeps the rate it was valued at. Every usage event already freezes the rate it used.
- Approvals move the configuration version, so every replica reloads the archive.
  - A row the database clock had reached when a replica read the archive is in effect there at once, even if that replica's clock is behind.
  - A scheduled row takes effect on each replica by that replica's clock, without another reload.
- Every import, supersession, approval and rejection is recorded in the control audit (`catalog_draft.create`, `catalog_draft.supersede`, `catalog_draft.approve`, `catalog_draft.reject`) with the actor and the request ID.

:::caution[Keep clocks synchronized]
Keep replica and database clocks synchronized (NTP): a clock that is off by a few seconds applies a scheduled row that much early or late.
:::

## Limits

- One import reads the source once, through the same 15-minute catalog cache as automatic pricing; a failed read imports nothing.
- The archive is not tamper-proof storage: a database owner can still change it.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `POST /api/v1/admin/catalog/drafts/{id}/decisions` | Approves or rejects the pending entries of a draft, all or by number, in one audited change |

## See also

- [Automatic pricing](/docs/features/automatic-pricing/) · [Manual price book](/docs/features/pricing/) · [Price book management](/docs/features/price-book-management/) · [Usage valuation](/docs/features/usage-valuation/)
