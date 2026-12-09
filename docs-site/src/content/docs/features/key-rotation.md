---
title: "Key rotation"
description: "Change a virtual key's secret without taking applications down. The gateway issues a new secret, and the old one keeps working during an overlap window you c..."
---

Change a virtual key's secret without taking applications down. The gateway issues a new secret, and the old one keeps working during an overlap window you choose, until the applications migrate.

- The key stays the same: ID, team, models, scopes, RPM and usage history do not change.
- The replacement may have no expiry; Never is the default unless you explicitly choose a duration or date.
- Flag: [`key_rotation`](#key_rotation-flag), which requires `identity_management`.

For operator encryption/session keys, use the separate [keyring maintenance guide](/docs/security/keyring-rotation/). The workflows below rotate an inference client credential.

## Turn it on

### `key_rotation` flag

| Field | Value |
| --- | --- |
| What it does | Rotates managed credentials with bounded overlap and audit history |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Virtual keys → Credential rotation** and the rotation routes below work, with up to two secrets valid at once during an overlap |
| When off | Management and history are hidden and the routes answer `404 feature_disabled`, but the deadlines and revocations still apply |
| Requires | `identity_management` (startup stops with `key_rotation requires identity_management`) and PostgreSQL (`503 storage_unavailable` without it) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/key_rotation` when `feature_management` is on |

```yaml
features:
  identity_management: true
  key_rotation: true
```

## How to use it

**In the console:** **Virtual keys → Credential rotation** shows the key's secret history, generates a new one with overlap and retires the old one before its deadline (**Retire now**).

**Through the API:**

| Endpoint | What it does |
| --- | --- |
| `GET /api/v1/admin/keys/{id}/credentials` | History and the current `version` |
| `POST /api/v1/admin/keys/{id}/rotate` | Generates the new secret |
| `POST /api/v1/admin/keys/{id}/credentials/{credential_id}/retire` | Retires an old secret now |

`rotate` takes:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `version` | required | The version read from the history, 0 or more | Guards against a concurrent change (`409 version_conflict` when it moved) |
| `overlap_seconds` | required | 0 to 86,400 (up to 24 h) | Coexistence between the old and the new secret |
| `expires_at` | omitted: Never | Optional absolute UTC deadline (RFC 3339), in the future | When the new secret stops working; omit/null for Never |
| `expires_in` | omitted: Never | Optional positive integer duration with s/m/h/d/w; exclusive with expires_at | The same as a duration, resolved from database time |

Any other field answers `400 invalid_rotation`.

### Rotate a key through the API

1. Read the history and keep its `version`:

   ```sh
   curl -b "$COOKIE_FILE" http://localhost:8080/api/v1/admin/keys/$KEY_ID/credentials
   ```

2. Generate the new secret with a one-hour overlap:

   ```sh
   curl -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF" -X POST \
     -H 'Content-Type: application/json' \
     -d '{"version": 3, "overlap_seconds": 3600}' \
     http://localhost:8080/api/v1/admin/keys/$KEY_ID/rotate
   ```

   You should see: a `201` response with `Cache-Control: no-store` whose body holds `rotation` and `secret`. It carries the new secret **only once**. Distribute it to the applications during the overlap.

3. When every application uses the new secret, retire the old one with **Retire now** or `POST /api/v1/admin/keys/{id}/credentials/{credential_id}/retire`.

If it fails:

| Answer | Cause and fix |
| --- | --- |
| `404 feature_disabled` | `key_rotation` is off; see [the flag](#key_rotation-flag) |
| `400 invalid_rotation` | A missing `version` or `overlap_seconds`, an overlap outside 0–86,400, an unknown field, or an expiry in the past or above the [key policy](/docs/features/key-policy/) maximum |
| `409 version_conflict` | Another change moved the credential generation; read the history again |
| `409 rotation_pending` | An earlier secret is still in its overlap; retire it or wait for the overlap to end |
| `409 key_inactive` | Only an active, unexpired managed key can rotate |
| `403 scope_forbidden` | The credential grants exceed the team administrator's permissions or the current team policy |
| `403 team_policy_required` | A current team policy is required before rotating credentials |

## How it works

- At the end of the overlap, the old secret stops authenticating on every replica. By default, the database checks the deadlines on each authentication, without a scheduled job.
- The optional [managed credential cache](/docs/features/managed-key-cache/) preserves the credential expiry/retirement deadline captured by that same SQL lookup; it never extends the overlap. Local successful rotation/revocation invalidates the serving replica, while earlier changes on another replica have the explicitly configured bounded cache visibility window.
- The overlap never extends the old secret: it goes away at whichever comes first, the end of the overlap or its original expiration.
- **Up to two secrets** are valid at the same time. A new rotation while an old one is still active returns `409 rotation_pending`: retire the old one or wait.
- Two simultaneous rotations of the same version: one succeeds, the other gets `409`.
- Only active, unexpired keys can be rotated.
- A managed key's [source CIDR ceiling](/docs/security/source-ip-controls/) and independent source-policy version remain on the parent key; credential rotation does not clear or broaden them.
- **Retire now** retires an old secret, idempotently. To invalidate the current one, revoke the key.
- Revoking the key or deleting the team invalidates every secret. Requests already authenticated may finish.
- Only the SHA-256 hashes of the secrets are stored.

### What the history shows

The history shows, with no secret or hash: ID, generation, predecessor (`replaces_id`), creation, expiration, scheduled or completed retirement and the state (`active`, `retiring`, `retired`, `expired`, `key_revoked`).

Each generation keeps the issuance `request_id`, which links to the `key.rotate` event in the audit trail. Pagination by `limit` (1 to 100) and `next_before_version`.

## Who can do it

- Reading with `keys:read` (viewer reads the metadata); rotation with `keys:manage`, a same-origin session and CSRF. Operator has no access to keys.
- Team roles see only their own teams' keys; IDs from other teams return 404.
- A `team_admin` does not rotate keys with `*`, `route:*` or `mcp:read`, and the key must stay within the team policy: rotation does not broaden access.

## Limits

- YAML keys are not rotated from the console: change the hash in the Secret and roll out. Do not put a managed key's secret in the YAML.
- Scheduled activation is the explicit prepared/confirmed profile below. There is no blind recurring key generation or secret delivery to Vault/KMS, email or generic webhooks. Expiry notices are metadata-only.
- Analytics keeps using the key's stable ID, not the ID of each secret.
- Turning off the flag hides management and history, but the deadlines and revocations still apply.
- Going back to a gateway version without rotation ends the overlap: old secrets may stop before their deadline. Do not restore an old backup to recover a secret, because that can reactivate revoked keys.

## Scheduled activation

Prepare the next credential in advance, distribute its secret, then explicitly confirm possession before it can activate at the chosen time. This is a one-shot schedule. It never generates an undistributable secret in a background job.

1. Read `GET /api/v1/admin/keys/{id}/rotation-schedule` and credential history. Keep the schedule `version` and active `credential_version`.
2. `POST` that endpoint with both versions, future `activate_at`, explicit `overlap_seconds` and an optional expiry choice. The 201/no-store response shows the new secret and an independent confirmation nonce once. Save them securely. The staged secret does not authenticate and the old credential is unchanged.
3. After distributing the secret, `POST /api/v1/admin/keys/{id}/rotation-schedule/confirm` with the current schedule `version` and `confirmation_nonce`. Live permissions, plan/license, policy and nonce are checked again. Unconfirmed preparation cannot retire the current credential.
4. At or after the chosen time, the worker atomically activates the known hash using PostgreSQL time and rechecks current actor/team/parent/policy/entitlement state. The overlap starts at actual activation, so a delayed worker does not consume it before the new secret works.
5. `DELETE /rotation-schedule` with the current version cancels a pending schedule; it never retires the current credential or reactivates old material. Retiring the staged credential (`POST /api/v1/admin/keys/{id}/credentials/{credential_id}/retire`) also cancels the schedule that names it: a retired credential is never activated.

### If the secret or nonce is lost

The console places these actions in the existing **Credential rotation** panel. Secret/nonce state is volatile: abandonment, logout and authority changes clear it. No read endpoint retrieves either value.

A lost prepare response leaves an unarmed schedule: inspect its metadata, cancel it and prepare again. Do not confirm a schedule whose secret was not retained.

### Expiry of a scheduled credential

| Choice | At activation |
| --- | --- |
| `expires_in` | Validity counts **after actual activation** |
| Fixed absolute deadline | Never moves; if it has passed when the worker executes, activation is blocked and the old credential is not retired |
| Never | Remains Never |

The selected prospective [key policy](/docs/features/key-policy/) is revalidated; it never injects an expiry or silently clamps the user's choice.

### What blocks activation

Any of these blocks activation:

- named-user demotion or disable;
- team deletion;
- parent revocation;
- stale parent versions;
- unavailable grants.

How a failure is handled depends on its kind:

- **Transient database/configuration-refresh faults** leave an armed intent eligible for retry.
- **An explicit authorization/policy/grant failure** records a blocked intent: correct the cause, cancel it and prepare/confirm a fresh schedule. Restoring a permission alone never silently resumes a business-blocked rotation weeks later.

A schedule prepared with the shared/bootstrap administrator is durable operator intent: rotating/disabling that interactive console token does not cancel it. Use explicit cancellation or operator feature controls; named-user schedules retain their live identity check.

A finite old deadline still applies if chosen earlier; preparation rejects a desired activation at or after that known deadline.

:::caution
Monitor blocked schedules rather than assuming a desired date proves execution.
:::

### Flags and permissions

Preparation, confirmation and execution under `scheduled_key_rotation` require `key_rotation`, a live scoped rotation permission and applicable team/organization plan rights.

- Historical scoped reads and cancellation of a pending schedule remain available under the existing live key authority when new processing/grants are off or unavailable; cancelling never changes the current credential.
- A flag or coarse console capability grants no selected team's access.
- Disabling processing leaves the current credential intact.
- The worker performs no secret delivery; existing [expiry notices](/docs/features/key-policy/#expiry-notifications) contain identifiers/deadlines only.

#### `scheduled_key_rotation` flag

| Field | Value |
| --- | --- |
| What it does | Pre-issued, confirmed, scheduled credential activation ([scheduled activation](#scheduled-activation)) |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `POST /api/v1/admin/keys/{id}/rotation-schedule` prepares and `…/confirm` arms a schedule; the lifecycle worker runs every `security.key_lifecycle.interval` ([lifecycle settings](/docs/features/key-policy/#expiry-notifications)) and activates due schedules |
| When off | Preparation and confirmation answer `403 feature_disabled`; armed schedules are not activated; historical reads and cancellation of a pending schedule stay available; the current credential stays intact |
| Requires | `key_rotation`, PostgreSQL, a live scoped rotation permission and, with plans, the team's `scheduled_key_rotation` right |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/scheduled_key_rotation` when `feature_management` is on |

```yaml
features:
  key_rotation: true
  scheduled_key_rotation: true
```

### How prepared material is stored

- Prepared material is excluded from every authentication path and the optional managed credential cache.
- Only the hash and confirmation hash are stored.
- Credential generations remain unique across cancellation; the active parent version changes only on actual activation.
- Concurrent prepare/confirm/cancel/activation uses its own schedule CAS and the existing user→control→team→key lock order.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `POST /api/v1/admin/keys/{id}/rotation-schedule` | Prepares the next credential now and returns its secret and confirmation nonce once |
| `DELETE /api/v1/admin/keys/{id}/rotation-schedule` | Cancels a pending schedule; the working credential stays |

## See also

- [Key expiry, tags and policy](/docs/features/key-policy/).
- [Access control](/docs/features/access-control/).
- [Key owners](/docs/features/identity-ownership/).
