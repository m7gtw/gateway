---
title: "Budgets and TPM"
description: "Budgets and TPM reserve capacity before a call reaches the provider, then settle against the usage it reports:"
---

Budgets and TPM reserve capacity **before** a call reaches the provider, then settle against the usage it reports:

- **Budget:** dollars per UTC day or month, with optional calendar week, quarter, year and nonresetting lifetime.
- **TPM:** tokens per minute (UTC). **TPD**, tokens per day, is covered in [attribution and alerts](/docs/features/quota-governance/#tokens-per-day-tpd).

The limits apply per key, team, model alias, user, project, organization or your app's end user, and they add up: a request only goes through if it fits within **every** limit that applies to it. Enforcement happens in PostgreSQL, so it covers all replicas together. No limit grants access to a model or route.

Each limit has its own counter, charged when a request is admitted. That is what happens when a team moves to another [organization](/docs/features/organizations/#when-a-team-moves):

- the team's budget keeps running (a team at 90% stays at 90%);
- the former organization's [tenant ceiling](/docs/features/quota-governance/#tenant-ceiling) keeps what the team spent there;
- the new organization's starts counting the team at the move.

For supported inference profiles without an approved rate, a dollar budget reserves against the [conservative pricing ladder](/docs/features/automatic-pricing/#price-and-token-estimates). A reported measurement settles at the captured rate. The budget charge report shows the estimated share of settled charges. When a sent request ends without usable measurement, the budget keeps the reserved amount until reconciliation. Request logs can show a separate cost estimate with its basis.

## How to turn it on

```yaml
features:
  usage_analytics: true
  durable_usage: true
  tpm_limits: true           # boot: token limit
  budget_limits: true        # boot: USD limit
  quota_management: true     # edit from the console and the API
quotas:
  settings:
    max_input_tokens: 2000000
    max_items: 1024
    max_tools: 128
    max_content_parts: 128
    overrun_alert_tolerance_percent: 0
    overrun_alert_dedupe_seconds: 0
  policies:
    - id: time-acme
      subject: team
      subject_id: acme
      tpm: 200000
      budget_usd: "500"
      budget_period: month
      alert_thresholds: [80, 100]
  rates:
    - provider_id: openai
      model: gpt-4.1-mini
      connection: "<hash shown in the console>"
      input_usd_per_million: "0.40"
      output_usd_per_million: "1.60"
      cache_read_usd_per_million: "0.10"   # optional: prompt-cache reads
      revision: rev-1
```

`tpm_limits`, `tpd_limits` and `budget_limits` are boot flags: they change on restart. They require PostgreSQL and durable usage. All flags start off. Each flag name below links to its full description.

| Flag | What it adds |
| --- | --- |
| [`budget_limits`](#budget_limits-flag) | USD budgets: reservations and settlement in dollars |
| [`tpm_limits`](#tpm_limits-flag) | Tokens-per-minute ceilings (`tpm`) |
| [`tpd_limits`](#tpd_limits-flag) | Tokens-per-UTC-day ceilings (`tpd`); requires `tpm_limits` |
| [`quota_management`](#quota_management-flag) | Edit policies and rates in the console and the API, with versioning and audit |
| [`calendar_budget_periods`](#calendar_budget_periods-flag) | Enable calendar week, quarter and year USD budgets; off by default and requires `budget_limits` |
| [`lifetime_budget_limits`](#lifetime_budget_limits-flag) | Enable a permanent USD budget with no automatic reset; off by default and requires `budget_limits` |
| [`temporary_budget_increases`](#temporary_budget_increases-flag) | Apply an optional time-limited addition to a policy ceiling; off by default and requires `budget_limits` |
| [`budget_fallbacks`](#budget_fallbacks-flag) | Serve a cheaper model alias once a budget's spend passes a percentage ([details](#cheaper-model-near-the-budget)); off by default and requires `budget_limits` |
| [`global_budget_limits`](#global_budget_limits-flag), [`provider_budget_limits`](#provider_budget_limits-flag) | One USD ceiling for the whole installation, or for one provider connection; require `budget_limits` |
| [`end_user_budgets`](#end_user_budgets-flag) | One counter per end user of a team, from `X-Gateway-End-User` |
| [`hierarchical_quotas`](#hierarchical_quotas-flag) | [Per-child templates](#per-child-templates): one ceiling applied independently to every key, user or team of a parent; off by default and requires `budget_limits` or `tpm_limits` |
| [`quota_subject_lists`](/docs/features/quota-governance/#quota_subject_lists-flag), [`membership_budgets`](/docs/features/quota-governance/#membership_budgets-flag) | One policy for a list of subjects, and the user-within-a-team subject |
| [`quota_streaming`](/docs/features/quota-protocols/#quota_streaming-flag) | Streams (SSE); requires `stream_usage` |
| [`quota_native_protocols`](/docs/features/quota-protocols/#quota_native_protocols-flag) | Native Anthropic Messages and Gemini; translated routes use the chat profile and do not require this native-profile flag |
| [`quota_embeddings`](/docs/features/quota-protocols/#quota_embeddings-flag) | Embeddings |
| [`quota_media`](/docs/features/quota-protocols/#quota_media-flag) | Image, transcription and rerank, per unit |
| [`quota_image_tokens`](/docs/features/quota-protocols/#quota_image_tokens-flag) | GPT Image requests priced per token category; requires `quota_media` |
| [`quota_background_responses`](/docs/features/quota-protocols/#quota_background_responses-flag) | Responses background mode under a budget ([details](#background-responses)) |
| [`quota_video`](/docs/features/quota-video/#quota_video-flag) | Runway asynchronous video ([details](/docs/features/quota-video/)) |
| [`quota_finance`](/docs/features/quota-finance/#quota_finance-flag) | Reconciliation, invoice imports and archiving ([details](/docs/features/quota-finance/)) |
| [`quota_manual_release`](/docs/features/quota-finance/#quota_manual_release-flag) | An administrator with `quota_reservations:release` gives back the holds of an unknown reservation, with a written reason and an audit record; nothing is released automatically ([details](/docs/features/quota-finance/#releasing-an-unknown-reservation-by-hand)); off by default and requires `quota_finance` |

What each profile requires is in [protected profiles](/docs/features/quota-protocols/).

## Core flags

These four flags turn enforcement and its management on. The flags of one feature (calendar periods, lifetime, per-child templates and so on) are described in that feature's section below.

### `budget_limits` flag

| Field | Value |
| --- | --- |
| What it does | Reserves USD before a call reaches the provider and settles the reservation against the usage the provider reports, shared by every replica through PostgreSQL |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Every applicable policy with `budget_usd` is enforced: a call that does not fit answers `429 quota_exceeded` (or [`422 quota_request_exceeds_limit`](#responses), with no `Retry-After`, when its reservation alone is larger than the whole budget of the caller's own ceiling), and a call without an [approved rate](#approved-rates) or a protected profile answers `422 quota_profile_unsupported`, both before the provider is called. Reservations and settlements are kept in the PostgreSQL ledger |
| When off | USD is not enforced: new calls go through without a USD reservation, earlier commitments stay recorded, and calls made while it is off are not charged later. `tpm` and `tpd` still apply when their flags are on |
| Requires | `durable_usage` (startup refuses `budget_limits requires durable_usage`) and the PostgreSQL store; an approved rate in `quotas.rates` for each connection and model a budget prices |
| Change it | YAML; restart only |

:::caution[Data integrity]
Turned off while budgets are in use, no request is limited meanwhile. Keep it on once budgets are in use.

- When it is on again, the gateway charges the requests served meanwhile to their own windows at their measured cost, so the budget shows the real spend. The log says `quota_backfill_done` with how many it charged.
- A request it cannot price (no approved rate, or a provider removed since) is not counted, and the log says `quota_backfill_unpriced`.

Starting with every quota flag off after budgets were used is announced: the log says `quota_off_period_opened` at warning level. The period is recorded before the gateway serves. If the database refuses the record, the log says `quota_off_period_not_recorded` (warning, with the error) and the requests served until a later start records the period are not charged when budgets come back on. See [feature flags and data integrity](/docs/reference/feature-flag-integrity/).
:::

```yaml
features:
  durable_usage: true
  budget_limits: true
```

### `tpm_limits` flag

| Field | Value |
| --- | --- |
| What it does | Reserves tokens per UTC minute before a call reaches the provider and settles them against the reported usage, shared by every replica through PostgreSQL |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Every applicable policy with `tpm` is enforced: a call that does not fit answers `429 quota_exceeded` with `X-Gateway-Quota-Dimension`, before the provider is called; a call whose reservation alone is larger than the whole limit of the caller's own ceiling answers [`422 quota_request_exceeds_limit`](#responses) with no `Retry-After` |
| When off | `tpm` is not enforced, and neither is `tpd`, which counts on the same reservation; USD budgets still apply when `budget_limits` is on |
| Requires | `durable_usage` (startup refuses `tpm_limits requires durable_usage`) and the PostgreSQL store |
| Change it | YAML; restart only |

```yaml
features:
  durable_usage: true
  tpm_limits: true
```

### `tpd_limits` flag

| Field | Value |
| --- | --- |
| What it does | Adds UTC-day token ceilings (`tpd`) on the same reservation and settlement as TPM; see [tokens per day](/docs/features/quota-governance/#tokens-per-day-tpd) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A policy's `tpd` is enforced: over the limit the answer carries `X-Gateway-Quota-Dimension: tokens_day` and a `Retry-After` until UTC midnight. Image, audio, video and rerank have no tokens and are rejected when a TPD applies |
| When off | `tpd` is not enforced; `tpm` and `budget_usd` on the same policy still are |
| Requires | `tpm_limits` (startup refuses `tpd_limits requires tpm_limits`) |
| Change it | YAML; restart only |

```yaml
features:
  tpm_limits: true
  tpd_limits: true
```

### `quota_management` flag

| Field | Value |
| --- | --- |
| What it does | Lets administrators edit quota policies, approved rates and [quota settings](#quota-settings) from the console (**Budget & TPM**) and the admin API, with versioning and audit |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `PUT` and `DELETE` on `/api/v1/admin/quota-policies/{id}`, `/api/v1/admin/quota-rates` and `/api/v1/admin/quota-settings`, and `POST /api/v1/admin/quota-policies/adopt-base`, accept writes from an administrator with `quotas:manage`, checked against the current version and base fingerprint and audited |
| When off | Those writes answer `404 feature_disabled` ("Quota management is disabled"). Reads such as `GET /api/v1/admin/quota-policies` still answer while `budget_limits` or `tpm_limits` is on, and answer `404 feature_disabled` when all three flags are off. Policies from the YAML keep being enforced |
| Requires | `ui` (startup refuses `quota_management requires ui`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/quota_management` when `feature_management` is on |

```yaml
features:
  quota_management: true
```

## Policies

Policies are set under `quotas.policies` in the YAML, or from the console (**Budget & TPM**) and `PUT /api/v1/admin/quota-policies/{id}` when `quota_management` is on.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `quotas.policies[].id` | required | 2–64 characters: a lowercase letter, then lowercase letters, digits, `_` or `-`; unique | Names the policy in refusals, status, alerts and the API |
| `quotas.policies[].subject` | required | `key`, `team`, `model`, `user`, `project`, `organization`, `end_user`; `group` with `attribution_groups` ([attribution groups](/docs/features/attribution-groups/)); `tenant`, `subjects` and `membership` ([attribution and alerts](/docs/features/quota-governance/)); `global` and `provider` ([below](#global-and-provider-budgets)) | Whose counter the limits apply to |
| `quotas.policies[].subject_id` | required; empty for `subject: subjects` | The subject's ID; for `model`, the exact public alias (up to 128 characters); for `end_user`, the team; for `group`, the attribution group ID | Which subject of that kind |
| `quotas.policies[].tpm` | none | Positive integer, 1–100,000,000; enforced with `tpm_limits` | Tokens per UTC minute |
| `quotas.policies[].tpd` | none | 1–100,000,000,000; requires the `tpd_limits` flag | Tokens per UTC day |
| `quotas.policies[].budget_usd` | none | Positive decimal as a string, up to six decimal places, at most 1,000,000; enforced with `budget_limits` | USD ceiling for each `budget_period` |
| `quotas.policies[].budget_period` | none; required with `budget_usd` | `day`, `month`; `week`, `quarter`, `year` additionally require `calendar_budget_periods`; `lifetime` requires `lifetime_budget_limits` | The window the USD ceiling resets on |
| `quotas.policies[].soft_budget` | `false` | `true` or `false`; requires `budget_usd` | `true` alerts without denying on USD; TPM stays hard |
| `quotas.policies[].alert_thresholds` | none (no alerts) | Up to five unique percentages from 1 to 100, in ascending order; requires `budget_usd` | Records an alert when committed use crosses each percentage |
| `quotas.policies[].disabled` | `false` | `true` or `false` | Keeps the policy without applying it |
| `quotas.policies[].child` | none | Optional [per-child template](#per-child-templates); requires `hierarchical_quotas` | One ceiling for every child of the subject |
| `quotas.policies[].clients` | none (every client) | 1 to 16 unique client names; requires `ai_tool_budgets` | Counts and refuses only the requests of these [recognized clients](#budgets-per-ai-coding-tool), each on its own counter |
| `quotas.policies[].temporary_budget_increase` | none | See [temporary budget increases](#temporary-budget-increases); requires `temporary_budget_increases` to take effect | Raises the USD ceiling until an expiry |

A policy needs at least one of `tpm`, `tpd`, `budget_usd` and `child`. A user budget follows the key’s user owner. A project budget follows the key’s optional project and uses `<team ID>/<project ID>` as its subject ID. An organization budget follows the key’s team and uses the tenant organization’s ID. See [projects and budget alerts](/docs/features/quota-governance/). Up to 128 policies and 256 rates fit.

### Set a spending limit when you create a key

1. In **Virtual keys → Create key**, open **Limits**. Enter **Spending limit (USD)** and choose the period. The console starts on a UTC month. Leave the amount blank to skip the key budget. The field requires `budget_limits`, `quota_management` and quota policy write access. Week, quarter and year require `calendar_budget_periods`. Lifetime requires `lifetime_budget_limits` and does not reset.
2. Create the key and copy its one-time secret. The console saves the budget after issuing the key. If the policy fails, keep the secret and select **Retry limits**. Wait for the save to succeed before using the key under the new cap. Covered calls require an approved [quota rate](#approve-a-rate).
3. Open the key's **Overview → Limits** to see applicable policies and current balances when your role can read them. The smallest remaining hard shared budget constrains additional spend at the time shown. A specific model, provider, client or end user can have a tighter cap. Select an editable policy to open its editor.

With the API, make two writes. First call `POST /api/v1/admin/keys` with the key's usual fields and copy the returned secret. Then read `GET /api/v1/admin/quota-policies` for the current `version` and `base_fingerprint`, and use them in a session-authenticated, CSRF-protected `PUT /api/v1/admin/quota-policies/key-monthly`. For example, a catalog at version zero could produce this body. Substitute its fingerprint and the `key.id` returned by the first write.

```json
{
  "version": 0,
  "base_fingerprint": "REPLACE_WITH_CURRENT_BASE_FINGERPRINT",
  "policy": {
    "id": "key-monthly",
    "subject": "key",
    "subject_id": "batch-key",
    "budget_usd": "50.00",
    "budget_period": "month"
  }
}
```

Use a unique policy ID for each key. On a conflict, read the catalog again and review any policy at that ID before retrying the policy write. For an optional request cap, see [key request limits](/docs/features/rate-limits/#set-requests-per-minute-when-creating-a-key).

In YAML, use the ID of an existing key. A YAML policy applies with `budget_limits` enabled and needs no management write.

```yaml
features:
  budget_limits: true
quotas:
  policies:
    - id: key-monthly
      subject: key
      subject_id: batch-key
      budget_usd: "50.00"
      budget_period: month
```

### Per end-user limits

With `end_user_budgets` (which requires `end_user_tracking` and `budget_limits` or `tpm_limits`), a `subject: end_user` policy whose `subject_id` equals a team applies the limit to **each** end user of that team, identified by the `X-Gateway-End-User` header. The header is declared by the key, not authenticated: it serves to split the quota among your app's users, not as an identity control.

```yaml
quotas:
  policies:
    - {id: per-customer, subject: end_user, subject_id: acme, tpm: 10000, budget_usd: "2", budget_period: day}
```

#### `end_user_budgets` flag

| Field | Value |
| --- | --- |
| What it does | Applies a `subject: end_user` policy to each end user of one team, declared in the `X-Gateway-End-User` header |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each end user a key of the team declares gets its own counter, named after the team and the end user (`acme/<end user>`), in PostgreSQL; a request without the header counts against no end user |
| When off | The admission does not read the end user, so `subject: end_user` policies count nothing. A YAML policy with `subject: end_user` that is not `disabled` is refused by configuration validation (`quota policy "<id>" with subject end_user requires end_user_budgets`) |
| Requires | `end_user_tracking` and `budget_limits` or `tpm_limits` (startup refuses `end_user_budgets requires end_user_tracking and budget_limits or tpm_limits`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/end_user_budgets` when `feature_management` is on |

```yaml
features:
  end_user_tracking: true
  end_user_budgets: true
```

### Amounts in the console

**Budget & TPM** prints every amount with the console's one money format: `US$` and the exact decimal the gateway stores, without trailing zeros and with thousands separators, for example `US$0.000008 / UTC calendar day` and `US$0 / US$0.000008` for committed and remaining. Nothing is rounded: `US$0.125000000001` keeps every digit. An amount the gateway cannot read is shown as **Unavailable**, never as `US$0`. The same format is used on the Evals, request log and usage screens, so an amount reads the same everywhere.

## Per-child templates

A **per-child template** gives every child of a parent its own ceiling, without one policy per child: every key of team `acme` gets 20,000 TPM and $5 a day, while the team keeps its cumulative $50 a day. New keys are covered the moment they exist. It needs the `hierarchical_quotas` flag (operator control, off by default, requires `budget_limits` or `tpm_limits`) and is available only with the PostgreSQL quota store.

```yaml
features:
  hierarchical_quotas: true
quotas:
  policies:
    - id: acme-tree
      subject: team
      subject_id: acme
      tpm: 100000          # cumulative parent ceilings (optional)
      budget_usd: "50"
      budget_period: day
      child:
        selector: key      # each key of the team
        tpm: 20000
        budget_usd: "5"    # each key, per UTC day (the parent's period)
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `child.selector` | required | `key` or `user` under a `team`; `team`, `key` or `user` under a `project` or `organization` | Which children get their own counters |
| `child.tpm` | none | 1–100,000,000; not above the parent's `tpm` when both are set | Each child's tokens per UTC minute |
| `child.tpd` | none | 1–100,000,000,000 (requires `tpd_limits`); not above the parent's `tpd` | Each child's tokens per UTC day |
| `child.budget_usd` | none | Positive decimal string, up to six decimal places; not above a hard parent budget of the same period | Each child's USD ceiling |
| `child.budget_period` | the parent's `budget_period` | `day`, `month`; `week`, `quarter`, `year` with `calendar_budget_periods`; `lifetime` with `lifetime_budget_limits` | The window of each child's USD ceiling |

A template needs at least one of `child.tpm`, `child.tpd` and `child.budget_usd`. The policy's own `tpm`, `tpd` and `budget_usd` stay optional: when set, they are the parent's cumulative ceiling over all of its children. `soft_budget`, alert thresholds and temporary increases apply to the parent ceiling only; child ceilings are always hard.

How it is accounted:

- **Independent counters.** Each child has its own counters, named after the parent and the child (`team:acme/key:k1`). Two children never share one, so a busy key cannot use a quiet key's room, and two parents never share one either.
- **One transaction.** A request reserves its child counters and the parent ceilings together, in the same PostgreSQL transaction as every other applicable policy: it fits all of them or none. Concurrent requests of many children serialize on the counters, so no child passes its own ceiling and, when the policy sets its own `tpm`, `tpd` or `budget_usd`, the children together never pass it. A template without parent limits caps each child only.
- **Exact settlement.** Settlement moves the child and the parent by the same measured amount; an unknown outcome keeps both holds, as for any policy.
- **Who the child is.** The child is server-owned identity: the request's key, the key's team, or the key’s [user owner](/docs/features/access-control/#virtual-keys). A request whose child cannot be established (a key with no attributed user under a `user` template, for example) is refused before any provider call with `422 quota_profile_unsupported (child_identity_required)`, never let through without its child ceiling.
- **Over the limit.** A child counter that refuses answers `429 quota_exceeded` with the template's policy ID and an extra `X-Gateway-Quota-Scope: child` header; a refusal by the parent's own ceiling has no such header.
- **Windows and restarts.** Child counters use the same UTC windows as every other counter (minute, day, calendar periods, lifetime), live in PostgreSQL and survive restarts; expired windows are pruned like the others.
- **Flag off.** With an enabled template in the YAML, `hierarchical_quotas` is required at boot; a disabled template may stay without it. If a console-managed template exists and the flag is later turned off, a request whose enforced dimensions the template limits is refused with `503 quota_unavailable` instead of running under the parent ceiling alone.
- **Editing.** `PUT /api/v1/admin/quota-policies/{id}` replaces the whole policy: a body without `child` removes the template. Read the policy first and send its `child` back to keep it. `child` and its fields cannot be `null`.
- **Realtime.** Each realtime response is reserved like an HTTP request, child counters included; a session whose child cannot be identified opens, and each response is then refused with `quota_profile_unsupported`.
- **Two templates, same parent and child kind.** They share the child counters, and the lower ceiling applies, as two policies on the same subject do.

`GET /api/v1/admin/quota-policies/{id}/children?limit=100` lists the children of one template with their current use and remaining room (minute, UTC day and the child budget period), highest share of its ceiling first; `limit` is 1–1,000 (default 100) and `truncated` says more children have counters. Children that used nothing in the current windows are not listed. The console shows the same under **Budget & TPM → Per-child usage**, and edits the template in the policy editor's **Per-child template** section. Requires `quotas:read`; editing requires `quota_management` and `quotas:manage`.

### `hierarchical_quotas` flag

| Field | Value |
| --- | --- |
| What it does | Lets a policy carry a `child` template: one TPM, TPD or USD ceiling applied independently to every key, user or team of a parent team, project or organization, reserved atomically with the parent's cumulative ceiling |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each child has its own counters in PostgreSQL, reserved in the same transaction as the parent; a child refusal answers `429 quota_exceeded` with `X-Gateway-Quota-Scope: child`; one reservation may store up to 132 charges |
| When off | An enabled `child` template in the YAML is refused at boot (`quota policy "<id>" with a child template requires hierarchical_quotas`), and a console or API write of one answers `422 feature_disabled`. A console-managed template that already exists makes the requests it limits answer `503 quota_unavailable` instead of running under the parent ceiling alone |
| Requires | `budget_limits` or `tpm_limits` (startup refuses `hierarchical_quotas requires budget_limits or tpm_limits`); the PostgreSQL quota store |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/hierarchical_quotas` when `feature_management` is on |

```yaml
features:
  budget_limits: true
  hierarchical_quotas: true
```

## Requests paid by a person's own plan

A request served through [subscription passthrough](/docs/features/subscription-passthrough/) is billed by the provider to the person's plan. No `budget_usd` policy counts it or refuses it. `tpm` and `tpd` policies count it like any request, and request rate limits apply unchanged.

## Budgets per AI coding tool

A quota policy with a `clients` list is a budget for one coding agent or IDE assistant: "Engineering spends at most $120 a month through Claude Code". The policy counts and refuses only the requests of the listed clients. It needs the `ai_tool_budgets` flag, which is off by default.

The client is the name [agent recognition](/docs/features/agent-recognition/) gives a request from its User-Agent and headers: `claude-code`, `codex`, `gemini-cli`, `opencode`, `grok-cli`, or a rule you add for another tool.

### How to turn it on

1. Turn on `agent_recognition` (with `agent_sessions`, `session_tracking` and `span_store`, which it requires) and `budget_limits` or `tpm_limits`.
2. Turn on `ai_tool_budgets`.
3. Add a rule for each tool the shipped rules do not name. Check the User-Agent your version of the tool sends.
4. Add one policy per tool and subject. A team subject is the team's budget for the tool; a `user` or `membership` subject is one member's.

```yaml
features:
  budget_limits: true
  agent_recognition: true
  ai_tool_budgets: true
agent_recognition:
  clients:
    - name: copilot
      user_agent_prefixes: ["GitHubCopilotChat/"]
quotas:
  policies:
    - id: engineering            # every request of the team
      subject: team
      subject_id: engineering
      budget_usd: "500"
      budget_period: month
    - id: engineering-claude     # the team's Claude Code budget
      subject: team
      subject_id: engineering
      budget_usd: "120"
      budget_period: month
      alert_thresholds: [80]
      clients: [claude-code]
    - id: engineering-copilot    # the team's Copilot budget
      subject: team
      subject_id: engineering
      budget_usd: "90"
      budget_period: month
      clients: [copilot]
    - id: alex-copilot           # one member's Copilot budget
      subject: user
      subject_id: usr_alex
      budget_usd: "50"
      budget_period: month
      clients: [copilot]
```

**Expected result.** A Claude Code request of the team past $120 in the month answers `429 quota_exceeded` with `X-Gateway-Quota-Policy: engineering-claude` and `X-Gateway-Quota-Scope: client`. Copilot requests of the same team keep passing until their own limit.

### The `clients` field

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `quotas.policies[].clients` | none: the policy counts every request of its subject | 1 to 16 unique names. A name is a recognition rule's name (lowercase letters, digits, dots, underscores and dashes, at most 64) or `user-agent:<product>` | The policy counts and refuses only requests of these clients |

- **Subjects.** `key`, `team`, `user`, `membership`, `project`, `organization` and a `subjects` list. A `user` subject needs the key’s [user owner](/docs/features/access-control/#virtual-keys), as any user policy does.
- **One counter per client.** `clients: [claude-code, codex]` gives each tool its own counter with the policy's limits, as a subject list does for subjects. For one shared ceiling over several tools, use the subject's own policy.
- **Limits and alerts.** `tpm`, `tpd`, `budget_usd`, every budget period, `soft_budget` and `alert_thresholds` work as on any policy, read on the client's own counter.
- **Not combined.** A policy with `clients` cannot carry a `child` template, `budget_fallbacks` or a `temporary_budget_increase`.
- **Unrecognized tools.** With `agent_recognition.unknown_client: user_agent_product`, a User-Agent no rule matches is named by its product token: `GitHubCopilotChat/0.26.7` is `user-agent:githubcopilotchat`.
- **Where to set it.** YAML, `PUT /api/v1/admin/quota-policies/{id}` and the console's policy editor (**Budget & TPM → Add quota policy → Clients**).

### A tool budget only narrows

:::caution
The client name comes from the request's User-Agent and headers, which the caller writes. A caller can change them.
:::

A `clients` policy is therefore an extra ceiling, never the only one:

- A request that names another client, or none, is **not counted** by the tool's policy and is not refused by it.
- That request is still counted and refused by every policy without `clients`: the team's, the member's, the key's.
- No client name ever lifts a limit. A forged User-Agent moves spend out of one tool's counter, and the subject's own policy still holds the total.

Give each team or member a policy without `clients` for the amount you are not willing to exceed, and use tool budgets to split that amount.

### What is recorded and where to read it

- **Status.** `GET /api/v1/admin/quota-policies/status?status_version=5` and the console list one row per client of a policy, with `client` and the client's own committed and remaining amounts.
- **Alerts.** A threshold of a tool budget raises the usual budget alert, with subject `client` and the counter `<subject>:<subject ID>/<client>`.
- **Request log.** Each request stores its client; a request that named none, or was served with the flag off, stores nothing.
- **Spend by tool.** The usage query groups by `client`: `GET /api/v1/admin/analytics/query?group_by=client&metrics=requests,cost_usd`. Add `team` or `principal` to `group_by` for a team or member view. Dashboards offer the same dimension. `cost_usd` needs `usage_valuation`.

### Flag off and limits

- **Flag off with a clients policy.** An enabled `clients` policy in the YAML is refused at boot. If a console-managed one exists and the flag is turned off later, every request of that policy's subject answers `503 quota_unavailable` instead of running without the tool's ceiling. Remove or disable the policies first.
- **Routes.** Rules that match the User-Agent or a header name the client on every route. A rule that only matches system prompt text (`pi`) names it on the routes that read the conversation: Chat Completions, Messages, Responses and GenerateContent.
- **Traffic that is not a caller's own** (judges, helpers, replays, the Playground) has no client.

### `ai_tool_budgets` flag

| Field | Value |
| --- | --- |
| What it does | Lets a quota policy carry a `clients` list, so it counts and refuses only the requests of the listed recognized clients, each on its own counter; records the client on each request so the usage query groups by it |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The quota admission reads the request's recognized client; a `clients` policy reserves and settles on the counter `client` / `<subject>:<subject ID>/<client>`; a refusal answers `429 quota_exceeded` with `X-Gateway-Quota-Scope: client`; the request log stores the client and `group_by=client` is accepted |
| When off | A `clients` policy in the YAML is refused at boot (`quota policy "<id>": clients requires ai_tool_budgets`), and a console or API write of one answers `422 feature_disabled`. A stored one makes the requests of its subject answer `503 quota_unavailable`. No client is stored, and `group_by=client` answers `400 feature_disabled` |
| Requires | `agent_recognition`, and `budget_limits` or `tpm_limits` (startup refuses `ai_tool_budgets requires agent_recognition and budget_limits or tpm_limits`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/ai_tool_budgets` when `feature_management` is on |

```yaml
features:
  budget_limits: true
  agent_recognition: true
  ai_tool_budgets: true
```

## Calendar budgets

Use `week`, `quarter` or `year` for a calendar USD budget. These are exact named periods, not rolling durations:

| Period | Inclusive start, UTC | Exclusive reset, UTC |
| --- | --- | --- |
| `day` | Current date at 00:00 | Next date at 00:00 |
| `week` | Monday at 00:00 | Following Monday at 00:00 |
| `month` | First day of current month | First day of next month |
| `quarter` | January, April, July or October 1 | First day of next quarter |
| `year` | January 1 | Following January 1 |

Leap years use the actual calendar. For example, on February 29, 2024 the current quarter is `[2024-01-01T00:00Z, 2024-04-01T00:00Z)`, not a 90-day duration. The authoritative clock is PostgreSQL, shared by the replicas. The existing token minute/day periods do not change.

```yaml
features:
  usage_analytics: true
  durable_usage: true
  budget_limits: true
  calendar_budget_periods: true
  quota_management: true
quotas:
  policies:
    - id: platform-quarter
      subject: team
      subject_id: platform
      budget_usd: "1500"
      budget_period: quarter
      alert_thresholds: [80, 100]
```

Replace `platform` with the actual team ID, not its display name. Add approved connection-specific rates as described above; a public price catalog is not that approval. The same `budget_period` field is editable through **Budget & TPM** and `PUT /api/v1/admin/quota-policies/{id}` using the current quota version and base fingerprint. The new-period editor additionally requires valid V15 metadata and `quota_policy_access.calendar_write`; a catalog or flag never grants administrative permission. Commercial classification is supplied by the build; this feature does not choose a free/enterprise allocation.

You may stage a new-period policy while its flag is off. If `budget_limits` is on and that policy applies, inference fails closed with 503 before external work until the flag is enabled or the policy is changed/disabled. The gateway does not silently remove the USD ceiling. Turning off `budget_limits` retains the existing token-only behavior; USD is then not enforced. Check effective status before sending traffic.

For every protected USD subject, the gateway records the same reserved/settled amount in all five calendar windows, even when only day/month enforcement is selected. Only the selected period's ceiling denies the request; the other windows preserve consumption for a later period change. These are five views of one reservation, never five provider charges. Unknown usage remains held. A soft budget changes USD denial, not capture, unknown-hold safety or token ceilings. Threshold alerts belong to the selected policy/window.

### `calendar_budget_periods` flag

| Field | Value |
| --- | --- |
| What it does | Adds the calendar UTC `week`, `quarter` and `year` values of `budget_period` for USD budgets |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A policy with one of those periods denies on its calendar window, with the boundaries in the table above taken from the PostgreSQL clock. Writing such a policy from the console also needs `quota_policy_access.calendar_write` |
| When off | Such a policy can still be staged; while `budget_limits` is on and it applies, inference fails closed with `503 quota_unavailable` ("Calendar budget period is disabled") before external work. `day` and `month` budgets are unaffected |
| Requires | `budget_limits` (startup refuses `calendar_budget_periods requires budget_limits`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/calendar_budget_periods` when `feature_management` is on |

```yaml
features:
  budget_limits: true
  calendar_budget_periods: true
```

### Read current calendar status

`GET /api/v1/admin/quota-policies/status?status_version=2` opts into a versioned snapshot: quota version, base fingerprint, database observation time, calendar flag and per-policy window start/reset. It keeps those separate from the global configuration version. The console uses that snapshot and shows UTC boundaries and whether USD enforcement is active/blocked.

Missing/stale/malformed status never means zero consumption or unlimited headroom. Omitted status version retains the legacy response for existing clients: day/month USD stays unchanged, while a week/quarter/year policy contributes only its configured TPM/TPD fields. A calendar policy with no token limit is omitted from that legacy projection. Use V2 to inspect calendar budgets; the legacy projection does not imply that those budgets are absent or unenforced.

## Lifetime budgets

Use `budget_period: lifetime` for a permanent USD ceiling on an existing financial subject. Enable `lifetime_budget_limits` with `budget_limits`; it is independent of the optional calendar-period flag. The same field is available in YAML, the policy API and **Budget & TPM**. For example, use an actual managed key ID:

```yaml
features:
  usage_analytics: true
  durable_usage: true
  budget_limits: true
  lifetime_budget_limits: true
  quota_management: true
quotas:
  policies:
    - id: integration-total
      subject: key
      subject_id: key_actual_id
      budget_usd: "100"
      budget_period: lifetime
```

Add approved rates for the configured connection as with other budgets. No renewal schedule is created. Changing the policy ID or ceiling, switching periods, deleting a policy and creating it again do not clear a subject’s recorded consumption. A new subject ID is a different financial identity, not a reset of an existing one. There is no spend-reset operation in this profile.

Every protected USD reservation records the same obligation in one lifetime view and the five calendar views. These remain six views of one charge. Lifetime includes settled amounts and held unresolved reservations; proven USD reconciliation can replace the money hold without proving tokens. Traffic previously unprotected in USD is not retroactively priced from analytics or public catalogs.

You can stage a lifetime policy with its flag off. While USD protection is enabled, an applicable lifetime policy then blocks inference with503 before external work; the gateway never silently drops the ceiling. With the flag enabled, an exhausted hard lifetime ceiling returns429 **without Retry-After**, because waiting does not renew it. Other applicable calendar/token ceilings retain their own truthful reset hints. Soft budgets keep their established alert-only USD behavior and hard token limits.

### `lifetime_budget_limits` flag

| Field | Value |
| --- | --- |
| What it does | Adds `budget_period: lifetime`: a permanent USD ceiling with no automatic reset |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A lifetime policy denies once the subject's recorded consumption, settled and held, reaches its ceiling, with `429` and no `Retry-After`. Each distinct protected financial subject keeps one permanent counter row. Writing such a policy from the console also needs the `lifetime_write` capability |
| When off | A lifetime policy can still be staged; while `budget_limits` is on and it applies, inference fails closed with `503 quota_unavailable` ("Lifetime budget period is disabled") before external work |
| Requires | `budget_limits` (startup refuses `lifetime_budget_limits requires budget_limits`); independent of `calendar_budget_periods` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/lifetime_budget_limits` when `feature_management` is on |

```yaml
features:
  budget_limits: true
  lifetime_budget_limits: true
```

### Retained capacity

Lifetime counters have no TTL or safe balance-preserving eviction. There is one additional permanent row per distinct protected financial subject, including each declared end user. Provision storage for that retained cardinality. The existing accounting model uses signed64-bit counters in10^-12USD units: each subject/window must fit within9,223,372.036854775807USD, including unselected views. Accounting overflow fails closed rather than wrapping, saturating or inventing headroom. A capacity failure needs an explicit accounting solution; deleting history is not recovery.

### Read the lifetime status

Request `GET /api/v1/admin/quota-policies/status?status_version=3`. It carries the quota version/base fingerprint, database observation, both period flags and exact money. Lifetime rows have explicit null `budget_window_start` and `budget_resets_at`; the console displays **Never resets**. Null does not certify complete provider-invoice coverage. The internal fixed bucket identity is not exposed as a claim that coverage started in1970.

StatusV1 keeps day/month money only; V2 adds calendars. Neither publishes an unfamiliar lifetime USD profile: it retains any configured token fields and omits a tokenless lifetime row. V3 is the minimum lifetime-aware profile; temporary allowances require V4. The current console negotiates metadataV18/statusV5 and needs the independent `lifetime_write` capability; selectors1–15 retain calendar-only capability and16 retains calendar/lifetime. Before/after license guards also protect lifetime removal, conversion and YAML adoption. A flag or metadata row does not grant permission.

## Temporary budget increases

A temporary increase raises an existing USD ceiling until an absolute expiry; it does not add a spendable credit or reset consumption. Configure one optional profile per policy:

```yaml
features:
  usage_analytics: true
  durable_usage: true
  budget_limits: true
  quota_management: true
  temporary_budget_increases: true
quotas:
  policies:
    - id: rollout-allowance
      subject: key
      subject_id: key_actual_id
      budget_usd: "100"
      budget_period: month
      temporary_budget_increase:
        amount_usd: "25"
        expires_at: "2027-01-01T00:00:00Z"
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `quotas.policies[].temporary_budget_increase` | none (no increase) | One object per policy, on a policy with a positive `budget_usd`; `null` in an API update clears it | Declares the increase |
| `quotas.policies[].temporary_budget_increase.amount_usd` | required in the object | A positive exact string with up to six decimal places; base plus increase at most 1,000,000 USD | USD added to the policy's ceiling until the expiry |
| `quotas.policies[].temporary_budget_increase.expires_at` | required in the object | A complete RFC 3339 timestamp with its time zone (`Z` or `±hh:mm`), normalized to UTC | When the increase ends |

Use an actual key ID, approved rates and your intended expiry. The example’s ceiling is125USD per month until that instant, then100USD; it is not25USD to consume once across months. A lifetime policy raises its same permanent ceiling instead. Amounts are exact strings with up to six decimal places. The configured base plus increase must remain within the existing1000000USD policy-ceiling bound. A positive base is required. There is no stacking or future activation schedule.

Expiry is a complete RFC3339 timestamp with an explicit timezone, normalized to UTC; a date alone or a time without a timezone is rejected. Expired profiles may remain as historical configuration. Repeating the same amount/expiry does not move the deadline. In the console, **Budget & TPM** shows base, effective ceiling, expiry and whether the increase was active, expired, staged or disabled at the database observation time. Displayed eligibility is not permission or provider health.

With `temporary_budget_increases` off, the increase is staged/inactive and the **base remains enforced**. Removing an optional allowance cannot weaken the base. Calendar/lifetime feature requirements and every other applicable ceiling still apply. Per-end-user policies raise each covered end user’s individual ceiling, not a shared pool.

### `temporary_budget_increases` flag

| Field | Value |
| --- | --- |
| What it does | Applies a policy's optional `temporary_budget_increase`: an additive USD ceiling until an absolute expiry |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | An unexpired increase raises the policy's effective ceiling; the database clock, read after the counters are locked, decides whether it is still active. Writing one from the console also needs the `temporary_write` capability, and every change is recorded in the temporary history |
| When off | The increase is staged and inactive, and the **base remains enforced**; consumption and holds are unchanged |
| Requires | `budget_limits` (startup refuses `temporary_budget_increases requires budget_limits`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/temporary_budget_increases` when `feature_management` is on |

```yaml
features:
  budget_limits: true
  temporary_budget_increases: true
```

### Expiry, reservations and alerts

The gateway locks the applicable counters, then checks the database clock for the final temporary decision before changing balances. A request that waited beyond expiry uses the base, even if it reached the gateway earlier. Existing reservation window identities keep their original capture; the later temporary decision time is stored separately. No workstation clock authorizes the increase.

Consumption and unknown reservations remain intact when an increase expires, is cleared, edited or disabled. A request already admitted can complete and settle after expiry; it is neither canceled nor replayed. A subject already above its restored base is refused until there is legitimate headroom. For lifetime, waiting does not renew that headroom, so its429 still has no Retry-After.

The reservation captures the original policy and the applied effective ceiling, observation and version/provenance. Settlement, reconciliation and threshold alerts use that capture, not a later edited policy or clock. The existing alert identity remains once per policy/subject/window/threshold; editing an increase does not promise a duplicate threshold notification. All calendar/lifetime views remain views of the same charge.

### Edit, clear and audit

The existing versioned policy API and console edit the same optional object. **Omission in an API update preserves its current value under the quota transaction; explicit `temporary_budget_increase: null` clears it.** This prevents an older client from accidentally erasing a field it does not know.

YAML absence means no declared increase and follows explicit base adoption. To remove the USD budget, explicitly clear an existing increase too. CAS, audit, administrator permission and the independent `temporary_write` capability apply; a metadata row or flag grants no rights.

Temporary changes have a bounded append-only history at `GET /api/v1/admin/quota-policies/temporary-increases/history`, also available in the budget page. It records the policy, before/after temporary context, actor, quota version, real timestamp and request/trace IDs in the same transaction as the mutation.

- A **Declared YAML base** entry describes the adopted base even if a console override masks it.
- An **Effective policy** entry records a managed policy change.

No context recorded never means the entire policy was absent or its balance was zero. History does not invent pre-feature configuration values and remains readable by authorized global quota readers when the operational flag is off.

### Status versions

StatusV4 and metadataV17 describe the temporary profile and effective ceiling. Earlier metadata selectors retain their exact capability shapes. StatusV1–3 keep token fields but hide the USD section of any policy carrying a temporary profile; useV4 for its complete supported quota view. Unknown measurements/status remain unavailable. The general administrative audit and its CSV retain their existing contract; the temporary history is a narrow financial view.

## Cheaper model near the budget

A budget policy can name cheaper model aliases for its last stretch. Once the subject's spend reaches a percentage of the budget, requests for the expensive alias are served by the cheaper one, so a team keeps working instead of hitting the refusal in the middle of a task. The budget itself still refuses at 100%.

- **Where:** `quotas.policies[].budget_fallbacks`, up to five tiers, each a percentage and an alias.
- **Routes:** Chat Completions, Messages, Responses and GenerateContent, streamed or not, native or translated.
- **Subjects:** every budget subject except `model` and `provider`, whose counter the switch would leave.

### How a request is switched

1. Before anything is admitted or reserved, the gateway reads the counter of every budget policy with tiers that applies to the request.
2. The counter is the one the reservation charges: settled requests plus every reservation still open in the window.
3. The tier with the highest percentage reached that lists the requested alias wins. Across several policies, the highest percentage wins.
4. From there on the tier's alias serves the request, exactly as if the client had named it.

Step 4 means the cheaper alias passes every check the client's own choice would: the key's allowed models, the team and organization policy, the plan, feature rights, its rate limit, the [request ceilings](/docs/features/request-ceilings/), guardrails and caches. The reservation then prices the cheaper model, so a large request near the ceiling is not refused for the price of the model it no longer uses.

A threshold is reached at `ceil(budget × percent / 100)`, the rule the [budget alerts](/docs/features/quota-governance/) use. One switch per request: the cheaper alias's own tiers are not applied again.

### `budget_fallbacks` flag

| Field | Value |
| --- | --- |
| What it does | Applies the `budget_fallbacks` tiers of budget policies: from each tier's percentage of the budget, requests of the listed aliases are served by the tier's alias |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | One short PostgreSQL read per Chat Completions, Messages, Responses or GenerateContent request, before the reservation; a request past a tier runs on, is reserved for and is billed at the cheaper alias |
| When off | Tiers stay stored and validated but do nothing: the requested alias serves until the budget refuses at 100% |
| Requires | `budget_limits` (startup refuses `edition flag budget_fallbacks requires budget_limits`) and PostgreSQL; writing tiers from the console or the API also needs `quota_management` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/budget_fallbacks` when `feature_management` is on |

```yaml
features:
  budget_limits: true
  budget_fallbacks: true
quotas:
  policies:
    - id: team-acme
      subject: team
      subject_id: acme
      budget_usd: "500"
      budget_period: month
      budget_fallbacks:
        - at_percent: 80
          model: chat-mini            # from 80%, chat is served by chat-mini
          from: [chat]
        - at_percent: 95
          model: chat-nano            # from 95%, every alias but chat-nano
```

### Tier fields

| Field | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `at_percent` | none (required) | 1 to 99, ascending and unique within the policy | Share of the effective budget (a [temporary increase](#temporary-budget-increases) included) from which the tier applies |
| `model` | none (required) | A configured, enabled alias that is not auto-routed | The alias that serves the request from this tier on |
| `from` | empty: every alias of the four routes except `model` | Up to 32 distinct aliases, `prefix/*` wildcards allowed, never `model` itself | The requested aliases this tier switches; the requested name, the alias it resolves to and the served alias all match |

Set the tiers in YAML, in the console (**Budget & TPM**, policy editor, **Budget fallbacks**, one tier per line such as `80 = chat-mini from chat`) or with `PUT /api/v1/admin/quota-policies/{id}`. The API refuses a tier with a misspelled field, a percentage outside 1 to 99, or an alias the configuration does not serve.

### What the client sees

- `X-Gateway-Fallback: budget:<alias>`, the same header the [semantic fallbacks](/docs/features/routing-strategies/#semantic-fallbacks) use, names the alias that served.
- `X-Gateway-Budget-Fallback: policy=<policy ID>; at_percent=<percent>` names the tier.
- The answer's `model` is the provider's, or the serving alias on a translated route.
- The request log keeps the client's alias as `requested_model` and the serving alias as `model`; the [request event](/docs/features/request-events/) adds `budget_fallback` with the policy, the percentage and both aliases.
- A request refused at 100% keeps both headers: the tier chose the alias, and that alias's reservation was refused.

### When the cheaper alias cannot serve

The request is refused before any provider call, with `422 budget_fallback_unavailable` and `X-Gateway-Fallback-Refused: budget:<reason>`. The message names the policy, the percentage and the alias. Reasons:

| Reason | Cause | Fix |
| --- | --- | --- |
| `model_forbidden` | The key, or the team's plan, may not use the tier's alias | Add the alias to the key's allowed models, or list only aliases this team may use in `from` |
| `model_unavailable` | The alias is unknown, disabled or auto-routed | Point the tier at a served alias |
| `capability_unsupported` | The alias does not serve this route (a chat-only alias for a Messages request) | Give the alias the capability, or narrow `from` to aliases of the same route |
| `system_prompt_unavailable` | The requested alias has a mandatory system prompt the tier's alias lacks | Give both the same `system_prompt` |

A feature right the tier's alias needs and the key lacks answers with its own refusal, as for a model the client named. A context window the cheaper model cannot hold is caught by the [context window check](/docs/features/context-window-check/) at dispatch.

### Requests in flight and concurrency

Open reservations count, so a burst switches before anything settles. Requests that read the counter at the same moment can still all see it below a threshold: a few of them may run on the expensive alias past the threshold. The reservation then bounds them, and the budget refuses at 100% as always.

If the counter cannot be read, the request keeps its alias, a `budget_fallback_unread` warning is logged and the reservation decides. A storage failure there refuses the request, as without tiers.

### Check it

1. Turn on `budget_limits` and `budget_fallbacks`, give a team a small budget with a tier at a low percentage, and approve rates for both aliases.
2. Send requests until the team's spend passes the tier (**Budget & TPM** shows it).
3. Send one more request for the expensive alias with `curl -i`.

You should see `X-Gateway-Fallback: budget:<cheaper alias>` and the cheaper model in the answer. If not:

- no header, and the counter is past the tier: the flag is off, or `from` does not list the alias you asked for;
- `422 budget_fallback_unavailable`: read the reason in the table above;
- `429 quota_exceeded`: the budget itself is spent, which no tier changes.

## Require the end user and tags

An end-user limit only counts the requests that declare an end user (there is no budget per usage tag; [attribution groups](/docs/features/attribution-groups/) budget server-decided groups). A request that leaves `X-Gateway-End-User` out is simply not counted against any end user. To close that gap, a **team**, a **key**, or both can require every inference request to declare an end user and usage tags with given names. A request that lacks one is refused before anything else happens to it.

### How to turn it on

```yaml
features:
  attribution_requirements: true   # off by default; enforces every require block
  end_user_tracking: true          # needed by require.end_user
  usage_analytics: true            # needed by end_user_tracking and usage_tags
  usage_tags: true                 # needed by require.tags
usage_tags:
  allowed_values:
    project: [apollo, gemini]
    cost_center: [cc-100, cc-200]
keys:
  - id: checkout-app
    team: platform
    # ...
    require:
      tags: [project]              # this key's requests must also carry project
team_requirements:
  - team: platform                 # every key of the team, whenever it was issued
    require:
      end_user: true
      tags: [cost_center]
```

`attribution_requirements` is the catalog flag (operator control, default `false`). It switches enforcement for every team and key at once and is changed like any runtime flag. Each `require` block is a per-team or per-key setting under it; both start empty, which requires nothing.

#### `attribution_requirements` flag

| Field | Value |
| --- | --- |
| What it does | Enforces the team and key `require` blocks: an inference request that does not declare `X-Gateway-End-User` or the listed usage tags is refused before any provider call or quota reservation |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Every request under an inference route scope is checked once, before the rate limit, against the union of its key's and team's requirement; a gap answers `400 missing_attribution`. A YAML key of a console team reads that team's stored requirement from PostgreSQL on each request (`503 attribution_unavailable` if the read fails). Positive [managed credential caching](/docs/features/managed-key-cache/) is bypassed |
| When off | No request is checked; stored and YAML `require` blocks are kept and apply again when the flag is turned back on |
| Requires | Nothing at startup. `require.end_user` needs `end_user_tracking`, and `require.tags` needs `usage_tags` with each name in `usage_tags.allowed_values` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/attribution_requirements` when `feature_management` is on |

```yaml
features:
  attribution_requirements: true
```

| Field | Default | What it requires |
| --- | --- | --- |
| `team_requirements[].team` | required | The team the entry binds, a YAML or console team ID; one entry per team, and its `require` block takes the fields below |
| `keys[].require.end_user`, `team_requirements[].require.end_user` | `false` | The `X-Gateway-End-User` header, one value of 1–128 printable characters. Needs `end_user_tracking`. The OpenAI `user` body field does **not** count: the header is what every end-user control reads at admission (the end-user RPM counter reads only the header). |
| `keys[].require.tags`, `team_requirements[].require.tags` | `[]` | Up to 8 unique usage tag names that the request's merged tags must contain: the `X-Gateway-Tags` header plus the team's defaults (`usage_tag_defaults`). Needs `usage_tags`, and each name must be in `usage_tags.allowed_values` when the requirement is written. Only the name is required; the value is checked by the taxonomy as usual. |

### Team and key: the stricter wins

The request must meet the **union** of the key's requirement and its team's:

- an end user is required when the team **or** the key requires one;
- the required tag names are those of the team **plus** those of the key.

A key's block can only add to its team's. A key with `require: {end_user: false}` in a team that requires an end user still has to send one. A team's requirement binds **every** key of the team at its next request, including keys issued before the requirement was set: managed keys read their team's requirement from PostgreSQL in the same query that authenticates them.

A team's requirement comes from two places, and both apply: the `team_requirements` entry that names it (YAML; the only source for teams declared in YAML) and, for teams created in the console, the requirement stored with the team. A YAML key whose `team` is a console team is bound by that team's stored requirement as well; it is read from PostgreSQL on each of its requests, and a read failure answers `503 attribution_unavailable` without calling the provider.

Keep the union within 8 tag names: a request carries at most 8 usage tags, so a key and team that together require more can never be met.

### What the client must send

```http
POST /v1/chat/completions
Authorization: Bearer gw_...
X-Gateway-End-User: customer-4821
X-Gateway-Tags: {"project":"apollo","cost_center":"cc-100"}
```

A request that lacks something answers **400** before any provider call, quota reservation, rate counter, guardrail or routing classifier:

```json
{"error":{"code":"missing_attribution","message":"This request lacks attribution that its policy requires: the X-Gateway-End-User header (required by the team policy); usage tag project (required by the key policy)"}}
```

The message lists every missing item and says whether the **team**, the **key** or **both** policies require it. It names tag names only, never values. With `end_user_tracking` off, the gateway cannot record an end user, so a requirement for one refuses every request and the message says so.

### Where it is checked

- **Every request admitted under an inference route scope** (`route:<capability>` other than `route:models`): chat completions, Responses, Messages, Gemini, embeddings, images, audio, video, rerank, moderations, OCR, decisions, realtime sessions and realtime client secrets, fine-tuning, token counting and the stored-response, conversation and container routes. These are the same requests rate policies count. The check runs once per request, before the rate limit.
- **Semantic fallbacks** are checked like a client request at their destination. They carry the client's `X-Gateway-End-User` and `X-Gateway-Tags`, so a request that met the requirement keeps meeting it. The fallback of one of the gateway's own in-process calls (below) is exempt like the call itself.
- **Batches** are checked when created: a batch line carries no client headers, so it cannot declare an end user and has only the team's default tags. A key whose requirement lines could not meet gets `400 missing_attribution` from `POST /v1/batches`, naming what is missing. Lines run later as the gateway's own work and are not checked one by one; a requirement added after the batch was created does not stop it.
- **Not checked:** the gateway's own in-process calls made for a request that was already admitted (provider guardrails, semantic cache embeddings, routing classifier and embeddings) or with no client present (evaluations, m7 ai). `GET /v1/models`, MCP, agents, files and vector stores are not inference routes.
- **Realtime from a browser:** a browser WebSocket cannot set custom headers, so a key that requires an end user cannot open a realtime session with an ephemeral client secret. Open it from a server that sends the header.

### Console and API

- **Keys:** **Virtual keys → Create key** has the attribution fields; **Attribution** in a managed key's **Manage** menu edits its own requirement. API: `require` on `POST /api/v1/admin/keys`, and `PUT /api/v1/admin/keys/{id}/require` with `{"require": {...}, "version": <require_version>}`. Global administrators edit any key, team administrators the keys of the teams they administer, so a team administrator can clear a key's own requirement; a requirement that team administrators must not relax belongs on the team. YAML keys take `require` from the configuration.
- **Teams:** the **Attribution** action on a console team card (global administrators). API: `PUT /api/v1/admin/teams/{id}/require` with the team's current `version`, which it advances. YAML teams answer `409 yaml_owned`; use `team_requirements`. Team listings show `require` (stored) and `yaml_require` (from `team_requirements`, when present).
- Writing a non-empty requirement while a flag it needs is off, or with a tag outside the taxonomy, answers `400 invalid_require`. Clearing a requirement is always accepted. A stale version answers `409 version_conflict`.

### Validation

Nothing changes until `attribution_requirements` is on and a requirement is set. Configuration validation checks the shape of `require` blocks and `team_requirements` entries (unique valid tag names, at most 8, one entry per team). The flags and the tag taxonomy stay runtime settings, so `attribution_requirements`, `end_user_tracking` and `usage_tags` can always be switched off and the taxonomy edited.

A requirement that the current flags or taxonomy make impossible to meet (for example a tag later removed from `usage_tags.allowed_values`) refuses its requests, and the `missing_attribution` message says why, until the requirement, the flag or the taxonomy is fixed. The admin API refuses to write such a requirement (`400 invalid_require`).

## Approved rates

The budget uses `quotas.rates`, a list of rates that **you approve** for enforcement, separate from the reference prices of [automatic pricing](/docs/features/automatic-pricing/). That way, a change in a public catalog does not change your limit without your review.

- Each rate identifies the provider, the exact upstream model and the connection:

  | Parameter | Default | Allowed values | Effect |
  | --- | --- | --- | --- |
  | `quotas.rates[].provider_id` | required | A configured provider ID: 2–64 lowercase letters, digits, `_` or `-`, starting with a letter; for a [per-call rate](#per-call-rates), an agent's or an MCP server's ID | ID of the configured provider connection the rate prices |
  | `quotas.rates[].model` | required | Up to 256 characters; one rate per provider, model, unit and variant | Exact upstream model ID the provider bills |
  | `quotas.rates[].connection` | required | 64 lowercase hexadecimal characters, as shown in the console | Hash of the provider's protocol, Base URL and API version; a rate stops applying when the connection changes, so a new endpoint needs a new approval |
  | `quotas.rates[].input_usd_per_million`, `quotas.rates[].output_usd_per_million` | required for a token rate | Decimal USD string, up to six decimal places, at most 10,000 | Text input and output prices per million tokens |
  | `quotas.rates[].reasoning` | `false` | `true` or `false` | Marks a model that reasons by default: an OpenAI-compatible chat call to it must carry `max_completion_tokens`, which bounds its reasoning, since `max_tokens` may not |
  | `quotas.rates[].revision` | required | Same form as `provider_id` (for example `rev-1`) | Required identifier of this approval; give it a new value when you approve new prices |
- Text uses `input_usd_per_million` and `output_usd_per_million`. Image, audio and rerank use `unit`, `variant` and `unit_usd`, and so do the [per-call rates](#per-call-rates) of agents, MCP tools, fine-tuning jobs and containers.
- A realtime model adds `audio_input_usd_per_million` and `audio_output_usd_per_million` (both or neither), for the audio tokens its responses report separately. Reservations consider the long-context text rates when the input bound crosses the threshold. Settlement uses the total input count, including audio, to choose the text tier. Above the threshold, any audio usage keeps the reservation held because the long-context tier has no audio prices.
- Prompt caching adds `cache_read_usd_per_million` and `cache_write_usd_per_million`, each optional. When the answer reports tokens read from or written to the provider's prompt cache, they are charged at these prices and the rest of the input at `input_usd_per_million`. Without the matching price, such an answer **keeps its reservation**: cached tokens are never charged as plain input. The write price is the five-minute write; a one-hour write uses `cache_write_1h_usd_per_million`, or keeps the reservation without it. On a TPM-only policy, cached tokens simply count as tokens.
- **Long context** adds a higher tier that providers bill for a whole request whose input crosses a threshold:

  ```yaml
  long_context:
    threshold_tokens: 200000          # input tokens, cache included
    input_usd_per_million: "6"
    output_usd_per_million: "22.5"
    cache_read_usd_per_million: "0.6" # optional, like the base tier's cache prices
  ```

  The tier is absent by default. `threshold_tokens` accepts 1–100,000,000; input and output prices are required when it is present, and the cache prices are optional. A request whose input exceeds the threshold settles input, output and cache at these prices. A reservation whose input estimate exceeds the threshold is priced at the highest prices of both tiers, since the answer may fall on either side.
- **The model's maximum output** is optional: `max_output_tokens` on a text rate (1–10,000,000) is the most output tokens the model writes in one answer, as its provider documents it. A request that asks for more is refused with `output_limit` before the call, instead of earning the provider's refusal after it, which would leave the reservation held. Without it, only `quotas.settings.max_output_tokens` bounds the limit. The gateway does not read this number from a model catalogue: catalogues are advisory and may be absent, and a rate is what you approved.
- **Images** need `image_input_tokens`: your ceiling of input tokens one image can bill on this model, taken from the provider's pricing rules (for example the largest tile count of the model's own tiling), and optionally `max_images` per request.

  | Rate key | Default | Bounds | Meaning |
  | --- | --- | --- | --- |
  | `image_input_tokens` | 0 (images are not approved) | 1–1,000,000 | Ceiling of input tokens one image can bill |
  | `max_images` | 0 (no additional per-rate cap) | 1–1,000 | Images per request; never bypasses the profile's 1,000-image bound or request-size limits |
  | `image_urls` | — | `true` | Your statement that the ceiling bounds whatever an image URL bills, on a connection whose provider does not document it |

  Each image is reserved at the larger of that ceiling and the tokens the provider documents for the image's size, read from its PNG, JPEG, GIF or WebP header (see [image sizes](/docs/features/quota-protocols/#image-sizes)), and settled from the prompt tokens the provider reports.

  Image URLs are accepted where the provider documents that it bills a URL as an image only (the OpenAI API, Claude Messages on the Anthropic API), reserved at its documented maximum per image; on any other connection they need `image_urls: true`.

  Without the ceiling, a request with images is refused with `422 quota_profile_unsupported` (reason `image_ceiling_not_approved_or_exceeded`), under a budget or a token ceiling alike: nothing else bounds what an image bills.
- **`image_floor: ceiling`** (with `image_input_tokens`) reserves each image at your ceiling alone, overriding the provider's documented tokens for its size: for a model whose provider changed its rule before the gateway's table follows. Without it, each image takes the larger of the two.
- **Service tiers** add `service_tiers` (`priority`, `flex`, `batch`), each with `input_usd_per_million`, `output_usd_per_million` and the optional cache prices. A chat or Responses request that asks for a tier reserves at the higher of the tier's and the standard prices and is refused (`service_tier_not_approved`) when the rate does not approve it; a request without `service_tier` reserves at the highest approved tier, `default` at the standard prices alone. Settlement uses the tier the provider reports; a tier without approved prices keeps the reservation. See [service-tier pricing](/docs/features/service-tier-pricing/).
- `response_models` accepts up to eight additional IDs that the provider may return in the response (for example, the dated snapshot of an alias). No wildcards.
- `revision` is an identifier such as `rev-1`. Changing the target invalidates the approval; a new rate needs a new `revision`.

## Per-call rates

Four kinds of call spend money that no token count measures: a call to an [A2A](/docs/features/a2a-agents/) or [AG-UI](/docs/features/ag-ui-agents/) agent, an [MCP tool call](/docs/features/mcp-execution/), a [fine-tuning job](/docs/features/fine-tuning/) and a [container](/docs/features/containers/). Under a budget, each one is priced per call at a rate you approve in `quotas.rates`, reserved before the upstream is called and settled once after. This is part of `budget_limits`; there is no flag of its own.

### The four units

| `unit` | The call | `provider_id` | `model` | `variant` | `connection` |
| --- | --- | --- | --- | --- | --- |
| `agent_call` | An A2A message (`message/send`, `message/stream`, `SendMessage`, `SendStreamingMessage`) or an AG-UI run | The agent's ID | `agent` | The agent's protocol: `a2a` or `ag_ui` | The agent's fingerprint |
| `tool_call` | An MCP `tools/call`, through every entry point: the REST route, the [MCP ingress](/docs/features/mcp-ingress/), [composition](/docs/features/mcp-composition/) and [code mode](/docs/features/mcp-code-mode/) | The MCP server's ID | The tool's name | `mcp` | The server's fingerprint |
| `fine_tuning_job` | `POST /v1/fine_tuning/jobs` | The provider connection's ID (OpenAI) | The job's upstream base model (the alias's target model) | The method: `supervised` (when the request names none), `dpo` or `reinforcement` | The provider connection's fingerprint |
| `container` | `POST /v1/containers` | The provider connection's ID (OpenAI) | `container` | The memory limit: `1g` (when the request names none), `4g`, `16g` or `64g` | The provider connection's fingerprint |

`unit_usd` is the price of one call: a decimal USD string with up to six decimal places, from `0` to `10000`. A call reserves exactly that amount and settles one call, or a known zero (below). The configuration refuses a per-call rate with another `model` or `variant` than the table allows, or with any token price.

### Approve a rate

1. Read the fingerprint. The console's **Quotas** page lists it under **Connection fingerprints for explicit rate approval**, and `GET /api/admin/quota-policies` returns it in `connections`: an agent's entry carries `unit: agent_call`, an MCP server's `unit: tool_call`, a provider's no `unit`. An agent's fingerprint covers its protocol and URL; a server's covers its kind (`mcp` or `openapi`) and endpoint. Moving either to another endpoint voids its rates, as for a provider.
2. Add the rate in YAML, in the console's rates editor or with `PUT /api/admin/quota-rates`:

   ```yaml
   quotas:
     rates:
       - provider_id: research-agent       # an agent's ID
         model: agent
         unit: agent_call
         variant: a2a
         unit_usd: "0.05"
         connection: 5d0c…                  # from the connections list
         revision: agent-v1
       - provider_id: github               # an MCP server's ID
         model: create_issue                # the tool's name
         unit: tool_call
         variant: mcp
         unit_usd: "0"                      # declared free
         connection: 9a41…
         revision: tools-v1
       - provider_id: openai
         model: container
         unit: container
         variant: 1g
         unit_usd: "0.03"
         connection: 7be2…
         revision: container-1g
   ```

3. Check it: a call under the budget answers with an `X-Gateway-Quota-Reservation` header, and the reservation appears in the quota ledger with its unit.

The API accepts an `agent_call` rate only for an existing agent of that protocol, a `tool_call` rate only for a trusted server that grants that tool or a tool the gateway's own server `m7gtw` serves, and `fine_tuning_job` and `container` rates only on an OpenAI connection, each at its current fingerprint. An approval is stored by provider, model and revision, so the rates of one model that differ only in variant (the container's memory limits) each need their own `revision`.

An ID the `provider_id` form cannot hold cannot be priced: an agent ID that starts with a digit or has one character, an MCP server ID with capitals or dots. Under a budget, calls to it answer 422; rename the agent or server to price it.

### When a call is reserved, settled or held

| What happened | The reservation |
| --- | --- |
| A budget applies and the rate exists | Reserved before anything is sent to the agent, server or provider |
| The budget is spent | `429 quota_exceeded`, with `X-Gateway-Quota-Policy`; nothing is sent |
| The rate alone is larger than the budget's whole limit | On the caller's own ceiling, `422 quota_request_exceeds_limit`, with `X-Gateway-Quota-Policy` and no `Retry-After`: no window admits the call unless the policy's limit is raised (a temporary increase included) or the rate changes; nothing is sent. On another subject's ceiling, the `429 quota_exceeded` of a full window ([why](#over-the-whole-limit)). On the MCP endpoint, a JSON-RPC refusal (`-32001`) whose `data` holds `code: quota_request_exceeds_limit` and `http_status: 422` |
| A budget applies and no rate prices the call | `422 quota_profile_unsupported`; nothing is sent |
| Nothing was sent (a fine-tuning file copy failed, an MCP server could not be initialized, the tool's arguments failed validation) | Released |
| The upstream answered with success and the answer was received whole | Settled at one call |
| The upstream refused before any work: a client error other than 408, or 503 or 529 | Settled at a known zero |
| No answer, a timeout, a server error, an answer cut short, a redirect | Held as `unknown` at the reserved amount |

A stream (an A2A `message/stream`, an AG-UI run) is billed once the agent accepts the call with its headers, since the agent works from then on. Only its end proves it: a stream that completes settles one call, and one that breaks, on either side, is held as unknown.

An MCP tool result is the server's answer to a call it ran, so a result the tool marks as an error (`isError`) settles one call. A server that refuses the gateway's credential (401 or 403) is a known zero; any other failure of an MCP server, a 503 or a JSON-RPC error included, is held as unknown, since the MCP transport does not tell a refusal from a failure. For a generated API tool, the API's HTTP status decides, as above.

An unknown reservation stays held until an audited [manual release](/docs/features/quota-finance/) or a reconciliation: an unknown cost is never zero. A settlement repeated with the same outcome changes nothing; a different one is refused.

### What the reservation counts

The call counts in every budget that applies to the key: its key, team, organization, user, end user, customer and attribution group, and the global budget. It also counts in the provider-scoped budget of its `provider_id`; an agent or MCP server whose ID equals a provider's shares that provider's scope, so give agents and servers IDs no provider uses.

Token ceilings (TPM, TPD) do not apply: a call has no tokens. A policy over a model sees the request's model: `agent:<id>` for an agent, the alias for a fine-tuning job or a container created with one, `mcp:<server>/<tool>` for a tool, `container` for a container created without an alias.

The tools of the gateway's own MCP server ([Management MCP](/docs/features/management-mcp/), [Artifacts](/docs/features/artifacts/)) are priced like any server's: `provider_id: m7gtw`, the tool's name as `model`, and the fingerprint the connections list gives for `m7gtw` (protocol `gateway`), listed while `management_mcp` or `artifacts` is on. Under a budget, each of its tools a budgeted key calls needs a rate, as any server's does.

Listing an agent's card, reading or cancelling a task, and listing MCP tools are not priced: they are discovery and control, and no agent or server bills them.

### Unpriced calls are refused, not free

A budget that applies to a call with no approved rate refuses it, as it refuses an inference request without one. Some gateways treat an agent or tool call with no configured price as free; this gateway does not, because an unknown cost is not zero, and a call it cannot price could spend the budget unseen. To declare a call free, approve a rate with `unit_usd: "0"`: it is reserved and settled as a known zero.

### Upgrade note

Before this release, agent calls, MCP tool calls, fine-tuning jobs and containers did not count in any budget. Now, a key under a budget policy needs an approved per-call rate for each agent, tool, fine-tuning base model and container memory limit it uses, or those calls answer `422 quota_profile_unsupported`. Before upgrading, list the agents, tools and models your budgeted keys call, and approve a rate for each, `unit_usd: "0"` for those that cost nothing.

## Global and provider budgets

Two flags add two monetary subjects: [`global_budget_limits`](#global_budget_limits-flag) turns on the `global` subject, one monetary ceiling shared by the whole installation, and [`provider_budget_limits`](#provider_budget_limits-flag) turns on the `provider` subject, a monetary ceiling on one exact provider connection. Both default to `false` and require `budget_limits`.

A global ceiling covers supported protected inference across every replica sharing this gateway database. A provider ceiling covers one configured provider **connection ID** across its models, keys and teams. It does not group all connections using the same vendor or protocol. Both are monetary policies; they do not add TPM/TPD limits or grant model access.

```yaml
features:
  budget_limits: true
  global_budget_limits: true       # default false; requires budget_limits
  provider_budget_limits: true     # default false; requires budget_limits
quotas:
  policies:
    - id: installation-month
      subject: global
      subject_id: gateway           # exact fixed ID; not a hostname or replica ID
      budget_usd: "1000"
      budget_period: month
    - id: openai-connection-month
      subject: provider
      subject_id: openai            # an exact existing providers[].id
      budget_usd: "500"
      budget_period: month
```

The example assumes an existing `providers[].id: openai` and the normal usage/storage prerequisites above. The provider ID follows the existing financial identifier profile: 2–64 lowercase ASCII letters/digits/underscore/hyphen, starting with a letter, and must exist in the reviewed provider catalog.

Both new subjects require positive USD up to 1000000, an existing supported budget period, and zero/absent `tpm` and `tpd`. They support the same optional temporary increase, soft-budget alerts and exact approved rates. A call must satisfy **every** matching global, selected-provider and existing owner/model ceiling in the same reservation transaction. The counter views are not separate bills.

With an applicable global/provider ceiling configured but its corresponding flag off, protected inference fails closed with503. Staging and authorized recovery reads still work. This differs from turning off a temporary allowance, which restores the valid base ceiling. Calendar/lifetime flag requirements still apply. Editing, disabling, reverting or recreating a policy never resets its shared balance or releases an unknown hold.

### `global_budget_limits` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the `global` subject: one USD ceiling shared by the whole installation, with the fixed `subject_id: gateway` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A `global` policy covers supported protected inference across every replica sharing this gateway database; its counter rows serialize that shared boundary across replicas. Writing one from the console also needs the `global_write` capability |
| When off | A `global` policy can still be staged; while `budget_limits` is on and it applies, protected inference fails closed with `503 quota_unavailable` ("Applicable monetary scope is disabled") |
| Requires | `budget_limits` (startup refuses `global_budget_limits requires budget_limits`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/global_budget_limits` when `feature_management` is on |

```yaml
features:
  budget_limits: true
  global_budget_limits: true
```

### `provider_budget_limits` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the `provider` subject: a USD ceiling on one exact provider connection (`subject_id` is an existing `providers[].id`) across its models, keys and teams |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A `provider` policy is charged by every protected call whose selected upstream connection is that provider; removing a provider a policy references is refused. Writing one from the console also needs the `provider_write` capability |
| When off | A `provider` policy can still be staged; while `budget_limits` is on and it applies, protected inference fails closed with `503 quota_unavailable` ("Applicable monetary scope is disabled") |
| Requires | `budget_limits` (startup refuses `provider_budget_limits requires budget_limits`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/provider_budget_limits` when `feature_management` is on |

```yaml
features:
  budget_limits: true
  provider_budget_limits: true
```

### Provider identity and supported traffic

The provider is the actual selected upstream connection, captured in the reservation. Credential-pool entries are not separate providers. Historical captures settle against their original connection and approved rate even if that provider has since been removed after its policy was cleared.

The existing supported protected native, translated, media/transcription and realtime paths share this reservation boundary; async operations retain their hold until terminal proof. A routing profile without a proven selected provider cannot skip a configured provider ceiling: candidate IDs may detect applicable protection and trigger the existing unsupported-profile refusal **before sending**, but never select the first target or invent its cost.

This change does not enable new retry/fallback financial profiles. Existing operator guardrail/moderation exemptions and traffic without an approved monetary profile are not silently priced. The global view covers protected gateway inference, not every HTTP/MCP/tool expense or a complete provider invoice.

### Management and compatibility

The existing quota API and **Budget & TPM** editor use these same policies. The console fixes the global ID to `gateway` and selects a provider from its reviewed configuration. Provider references, including disabled policies, are checked against effective configuration under the existing control/quota version fence. Removing an in-use provider is refused; reverting a console provider to a YAML provider of the same ID keeps the reference valid. Startup or refresh cannot publish an orphaned configuration; a failed refresh preserves the last valid snapshot.

Current console metadata isV18 with separate `global_write`/`provider_write` capabilities; earlier selectors retain their exact shapes. StatusV5 reports both operational flags and the global and provider monetary subjects. V1–4 omit unfamiliar global/provider rows, while preserving their existing old-subject profiles. History keeps its source/known-context distinctions; it does not create records for a time before the feature existed. Flags, commercial classification and permissions remain separate.

### Coverage and contention

Global counter rows serialize the shared financial boundary across replicas. This is an explicit correctness/throughput tradeoff; existing pool/admission controls still apply. Historical coverage is retained **protected** accounting, not a reconstruction of all provider charges.

## Quota settings

Bounds on protected requests and on the overrun alert, with defaults, set under `quotas.settings` in the YAML and replaceable from the console (**Budget & TPM → Quota settings**) or the API; a zero or omitted field takes its default, and a revert returns to the YAML.

Read effective values and `settings_source` with `GET /api/v1/admin/quota-policies`; replace or revert them with `PUT` or `DELETE /api/v1/admin/quota-settings`, using the current `version` and `base_fingerprint`. Writes require an authorized administrative session and `quota_management`, use CSRF protection and version checks, and are audited. They are not part of the approval fingerprint, so a YAML change needs no adoption.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `quotas.settings.max_input_tokens` | 2,000,000 | 1-100,000,000 | Most input tokens one reservation may estimate, images included (`input_limit`) |
| `quotas.settings.max_output_tokens` | 1,000,000 | 1-10,000,000 | Most output tokens one reservation may hold. A request reserves the output limit it asks for; one that asks for more is refused (`output_limit`). A rate's `max_output_tokens` declares a lower maximum for its model |
| `quotas.settings.max_items` | 1,024 | 1-100,000 | Most messages, contents or input items in one request (`item_limit`) |
| `quotas.settings.max_tools` | 128 | 1-4,096 | Most function tools, or Gemini function declarations (`tool_limit`) |
| `quotas.settings.max_content_parts` | 128 | 1-4,096 | Most parts or blocks in one message (`content_part_limit`) |
| `quotas.settings.overrun_alert_tolerance_percent` | 0 | 0-1,000 | The `quota_reservation_overrun` alert fires only above this share of the reservation, in tokens or USD; the ledger records every overrun |
| `quotas.settings.overrun_alert_dedupe_seconds` | 0 | 0-86,400 | 0 raises one alert per reservation; a window folds only the same model and identical billed-policy subject set. Once any channel queues an event, or its metadata list fills, later overruns start another event |

A request over a limit gets `422 quota_profile_unsupported` with the reason in parentheses, before any provider call. Each reservation keeps the alert settings it was taken under.

A folded event records `count` and `reservation_ids`. Its reserved/measured amounts and `request_id` describe the latest included reservation, not a sum for the group; use the ledger for financial totals. Folding keys include every billed policy subject (such as team, key, user, project, organization or end user), independent of counter dimension. Queuing and folding serialize on the event row, so a channel never receives details that can later change. Delivery retries may repeat a notification; receivers should honor its [idempotency key](/docs/features/alerting/#how-delivery-works).

## How the reservation works

1. The key is authorized (route, model, access policy).
2. The gateway estimates the maximum the call can consume and **reserves** that amount in every applicable policy, in a single transaction: it reserves in all of them or in none.
   - Input: `payload bytes + tool and output schemas once more + 1024 × (messages, tools and tool calls) + 4096`, plus each image at the larger of the rate's `image_input_tokens` and the provider's documented tokens for it, up to the `max_input_tokens` [quota setting](#quota-settings) (2,000,000 by default). Why each term:
     - byte-level tokenizers emit at least one byte per token, so the bytes bound the text;
     - schemas count twice because chat templates re-serialize them;
     - 1024 per item covers each message's template;
     - 4096 covers a provider's fixed preamble, such as the system prompt it adds when tools are present.
   - Output: the request's `max_tokens` (or `max_completion_tokens`), required, reserved as the request asks for it: its worst case.
     - There is no fixed cap: a limit above `quotas.settings.max_output_tokens` (1,000,000 by default), or above the `max_output_tokens` its approved rate declares for the model, is refused with `output_limit` before the call.
     - A coding agent that asks for 128,000 output tokens on every call therefore reserves 128,000 at the output price; give the budget room for it, or lower the limit with the target's [`max_output_tokens`](/docs/features/request-parameter-policy/).
     - Where `max_tokens` may not bound reasoning, a call that asks for reasoning must use `max_completion_tokens` (see [protected profiles](/docs/features/quota-protocols/#agents-what-the-chat-profile-accepts)); a rate with `reasoning: true` requires it on every OpenAI-compatible chat call.
   - With input guardrails on, the estimate uses the request as they rewrote it.
   - Money: input at the highest input-side price the rate approves (a cache write usually costs more than plain input), output at the output price, so no mix of categories the answer can report costs more than the reservation.
3. Only after the reservation is confirmed does the call go to the provider.
4. With a complete and valid response, the reservation is swapped for the real usage reported by the provider: a smaller difference goes back to the balance; a larger one is debited in full. The response is complete once the provider's answer has ended, even if the client disconnects right after.
   - When the gateway translates the provider's answer (Bedrock, Anthropic, Gemini or Cohere behind the chat route, or any translated route), the measurement is the provider's own native usage, read by the adapter before translation; see [protected profiles](/docs/features/quota-protocols/#translated-providers).
5. If the call never went out, the reservation is released. If it went out and something went wrong (timeout, cancellation before the answer ended, truncated response, missing counters), **the reservation stays**, because the provider may have charged for it.
   - A stream whose client disconnects is such a cancellation; with [`stream_settle_on_disconnect`](/docs/features/stream-usage/#when-the-client-disconnects) the gateway reads the provider's answer to its end instead and settles the measured amount.
   - A reservation that can never be reconciled is given back only by an administrator's [audited manual release](/docs/features/quota-finance/#releasing-an-unknown-reservation-by-hand).

Practical consequences:
- The sum of reservations never exceeds the limit. Real usage can, if the provider reports more than the estimate; the excess is debited in full, shows as `overrun_tokens` in the ledger and the proof, and raises the `quota_reservation_overrun` [alert](/docs/features/alerting/) event, written with the settlement so none is lost.
- `X-Request-Id` can repeat; each request has its own internal ID in the ledger.
- A crash neither releases reservations nor repeats calls to the provider.
- A reservation uses the rates and windows in force when it was made; editing the policy afterwards does not rewrite the past or reset consumption.
- Switching a protected policy between supported calendar periods reuses the consumption already recorded in that calendar, including outstanding holds. See [calendar budgets](#calendar-budgets).
- Each replica prunes, once an hour, the counters of windows that ended more than an hour earlier, in small batches that never wait on admission or on another replica. A window still referenced by an open reservation (reserved or unknown) is kept until that reservation settles or is reconciled. Without the pruning, every end user an application declares would leave one row per window forever.

With no policy applicable to a key, nothing changes for it. With a policy, a call that the gateway cannot measure safely is **rejected before sending**, not let through without control.

**One exemption: the moderation guardrail's check.** A [moderation guardrail](/docs/features/guardrails/#moderation-model) sends the request's text to a moderations alias through the gateway, as the caller. Moderation has no quota profile, so that call would be refused (`422 quota_profile_unsupported`) under every policy that applies to the caller and the guardrail would fail every request. The check is the gateway's own call, made because the operator configured it, so it is exempt from this admission:

- no reservation, no `422`, and nothing counted against any budget, TPM or TPD, whichever subject the policy names (key, team, user, project, organization, end user, or the moderation alias);
- the guarded request itself is reserved, settled and refused over the limit as usual. Input guardrails run before that reservation, which is estimated from the request as they rewrote it. A precheck keeps a provider that bills moderation from being charged for a check of a request already bound to be refused (see [the precheck](#the-precheck-before-a-moderation-check) below);
- a policy whose subject is the moderation alias refuses every direct call to it (`422`) and never applies to guardrail checks;
- the check still appears in the request log and the usage ledger under the caller's key and team, with the request ID `<request_id>.guardrail` (`.guardrail-output` on the answer) and tokens and cost unknown. A provider that bills moderation charges the connection's account; that cost is outside the budget and visible only on the provider's bill;
- it is not counted toward the caller's [RPM](/docs/features/access-control/#request-limits-rpm) either; the guarded request is, once.

Only that in-process call is exempt. A client calling `/v1/moderations` directly under an applicable policy still gets `422 quota_profile_unsupported`, and no header or body field can claim the exemption; the gateway's other in-process calls (semantic fallbacks, routing embeddings, evaluations, batch lines) go through this admission like a client request.

### The precheck before a moderation check

Right before the first moderation check, and without reserving anything, the gateway asks whether this admission is certain to refuse the request whatever the guardrails do to its text. It is certain when either holds:

- what settled requests already spent on an applicable calendar budget or TPD counter leaves no room for the smallest reservation the request could take (its output limit plus the fixed 4,096-token input allowance, with its images and shape);
- a ceiling is below that reservation by itself.

Then the request answers `429 quota_exceeded` for that policy, with the `Retry-After`, `X-Gateway-Quota-Policy` and `X-Gateway-Quota-Dimension` this admission uses, and neither the moderation provider nor the model's provider is called.

The precheck applies the admission's own comparison to that lower bound and counts only what cannot free first: not the reservations of requests in flight, not a TPM minute, and not a calendar window that ends within the time the checks and the admission can take (7 seconds per provider check, plus 5). So it never refuses a request the admission would admit, short of an operator action in those seconds.

Anything less than certain runs the check and leaves the answer to the admission, which then refuses after the moderation call; the [guardrail page](/docs/features/guardrails/#moderation-model) has the details. Less than certain means:

- room smaller than this request's estimate;
- room held only by requests in flight;
- a profile refusal;
- storage trouble;
- a quota store other than PostgreSQL.

## Background responses

A Responses request with `background: true` answers at once, before the model has produced anything, so its reservation cannot be settled with that answer. Without the flag, a budget or TPM policy refuses it with `422 quota_profile_unsupported` (`unsupported_parameter`). With the operator flag [`quota_background_responses`](/docs/features/quota-protocols/#quota_background_responses-flag) (off by default; requires `responses_lifecycle` and `budget_limits` or `tpm_limits`, and the PostgreSQL store):

- **At create** the request is reserved like any other Responses call (same estimate, same `429 quota_exceeded` when a limit is reached, before the provider is called). `stream` must be `false` and `store` must not be `false`. The reservation stays open, bound to the provider's response in a durable row.
- **When it ends** the reservation settles from the provider's own response object, the first time any replica sees it terminal:
  - a client `GET /v1/responses/{id}` or `POST /v1/responses/{id}/cancel` (the object is read before it is returned);
  - or the background worker, which asks the provider every `charge_accounting.background_poll_seconds` (default 30, 5–3600) about the responses still open.
- **What it settles to:**

| The provider shows | The reservation |
| --- | --- |
| `completed` or `incomplete` with usage the approved rate prices | Settled at the exact usage |
| `cancelled` or `failed` with no output and no usage, never seen `in_progress` | Released |
| `cancelled` or `failed` with no output and no usage after it was seen `in_progress` (it may have billed its prefill) | Held as unknown |
| `cancelled` or `failed` with usage | Settled at that usage |
| Anything else terminal (a hosted tool, another model, an unpriced category) | Held as unknown, for [reconciliation](/docs/features/durable-usage/) |
| Nothing terminal within `charge_accounting.background_max_age_seconds` (default 86400, 600–604800) | Held as unknown; the worker stops asking |

- **Once only:** the store decides the first terminal observation and ignores the rest, so a repeated `GET`, the worker and another replica never charge twice. A replica restart loses nothing: the row and the reservation are in PostgreSQL, and any replica settles them.
- **Delete:** `DELETE /v1/responses/{id}` on a response whose reservation is still open answers `409 background_response_pending`; cancel it or wait until it ends. When the tracking state cannot be read, it answers `503 background_state_unavailable` instead of deleting.
- **Workers:** each pass leases the responses it polls; a replica only gives back its own lease. A row that keeps failing never blocks the expiry of the others. Ended rows are removed 31 days after they end.
- **Overrun:** a settlement above the reservation's tokens is logged as `quota_reservation_overrun` (`source: background_response`) and debited in full.
- **Connection:** the response is only asked about on the provider connection it was created on. If that connection changes or disappears, the reservation waits, then expires as unknown.
- **Receipts:** with `single_charge_settlement`, the create's receipt is not linked to the reservation (it settles later, from the terminal response, not with the receipt).
- **Console:** **Logs → Delivery receipts → Background responses** shows the poll interval, the maximum age and how many background responses are open, settled, released, held or expired (`background_responses` in `GET /api/v1/admin/durable-usage`).
- **Turning it off** stops the polling and the settlement on `GET`; open reservations stay held, and the worker still holds those past their maximum age as unknown, so none stays open forever.

The two worker settings are set under `charge_accounting` in the YAML; a zero or omitted value takes the default:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `charge_accounting.background_poll_seconds` | 30 | 5–3600 | How often the background worker asks the provider about a background response whose reservation is still open |
| `charge_accounting.background_max_age_seconds` | 86400 | 600–604800 | How long a background response is tracked; past it, one never seen terminal is held as unknown and the worker stops asking |

```yaml
charge_accounting:
  background_poll_seconds: 30
  background_max_age_seconds: 86400
```

## Tools that name a model

A request whose provider tool makes the provider call a second model is reserved for every model it reaches, each at its own approved rate, and settled with each part the answer reports. Two tools do this: the Anthropic advisor (`advisor_20260301`, on `/v1/messages`) and the Responses `image_generation` tool (on `/v1/responses`). The [capabilities page](/docs/features/capabilities/#tools-that-name-a-model) says how the tool's model is authorized.

### What the request must carry

| Tool | Required under a budget or TPM | Refusal without it |
| --- | --- | --- |
| Advisor | `max_uses` from 1 to 10 on the tool | `422 quota_profile_unsupported`, reason `tool_model_calls_required` |
| Advisor | `max_tokens` (at least 1,024) on the tool, or a `max_output_tokens` on the advisor model's [approved rate](#approved-rates) | reason `advisor_max_tokens_required` |
| `image_generation` | `max_tool_calls` from 1 to 10 at the top level | reason `tool_model_calls_required` |
| Both | an approved rate for the tool's model on the same connection | reason `tool_model_rate_required` (budget); `image_ceiling_not_approved_or_exceeded` for images |

The provider's own default for both caps is unlimited, which no reservation can bound. The advisor accepts `caching` (its own prompt cache); the image tool accepts `size`, `quality`, `output_format` (`png`, `jpeg` or `webp`), `output_compression`, `background`, `moderation`, `input_fidelity` and up to 3 `partial_images`. `tool_choice: {"type": "image_generation"}` is accepted when the tool is declared.

### The worst case it reserves

Let `I` be the request's input estimate (above), `O` its output limit, `N` the tool's call cap, `A` the advisor's `max_tokens` (or its model's approved `max_output_tokens`) and `P` = 4,096 tokens for the tool's own system prompt, which the provider adds and the request does not show (measured on 2026-11-29: about 1,000 tokens for the executor and 1,600 for the advisor).

1. Any one prompt in the request is at most `C = I + P + (N + 1) × O + N × A`.
2. The request's own model runs up to `N + 1` iterations, each reading at most `C` and writing at most `O`. The first is the reservation's own input and output; the rest are an `executor` part at the same rate.
3. Each advisor call reads at most `C` and writes at most `A`, at the advisor model's rate.
4. Each image call reads at most `C` of text plus every image the request carries or an earlier call made (each at the image rate's `image_input_tokens`), and makes one image at its `image_output_tokens` ceiling, plus 100 output tokens per partial image. The request's model may read each generated image back, at its own rate's `image_input_tokens`.

Each part is priced at the highest prices its rate approves, as the main reservation is. Example, measured on 2026-11-29 with Claude Haiku 5.5 as executor and advisor (US$0.10 and US$0.50 per million), `max_tokens` 400, `max_uses` 1 and an advisor `max_tokens` of 1,024: the reservation held 39,162 tokens and US$0.0083796; the answer settled at US$0.0006311.

### How it settles

- **Advisor:** the top-level `usage` counts the executor alone; each `advisor_message` iteration of `usage.iterations` is the advisor's, with its own `model`. Each iteration is read with the same parser as the top-level usage: cache reads, cache writes split by time to live (`cache_creation`) and thinking tokens inside `output_tokens`. A stream carries the list on its final `message_delta`. An iteration type other than `message` and `advisor_message` proves no cost.
- **Image tool:** the response's `usage` is its own model's; `tool_usage.image_gen` is the image model's, with text and image tokens apart, priced at the image rate's text and image prices. The image model is the one the response's `tools` echo names.
- The budget is settled with the sum of the parts, and TPM and TPD with the sum of their tokens. A measured part that no captured rate of its kind prices (another model, or a cache category its rate has no price for) leaves the reservation `unknown`, never charged at zero.
- The [ledger](#console-and-api) lists the models a reservation also holds in `part_rates` (`executor`, `advisor` or `image_generation`, with the provider and model, without the prices).

Not covered: an assistant turn in the history that holds earlier advisor blocks (`server_tool_use`, `advisor_tool_result`) still leaves the profile (`text_messages_only`), as does any other server tool.

## Realtime

A [realtime](/docs/features/realtime/) session is not reserved as a whole: **each response inside it** is reserved, settled and, when its outcome is unknown, held, like an HTTP request.

- The connection checks only that quota storage answers (`503 quota_unavailable` otherwise) and, under a budget, that the model's approved rate has `audio_input_usd_per_million` and `audio_output_usd_per_million` (`422 quota_profile_unsupported` otherwise).
- Each `response.create` (or each `response.created` the provider starts by itself) is reserved with the estimate described in [realtime](/docs/features/realtime/#the-reservation), priced at the higher of the text and audio prices. A refusal drops the request (or cancels the provider's response) and sends the client an `error` event with `budget_exceeded`, `tpm_exceeded` or `tpd_exceeded` and `retry_after`; the session stays open.
- A response whose reservation alone is larger than the whole limit of the caller's own ceiling gets `quota_request_exceeds_limit` with no `retry_after`, since waiting cannot admit it; over another subject's limit it gets the ordinary code and `retry_after`.
- `response.done` settles it: TPM with the token totals, the budget with text and audio tokens each at its own approved price. Cached input is charged at the full price.
- A response cut by the end of the session keeps its reservation, like an HTTP answer cut mid-stream.

## Responses

| Situation | Response |
| --- | --- |
| Limit exceeded | `429 quota_exceeded`, with `Retry-After`, `X-Gateway-Quota-Policy` and `X-Gateway-Quota-Dimension`; the message names the policy and when it resets and, for the caller's own ceiling (its key, team, user, end user or a per-child counter), the exact limit: `Budget limit exceeded: policy tiny-budget allows US$0.000008 per UTC calendar day; it resets at 2026-11-24T00:00:00Z` (`Token limit exceeded: policy tpm allows 1000 tokens per minute; …`; a lifetime budget says it never resets). A global, provider, model, organization or customer ceiling is the operator's financial inventory: its refusal names the policy and the reset only (`Budget limit exceeded: policy global-monthly; it resets at …`). With [`span_store`](/docs/features/traces/) the request span has a `quota_refused` event with the same policy, dimension, reset, `reason` (`quota_exceeded`, or `quota_request_exceeds_limit` for the row below) and, under the same rule, limit; `gateway_quota_refusals_total{dimension,reason}` counts both ([metrics](/docs/features/observability/#metrics-prometheus)) |
| Request larger than the whole limit of the caller's own ceiling | `422 quota_request_exceeds_limit`, with `X-Gateway-Quota-Policy` and `X-Gateway-Quota-Dimension` and **no `Retry-After`**, before the provider (or a moderation guardrail) is called. The request's own reservation, its input estimate plus its output limit, is larger than the whole limit of a policy on its key, team, user, end user or a per-child counter, in that dimension (tokens per minute or per day, a budget), so no window admits it at that limit and the OpenAI and Anthropic SDKs, which retry `429`, do not retry it. The message names the policy, the limit and the reservation: `Request exceeds the token limit: policy tpm allows 1000 tokens per minute, and this request reserves at least 4096 tokens for its input estimate plus its output limit, so no window can admit it unless the policy's limit is raised; lower max_tokens (or max_output_tokens), or use a model whose target sets a smaller max_output_tokens`. A budget's message adds that a temporary increase can raise the limit. Lower the request's output limit, or the target's `max_output_tokens` when the request sets none |
| Request larger than the whole limit of another ceiling | The `429 quota_exceeded` of a full window, with its `Retry-After` and the same message, never the `422` ([why](#over-the-whole-limit)) |
| Profile or rate without coverage | `422 quota_profile_unsupported`, before sending to the provider |
| Database unavailable or configuration base diverged | `503` |
| Realtime response over a limit | An `error` event inside the session (`budget_exceeded`, `tpm_exceeded`, `tpd_exceeded`, or `quota_request_exceeds_limit` with no `retry_after` when the response's reservation alone is larger than the whole limit of the caller's own ceiling), not an HTTP status |

### Over the whole limit

Only the caller's own ceilings (its key, team, user, end user or a per-child counter, the same set the quota-remaining headers report) get the final `422`. A global, provider, model, organization, customer or client ceiling is the operator's inventory, and the boundary between "does not fit now" and "larger than the whole limit" would show where its limit lies: a key holder could halve `max_tokens` request after request, for free, until the answer changed.

So a request larger than the whole limit of such a ceiling takes the path of one that only meets a full window: the same `429 quota_exceeded`, `Retry-After` and message, and, with a moderation guardrail, the same steps before the answer.

On a token-per-minute ceiling the moderation check runs first in both cases, because the precheck leaves such a window to the admission; on a budget both are refused before it, or both after it when the window ends before the guardrails would. Neither the answer nor its timing tells the two apart.

What this protects is narrower than the limit itself: the refusal tells the caller nothing an admitted request would not, namely that this request does not fit now. A caller can still learn where a ceiling lies from the requests that are admitted, and pays for each of them.

The tradeoff: its SDK retries a request that cannot fit until the policy changes, and the span event and `gateway_quota_refusals_total` record it with the reason `quota_exceeded`, as answered. Operators find such requests by the policy in `X-Gateway-Quota-Policy` and in the request log.

## Console and API

The **Budget & TPM** menu uses the same API:

| Endpoint | What it does |
| --- | --- |
| `GET /api/v1/admin/quota-policies` | Policies, version, fingerprint and connections |
| `PUT` / `DELETE /api/v1/admin/quota-policies/{id}` | Create, edit or revert to the YAML |
| `PUT` / `DELETE /api/v1/admin/quota-rates` | Replace the approved rates or revert to the YAML |
| `PUT` / `DELETE /api/v1/admin/quota-settings` | Replace the [quota settings](#quota-settings) or revert to the YAML |
| `POST /api/v1/admin/quota-policies/adopt-base` | Adopt a new YAML without resetting balances |
| `GET /api/v1/admin/quota-policies/status` | Committed balance and next reset |
| `GET /api/v1/admin/quota-policies/ledger` | Reservations, paginated, without prompts or secrets |
| `GET /api/v1/admin/quota-policies/{id}/children` | Current use of each child of a [per-child template](#per-child-templates) |

- **Who can:** admin edits; global viewer and operator read. Team roles do not see the financial inventory.
- **Did the YAML change?** The base fingerprint diverges and admission stays blocked until an admin adopts the new base. This prevents an old replica from applying the old configuration again.
- **Committed balance** includes open, unknown and settled reservations; it is not confirmed spend. In a TPM-only policy, `budget_applied` is `false` and `reserved_usd: "0"` does not mean a free call.
- **API reference**, in the console, has ready-made examples.

## Turning it on and off safely

- Enable it on every replica before relying on the limit: replicas without enforcement do not respect the ceiling.
- Turning it off lets new calls through without a reservation, but does not erase earlier commitments. Calls made without a policy are not charged later, when a new policy appears.
- To go back to an earlier gateway version, first remove the flags, fields and overrides it does not know. Do not delete balances or migrations.

## Limits

- The reservation is a conservative estimate, not a tokenizer, and it does not guarantee the amount on the external invoice.
- The gateway does not control provider price changes, charges from another source or wrong provider counters.
- `/v1/models` and MCP do not consume these limits.
- Budgets and TPM do not limit how many requests run at once; for that, use a [concurrency cap per key or team](/docs/features/access-control/#concurrent-requests-per-key-team-and-organization).
- Alerts stay in the console; for email, Slack or a webhook, use [alerts](/docs/features/alerting/).

## See also

- [Attribution, TPD and alerts](/docs/features/quota-governance/).
- [Protected profiles](/docs/features/quota-protocols/): what each type of call requires.
- [Financial reconciliation](/docs/features/quota-finance/) and [billing imports](/docs/features/native-billing-imports/).
- [Asynchronous video](/docs/features/quota-video/).


## Configuration and price semantics

Quota policy identities, owners, approval fingerprints and rates remain typed domain data. Shared [parameter definitions](/docs/reference/parameter-registry/) consolidate consumed validation/defaults; they do not approve a rate or activate enforcement. Protected rates and budgets use validated decimal strings, separate from the advisory price catalog and valuation adjustments. Existing managed changes retain version, audit and approval checks; file changes retain their documented rollout/adoption requirements.

The quota-settings editor binds a draft to the version and base fingerprint that were reviewed when it was opened. A concurrent update returns a conflict and keeps that draft; cancel and reopen to review the new state. A draft closes after a successful save and is discarded on observed loss of access or invalid configuration metadata.
