---
title: "Display currency"
description: "The gateway counts, budgets and enforces in USD, always; display currency only changes how amounts are shown."
---

The gateway counts, budgets and enforces in USD, always; display currency only changes how amounts are shown.

- With [`fx_display`](#fx_display-flag), the console and the report and analytics responses can also **show** amounts in another currency.
- Amounts are converted with the daily reference rate of the European Central Bank (ECB) and always labelled with that rate's date.
- A budget typed in another currency is converted to USD once, when you save it, and stored in USD with the rate used.

## How to turn it on

```yaml
features:
  fx_display: true                 # off by default; requires PostgreSQL
fx:
  default_display_currency: USD    # gateway default; USD, EUR or an ECB reference currency
  refresh_interval: 6h             # 1h to 24h; how often each replica fetches the ECB file
  stale_after: 96h                 # 24h to 336h; an older rate shows USD with a notice
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `fx.default_display_currency` | `USD` | `USD`, `EUR` or an ECB reference currency ([list](#where-the-rates-come-from)) | The currency amounts are shown in when neither the user nor the organization chose one |
| `fx.refresh_interval` | `6h` | 1h–24h | How often each replica fetches the ECB reference rates |
| `fx.stale_after` | `96h` | 24h–336h | How old the latest rate date may be before amounts fall back to USD with a notice; the default spans a weekend plus a holiday |

A value outside these bounds stops the configuration from loading (`fx.default_display_currency must be USD, EUR or an ECB reference currency`, `fx.refresh_interval must be a duration from 1h to 24h`, `fx.stale_after must be a duration from 24h to 336h`).

`fx_display` is an operator flag; it can be switched in the console. The `fx` settings are read on every cycle and request.

### `fx_display` flag

| Field | Value |
| --- | --- |
| What it does | Shows USD amounts in a user, organization or gateway display currency, converted with daily ECB reference rates and labelled with the rate date |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A background job on every replica fetches the ECB file every `fx.refresh_interval` and stores each day with its date and source; valuation and analytics query responses add `display_currency`; a budget may be entered in another currency and is stored in USD with the rate used; the ledger and enforcement stay in USD |
| When off | No rate is fetched; responses carry no `display_currency`; `GET /api/v1/admin/fx` and `PUT /api/v1/admin/fx/preference` answer `404 feature_disabled` ("Display currency is disabled"); `budget_entered` answers `422 feature_disabled` ("A budget in another currency requires fx_display"); user and organization currency choices stay stored and apply again when the flag is turned back on, and budgets already converted stay in USD |
| Requires | PostgreSQL; otherwise `PostgreSQL is required: set GATEWAY_DATABASE_URL ...` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/fx_display` when `feature_management` is on |

```yaml
features:
  fx_display: true
```

## Where the rates come from

- A background job on every replica fetches `https://www.ecb.europa.eu/stats/eurofxref/eurofxref-daily.xml` every `refresh_interval` (and at start). No account or key is needed, and no request ever waits for it.
- The file gives units per euro. The gateway stores units **per USD**: `rate(X) / rate(USD)`, and for the euro `1 / rate(USD)`, computed exactly and rounded half to even at 10 decimals. Each row keeps its source (`ecb`), the rate date and when it was fetched. A day already stored is never rewritten.
- A failed fetch keeps the last stored day. Its date then ages; once it is older than `stale_after` (counted from the end of the rate date), amounts are shown in USD with a notice. A rate is never guessed or carried forward silently.

Currencies: USD, EUR, JPY, CZK, DKK, GBP, HUF, PLN, RON, SEK, CHF, ISK, NOK, TRY, AUD, BRL, CAD, CNY, HKD, IDR, ILS, INR, KRW, MXN, MYR, NZD, PHP, SGD, THB, ZAR and BGN (when the ECB publishes it).

## Choosing the display currency

The effective currency is, in order: the user's own choice, then the user's organization, then `fx.default_display_currency`.

**In the console:** **Settings & sources → Display currency**.

- A named console user picks **My display currency**.
- A global admin, or an organization admin for its own organization, picks the **Organization display currency**.

The panel shows the latest rate date and any notice, and, read-only, the effective `fx.refresh_interval` and `fx.stale_after` (restart required to change them). `GET /api/v1/admin/fx` returns the three `fx.*` settings under their YAML names: `default_display_currency`, `refresh_interval` and `stale_after`.

**Through the API:**

```bash
curl -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/fx"
curl -sS -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -X PUT -d '{"scope":"user","currency":"EUR"}' "$BASE_URL/api/v1/admin/fx/preference"
```

For an organization: `{"scope":"organization","organization_id":"org_research","currency":"BRL"}`. A global admin names the organization; an organization admin may omit it and always sets its own.

An empty `currency` clears the choice. The shared admin and viewer tokens have no personal preference (`422`) and use the organization or gateway default. Every change is audited as `fx.preference`.

Prices a provider publishes in another currency (Maritaca AI, in BRL) are a separate conversion: they become USD prices at `fx.price_rates`, a fixed rate you set (default `BRL: "5.4984"`), never at the day's ECB rate, so a recorded cost does not move. See [Maritaca AI](/docs/features/maritaca/#conversion-rate).

## What is converted

Responses keep every `*_usd` field unchanged and add a `display_currency` object:

```json
"display_currency": {"currency": "EUR", "status": "ok", "per_usd": "0.91000091",
  "rate_date": "2026-11-17", "source": "ecb", "chosen": "EUR", "from": "user"}
```

`status` is `usd` (nothing to convert), `ok`, `stale` or `missing`; only `ok` converts, and then `currency` is the display currency. Otherwise `currency` is `USD` and `notice` says why.

| Response | Added |
| --- | --- |
| `GET /api/v1/admin/valuation` | `display_currency`, and `known_amount_display` when `ok` |
| `GET /api/v1/admin/analytics/query` with `cost_usd` | `display_currency`, and a `cost_display` column after the others when `ok` |
| Console: **Estimated cost** (valuation) | "≈ 9.10 EUR · ECB rate of 2026-11-17" under the USD amount, or the notice |

Converted amounts are rounded half to even to the currency's minor units (0 decimals for JPY, ISK and KRW, 2 for the others). They are display values: exports, budgets, alerts, invoices and the ledger stay in USD.

## A budget in another currency

Send `budget_entered` instead of `policy.budget_usd` when you create or edit a [quota policy](/docs/features/budgets-and-tpm/):

```json
PUT /api/v1/admin/quota-policies/team_research_monthly
{"version": 12, "base_fingerprint": "...",
 "policy": {"id": "team_research_monthly", "subject": "team", "subject_id": "research", "budget_period": "month"},
 "budget_entered": {"amount": "500", "currency": "EUR"}}
```

- The amount is converted once, at the latest fresh rate: `amount / per_usd`, rounded half to even at 6 decimals, and saved as `budget_usd`. From then on the budget is that USD value; later rate changes do not move it.
- The answer includes `budget_entered` with the amount, the currency, the rate and its date; `GET /api/v1/admin/fx/budget-conversions?policy_id=...` (global admin) lists them.
- With a missing or stale rate the request answers `409 fx_rate_unavailable` and nothing is saved. Sending both `budget_usd` and `budget_entered` is `400`.

## Limits

- If the conversion record cannot be written after the policy is saved, the answer is `503`: the budget is saved in USD; read it back before retrying.
- Rates are ECB reference rates for information, not transaction rates.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/fx` | The default, user and organization display currencies, the effective one and the latest stored rates |
| `PUT /api/v1/admin/fx/preference` | Sets or clears the display currency of the session user, or of an organization |

## See also

- [Usage valuation](/docs/features/usage-valuation/) · [Budgets and TPM](/docs/features/budgets-and-tpm/) · [Finance](/docs/features/quota-finance/)
