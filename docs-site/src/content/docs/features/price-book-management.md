---
title: "Price book management"
description: "Price book management lets you edit the manual price book from the console or the API, with a revision history and a revert to the YAML at any time. Flag: pr..."
---

Price book management lets you edit the [manual price book](/docs/features/pricing/) from the console or the API, with a revision history and a revert to the YAML at any time. Flag: `price_book_management`, which requires `manual_price_catalog`, the UI and PostgreSQL.

## Turning it on

### `price_book_management` flag

| Field | Value |
| --- | --- |
| What it does | Versioned management of the manual price book from the console or the API, with a revision history |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The `/api/v1/admin/price-book` routes below answer and **Settings & sources** shows the editor; each save writes an override and a revision to PostgreSQL |
| When off | Those routes answer `404 feature_disabled` ("Price book management is disabled"); the YAML `price_book` is the one used; revisions and the saved override stay stored, untouched, and the override applies again when the flag is turned back on |
| Requires | [`manual_price_catalog`](/docs/features/pricing/#manual_price_catalog-flag), [`ui`](/docs/features/console/#ui-flag) and PostgreSQL; otherwise validation refuses the configuration with `price_book_management requires ui and manual_price_catalog`, and without a database the routes answer `503 storage_unavailable` ("Price book storage unavailable") |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/price_book_management` when `feature_management` is on |

```yaml
features:
  ui: true
  manual_price_catalog: true
  price_book_management: true
```

## How it works

The YAML `price_book` is the baseline. Saving from the console writes an **override** of the YAML book to PostgreSQL, which takes precedence over the YAML until it is removed.

The book in effect, YAML or override, wins over the automatic catalogs for every model it prices ([when the manual price is used](/docs/features/pricing/#when-the-manual-price-is-used)); remove an entry to return that model to its [automatic price](/docs/features/automatic-pricing/). Each save becomes a revision in the history.

The rules for each rate are the same as in the YAML: connection + exact upstream ID, USD per million text tokens as a decimal, RFC3339 effective date and an HTTPS source. Missing is not zero: a model without an entry keeps its automatic price, or stays unknown.

## How to use it

**In the console:** **Settings & sources**. The editor has one field per rate, 20 per page, adding, removing, saving everything at once and **Revert to YAML**.

- **Prepare revision** only fills in a draft; nothing changes until you save.
- If someone saved before you, your draft is kept for review. **Reload** discards it and shows the current state.

**Through the API:**

| Endpoint | What it does |
| --- | --- |
| `GET /api/v1/admin/price-book` | Version, source (YAML or override) and the rates in effect |
| `PUT /api/v1/admin/price-book` | Replaces the whole book: `{version, prices}`, up to 4 MiB and 10,000 rates. An empty list is an empty override |
| `DELETE /api/v1/admin/price-book` | `{version}`; reverts to the YAML. Different from saving an empty list |
| `GET /api/v1/admin/price-book/history` | Revisions, paginated by `before_version` and `limit` (1 to 100) |
| `GET /api/v1/admin/price-book/history/{version}` | The book as it was at that revision |

- **Who can:** the global admin edits (`prices:manage`); global admins and viewers read (`prices:read`). Operators and team roles cannot see it.
- Writes require a same-origin session, CSRF and the `version` that was read, and are recorded in the audit log with the actor and the request ID.
- An unavailable database blocks reading and editing; inference continues with the last valid configuration.

If a write fails, the answer says why and nothing changes:

| Answer | Cause |
| --- | --- |
| `409 version_conflict` | "Configuration changed; reload before saving": someone saved first; reload and review |
| `422 invalid_price_book` | A rate breaks a [price book rule](/docs/features/pricing/#text-rate-entries-in-price_book); the message is the validation error |
| `400 invalid_price_book` | `version` is missing, or `PUT` has no `prices`, or `DELETE` carries `prices` |
| `400 invalid_request` | The body is not valid JSON, or exceeds 4 MiB |

## History

- The history only grows: there is no API to edit or delete revisions.
- Numbering follows the global configuration version and can have gaps.
- A revert's revision stores the YAML at that moment. Later changes to the YAML or the automatic catalogs do not enter the history.
- A database administrator can still change the data: the history is not tamper-proof storage.

## Limits

- Turning off `price_book_management` does not delete revisions or the saved override, but only the YAML `price_book` is used until it is turned back on; whether a manual price is used at all is decided by `manual_price_catalog`.
- Reference price: it does not generate spend, budget or invoices, and it does not reprice past events.
- When you go back to a gateway version without this management, the overrides are ignored and the YAML applies. Before that, copy the rates you want to keep into the YAML.

## See also

- [Manual price book](/docs/features/pricing/).
- [Automatic pricing](/docs/features/automatic-pricing/).
- [Configuration parity](/docs/reference/configuration-parity/).


## Price data versus parameter defaults

A price-book entry is identified advisory data with an effective date, model/provider identity and source. It has no fabricated global price default. Shared [parameter definitions](/docs/reference/parameter-registry/) preserve its existing numeric and reference validation without approving enforcement prices, changing historical events or authorizing a model capability. The managed writer retains its version, audit and whole-snapshot checks.
