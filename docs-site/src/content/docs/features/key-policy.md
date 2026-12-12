---
title: "Key expiry, tags and lifecycle policy"
description: "A key can have no expiration, an explicitly selected duration or an absolute UTC deadline. Creation and rotation default to Never."
---

A key can have **no expiration**, an explicitly selected duration or an absolute UTC deadline. Creation and rotation default to **Never**.

- An operator policy can limit a duration the user explicitly selects; it never makes a nonexpiring choice expire.
- There is no automatic 90-day default or mandatory 1-year rotation ceiling.

## Choose an expiry

For managed creation or immediate rotation, send at most one of:

| Choice | Request |
| --- | --- |
| Never | Omit both expiry fields, or send one as `null` |
| Relative duration | `"expires_in": "7d"` |
| Absolute date | `"expires_at": "2030-04-20T15:30:00Z"` |

Both field names together are rejected even when one is null.

### Relative duration (`expires_in`)

- `expires_in` accepts a positive integer followed by `s`, `m`, `h`, `d` or `w`, within the published signed-duration representation bound (at most 9,223,372,036 seconds, about 292 years).
- Empty strings, zero, negative, fractional and overflowing durations are rejected.
- Relative time uses PostgreSQL time after the mutation locks, not the browser or gateway host clock.

### Absolute date (`expires_at`)

- Absolute dates must be valid RFC3339 timestamps after the database clock; timezone offsets are compared as UTC instants.
- Responses may carry a valid RFC3339 offset; compare the instant rather than a string prefix.
- The API supports fractional precision; the console preserves an existing timestamp when it is untouched rather than silently rounding it.

### The configured maximum

A configured finite maximum rejects an excessive selected expiry; it does not clamp it or inject an expiry into Never. With no maximum, there is no configured lifetime ceiling; a syntactically representable future absolute date remains a user choice.

### In the console and with scheduled rotation

**In Virtual keys:** choose Never, Duration or Date in the creation/rotation form. The date field is explicitly UTC. Switching to Never clears the other choice; a hidden stale field cannot quietly keep an expiry active.

For [scheduled rotation](/docs/features/key-rotation/#scheduled-activation), a relative duration begins at **actual activation**. An absolute date stays fixed; an activation delayed beyond that date is blocked without retiring the old credential.

## Declarative defaults

```yaml
features:
  key_policies: false
  key_metadata_tags: false
  scheduled_key_rotation: false
  key_expiry_warnings: false
security:
  key_policy:
    max_expiring_lifetime: 0s
    require_owner: false
    required_tags: []
  key_lifecycle:
    interval: 30s
    state_timeout: 5s
    batch_size: 100
    warning_before: [168h, 24h, 0s]
```

The four flags default off. A flag grants no permission.

- Policy and warning processing are operator controls.
- Metadata tags and scheduling also require applicable tenant/organization plan rights and the action's live permissions.
- Scheduling requires the existing [`key_rotation`](/docs/features/key-rotation/#key_rotation-flag) feature; creation still uses `identity_management`.
- The scheduling flag, [`scheduled_key_rotation`](/docs/features/key-rotation/#scheduled_key_rotation-flag), is documented with [scheduled activation](/docs/features/key-rotation/#scheduled-activation).

The compiled defaults work without declaring these blocks. Precedence, from weakest to strongest:

1. The compiled default.
2. An explicit YAML value, which wins over its default. File edits need rollout.
3. A versioned console/API override, which wins over the YAML until reverted. The managed override applies through normal replica refresh.

New operations capture the effective policy. The console shows effective values, defaults, source and override/base conflicts; metadata never proves a worker or notification succeeded.

### `key_policies` flag

| Field | Value |
| --- | --- |
| What it does | Prospective managed key governance: enforces the [governance policy](#governance-policy) (`security.key_policy`) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Managed creation, immediate rotation and scheduled activation check the maximum expiring lifetime, the owner requirement and the required tags; a violation answers `422 key_policy_violation`, and an expiry over the maximum `400 invalid_expiry`. Existing traffic is not revoked |
| When off | No requirement is checked; a policy can still be staged and saved |
| Requires | `key_metadata_tags` when `required_tags` is not empty, and [`identity_ownership`](/docs/features/identity-ownership/#identity_ownership-flag) when `require_owner` is `true`; otherwise startup stops with `key policies requiring tags need key_metadata_tags` or `key policies requiring owners need identity_ownership` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/key_policies` when `feature_management` is on |

```yaml
features:
  key_policies: true
```

### `key_metadata_tags` flag

| Field | Value |
| --- | --- |
| What it does | Static managed key metadata tags ([static key tags](#static-key-tags)) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `PUT /api/v1/admin/keys/{id}/tags` replaces a key's tags, with `keys:rotate` on the key's team and, with plans, the team's `key_metadata_tags` right |
| When off | Existing tag metadata is preserved; a tag write answers `403 feature_disabled` |
| Requires | Nothing else; a team plan must include the right when plans enforce tenant features |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/key_metadata_tags` when `feature_management` is on |

```yaml
features:
  key_metadata_tags: true
```

### `key_expiry_warnings` flag

| Field | Value |
| --- | --- |
| What it does | Explicit credential expiry notifications ([expiry notifications](#expiry-notifications)) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | The lifecycle worker runs every `security.key_lifecycle.interval` and records a durable notice for each `warning_before` threshold of an explicitly expiring managed credential, delivered through [alert channels](/docs/features/alerting/) |
| When off | No new notice is evaluated; no credential deadline or revocation changes |
| Requires | PostgreSQL; delivery outside the console needs the alert channels' own flags and configuration |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/key_expiry_warnings` when `feature_management` is on |

```yaml
features:
  key_expiry_warnings: true
```

## Governance policy

Keys of the `security.key_policy` block:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `security.key_policy.max_expiring_lifetime` | `0s` | `0s`, or a single-unit duration: a positive integer followed by `s`, `m`, `h`, `d` or `w` | `0s` is no finite maximum. A nonzero duration constrains only an explicitly expiring managed issuance |
| `security.key_policy.require_owner` | `false` | `true`, `false` | Optional prospective requirement for an active authorized owner |
| `security.key_policy.required_tags` | `[]` | At most 16 unique valid tag names | Optional required static key-tag names |

A policy outside these values is refused with `invalid key duration` or `invalid required key tags`.

This is a global policy. It does not add another team-policy override system. Existing team model/scope limits remain cumulative and unchanged.

### When the policy is checked

Full governance is checked on managed creation, immediate rotation and scheduled activation. Enabling a requirement does not silently revoke existing traffic.

A legacy key missing both owner and tags can be repaired one field at a time:

- Owner changes check the owner requirement; tag changes check tag requirements.
- Untouched legacy drift remains visible until repaired.
- A required valid owner/tag cannot be removed.
- Full issuance/rotation waits until all requirements are satisfied.

### Who may set owners and tags

- **Owner assignment** retains its existing global-administrator authority.
- **Static tag edits** use the existing scoped `keys:rotate` authority, plus the metadata feature and applicable plan/license ceilings; this grants no model, route, team membership or console role.
- **Operators** retain their established lack of key-management authority.

### Staging a requirement

A required-tag policy can be staged with `key_policies` off. Activating it requires `key_metadata_tags`; whole-configuration validation prevents turning off that feature beneath an active requirement. The same applies to the existing ownership feature when requiring an owner.

Existing tag metadata is preserved when controls are off. Explicit tag writes and clears remain guarded; omission in unrelated actions preserves authoritative metadata.

## Static key tags

Tags are administrative metadata on the key, such as:

```json
{"app":"support-api","environment":"production"}
```

At most 16 name/value pairs are accepted, each using the published 64-byte token grammar. Keep secrets out of tags.

These are separate from client-supplied `X-Gateway-Tags`, request attribution requirements, routing conditions and spend tracking; the gateway never copies them into those surfaces or telemetry.

`GET /api/v1/admin/keys/{id}/tags` returns the key ID, tags, current `version` and a safe write capability. `PUT` replaces the map with that captured version.

- A conflicting edit returns 409; it never overwrites an unseen change.
- Team access is checked before returning metadata, and IDs from other teams remain 404.

## Policy API and console

The global editor lives in **Virtual keys**. Authorized administrators edit; global readers inspect. Scoped users receive only safe applicable policy/action notices, never the global override or lifecycle administration.

| Endpoint | Action |
| --- | --- |
| `GET /api/v1/admin/security/key-policy` | Effective policy/lifecycle, defaults, sources, base fingerprints and safe edit rights |
| `PUT /api/v1/admin/security/key-policy` | Save an override with current `version` and `expected_base_fingerprint` |
| `DELETE /api/v1/admin/security/key-policy` | Revert to YAML/defaults with the same guards |

Writes retain live role/license checks, global CAS, same-origin session/CSRF and audit. Equivalent duration units have the same baseline identity; a real YAML policy change requires explicit review of a stale override.

A draft never silently rebases after 409 or survives known permission loss. Reload after restoring access.

## Expiry notifications

Keys of the `security.key_lifecycle` block:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `security.key_lifecycle.interval` | `30s` | 1s–1h, whole milliseconds | Time between two runs of the lifecycle worker |
| `security.key_lifecycle.state_timeout` | `5s` | 100ms–1m, whole milliseconds | Time limit of one state operation (one worker run) |
| `security.key_lifecycle.batch_size` | `100` | 1–1000 | The most due scheduled activations, and the most notices per threshold, one run handles |
| `security.key_lifecycle.warning_before` | `[168h,24h,0s]` | At most 8 unique thresholds, 0–8760h | How long before expiry a notice is recorded; empty disables notices |

Values outside these bounds are refused with `invalid key lifecycle duration`, `invalid key lifecycle bounds` or `invalid key warning threshold`. The worker runs only when `key_expiry_warnings` or `scheduled_key_rotation` is on.

With `key_expiry_warnings`, the worker records durable notices for the current explicitly expiring managed credential. Never produces no expiry event. The zero threshold is an expired notice, so a missed earlier window can still produce an accurate event after recovery.

How events are delivered:

- Events are deduplicated by key, credential generation, actual expiry and threshold, then delivered through existing [alert channels](/docs/features/alerting/).
- Payloads contain identifiers/deadlines and request/trace correlation, never a secret, confirmation nonce, arbitrary tag value or inference content.
- External channels require their existing flags, policy and configuration; generating an event does not certify delivery. The console/audit/delivery state makes these stages distinct.

Disabled processing pauses future evaluation; it never changes a credential's chosen deadline or revocation. Existing notification retry/delivery semantics apply; a transport retry does not create another expiry event.

## YAML bootstrap keys

Static keys can declare an optional fixed deadline:

```yaml
keys:
  - id: local-app
    principal: example-app
    team: platform
    kind: service_account
    sha256_env: GATEWAY_CLIENT_KEY_SHA256
    allowed_models: [chat-default]
    scopes: [route:chat]
    expires_at: 2030-04-20T15:30:00Z
```

Omit it for no expiration. A static deadline is startup-owned and read-only in the console; edit YAML and roll out. There is no relative boot duration that renews on restart. Managed secret issuance and confirmation remain authenticated API/console actions; YAML does not execute a secret issuer or bypass possession confirmation.

## Cache-only keys

A key can be limited to answers the chat answer cache already holds, for a CI suite that replays recorded answers and must never spend. Set `keys[].cache_only: true` in YAML, or use **Virtual keys → Manage → Cache-only** (`PUT /api/v1/admin/keys/{id}/cache-only`) for a console key. It needs the `cache_only_requests` flag; the behaviour, the `504` a miss answers and the routes it covers are in [cache-only requests](/docs/features/semantic-cache/#cache-only-requests).

## Cache group of a key

A key can be bound to one [cache group](/docs/features/semantic-cache/#cache-groups), so its chat requests store and replay answers in that group alone and cannot name another. Set `keys[].cache_group: <name>` in YAML, or use **Virtual keys → Manage → Cache group** (`PUT /api/v1/admin/keys/{id}/cache-group`) for a console key. It needs the `cache_groups` flag; the name rule, the `400` another group answers and the purge are in [the key group](/docs/features/semantic-cache/#the-key-group).

## Recovery

Authentication always applies credential expiry, parent/team revocation, ownership, route/model rights and existing cache visibility. Pending prepared credentials never authenticate. No policy makes an expired or revoked credential valid again. See [rotation](/docs/features/key-rotation/) for lost-response recovery, cancellation and the safe handoff sequence.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `PUT /api/v1/admin/keys/{id}/tags` | Replaces a key's static metadata tags; `{}` clears them |
| `GET /api/v1/admin/keys/{id}/cache-only` | Reads a key's [cache-only setting](#cache-only-keys) and its version |
| `PUT /api/v1/admin/keys/{id}/cache-only` | Sets a console key's cache-only setting with its current version |
| `GET /api/v1/admin/keys/{id}/cache-group` | Reads a key's [cache group](#cache-group-of-a-key) and its version |
| `PUT /api/v1/admin/keys/{id}/cache-group` | Sets or removes a console key's cache group with its current version |
