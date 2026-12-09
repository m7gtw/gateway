---
title: "Customer portal"
description: "The customer portal lets an operator that sells AI usage to its own customers budget, enforce and report that usage per customer. Flag: customer_portal (defa..."
---

The customer portal lets an operator that sells AI usage to its own customers budget, enforce and report that usage per customer. Flag: `customer_portal` (default `false`).

- The operator registers **customer organizations**, their **customer teams** and **members** under one of its gateway teams, and gives them budgets.
- Its backend calls the gateway with one of that team's keys plus headers that name the customer.
- The gateway charges the organization, the customer team and the member in the same quota reservation as every other budget, and refuses a request that would pass any of their hard ceilings before the provider is called.
- It raises a `customer_budget_crossed` alert and reports usage per customer.

:::note[Customers are not users]
Customers are not console users, gateway teams or end users: they never sign in, own no keys and get no access to anything. They are financial subjects that the operator's backend names on each request.
:::

## Enable it

```yaml
features:
  budget_limits: true       # required (a restart flag)
  durable_usage: true       # required by budget_limits
  usage_analytics: true     # required
  customer_portal: true
  customer_portal_credentials: true  # optional: scoped backend credentials
  customer_self_service: true        # optional: read-only customer view links
  customer_budget_windows: true      # optional: several budgets per level (a day and a month)
customer_portal:
  trusted_keys:
    - key_id: backend-prod    # a YAML or managed key ID
      require_identity: true  # optional; default false
  require_override_approval: false  # optional; see override approval requests
  override_request_ttl_hours: 168   # optional
  auto_register_members: false      # optional; see auto-registration
  view_token_max_minutes: 1440      # optional; see the self-service view
  auto_register_organizations: false  # optional; see auto-registration
  max_auto_organizations: 100         # optional; per operator team
  auto_organization_profile:          # required with auto_register_organizations
    id: default
    budget_usd: "5"                   # each member's ceiling
    budget_period: month
    organization_budget_usd: "200"    # the organization's own ceiling
    organization_budget_period: month
```

The flag is an operator control, changes at runtime and applies on the next request.

It needs PostgreSQL for both the store and the quota ledger: the customer tables live there, and usage events and durable receipts record the captured customer. Without PostgreSQL an inference request that would resolve a customer answers `503 customer_unavailable` and the API answers `503` (`storage_unavailable`, *The customer portal requires PostgreSQL*).

### `customer_portal` flag

| Field | Value |
| --- | --- |
| What it does | Customer organizations, customer teams and members of an operator's own end customers, named by headers that only trusted keys may send, with budgets reserved atomically with every other budget, a `customer_budget_crossed` alert and usage per customer |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | A trusted key's request that names a customer reserves USD on the organization, customer team and member counters in the same quota transaction as every other budget, and is refused before the provider call when a hard ceiling would be passed |
| When off | A request with a customer header answers `422 customer_portal_disabled` (the headers are never silently ignored); the customer portal admin routes answer `404 feature_disabled` (*The customer portal is disabled*); an evaluation run that names a customer answers `422 customer_portal_disabled`. Stored records are not deleted |
| Requires | [`budget_limits`](/docs/features/budgets-and-tpm/) (which needs [`durable_usage`](/docs/features/durable-usage/#durable_usage-flag)), [`usage_analytics`](/docs/features/analytics-experience/#usage_analytics-flag) and PostgreSQL. Otherwise the gateway refuses to start, and a runtime change is refused: `customer_portal requires budget_limits and usage_analytics` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/customer_portal` when `feature_management` is on |

```yaml
features:
  customer_portal: true
```

### Portal settings

The `customer_portal` block holds the trust list and the portal's behaviour; customer records are data in PostgreSQL, managed through the API and the console. The settings are read at startup. Each key is explained in its section:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `customer_portal.trusted_keys` | none | up to 256 entries | Keys that may name customers ([trusted keys](#identify-customers)) |
| `customer_portal.require_override_approval` | `false` | boolean | Overrides go through [approval requests](#override-approval-requests) |
| `customer_portal.override_request_ttl_hours` | `168` (also when `0`) | 1-8784 | How long a pending override request may be decided |
| `customer_portal.auto_register_members` | `false` | boolean | [Registers unknown members](#members) of a registered organization |
| `customer_portal.auto_register_organizations` | `false` | boolean | [Registers unknown organizations](#organizations) |
| `customer_portal.max_auto_organizations` | `100` (also when `0`) | 1-10000 | Cap of auto-registered organizations per operator team |
| `customer_portal.auto_organization_profile` | `id: default`, periods `month`, no amounts | object | The ceilings of an auto-registered organization; both amounts required with `auto_register_organizations` |
| `customer_portal.view_token_max_minutes` | `1440` (also when `0`) | 1-10080 | Longest life of a [self-service view link](#self-service-customer-view) |

A value out of bounds stops the gateway at startup with a message that names it, for example `customer_portal.view_token_max_minutes must be 1-10080 (0 or omitted: 1440)` or `customer_portal.trusted_keys[].key_id must be a unique key ID of 1-128 characters`.

:::caution[Customer traffic is budgeted traffic]
Every request that names a customer reserves USD, so its model needs an approved quota rate ([budgets and TPM](/docs/features/budgets-and-tpm/#how-to-turn-it-on)), exactly as for a team budget. A request without one is refused with `422 quota_profile_unsupported`.
:::

<a id="identify-customers"></a>

## Trusted keys

Only a **trusted key** may name a customer, and only a customer of the key's own team. A key is trusted when it is listed in `customer_portal.trusted_keys` (read-only in the console) or when an administrator trusts it through the API or the console.

The team is always the key's own: it is never taken from the request or from the administrator's input, and a stored trust entry never moves to another team.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `customer_portal.trusted_keys[]` | none | up to 256 entries, unique `key_id` | The keys trusted in the YAML (read-only in the console). |
| `customer_portal.trusted_keys[].key_id` | required | a YAML or managed key ID, 1-128 characters | The trusted key. |
| `customer_portal.trusted_keys[].require_identity` | `false` | boolean | Refuse that key's inference requests that name no customer organization (`422 customer_identity_required`). |

Revoking trust takes effect on the next request: a request of that key that names a customer is refused. Trust is checked live in PostgreSQL on every request when the key is not trusted in the YAML.

## What a request sends

| Header | Required | Meaning |
| --- | --- | --- |
| `X-Gateway-Customer-Org` | yes, to name a customer | The organization ID. |
| `X-Gateway-Customer-Team` | no | A customer team of that organization. |
| `X-Gateway-Customer-Member` | no | A member of that organization. A member registered in a customer team charges that team too; a different team header is refused. |

```bash
curl https://gateway.example/v1/chat/completions \
  -H "Authorization: Bearer $BACKEND_KEY" \
  -H "X-Gateway-Customer-Org: acme-co" \
  -H "X-Gateway-Customer-Member: alice@acme.example" \
  -H "Content-Type: application/json" \
  -d '{"model":"fast-chat","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":256}'
```

### What the gateway refuses

The headers are resolved once per request, after authentication and before the durable receipt, the quota reservation or any provider call. Every refusal below happens before the provider is called:

| Answer | When |
| --- | --- |
| `422 customer_portal_disabled` | A customer header is present while the flag is off. The headers are never silently ignored. |
| `403 customer_identity_not_trusted` | The key is not trusted to assert customer identity. |
| `422 customer_identity_required` | The key requires identity and the request names no organization. |
| `422 customer_org_required` | A team or member header without an organization header. |
| `422 customer_unknown` | The organization, team or member is not registered under the key's team (also when it is deleted while the request is admitted). |
| `422 customer_team_mismatch` | The team header differs from the member's registered team. |
| `403 customer_disabled` | A named level is disabled. |
| `429 quota_exceeded` | A hard ceiling would be passed. `X-Gateway-Quota-Policy` is `customer:org`, `customer:team` or `customer:member`, and `X-Gateway-Quota-Dimension` is the period of the window that ran out. A level with [several budget windows](#several-budget-windows) names the window in the policy too: `customer:member:day`, `customer:org:month`. |
| `422 customer_budget_windows_disabled` | A named level holds several budget windows and `customer_budget_windows` is off. The stored windows are never reduced to one. |

### Which calls carry the customer

- **Inference routes.** Chat and the other inference routes, native Messages and Gemini, passthrough, video and each Realtime response are resolved.
- **Calls the gateway makes for a request.** A call the gateway makes while serving a client request of the same team (a moderation guardrail) inherits that request's customer.
- **Vector stores.** The embeddings of a vector store upload or search carry the client's customer headers, so they are resolved and charged like the client's own request.
- **Auto-routing helpers.** An auto-routing helper (the embedding or classifier call that picks the target) runs after the customer is checked but is not charged to it.

### Batches

`POST /v1/batches` from a trusted key may carry the customer headers, resolved exactly like a client request's. Every line is charged to that customer and recorded with it (the batch stores `customer_org`, `customer_team`, `customer_member`).

Each line is admitted on its own, so a line is refused (and reported in the error file) when:

- the customer's ceiling is reached;
- the customer is deleted or disabled;
- the key loses its trust while the batch runs.

A key with `require_identity` must name a customer to create a batch (`422 customer_identity_required`).

### Evaluations

`POST /api/v1/admin/evals/runs` takes an optional `customer` (`{"org": "acme-co", "member": "alice"}`; `team` optional). The run's model calls and its evaluators' judge calls are charged to that registered, enabled customer of the dataset's team, reserved and settled on the same ledger.

- A call that would pass a ceiling is refused (a refused judge call is not retried, and the item keeps no score).
- Because customer traffic is budgeted, the run's model calls are sent with `max_completion_tokens: 4096`.
- The session needs `customers:manage` for that team (`403 team_forbidden`); an unknown customer is `422 customer_unknown`.

## Records

Every record is keyed by IDs the operator chooses: 1-64 characters of `A-Z a-z 0-9 . _ @ : -`, starting with a letter or digit, so an email or a UUID fits. They live under the operator's gateway team, so two teams may use the same customer IDs without sharing anything.

| Kind | Fields |
| --- | --- |
| Organization | `name`, budget, `profile_id` (the default profile of its new members), limits, `disabled` |
| Customer team | `name`, budget, `profile_id` (the default profile of its new members, before the organization's), limits, `disabled` |
| Member | `name`, `customer_team`, `profile_id`, budget, limits, override, `disabled` |
| Budget profile | `name`, budget (required), limits |

Limits are the [token ceilings and per-model allowances](#per-model-allowances-and-token-ceilings) of a level.

The budget fields are shared by every record kind, in the API body and the console forms:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `budget_usd` | none | positive decimal string, up to six decimal places, up to 1,000,000 | The level's ceiling. Omitted: no ceiling, but spend is still counted, so a budget set later starts from the real spend. |
| `budget_period` | `month` | `day` or `month` (UTC); `week`, `quarter` and `year` need [`calendar_budget_periods`](/docs/features/budgets-and-tpm/#calendar-budgets); `lifetime` needs [`lifetime_budget_limits`](/docs/features/budgets-and-tpm/#lifetime-budgets) | The window the ceiling is counted in. |
| `soft_budget` | `false` | boolean | `true` alerts without refusing. |
| `alert_thresholds` | `[80, 100]` | up to five unique percentages 1-100 | The percentages that alert; `[]` disables alerts. |
| `budgets[]` | none | up to four budget windows with distinct periods | Several ceilings on one level; see [several budget windows](#several-budget-windows). More than one needs `customer_budget_windows`. |
| `budgets[].budget_usd` | required | as `budget_usd` | The window's ceiling. |
| `budgets[].budget_period` | `month` | as `budget_period`, unique within the level | The window's period. |

### A member's ceiling

A member's ceiling is, in order:

1. an unexpired **override**;
2. its own budget;
3. its **profile**.

A new member that names neither a profile nor a budget gets its customer team's default profile, else its organization's, once, at creation. A member follows its profile live: raising the profile raises every member that uses it. Up to 10,000 teams, members and profiles fit in one organization.

### Overrides

An **override** replaces a member's ceiling (higher or lower) until `expires_at`, at most 366 days ahead.

- **Several windows.** On a member with several budget windows it replaces the window its `budget_period` names, or the first (shortest) window when it names none; the other windows stay enforced.
- **Unknown period.** An override (or an override request) that names a period none of the member's windows has is refused with `422 invalid_customer`. When the window is removed afterwards, the override changes nothing.
- **No budget.** On a member without a budget the override is its one hard ceiling, counted in the period it names (default: the member's `budget_period`).
- **Decided per reservation.** Each reservation decides it after locking its counters, by the database clock, and the captured ceiling is the one its settlement and alerts use.

An override never resets spend: when it expires, the member's own or profile ceiling applies to what was already spent in the window.

### Several budget windows

A level may hold up to four budgets with distinct periods, for example 1 USD a day and 5 USD a month, so that a customer neither spends its month in one day nor passes its month. Flag: `customer_budget_windows` (default `false`, an operator control that needs `customer_portal` and applies on the next request).

#### `customer_budget_windows` flag

| Field | Value |
| --- | --- |
| What it does | Lets a customer organization, customer team, member or budget profile carry up to four budgets with distinct periods, reserved and settled together, with a refusal that names the window that ran out |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Writes may send `budgets` with up to four windows; every window is reserved in the same transaction, and `429 quota_exceeded` names the window (`customer:member:day`) |
| When off | A write with more than one window answers `422 feature_disabled`; a request that names a level with several stored windows answers `422 customer_budget_windows_disabled`. The stored windows are kept and never reduced to one |
| Requires | `customer_portal` (otherwise the configuration is refused, at startup or as a runtime override: `customer_budget_windows requires customer_portal`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/customer_budget_windows` when `feature_management` is on. Before turning it off, give the levels with several windows one budget |

```yaml
features:
  customer_portal: true
  customer_budget_windows: true
```

An example member with a daily and a monthly window:

```bash
curl -X PUT "$API/organizations/acme/acme-co/members/alice@acme.example" -d '{
  "budgets": [
    {"budget_usd": "1", "budget_period": "day"},
    {"budget_usd": "5", "budget_period": "month"}
  ]}' ...
```

- **All together.** Every window is reserved in the same transaction as the level's other budgets: the request fits all of them or none, concurrent requests on any number of replicas never pass any of them, and settlement moves all of them by the same measured amount.
- **The refusal names the window.** `429 quota_exceeded` carries `X-Gateway-Quota-Policy: customer:member:day` (the level and the period) and `X-Gateway-Quota-Dimension: day`, and `Retry-After` is when that window resets. A level with one window keeps the policy ID `customer:member`.
- **Alerts after a change of windows.** Budget alerts are deduplicated by policy ID, so a level that goes from one window to several (or back) may alert once more for a threshold it already crossed in the current window.
- **One budget is one window.** `budget_usd` with `budget_period` is the same as a `budgets` list of one entry, with or without the flag, and existing records and clients are unchanged. A record is returned with both: `budgets` lists its windows, shortest period first, and `budget_usd` and `budget_period` are the first one.
- **Writing.** Send one spelling: `budgets`, or `budget_usd` with `budget_period`. A client that reads a record and writes it back sends both, so the gateway settles them as described under [writing both spellings](#writing-both-spellings).
- **Profiles.** A profile's windows apply to every member that follows it, live.
- **Soft budgets and alerts.** `soft_budget` and `alert_thresholds` belong to the level and apply to each of its windows: each window alerts on its own thresholds, and the `customer_budget_crossed` event names the window in `budget_period`.
- **Status.** `effective.windows[]` lists every effective window with its `budget_usd`, `budget_period`, `committed_usd`, `window_start` and `source` (`override`, `own` or `profile`).

#### Writing both spellings

When a write carries both `budgets` and `budget_usd`:

- Several `budgets` entries are the whole list, and a `budget_usd` beside them must be the shortest window's, exactly as a read returns it.
- One `budgets` entry beside the same `budget_usd` and `budget_period` is one window.
- One `budgets` entry beside a different `budget_usd`: the side that still equals the stored record is what the client read, and the other side is the change. So changing `budget_usd` of a record with one budget works as it always did, and so does reducing several windows to one by sending the one entry.
- Anything else (two budgets that are both new, also on a create, or a `budget_usd` that disagrees with several entries) is refused with `422 invalid_customer`: a ceiling is never dropped by guessing.

| Answer | When |
| --- | --- |
| `422 feature_disabled` | A write with more than one window while `customer_budget_windows` is off, or with a period whose flag is off. |
| `422 invalid_customer` | More than four windows, two windows of one period, an amount that is not a positive decimal, or a `budget_usd` and `budgets` that name different budgets (see Writing). |
| `422 customer_budget_windows_disabled` | A request that names a level with several stored windows while the flag is off. Turn the flag on again, or give those levels one budget, before turning it off. |

### API

Every write needs `customers:manage` for the record's operator team and is audited (`customer.<kind>.put`, `.delete`, `customer.member.override`, `customer.trusted_key.put`); a cookie session also sends its CSRF token from the same origin. Reads need `customers:read`. See [who manages customers](#who-manages-customers) for which sessions hold them.

A create omits `version` and is refused with `409 customer_exists` when the record exists; a replace sends the current `version` and is refused with `409 version_conflict` when it changed.

```bash
API=https://gateway.example/api/v1/admin/customer-portal
# Organization with a monthly 100 USD ceiling and a default member profile.
curl -X PUT "$API/organizations/acme/acme-co/profiles/starter" -d '{"budget_usd":"5","budget_period":"month"}' ...
curl -X PUT "$API/organizations/acme/acme-co" -d '{"name":"Acme","budget_usd":"100","profile_id":"starter"}' ...
# Customer team and member (the member gets the starter profile).
curl -X PUT "$API/organizations/acme/acme-co/teams/eng" -d '{"name":"Engineering"}' ...
curl -X PUT "$API/organizations/acme/acme-co/members/alice@acme.example" -d '{"customer_team":"eng"}' ...
# Temporary override for one week, at the member's version.
curl -X PUT "$API/organizations/acme/acme-co/members/alice@acme.example/override" \
  -d '{"version":1,"budget_usd":"20","expires_at":"2026-11-22T00:00:00Z","reason":"launch week"}' ...
# Trust a managed key; its team is the key's.
curl -X PUT "$API/trusted-keys/key_backend" -d '{"require_identity":true}' ...
```

| Route | Purpose |
| --- | --- |
| `GET /customer-portal` | Trusted keys (YAML and stored), header names, default thresholds, periods |
| `PUT`, `DELETE /customer-portal/trusted-keys/{key_id}` | Trust or revoke a key |
| `GET /customer-portal/organizations?team=` | Organizations with their effective ceiling and committed spend |
| `GET`, `PUT`, `DELETE /customer-portal/organizations/{team}/{org}` | One organization; delete removes its teams, members and profiles. The read takes `member_q`, `member_sort` and `member_order` ([search and sort](#member-search-and-sort)) |
| `PUT`, `DELETE /customer-portal/organizations/{team}/{org}/{teams\|members\|profiles}/{id}` | Customer teams, members and profiles |
| `PUT`, `DELETE /customer-portal/organizations/{team}/{org}/members/{id}/override` | Set or clear an override |
| `GET`, `POST /customer-portal/credentials`, `POST /customer-portal/credentials/{id}/revoke` | Backend credentials (people only) |
| `GET /customer-portal/override-requests`, `POST .../organizations/{team}/{org}/members/{id}/override-requests` | List and file override requests |
| `POST /customer-portal/override-requests/{id}/approve`, `.../deny` | Decide a request (people only, never the requester) |
| `GET /customer-portal/usage?team=&org=&from=&to=&by=&format=` | Usage per customer and date range |
| `GET /customer-portal/organizations/{team}/{org}/export`, `POST /customer-portal/organizations/{team}/import` | Export and import an organization |
| `POST /customer-portal/organizations/{team}/{org}/view-tokens`, `POST /customer-portal/view-tokens/{team}/{id}/revoke` | Mint and revoke a self-service view link |

A customer team with members, or a profile that a member, team or the organization still names, cannot be deleted (`409 customer_in_use`). Deleting a record keeps its counters and its usage events; deleting a member or an organization also deletes its view links and override requests.

## Import and export

`GET /customer-portal/organizations/{team}/{org}/export` returns one organization as a portable `customer-portal/v1` document: the organization, its profiles, customer teams and members with their budgets, limits and allowances, without versions, timestamps, spend or overrides.

`POST /customer-portal/organizations/{team}/import?mode=merge|create` writes such a document into that operator team (the document's own `team` is ignored), so an export of one team or gateway imports into another unchanged.

```bash
curl "$API/organizations/acme/acme-co/export" ... > acme-co.json
curl -X POST "$API/organizations/acme-staging/import?mode=create" --data-binary @acme-co.json ...
# {"team":"acme-staging","org":"acme-co","mode":"create","created":42,"replaced":0}
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `mode` (query) | `merge` | `merge`, `create` | `merge` creates missing records and replaces existing ones at their current version; `create` refuses the import (`409 customer_exists`) when any record exists. |

A level's budget windows travel in `budgets`, so an export of an organization with several windows imports with all of them.

The import is one transaction, written in order (organization, profiles, customer teams, members) and validated as a whole first. It is refused, and nothing is written, on any of:

- an invalid record or a missing reference;
- a period, limit or number of budget windows whose flag is off;
- more than 10,000 records.

The body is at most 8 MiB. Overrides are never imported: they follow their own [approval flow](#override-approval-requests). Import needs `customers:manage` for the team (a team administrator only into its own teams), export `customers:read`; an import is audited as `customer.import.<mode>` with its record count.

## Auto-registration

Both kinds are off by default, apply only to requests of a trusted key and only inside that key's own team.

### Members

With `customer_portal.auto_register_members: true` (default `false`), a trusted key's request that names an unknown member of a registered, enabled organization registers that member before it is admitted. It goes in the named customer team when the request names one, with the default profile of that customer team, else of the organization.

Without a default profile, or with a disabled organization or team, the member stays unknown (`422 customer_unknown`).

Concurrent first requests of one member register it once. Each registration is audited as `customer.member.auto_register` by `system:customer-auto-register`, and counts toward the organization's 10,000 records.

### Organizations

With `customer_portal.auto_register_organizations: true` (default `false`), a trusted key's request that names an unknown organization registers that organization before it is admitted, with a default member profile. An operator whose backend already knows its tenants then does not have to register each one first.

The organization is always created in the key's own team; only a trusted key can do it, and a request from any other key is refused.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `customer_portal.auto_register_organizations` | `false` | boolean | Register an unknown organization named by a trusted key. |
| `customer_portal.max_auto_organizations` | `100` | 1-10000 | The most auto-registered organizations one operator team may hold. Organizations registered through the API, the console or an import do not count. |
| `customer_portal.auto_organization_profile.id` | `default` | a customer ID (1-64 characters of `A-Z a-z 0-9 . _ @ : -`) | The ID of the default member profile created in each such organization. |
| `customer_portal.auto_organization_profile.budget_usd` | required | a positive decimal, up to six places | The profile's ceiling. There is no default, because a ceiling is your decision; the gateway refuses to start with auto-registration on and no amount. |
| `customer_portal.auto_organization_profile.budget_period` | `month` | as `budget_period`; calendar and lifetime periods need their flags | The profile's window. |
| `customer_portal.auto_organization_profile.organization_budget_usd` | required | a positive decimal, up to six places | The organization's own hard ceiling, over all of its members together. Required whether or not members auto-register: the gateway refuses to start, and refuses a configuration change, with auto-registration on and no organization ceiling, so a request never creates an organization that can spend without limit. |
| `customer_portal.auto_organization_profile.organization_budget_period` | `month` | as `budget_period` | The organization ceiling's window. |

The refusals name the key, for example `customer_portal.auto_organization_profile.organization_budget_usd must be a positive decimal with up to six places (required with auto_register_organizations: an auto-registered organization always has a ceiling)`.

The settings are read at startup, like the rest of `customer_portal`. What a registration does:

1. The organization is registered with `organization_budget_usd` as its own hard ceiling and marked `auto_registered: true`.
2. The default profile is created in it and set as the organization's default profile, so its new members get that ceiling. Change the organization's budget or the profile through the API or the console afterwards.
3. The registration is audited as `customer.org.auto_register` by `system:customer-auto-register`.

#### When a request registers an organization

A request registers an organization only when it would then be admitted:

- it names no customer team (a new organization has none);
- it names a member only when `auto_register_members` is on too (the member is then registered with the default profile in the same request).

Concurrent first requests of one organization register it once, and the cap holds under any load. When nothing is registered, the answer is always `422 customer_unknown`:

| Case | Log | What happens next |
| --- | --- | --- |
| The request would not be admitted (a team, or a member without `auto_register_members`) | none | Nothing is registered. |
| Past `max_auto_organizations` | `customer_auto_register_capped` | The organization stays unknown: raise the cap, or delete organizations you no longer serve. |
| The registration could not be written (storage trouble, or a timeout behind many first requests of one team) | `customer_auto_register_failed` | The next request tries again. |

## Erasing a member

A member is erased through the [end-user deletion](/docs/features/data-governance/) API, by naming `customer_org` and `customer_member` instead of `end_user` (needs [`end_user_deletion`](/docs/features/data-governance/#end_user_deletion-flag) and `customer_portal`; a live global administrator with `retention:manage`, refused while a legal hold is active):

```bash
curl -X POST https://gateway.example/api/v1/admin/end-user-deletions \
  -d '{"team":"acme","customer_org":"acme-co","customer_member":"alice@acme.example","dry_run":true}' ...
curl -X POST https://gateway.example/api/v1/admin/end-user-deletions \
  -d '{"team":"acme","customer_org":"acme-co","customer_member":"alice@acme.example","confirm":true}' ...
```

**At once,** the request deletes the member record, its override requests and its view links, and removes the member from batches and evaluation runs that name it, so no new request can charge it.

**In a durable job** (subject `customer_member`), which the end-user deletion worker runs exactly like an end-user job:

- usage events and finalized receipts keep their tokens, costs and fingerprints with `customer_member` cleared (the organization and customer team stay);
- captured content, evaluation captures and annotations and client addresses of those requests are deleted;
- the member is redacted (`"erased"`) from the details of customer alert events.

**What stays.** Budget counters, reservations and budget alerts keyed by the member are financial evidence and stay until their windows age out; the dry run reports them. Jobs never return the member ID.

:::caution[Auto-registration brings the member back]
With auto-registration on, a later request that names the member registers it again: stop sending it first.
:::

## Override approval requests

Instead of setting a member override, its managers may **request** one, and someone else decides it:

- **Who requests.** Anyone who manages a team's customers: a global administrator, a team administrator of the team, or a managing backend credential.
- **Who decides.** A person who administers the team (a global administrator or another team administrator of the team) **approves** or **denies** it. That person is never the requester and, for a request filed with a backend credential, never the person who issued that credential. A backend credential never decides.

Approval writes the override on the member at its current version in the same transaction, so the decision and the ceiling never diverge.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `customer_portal.require_override_approval` | `false` | boolean | `true`: team administrators and backend credentials cannot set or clear an override directly (`403 approval_required`); global administrators keep the direct write. |
| `customer_portal.override_request_ttl_hours` | `168` | 1-8784 | How long a pending request may be decided, captured when it is filed; after that it is `expired`. |

```bash
# The backend (or a team administrator) files the request.
curl -X POST "$API/organizations/acme/acme-co/members/alice@acme.example/override-requests" \
  -H "Authorization: Bearer $CUSTOMER_CREDENTIAL" \
  -d '{"budget_usd":"20","expires_at":"2026-11-30T00:00:00Z","reason":"launch week"}'
# {"id":"cor_5b1e...","state":"pending","requested_by":"cpc_3f9a...","decide_by":"2026-11-23T...",...}
# Another administrator of the team decides.
curl -X POST "$API/override-requests/cor_5b1e.../approve" -d '{"note":"approved for the launch"}' ...
curl -X POST "$API/override-requests/cor_5b1e.../deny" -d '{"note":"not this month"}' ...
```

| Answer | When |
| --- | --- |
| `409 request_pending` | The member already has a pending request (one per member; up to 1,000 pending per team). |
| `403 self_approval` | The requester tries to decide its own request. |
| `403 team_forbidden` | The decider does not administer the request's team. |
| `409 request_closed` | The request was already decided, has lapsed (`expired`), or the requested override expiry has passed. |

### Audit, alerts and listing

Filing, approving and denying are audited (`customer.override_request.create`, `.approve`, `.deny`, plus `customer.member.override` for the applied override).

They also write the alert events `customer_override_requested` and `customer_override_decided`: subscribe an [alert channel](/docs/features/alerting/) to be notified. Their `operational.detail` carries `team`, `org`, `member`, `request`, `budget_usd`, `expires_at`, `state`, `requested_by`, `decided_by` (decisions) and `request_id`.

`GET /customer-portal/override-requests?team=&org=&state=` lists the requests of the session's teams, newest first.

## Per-model allowances and token ceilings

Every level (organization, customer team, member, profile) may also carry:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `tpm` | `0` (none) | up to 10^12; needs [`tpm_limits`](/docs/features/budgets-and-tpm/) | Tokens per minute of the level. |
| `tpd` | `0` (none) | needs [`tpd_limits`](/docs/features/budgets-and-tpm/) and `tpm_limits` | Tokens per UTC day of the level. |
| `model_allowances[]` | none | up to 16 allowances, one per model alias | Per-model ceilings of the level. |
| `model_allowances[].model` | required | a configured model (not an `alias_of` name) | Requests for it under any of its client names count. |
| `model_allowances[].budget_usd` | required | positive decimal, up to six places | A hard ceiling. |
| `model_allowances[].budget_period` | `month` | as `budget_period`; calendar and lifetime periods need their flags | The allowance's window. |
| `model_allowances[].fallback_model` | none | a configured alias | A cheaper alias used when the allowance is exhausted. |

- **Inheritance.** A member without its own `tpm`/`tpd`, or without its own allowances, follows its profile's, live.
- **Sharing.** An organization or team allowance is shared by every member of that level; a member allowance is the member's own.
- **One reservation.** Token ceilings and allowances are part of the same quota reservation as the budgets: the request fits all of them or none, concurrent requests never pass them, and they settle with the measured amount.
- **Never silently unenforced.** A write naming an alias that is not configured, or a limit whose flag is off, is refused with `422`.

```bash
curl -X PUT "$API/organizations/acme/acme-co/members/alice@acme.example" -d '{
  "tpm": 20000,
  "model_allowances": [
    {"model": "smart-chat", "budget_usd": "10", "budget_period": "month", "fallback_model": "fast-chat"}
  ]}' ...
```

### When an allowance is exhausted

- **With `fallback_model`**, a request of the chat pipeline (Chat Completions, and Messages or Responses requests translated through it to another provider's protocol) is answered through the fallback alias once, in the client's own dialect, with the same machinery as the [semantic fallbacks](/docs/features/routing-strategies/#semantic-fallbacks). The details follow this list.
- **Without it**, or on a native route (native Messages, Responses or GenerateContent to a provider of the same protocol, embeddings, media), which have no fallback machinery, the request is refused with `429 quota_exceeded` and `X-Gateway-Quota-Policy: customer:model:<org|team|member>` before any provider call.

How the fallback answer works:

- **Admission.** The destination is admitted like a client request of the same key: its allowed models, team policy, flags, rate limits and the same customer's budgets and its own allowance. The client's attribution headers are carried.
- **The answer.** It carries `X-Gateway-Fallback: allowance:<alias>`.
- **Accounting.** The answer is recorded under the request ID `<id>.fallback`, charged to the same organization, team and member. The relayed outer request names no customer, so customer usage counts it once.
- **Refused destination.** When the destination refuses before a provider answers (the key may not use it, its own allowance or budget is exhausted), the client gets the original `429` with `X-Gateway-Fallback-Refused: allowance:<code>`.

The fallback is one hop: the fallback alias's own allowance or budget is checked, but an exhausted fallback never falls back again. A chain or a loop of allowances can therefore never multiply sends or hide where a request was answered; the client gets the original refusal instead.

The allowance is counted in its own counter (`customer_model`), so changing it never resets the level's budget, and raising it to what was already spent keeps it exhausted. Allowances raise no threshold alert; the level budgets do.

## Self-service customer view

With `customer_self_service` (default `false`, an operator control that needs `customer_portal`), the operator's backend mints a short-lived, read-only **view link** for one customer organization or one member and hands it to that customer.

The link opens `/customer-view`, which shows only that scope: its ceiling and committed spend in the current window and its usage by UTC day over the last 30 days. It never shows the operator team, keys, other members or any record.

### `customer_self_service` flag

| Field | Value |
| --- | --- |
| What it does | Short-lived, read-only view tokens, minted by the operator's backend for one customer organization or member, that show only that scope's ceiling, committed spend and daily usage at `/customer-view` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `POST .../view-tokens` mints a link that lives at most `customer_portal.view_token_max_minutes`; the page and `GET /v1/customer-view` answer the token holder |
| When off | Minting, `/customer-view` and `GET /v1/customer-view` answer `404 feature_disabled` (*The self-service customer view is disabled*) |
| Requires | `customer_portal`; the `/customer-view` page also needs the console (`ui`); PostgreSQL (`503 storage_unavailable` otherwise) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/customer_self_service` when `feature_management` is on |

```yaml
features:
  customer_portal: true
  customer_self_service: true
```

### Mint and use a view link

```bash
curl -X POST "$API/organizations/acme/acme-co/view-tokens" \
  -H "Authorization: Bearer $CUSTOMER_CREDENTIAL" -d '{"member":"alice@acme.example","ttl_minutes":30}'
# {"view_token":{"id":"cvt_9c2d...","expires_at":"..."},"token":"gwcv_...","path":"/customer-view#token=gwcv_..."}
curl -X POST "$API/view-tokens/acme/cvt_9c2d.../revoke" ...
# The page reads the same data with the token:
curl https://gateway.example/v1/customer-view -H "Authorization: Bearer gwcv_..."
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `member` (request body) | none | a registered member | Omitted: the whole organization's view. Otherwise that member's. |
| `ttl_minutes` (request body) | `60` | 1 to `customer_portal.view_token_max_minutes` | How long the link lives. |
| `customer_portal.view_token_max_minutes` (YAML) | `1440` | 1-10080 (YAML/API) | The longest a link may live. |

How the link is protected:

- **Never in a URL.** The token travels in the link's fragment, so it is never sent to the server in a URL; the page removes it from the address bar and keeps it only in memory.
- **Stored as a hash.** Only its SHA-256 is stored.
- **Lifetime.** It expires by the database clock, can be revoked, and stops working when its organization or member is deleted.
- **Who mints.** Minting needs `customers:manage` for the team (a managing backend credential, a team administrator or a global administrator); each mint and revocation is audited.
- **Bounds.** Up to 1,000 live links per organization. Invalid links share the administrative Bearer failure limit.

## Who manages customers

| Session | Reads | Writes |
| --- | --- | --- |
| Global administrator | every team | every team: records, overrides, trusted keys, credentials |
| Viewer | every team | nothing |
| Team administrator ([`team_admin_console`](/docs/features/access-control/#team_admin_console-flag)) | the teams it administers | records, overrides (or override requests), trusted keys of its own team's keys, credentials, and decisions on other people's override requests, all of those teams |
| Customer credential, `access: read` | its own team | nothing |
| Customer credential, `access: manage` | its own team | records, overrides (or override requests) of its own team; never decisions |

A team administrator sees and changes only the customers of the teams it administers (with [`membership_roles`](/docs/features/access-control/#membership_roles-flag), the memberships where it is an administrator). Another team's organization, usage or credentials answer `403 team_forbidden`, and the organization list is filtered before its page bound.

Every write is checked again inside its database transaction against the live actor: a team administrator removed from the team, a disabled user or a revoked credential is refused on its next write even when the request was already admitted.

### Backend credentials

With `customer_portal_credentials` (default `false`, an operator control that needs `customer_portal`), a global administrator or a team administrator issues a **customer credential** for the operator's backend. It is a server-side secret bound to one operator team and to customer management.

#### `customer_portal_credentials` flag

| Field | Value |
| --- | --- |
| What it does | Scoped server-side secrets for an operator backend, bound to one operator team and to customer management (read or manage), with optional expiry, live revocation and audit |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | A global or team administrator issues credentials; the backend calls the customer routes of its team with `Authorization: Bearer gwcp_...`, without a cookie or CSRF token |
| When off | The credential routes answer `404 feature_disabled` (*Customer credentials are disabled*), and every credential is refused at once |
| Requires | `customer_portal`; without it the credential routes answer `404 feature_disabled` too |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/customer_portal_credentials` when `feature_management` is on |

```yaml
features:
  customer_portal: true
  customer_portal_credentials: true
```

#### Credential fields

The body of `POST /api/v1/admin/customer-portal/credentials`:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `team` | required | an operator team; a team administrator only its own | The team whose customers the credential reaches. |
| `name` | required | 1-120 characters, one line | A label for the credential. |
| `access` | `manage` | `read` or `manage` | `read`: the customer read routes of that team. `manage`: also its record, override and approval writes. |
| `expires_at` | none | optional; in the future and at most 1095 days away | When the credential stops working. |

```bash
API=https://gateway.example/api/v1/admin/customer-portal
# Issued from a console session; the secret is shown once (no-store).
curl -X POST "$API/credentials" -d '{"team":"acme","name":"billing-backend","access":"manage"}' ...
# {"credential":{"id":"cpc_3f9a...","team_id":"acme","access":"manage","state":"active",...},"secret":"gwcp_..."}
# The backend then calls the customer routes with it; no cookie or CSRF token.
curl -X PUT "$API/organizations/acme/acme-co/members/alice@acme.example" \
  -H "Authorization: Bearer $CUSTOMER_CREDENTIAL" -d '{"customer_team":"eng"}'
curl -X POST "$API/credentials/cpc_3f9a.../revoke" ...
```

#### What a credential reaches

The credential reaches only the customer record, usage and approval routes of its own team. It never opens the console, never changes trusted keys, never issues or revokes credentials and is no session on any other route (`401`).

#### When a credential stops working

It is checked live on every call: revocation and expiry (by the database clock) apply to the next call, and a write already holding the credential finishes first.

A credential also lives only as long as its issuer administers its team. Its next call answers `401` and the credential is revoked at once (`revoked_by: system:issuer-lost`, audited as `customer.credential.revoke_issuer_lost`) when:

- the person who issued it is disabled or deleted;
- that person loses the team administrator (or global administrator) role;
- that person leaves the team (with `membership_roles`, stops being its administrator);
- the team is deleted.

A sweep once a minute revokes the ones nobody presents. Turning the flag off refuses every credential at once.

#### Audit, storage and limits

- Writes are audited under the credential's ID (`cpc_...`); issuance and revocation are audited as `customer.credential.create` and `customer.credential.revoke`.
- Only the SHA-256 of the secret is stored.
- A team holds at most 100 active credentials, and a revoked credential stays listed as a tombstone.
- Failed attempts share the administrative Bearer limit (10 per client address per minute).

## How it is accounted

Each named level becomes one budget of the request, next to the quota policies that already apply to it:

- **One transaction.** The organization, customer team and member counters are reserved in the same PostgreSQL transaction as every other policy, after the customer records are read in that transaction: the request fits all of them or none. Concurrent requests of many members serialize on the counters, so no member passes its own ceiling and the members together never pass their team's or organization's. The ceiling is checked against reservations, not after the fact.
- **Exact settlement.** Settlement moves every customer counter by the same measured amount as the other budgets; an unknown outcome keeps the hold.
- **Windows.** Each level is counted in every money window (UTC day, month, calendar periods, lifetime), so changing a period never resets spend.
- **Committed spend** shown by the API and the console is the counter of the current window: settled spend plus open holds.

## Alerts

A level crossing one of its `alert_thresholds` writes a `quota_budget_threshold` alert and, in the same transaction, a `customer_budget_crossed` event. It is written once per level, window and threshold, so a retried or concurrent request never repeats it.

Subscribe an [alert channel](/docs/features/alerting/) to `customer_budget_crossed`. The webhook's `operational.detail` carries:

- `team`, `org`, `level` (`org`, `team` or `member`) and `customer_id` (team or member);
- `threshold`, `budget_usd`, `committed_usd`, `budget_period`, `window_start` and `soft_budget`;
- `basis` (`reservation` or `settlement`), `quota_alert_id`, `request_id` and `trace_id`.

It holds no prompt, response or credential.

:::tip[Warn before the ceiling]
A hard ceiling refuses a request that would pass it, so with hard budgets choose thresholds below 100 for an early warning.
:::

## Usage per customer

`GET /api/v1/admin/customer-portal/usage` reads the usage events of one operator team's customers over at most 366 days (default the last 30), optionally of one organization. It groups by `org` (default), `team`, `member`, UTC `day`, `model` or `day,model`.

| Row field | Meaning |
| --- | --- |
| requests, input and output tokens | The counts of the group. |
| `estimated_usd` | Known valuations priced from the price book with discounts and margins: an estimate, never a provider charge. |
| `budget_charge` | With `budget_charge_reports`, beside `estimated_usd`: what the customer budgets took at the approved rates, the number the budget state counts. See [budget charge beside the estimate](/docs/features/usage-valuation/#budget-charge-beside-the-estimate). |
| `valued_known`, `valued_partial`, `valued_unknown`, `valued_covered`, `not_valued`, `tokens_unknown` | The counts of known, partial, unknown, covered (paid by the person's own provider plan, [subscription passthrough](/docs/features/subscription-passthrough/): no dollar amount, and not an unknown one) and not valued events, which add up to `requests`, and `tokens_unknown`. In the CSV, `valued_covered` is the last column before any budget columns. |

Up to 1,000 rows; `truncated` says more exist. `format=csv` exports the same rows for billing.

**By model.** `by=model` gives one row per organization and served model alias, and `by=day,model` one row per organization, UTC day and model, newest day first (so a report cut at 1,000 rows keeps the recent days): what each customer used of each model, day by day. Add `org=` for one organization.

The rows carry `model` (and `day`), and their CSV has a `model` column after `day`; the other groupings keep their columns. The numbers are the same as the structured usage query below grouped by `customer_org` and `model` (its `calls`, `input_tokens` and `output_tokens`).

```bash
curl "$API/usage?team=acme&org=acme-co&by=day,model" ...
# {"by":"day,model","rows":[{"org":"acme-co","day":"2026-11-25T00:00:00Z","model":"fast-chat","requests":412,"input_tokens":188000,"output_tokens":51200,"estimated_usd":"0.42",...}],"truncated":false}
```

**By any grouping.** The [structured usage query](/docs/features/ask-ai/#the-structured-usage-query) takes `customer_org`, `customer_team` (`org/team`) and `customer_member` (`org/member`) as dimensions and filters with this flag on, across every team the reader sees. It gives spend, requests, tokens, the cost of one request and, with [evaluation metrics](/docs/features/evaluation-metrics/), pass rates by customer (`group_by=customer_org&metrics=cost_usd,p95_cost_usd`).

In the console, **Usage → Cost estimates** shows the spend by customer organization, and **Usage → Quality** the results of an evaluation by the judged request's customer organization.

## Member search and sort

`GET /customer-portal/organizations/{team}/{org}` takes three optional parameters that apply to its `members` (customer teams and profiles are returned as always):

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `member_q` | none | up to 120 characters | Keeps the members whose ID or name contains the text, ignoring case. |
| `member_sort` | `id` | `id`, `name`, `budget` (the ceiling of the member's first effective window), `committed` (the committed spend of that window) or `utilization` (the largest committed share among the member's windows) | The sort key of the members. |
| `member_order` | `asc` | `asc` or `desc` | The sort order. |

Members without the sorted value (no budget, no name) come last in either order, and ties keep the ID order. An invalid value answers `400 invalid_member_query`. `?member_sort=utilization&member_order=desc` lists the members closest to a ceiling first.

## Console

**Access control → Customer portal** is also shown to team administrators, scoped to their teams. Administrators create organizations and records, set overrides and trust keys; team administrators do the same for their teams; viewers read.

- **Lists.** The trusted keys (YAML entries without a revoke action), and the organizations with their committed spend against the effective ceiling.
- **An opened organization.** Its customer teams, members and profiles with the ceiling source (override, own, profile or none) and overrides.
- **Backend credentials** issues a credential (the secret is shown once) and revokes it.
- **Import organization** takes a document (pasted or from a file) and a mode.
- **Organization detail actions:**
  - **Export**;
  - **Erase member**, for global administrators with end-user deletion on, with a dry run and an explicit confirmation;
  - a **view link** for the organization or one member (shown once);
  - **Request override**, and **Set override** when direct overrides are allowed for the session;
  - **Search members** (by ID or name) with **Sort members by** ID, name, budget, committed spend or utilization;
  - **Daily usage by model**, the organization's last 30 days per UTC day and model.
- **Override requests** lists the requests with **Approve** and **Deny**.
- **The usage panel** groups by organization, team, member, day, model or day and model.
- **Budget windows.** With `customer_budget_windows`, the organization and record forms take **Budget windows** (`1/day, 5/month`), each level shows every window with its committed spend, and the override form chooses the **Window** it replaces.
- **Portal settings** shows whether unknown organizations are registered automatically, the cap and the default profile.

## Validation evidence

Recorded 2026-11-16 against a running gateway, separate from the in-process tests. Synthetic customers only; **no real provider was called** (0 calls, 0 USD).

The run used, all owned by the run and bound to 127.0.0.1:

- the binary built with `go build ./cmd/gateway`;
- a `postgres:16-alpine` container;
- a mock OpenAI-compatible provider (10 input and 5 output tokens per answer, 50 ms latency);
- a webhook receiver.

The gateway ran with:

- `customer_portal`, `customer_portal_credentials`, `customer_self_service`, `end_user_deletion`, `alert_channels` and team-scoped console users;
- `customer_portal.require_override_approval: true`;
- one YAML backend key trusted with `require_identity`;
- a webhook channel subscribed to the three customer events (`allow_loopback_http`).

| Step | Result |
| --- | --- |
| A team administrator (named user) issues a `manage` backend credential; the credential calls `GET /api/v1/admin/config` | `201`; `401` (no session outside customer routes) |
| The credential imports an organization (1 profile, 1 customer team, 6 members) with `mode=create`; into another team | `200`, 9 records created; `403` |
| Export from the team, import into a second team, export again | identical documents (9 records) |
| Organization hard cap set to 5.5 reservations above its spend; 30 concurrent requests from 6 members | 5 admitted, 25 refused with `429`, 5 provider calls; committed with open holds 0.005308 USD and after settlement 0.000090 USD, both under the 0.028796 USD cap; member counters sum to the organization's |
| Member at its own ceiling; the team administrator sets an override directly | `429 customer:member`; `403 approval_required` |
| The credential files an override request (25 s); the credential approves; the team administrator approves | `201 pending`; `401`; `200 approved` |
| The member's request under the override; again after it expires | `200`; `429 customer:member` (database clock) |
| Member allowance for `public` exhausted, fallback `cheap` | `200` with `X-Gateway-Fallback: allowance:cheap`, one call to the cheap model, usage recorded on `<id>.fallback` for the same member |
| Webhook receiver | `customer_budget_crossed` ×2 (50 % and 80 % of the cap, reservation basis), `customer_override_requested` ×1, `customer_override_decided` ×1 |
| View token for one member; the view; after revocation | `201`; only that member (6 requests), no operator team or other member; `401` |
| Member erasure (dry run, confirm) through `POST /api/v1/admin/end-user-deletions`; the member's next request | 5 usage rows found and cleared, record deleted, job `waiting_receipts` (receipt quiet period); `422 customer_unknown` |
| Backend credential revoked; its next call | `401` |

The gateway logged no error during the run. The run's processes, database and secrets were removed afterwards.

## Limits of this release

- Auto-routing helper calls are not charged to the customer.
- An erased member's ID stays in budget counters and budget alerts (financial evidence) until their windows age out. Prefer opaque IDs when that matters.
- Override approval gates overrides only: a team administrator or backend credential can still change a member's own `budget_usd` or import over it. Restrict who manages customers accordingly.
- An allowance fallback answers chat-pipeline requests only, once (no chain); native routes keep the `429`.
- Usage is reported from usage events.
- `soft_budget` and `alert_thresholds` are per level, not per budget window.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/customer-portal` | The portal settings: trusted keys, request header names, default alert thresholds and budget periods, and the effective `customer_portal` object (`require_override_approval`, `override_request_ttl_hours`, `auto_register_members`, `view_token_max_minutes`, `auto_register_organizations`, `max_auto_organizations`, `auto_organization_profile`), which the console shows read-only under **Portal settings**, and `max_budget_windows` |
| `GET /api/v1/admin/customer-portal/credentials` | Lists the server-side credentials issued for operator backends |
| `POST /api/v1/admin/customer-portal/credentials` | Issues a credential for an operator backend, bound to one team and to customer management |
| `POST /api/v1/admin/customer-portal/credentials/{id}/revoke` | Revokes a credential at once |
| `GET /api/v1/admin/customer-portal/organizations` | Lists the customer organizations of the caller's teams |
| `POST /api/v1/admin/customer-portal/organizations/{team}/import` | Writes one `customer-portal/v1` document (organization, profiles, teams, members) into the team in one transaction; `mode=create` refuses existing records |
| `GET /api/v1/admin/customer-portal/organizations/{team}/{org}` | Reads one customer organization with its teams, members and profiles; `member_q`, `member_sort` and `member_order` search and sort the members |
| `PUT /api/v1/admin/customer-portal/organizations/{team}/{org}` | Creates or replaces a customer organization |
| `DELETE /api/v1/admin/customer-portal/organizations/{team}/{org}` | Deletes an organization with all its teams, members and profiles |
| `GET /api/v1/admin/customer-portal/organizations/{team}/{org}/export` | Exports one organization in the import format |
| `PUT /api/v1/admin/customer-portal/organizations/{team}/{org}/members/{id}/override` | Sets a member's temporary budget ceiling |
| `DELETE /api/v1/admin/customer-portal/organizations/{team}/{org}/members/{id}/override` | Clears a member's override at its current version |
| `POST /api/v1/admin/customer-portal/organizations/{team}/{org}/members/{id}/override-requests` | Asks for a member override, for at most 366 days, to be approved by someone else |
| `POST /api/v1/admin/customer-portal/organizations/{team}/{org}/view-tokens` | Mints a read-only view token for the organization or one member, returned once |
| `PUT /api/v1/admin/customer-portal/organizations/{team}/{org}/{kind}/{id}` | Creates or replaces a customer team, member or budget profile of an organization |
| `DELETE /api/v1/admin/customer-portal/organizations/{team}/{org}/{kind}/{id}` | Deletes a customer team, member or profile |
| `GET /api/v1/admin/customer-portal/override-requests` | Lists the override requests of the caller's teams |
| `POST /api/v1/admin/customer-portal/override-requests/{id}/approve` | Approves a pending request; never by its requester or the issuer of the credential that filed it |
| `POST /api/v1/admin/customer-portal/override-requests/{id}/deny` | Denies a pending request, with the same rights as approving |
| `PUT /api/v1/admin/customer-portal/trusted-keys/{key_id}` | Trusts a key to assert the identity of its team's customers, or changes `require_identity` |
| `DELETE /api/v1/admin/customer-portal/trusted-keys/{key_id}` | Revokes a stored trust entry |
| `POST /api/v1/admin/customer-portal/view-tokens/{team}/{id}/revoke` | Revokes a view token at once |
