---
title: "Native console MFA"
description: "Native MFA adds a second factor after the console's first factor: an authenticator-app code (TOTP, RFC 6238), a passkey (WebAuthn), or a one-time recovery co..."
---

Native MFA adds a second factor after the console's first factor: an authenticator-app code (TOTP, RFC 6238), a passkey (WebAuthn), or a one-time recovery code. It protects console identity only; inference API keys, model requests and provider authentication are unchanged.

For proof of MFA performed by an identity provider, see [federated MFA](/docs/features/federated-mfa/); both can apply to the same sign-in.

## Which sign-ins need the second factor

Once an identity has a confirmed factor, every sign-in for it needs that factor:

- the shared admin or viewer token;
- a named user's personal token;
- OIDC (legacy and named providers);
- SAML.

A successful first factor opens only a restricted pending flow; the normal session cookie is issued when the second factor succeeds. The MFA response never grants a role, permission or team: the session has exactly the identity's existing authority.

## Enable it

All four switches default to `false`. The method switches have no effect without `local_mfa`.

| Flag | What it enables |
| --- | --- |
| [`local_mfa`](#local_mfa-flag) | Native MFA state, policy and the pending sign-in |
| [`local_totp`](#local_totp-flag) | Authenticator-app enrollment and verification (needs the provider encryption key) |
| [`local_webauthn`](#local_webauthn-flag) | Passkeys for an already identified user (needs `admin.local_mfa.webauthn` trust) |
| [`local_mfa_recovery`](#local_mfa_recovery-flag) | One-time recovery codes |

```yaml
features:
  local_mfa: true
  local_totp: true
  local_webauthn: true
  local_mfa_recovery: true
storage:
  provider_encryption_key_env: GATEWAY_PROVIDER_ENCRYPTION_KEY # factor secrets are encrypted with it
admin:
  local_mfa:
    required_roles: [admin]
    webauthn:
      rp_id: gateway.example.com
      origins: [https://gateway.example.com]
```

:::caution[Turning a switch off does not remove the requirement]
Turning a switch off never makes an enrolled or required identity sign in with one factor: its sign-in is refused (`403 native_mfa_unavailable`) until a usable method is back or an administrator resets it. Turn `local_mfa` off only after removing requirements and factors you no longer want.
:::

Authenticator secrets and passkey credentials are encrypted with the provider encryption keyring (labels `native-mfa:v1:<kind>:<principal>:<id>`) and are included in `gateway reencrypt`. Losing that key makes stored factors unreadable; affected users then need a reset.

### `local_mfa` flag

| Field | Value |
| --- | --- |
| What it does | Native console MFA after the first factor; an enrolled or required identity never falls back to one factor |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | a first factor for an enrolled or required identity answers `202` with a pending flow instead of a session; the policy in `admin.local_mfa` applies; every session read consults the identity's MFA state in PostgreSQL |
| When off | the method switches below have no effect; sign-in and MFA writes for an enrolled or required identity answer `403 native_mfa_unavailable` ("Native console MFA is disabled"); stored factors and the policy are kept |
| Requires | PostgreSQL, and at least one method switch to be useful |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/local_mfa` when `feature_management` is on |

```yaml
features:
  local_mfa: true
```

### `local_totp` flag

| Field | Value |
| --- | --- |
| What it does | Authenticator-app TOTP enrollment and verification (requires local_mfa and the provider encryption key) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `totp` appears in `methods` and `enroll_methods`; `POST /api/v1/admin/mfa/totp/begin` and `/confirm` enroll an app and `verify` accepts a code |
| When off | enrollment answers `403 mfa_method_unavailable` ("Authenticator-app enrollment is disabled") and verification answers `403 mfa_method_unavailable`; enrolled apps stay stored |
| Requires | `local_mfa` (without it the switch is inert) and `storage.provider_encryption_key_env` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/local_totp` when `feature_management` is on |

```yaml
features:
  local_mfa: true
  local_totp: true
```

### `local_webauthn` flag

| Field | Value |
| --- | --- |
| What it does | Passkey (WebAuthn) second factor for a known console identity (requires local_mfa and admin.local_mfa.webauthn trust) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | with `admin.local_mfa.webauthn.rp_id` and `origins` set, `webauthn` appears in `methods` and `enroll_methods`, and the `/mfa/webauthn/register/*` and `/mfa/webauthn/authenticate/*` ceremonies run |
| When off | no passkey ceremony runs and passkeys are not offered; stored passkeys are kept |
| Requires | `local_mfa` (without it the switch is inert), the `admin.local_mfa.webauthn` trust and `storage.provider_encryption_key_env` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/local_webauthn` when `feature_management` is on; the WebAuthn trust block itself needs a restart |

```yaml
features:
  local_mfa: true
  local_webauthn: true
```

### `local_mfa_recovery` flag

| Field | Value |
| --- | --- |
| What it does | One-time console MFA recovery codes (requires local_mfa) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the first enrolled factor returns `recovery_code_count` codes once, `recovery` appears in `methods`, and `POST /api/v1/admin/mfa/recovery-codes` replaces the batch |
| When off | a recovery code is refused with `403 mfa_method_unavailable` ("Recovery codes are not available"); unused codes stay stored |
| Requires | `local_mfa` (without it the switch is inert) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/local_mfa_recovery` when `feature_management` is on |

```yaml
features:
  local_mfa: true
  local_mfa_recovery: true
```

## Policy fields

`admin.local_mfa` is the YAML base. **Settings → Console MFA** and `PUT /api/v1/admin/security/local-mfa` store a complete override (current global `version` and `expected_base_fingerprint` required); `DELETE` returns to YAML.

The WebAuthn block is boot trust: it is read only from YAML, never from a request's `Host` or forwarded headers, and changing it needs a restart.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `admin.local_mfa.required_roles` | `[]` | built-in roles `admin`, `viewer`, `operator`, `user`, `team_viewer`, `team_admin`, `org_admin` (an [organization admin](/docs/features/organization-admins/), with `organization_admins`) | Roles that must use MFA. A custom role uses its base role |
| `admin.local_mfa.protect_bootstrap` | `false` | `true`, `false` | Require MFA for the shared admin token. It also blocks that token's Bearer path |
| `admin.local_mfa.protect_shared_viewer` | `false` | `true`, `false` | Same for the shared viewer token |
| `admin.local_mfa.challenge_ttl` | `5m` | `30s`–`15m` | Pending sign-in, TOTP enrollment and passkey prompt lifetime |
| `admin.local_mfa.fresh_proof_ttl` | `5m` | `30s`–`15m` | Lifetime of the one-use proof for a sensitive change |
| `admin.local_mfa.enrollment_ticket_ttl` | `1h` | `5m`–`72h` | Administrator reset ticket lifetime |
| `admin.local_mfa.max_attempts` | `5` | `1`–`10` | Failed proofs per identity, across methods and replicas |
| `admin.local_mfa.attempt_window` | `5m` | `30s`–`1h` | Window that counts failures |
| `admin.local_mfa.lockout_duration` | `5m` | `30s`–`1h` | Even a right code is refused during the lockout (`429 mfa_locked`, `Retry-After`) |
| `admin.local_mfa.max_pending_per_principal` | `3` | `1`–`10` | Oldest pending sign-ins (and session prompts) beyond it are dropped |
| `admin.local_mfa.max_pending_total` | `10000` | `100`–`100000` | Beyond it new sign-ins get `503 mfa_capacity` |
| `admin.local_mfa.max_passkeys` | `10` | `1`–`20` | Passkeys per identity |
| `admin.local_mfa.recovery_code_count` | `10` | `5`–`20` | Codes per batch |
| `admin.local_mfa.totp.issuer` | `m7gtw` | 1–80 bytes, no control characters or `:` | Issuer name shown by the authenticator app |
| `admin.local_mfa.totp.algorithm` | `SHA1` | `SHA1`, `SHA256`, `SHA512` | TOTP hash for new enrollments |
| `admin.local_mfa.totp.digits` | `6` | `6` or `8` | Code length for new enrollments |
| `admin.local_mfa.totp.period_seconds` | `30` | `15`–`120` | Timestep for new enrollments |
| `admin.local_mfa.totp.skew_steps` | `1` | `0`–`2` | Adjacent timesteps accepted for clock drift |
| `admin.local_mfa.webauthn.rp_id` | `""` | lowercase DNS name or `localhost` | Passkey relying party; empty admits no passkey ceremony |
| `admin.local_mfa.webauthn.origins` | `[]` | 1–8 exact `https://host[:port]` origins of `rp_id` or its subdomains; `http://localhost:<port>` only with `admin.allow_insecure_http` | Origins allowed to run a passkey ceremony |
| `admin.local_mfa.webauthn.display_name` | `m7gtw` | 1–80 bytes | Name shown by the browser |

A YAML value out of bounds stops the gateway at startup with an error that names the key, for example `admin.local_mfa.totp.digits must be 6 or 8` or `admin.local_mfa.webauthn.origins must be the rp_id or one of its subdomains`.

The TOTP algorithm, digits and period are stored with each factor: changing them affects new enrollments only. Most authenticator apps support only the defaults. Passkeys need a DNS name (not an IP address) as the relying party.

When a policy write makes a role or shared token required, the time is recorded in PostgreSQL. Sessions issued before it are refused from then on and do not come back if the requirement is later removed. A write that would require MFA for the saving administrator without a usable method is refused with `422`.

## Sign in

1. The first factor answers `202` instead of a session:
   ```json
   {"authenticated": false, "stage": "verify", "purpose": "login",
    "methods": ["totp", "webauthn", "recovery"], "enroll_methods": ["totp", "webauthn"],
    "expires_at": "2026-11-14T16:05:00Z", "challenge_csrf_token": "<value>", "principal_kind": "user"}
   ```
   An HttpOnly, SameSite=Strict `gateway_mfa_pending` cookie binds the flow to this browser. OIDC and SAML callbacks redirect to `/ui/#login=mfa` (or `/ui/#login=mfa_unavailable` when the identity cannot use any method). `GET /api/v1/admin/session` returns the same `202` view, so a reload resumes the flow.
2. Pending calls send `X-MFA-Challenge: <challenge_csrf_token>`:
   - `verify` stage: `POST /api/v1/admin/mfa/verify {"method":"totp","code":"123456"}`, `{"method":"recovery","code":"mfar_..."}`, or the passkey pair `POST /mfa/webauthn/authenticate/options` then `/finish {"credential": {...}}`.
   - `enroll` stage (a required identity without a factor): `POST /mfa/totp/begin` then `/mfa/totp/confirm {"factor_id","code"}`, or `/mfa/webauthn/register/options` then `/finish {"name","credential"}`. The first factor also returns the initial recovery codes once.
   - `ticket` stage (after an administrator reset): `POST /mfa/enrollment-ticket {"ticket":"mfae_..."}`, then enroll.
   - `POST /mfa/cancel` retires the pending flow only.
3. Success answers `{"authenticated": true, "csrf_token": "...", "mfa_method": "totp"}` and sets the normal session cookie; `/session` then reports `mfa_method`.

A pending flow can only add the identity's first factor; once a factor exists, other pending flows of the same identity must verify it.

Each TOTP timestep is accepted once per identity across all replicas, and each recovery code once. Every attempt, right or wrong, is counted before it is checked, so parallel guesses cannot exceed `max_attempts`.

## Manage your factors

**Account security** (every console role, from a browser session) shows your factors, how this session was verified and the recovery codes left (`GET /api/v1/admin/mfa`). Enrolling the first factor needs no extra step; the session is reissued under the protected identity and other sessions opened with the first factor alone end.

Removing a factor, replacing the recovery codes or adding another factor need a fresh proof:

1. Open the proof flow with `POST /mfa/challenge {"purpose":"manage"}`.
2. Send a `verify` or passkey proof with the session's `X-CSRF-Token`. That proof grants one credit for `fresh_proof_ttl`; it never performs the change.
3. Then make the change with `DELETE /mfa/totp`, `DELETE /mfa/passkeys/{id}` or `POST /mfa/recovery-codes`.

Removing a factor ends every session verified before it; removing your last factor signs you out. A required identity cannot remove its last factor (`409 mfa_required`).

## Reset by an administrator

A global administrator (`native_mfa:manage`) sees a user's status on **Console users → MFA** (`GET /api/v1/admin/users/{id}/mfa`, counts only) and can reset it with the user's current `version` (`POST /api/v1/admin/users/{id}/mfa/reset`).

1. The reset deletes the user's factors and recovery codes, ends its sessions and returns a one-time `mfae_` ticket valid for `enrollment_ticket_ttl`.
2. The user signs in with the first factor and presents the ticket (accepted for one pending sign-in).
3. The user must enroll a new factor; a reset never leaves the account with one factor.

Administrators cannot reset their own factors; they use Account security. Hand the ticket over privately; it is not stored in clear or logged. Resets are audited as `native_mfa.reset`.

### Reset a shared token

The shared admin and viewer tokens have no administrator above them. If their factors and recovery codes are lost, an operator with the configuration and database runs:

```sh
gateway native-mfa-reset --principal shared:admin --apply
```

It prints the ticket once as JSON (`--principal` also accepts `shared:viewer` or a `usr_` ID). The ticket lifetime is the YAML `enrollment_ticket_ttl`. There is no HTTP bypass.

## Operations

Every session read consults the identity's MFA state in PostgreSQL, including shared-token sessions and the shared-token Bearer path; when that state cannot be read, the request answers `503 authentication_state_unavailable` instead of being admitted.

Logs carry these events with the request ID:

- `native_mfa_verified`
- `native_mfa_failed` (with a finite reason)
- `native_mfa_locked`
- `native_mfa_enrolled`
- `native_mfa_removed`
- `native_mfa_reset`

Codes, secrets, tickets, challenges and WebAuthn parser errors are never logged. Identity audit rows record enrollment, removal, recovery use and regeneration, and resets.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/security/local-mfa` | The YAML base, console override and effective MFA policy, with defaults and bounds |
| `DELETE /api/v1/admin/security/local-mfa` | Removes the console override of the MFA policy |
| `POST /api/v1/admin/mfa/challenge` | Opens a proof flow for a signed-in session; a verified factor then earns one credit for removing a factor, replacing recovery codes or adding another |
| `POST /api/v1/admin/mfa/cancel` | Abandons a pending sign-in flow and clears its cookie; no session is revoked |
| `POST /api/v1/admin/mfa/enrollment-ticket` | Redeems the one-time `mfae_` ticket an administrator issued after resetting the identity, so it can enroll again |
| `POST /api/v1/admin/mfa/totp/begin` | Creates a pending authenticator app and returns its secret, URI and QR code once |
| `POST /api/v1/admin/mfa/totp/confirm` | Activates the pending app with a code; the first factor also returns the recovery codes once |
| `DELETE /api/v1/admin/mfa/totp` | Removes the authenticator app with a fresh proof, ending every session proven before |
| `POST /api/v1/admin/mfa/webauthn/register/options` | Starts registering a passkey for the identity |
| `POST /api/v1/admin/mfa/webauthn/register/finish` | Verifies and stores the new passkey |
| `POST /api/v1/admin/mfa/webauthn/authenticate/options` | Starts a passkey proof for the identity already identified by its first factor |
| `POST /api/v1/admin/mfa/webauthn/authenticate/finish` | Verifies the passkey proof: completes the sign-in or earns a fresh-proof credit |
| `DELETE /api/v1/admin/mfa/passkeys/{id}` | Removes one passkey with a fresh proof |
| `POST /api/v1/admin/mfa/recovery-codes` | Replaces the recovery codes with a fresh proof and returns the new batch once |
