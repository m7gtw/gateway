---
title: "Multiple OIDC login providers"
description: "Offer several corporate sign-in buttons on the console login screen. Each named provider has its own issuer, client, callback and explicit links to existing..."
---

Offer several corporate sign-in buttons on the console login screen. Each named provider has its own issuer, client, callback and explicit links to existing gateway users.

- Up to eight named profiles coexist with the existing single [OIDC](/docs/features/oidc/) and [SAML](/docs/features/saml/) logins.
- Named OIDC is a separate, opt-in feature; an empty configuration changes no existing login.
- This profile implements standard OpenID Connect.

:::note[MFA is configured separately]
A separate [federated MFA catalog](/docs/features/federated-mfa/) can require signed context/method proof and authentication freshness for an existing profile. It does not add fields to the original five-field named-provider policy. Changes invalidate the affected MFA authority without granting a role or altering another provider.
:::

## What was qualified

The local qualification of this profile uses Keycloak 26.4.0 and PostgreSQL 16.15, two gateway processes and two real realms with deliberately equal subjects. The two isolated IdP instances are test infrastructure, not a deployment requirement: multiple realms on one IdP are supported with their own real subjects.

[Native Google/Microsoft profiles](/docs/features/oidc-vendors/) additionally have real Web-client/account qualification; this is separate evidence from Keycloak.

GitHub user OAuth is not OIDC and is not supported by this native profile.

## Enable and configure

| Setting | Default | Purpose |
| --- | --- | --- |
| [`features.oidc_providers`](#oidc_providers-flag) | `false` | Enable the configured named login profiles |
| [`features.oidc_provider_management`](#oidc_provider_management-flag) | `false` | Permit global administrators to edit their access policies |
| [`features.google_oidc_login`](/docs/features/oidc-vendors/#google_oidc_login-flag) | `true` | Standby admission for official Google named profiles; parent/runtime and explicit local links still required |
| [`features.microsoft_oidc_login`](/docs/features/oidc-vendors/#microsoft_oidc_login-flag) | `true` | Standby admission for official organizational-tenant Microsoft named profiles |
| `admin.oidc_providers` | `[]` | Boot-admitted provider trust and declared access policies |

Named runtime also requires `ui`, `console_users` and [`oidc_login`](/docs/features/oidc/#oidc_login-flag), the existing session signing key, PostgreSQL and the secret for each configured client. A named-only deployment needs no legacy `admin.oidc`.

Management can stage a declared provider while named runtime is off. Flags enable behavior; they never grant a local role, membership or custom permission.

### `oidc_providers` flag

| Field | Value |
| --- | --- |
| What it does | Named OIDC providers with isolated trusted identity bindings |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | each enabled entry of `admin.oidc_providers` with a valid explicit local-user link gets its own button on the login screen and its own `/api/v1/admin/auth/oidc/<id>/start` and callback routes |
| When off | named providers are not listed by `GET /api/v1/admin/auth/providers`, and their start route answers `404 not_found` ("Named OIDC provider is unavailable"); the legacy `admin.oidc` profile and SAML are unchanged; turning it off and on again does not revive old flows or sessions |
| Requires | `oidc_login`, `ui` and `console_users` (startup error `oidc_providers requires oidc_login, ui and console_users`), the session signing key, PostgreSQL and each client's secret |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/oidc_providers` when `feature_management` is on; `oidc_login` itself is restart only |

```yaml
features:
  oidc_providers: true
```

### `oidc_provider_management` flag

| Field | Value |
| --- | --- |
| What it does | Manage boot-admitted named OIDC policies |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | a builtin global administrator can replace, revert and adopt the mutable access policy of each named provider from **Console users → Named OIDC providers** or the [API](#api-operations); trust keys stay boot-only |
| When off | the catalog stays readable by a global administrator, but `PUT`, `DELETE` and adopt-base answer `404 feature_disabled` ("Named OIDC management is disabled"); the YAML policies keep applying |
| Requires | `ui` and `console_users`, PostgreSQL (`503 storage_unavailable` without it) and the `oidc_providers:manage` authority of a global administrator; a non-admin gets `403 role_forbidden` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/oidc_provider_management` when `feature_management` is on |

```yaml
features:
  oidc_provider_management: true
```

### Example: one staged provider

```yaml
features:
  ui: true
  console_users: true
  oidc_login: true
  oidc_providers: true
  oidc_provider_management: true
admin:
  allow_insecure_http: false
  oidc_providers:
    - id: employees
      label: Employee sign-in
      disabled: true
      issuer_url: https://identity.example.com/realms/employees
      client_id: gateway-console
      client_secret_env: GATEWAY_EMPLOYEE_OIDC_SECRET
      redirect_url: https://gateway.example.com/api/v1/admin/auth/oidc/employees/callback
      allowed_endpoint_origins: []
      allow_loopback_http: false
      post_logout_redirect_url: https://gateway.example.com/ui
      session_epoch: initial-v1
      subject_users: {}
      group_policy: null
```

### `admin.oidc_providers` keys

Each entry of `admin.oidc_providers` (at most 8) takes these keys. Trust keys are boot-only; the access policy keys (`label`, `disabled`, `session_epoch`, `subject_users`, `group_policy`, `scopes`) can also be replaced from the console or the API, see below.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `id` | required | `[a-z][a-z0-9_-]{0,63}`, not `oidc` or `saml`, unique | Lower-case identifier of the profile; it is part of its callback path and never changes |
| `issuer_url` | required | absolute HTTPS URL, at most 2048 bytes | The provider's issuer, compared byte for byte with the token's `iss` |
| `client_id` | required | 1–512 bytes; an active issuer/client pair may appear only once, including the legacy profile | The confidential client registered at the provider |
| `client_secret_env` | required | environment variable name whose value is at least 8 bytes | Names the environment variable or Secret key that holds the client secret |
| `redirect_url` | required | exactly `/api/v1/admin/auth/oidc/<id>/callback` on the console origin | The registered callback |
| `post_logout_redirect_url` | empty | absolute URL with the same scheme and host as `redirect_url` | Where the provider returns the browser after an RP-initiated logout; must be on the console origin |
| `allowed_endpoint_origins` | `[]` | up to 8 exact HTTPS origins, no path | Extra origins for the provider's token and JWKS endpoints |
| `allow_loopback_http` | `false` | `true`, `false`; `true` needs a loopback redirect | `http://localhost` for local development only, together with `admin.allow_insecure_http: true` |
| `label` | required | 1–80 UTF-8 bytes, no control characters or edge spaces | Text of the provider's login button (policy key) |
| `disabled` | `false` | `true`, `false` | A disabled provider is staged: no button, no login (policy key) |
| `session_epoch` | required | 1–64 ASCII letters, digits, `_` or `-` | Security generation; changing it ends the provider's sessions (policy key) |
| `subject_users` | `{}` | up to 1,000 links of subject (at most 255 UTF-8 bytes) to `usr_` + 32 hex; at least one when `disabled: false` | Explicit links from the IdP's immutable `sub` to local users (policy key) |
| `group_policy` | `null` | `null`, or `claim`, `match` (`any` or `all`) and `required_groups` | Optional [group sign-in restriction](/docs/features/oidc-groups/); required on every active provider when `oidc_group_policy` is on (policy key) |
| `scopes` | `[]`, which asks for `openid` | up to 16 unique scope tokens of 1–64 printable ASCII characters without space, `"` or `\`; must include `openid` | The whole scope request of the provider's sign-in, as for [the legacy profile](/docs/features/oidc/#scopes); changing it ends the provider's sessions (policy key) |

### Take a staged provider live

The example stages a disabled provider without fabricating a user link. To take it live:

1. Create the confidential OIDC client, require Standard Flow and PKCE S256, and register the exact callback and optional post-logout URL.
2. Put its secret in the referenced environment variable or an existing Kubernetes Secret.
3. Create the local user in **Console users**, obtain its gateway-generated ID and the immutable `sub` from the trusted IdP.
4. Add that exact subject→user link, then enable the provider (`disabled: false`), in the YAML or as a [policy replacement](#what-can-change-without-restart).
5. Check a YAML change before the restart:

   ```sh
   gateway validate
   ```

   You should see: `configuration valid`.

6. Read the public provider list:

   ```sh
   curl -s https://gateway.example.com/api/v1/admin/auth/providers
   ```

   You should see: an entry with `"id": "employees"`, its `label` and `"login_url": "/api/v1/admin/auth/oidc/employees/start"`.

Do not use an email address as a substitute for `sub`.

If it fails, the startup errors name the cause:

| Error | Cause and fix |
| --- | --- |
| `at most 8 named OIDC providers` | Remove entries |
| `invalid named OIDC provider` | Fix the `id` (pattern, reserved name, duplicate) or the policy keys (label, epoch, links; an enabled provider needs at least one link) |
| `invalid named OIDC trust` | Check `issuer_url` length, `client_id`, and that `client_secret_env` names a variable holding at least 8 bytes |
| `invalid named OIDC callback` | The `redirect_url` path must be `/api/v1/admin/auth/oidc/<id>/callback` |
| `duplicate active OIDC issuer/client` | Another active profile, or the legacy `admin.oidc`, uses the same issuer and client |
| `named OIDC group policy required` | `oidc_group_policy` is on: give every active provider a `group_policy` |
| `named OIDC loopback requires admin.allow_insecure_http` | Set `admin.allow_insecure_http: true` for loopback development, or turn `allow_loopback_http` off |
| `invalid OIDC logout redirect` | Put `post_logout_redirect_url` on the same scheme and host as `redirect_url` |

:::caution[Local HTTP is for loopback development only]
Local HTTP is limited to explicit loopback development with both `allow_loopback_http: true` and `admin.allow_insecure_http: true`. It is not a private-network or production exception.
:::

Endpoint origins are exact HTTPS origins, not wildcard domains. Discovery, token and JWKS requests do not follow redirects.

## What can change without restart

**Console users → Named OIDC providers** and the administrative API expose the same declared/effective policy, override, source, current generation, version and base fingerprint.

| Fields | Change procedure |
| --- | --- |
| `label`, `disabled`, `session_epoch`, `subject_users`, `group_policy`, `scopes` | Complete versioned policy replacement through console/API, or reviewed YAML baseline |
| ID, issuer, client ID, secret reference, redirect, endpoint origins, loopback and post-logout redirect | Boot trust: edit YAML and restart; shown read-only/restart-required in the console/API |
| Secret value | Operator-owned Secret/ENV; never returned by a read or export |

A policy replacement supplies all five mutable fields, and `scopes` when the provider asks for more than `openid`:

- `group_policy: null` explicitly clears it; otherwise it contains `claim`, `match` (`any` or `all`) and `required_groups`.
- `scopes` absent or `[]` asks for `openid` alone; `null`, a list without `openid`, a duplicate or more than 16 scopes is refused with `400`. In the console it is **Requested scopes**, space separated.
- An enabled provider requires at least one valid explicit local-user link.
- With `oidc_group_policy` enabled, every active named provider also needs its explicit valid group restriction.

Groups restrict sign-in; they do not assign access.

### Who can change a policy

Only a builtin global administrator with current `oidc_providers:manage` authority may access the management API. Custom role ceilings and classified enterprise write restrictions still apply. An operator, viewer or team administrator does not inherit this authority.

Mutations require CSRF and current version/base guards, validate the whole resulting configuration and record a correlated metadata-only audit event. A stale version or unreviewed baseline drift is a conflict. Validation, authorization and CAS failures change no policy.

:::caution[A 503 after the commit is not a failed write]
If the database commit succeeds but the local configuration refresh fails, `503 configuration_sync_pending` explicitly means the policy **was committed**: read the catalog before attempting another mutation; do not replay the previous PUT blindly.
:::

### Override, revert and adopt base

A console override takes precedence over the declared YAML policy.

- **Revert** removes an existing override and returns to the declared policy; it does not delete the boot provider or its users.
- **Adopt base** explicitly accepts a reviewed changed YAML baseline. Do not use adoption to bypass reviewing the complete declared provider set.

A trust change or ID addition/removal uses a coordinated restart and reviewed base adoption; authentication remains closed while authority is unresolved.

### Rotating a client secret

Client secrets are captured by the named runtime generation. Replacing material under the same secret reference does not change a callback midway.

Every secret-material rotation **and rollback requires a deliberate `session_epoch`/security-generation change**. Deliver the intended material and coordinate replicas so they use the same trust, epoch and current secret.

A restart applies material but is never a substitute for durable revocation; restarting with an old secret and unchanged epoch is not a supported rotation/rollback procedure. A label edit does not recapture secret material or revoke sessions.

Preserve recovery access through an authorized named administrator or the explicitly configured bootstrap flow.

## API operations

All paths below have versioned canonical URLs. The **API access** menu contains runnable examples that discover the current ID and version rather than embedding a real secret or fictional user.

| Method and path | Result |
| --- | --- |
| `GET /api/v1/admin/auth/providers` | Anonymous, minimal `{id,label,login_url}` list |
| `GET /api/v1/admin/auth/oidc/{id}/start` | Browser redirect, with a provider-specific encrypted flow cookie |
| `GET /api/v1/admin/auth/oidc/{id}/callback` | Same-browser code/state callback; verified local session |
| `POST /api/v1/admin/auth/oidc/{id}/backchannel-logout` | Optional authentic IdP-signed logout, scoped to that provider |
| `GET /api/v1/admin/oidc-providers` | Private administration catalog |
| `GET /api/v1/admin/oidc-providers/{id}` | Declared/effective/override policy and boot trust detail |
| `PUT /api/v1/admin/oidc-providers/{id}` | Complete mutable-policy replacement |
| `DELETE /api/v1/admin/oidc-providers/{id}` | Remove an existing policy override |
| `POST /api/v1/admin/oidc-providers/adopt-base` | Adopt the reviewed declared baseline |

Request bodies:

| Call | Body |
| --- | --- |
| PUT | `{version, expected_base_fingerprint, provider}` |
| DELETE and adoption | `{version, expected_base_fingerprint}` |

Successful writes return 204: fetch the current catalog afterward. Reads are private/no-store; public login metadata includes no issuer, client/secret reference, subject map or administration fetch.

The browser renders labels as text and accepts only exact same-origin provider start paths.

## Identity, session and logout isolation

### What the callback verifies

The callback verifies the selected issuer, sole client audience, optional authorized-party claim, signature, expiry, nonce, PKCE, browser state and current durable provider generation.

A present authorization-response `iss` must match that issuer before code exchange. If trusted discovery declares support for this parameter, a missing `iss` is also refused.

Different providers have different callback paths, flow cookies and cryptographic binding domains; parallel browser flows cannot borrow another provider's state.

### How an identity resolves to a local user

Named identities resolve **only** through that provider's current `subject_users` map. Two realms with the same subject or email can map to different local users.

There is no email/domain merge, global SCIM `externalId` lookup, claim-to-role grant or automatic JIT creation on this path. An administrator may explicitly link an existing SCIM-created local user; that user's current active state remains authoritative. The [legacy JIT](/docs/features/jit-provisioning/) and singleton OIDC behavior are unchanged.

### What ends flows and sessions

Security edits advance persistent generations. Disable/re-enable, flag off/on, removal/recreation, mapping or group changes and baseline security drift cannot revive old flows or sessions by restoring an earlier value.

Local role, membership, disabled state and custom ceilings are checked against current storage. A delayed discovery or callback cannot issue authority after its generation is withdrawn. Label-only edits retain sessions.

### Logout

Optional [RP and backchannel logout](/docs/features/oidc-logout/) select the authenticated named provider. Another provider and legacy/local-token sessions are independent.

A logout token does not contain the gateway generation: a database-clock `iat` fence also considers the verifier's existing 30-second positive clock-skew allowance. Consequently, backchannel tokens are conservatively refused for up to 31 seconds after a security-generation change.

This is a timestamp/skew safeguard, not cryptographic proof of when the token was minted; an IdP retry is not promised. Configuration-triggered session invalidation is immediate, and local/RP sign-out remains available.

The tested [Keycloak logout profiles](/docs/features/oidc-logout/#named-providers-and-the-tested-keycloak-profile) distinguish session-specific notifications from subject-wide logout. Configure that distinction at the IdP; the gateway never guesses which unnotified sessions to revoke.

### Issued-at fence and failed logins

The named issued-at precheck matches the existing SQL five-minute-plus-30-second past and 30-second future fence; nonce/state freshness and durable authority remain independent checks.

A failed new login preserves a valid earlier session, with an explicit [console warning and finite diagnostics](/docs/features/oidc-vendors/#failed-sign-in-and-diagnostics). A page that still opens under the earlier cookie is not evidence that the new provider succeeded.

## Limits and failure behavior

- At most eight named providers; IDs match `[a-z][a-z0-9_-]{0,63}` and cannot be `oidc` or `saml`. Reject duplicate IDs and duplicate active issuer/client pairs, including the legacy profile.
- Labels: 80 UTF-8 bytes. Security epochs: 1–64 ASCII letters, digits, `_` or `-`.
- Up to 1,000 subject links per provider, each subject at most 255 UTF-8 bytes. Local user IDs are generated by the gateway.
- Up to 20 required groups, 256 UTF-8 bytes each, with a top-level claim name at most 64 bytes; reserved identity/security claim names are refused.
- At most eight extra trusted endpoint origins per provider. Management JSON is limited to 1 MiB. The API publishes the exact current limits.
- Existing bounded OIDC discovery, JWKS, token, callback admission and cancellation rules apply. Discovery failure, malformed state, invalid local authority or PostgreSQL outage issues no session. A flag or hidden button is never the authorization boundary.
- When the gateway cannot read a provider's state from PostgreSQL in time (2 s), the sign-in page says single sign-on could not be loaded instead of silently leaving the button out; `GET /api/v1/admin/auth/providers` reports how many in `sso_unavailable`, and the log has `oidc_provider_state_unavailable`. A provider that is disabled or off is left out without a word.
- An existing named-provider session whose lookup does not finish in time answers 503 `storage_unavailable`, not 401: the person stays signed in and the console offers to retry.

Request IDs and W3C trace context correlate safe start/callback activity, outbound calls and administrative audits. A newly issued named flow encrypts its origin IDs.

After validating the callback flow, the contextual `oidc_callback_origin` event joins `origin_request_id`, `origin_trace_id` and `origin_span_id` to the callback’s own IDs. Existing JSON and OTLP log export carry these fields; this profile does not claim a separate OTLP span-link implementation.

OAuth codes/state, verifiers, cookies, tokens, claims, secrets and subject maps are never telemetry payloads.

See [OIDC](/docs/features/oidc/), [groups](/docs/features/oidc-groups/), [logout](/docs/features/oidc-logout/), [access control](/docs/features/access-control/), [configuration parity](/docs/reference/configuration-parity/) and the [OpenAPI contract](/docs/api/).
