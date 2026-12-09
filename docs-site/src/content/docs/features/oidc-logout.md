---
title: "Logout with SSO"
description: "Two logout directions for those who sign in to the console through SSO:"
---

Two logout directions for those who sign in to the console through [SSO](/docs/features/oidc/):

| Feature | What it does | Flag |
| --- | --- | --- |
| **Backchannel logout** | The IdP notifies the gateway when the session ends there (logout, employee offboarding), and the console session drops on the next request, on any replica | [`oidc_backchannel_logout`](#oidc_backchannel_logout-flag) |
| **Sign out of the console and the IdP** | When you click sign out, the console also ends the session at the IdP | [`oidc_rp_logout`](#oidc_rp_logout-flag) |

Both affect only federated sessions. Local login, the bootstrap token and inference keys are not touched. A third flag, [`oidc_epoch_guard`](#oidc_epoch_guard-flag), makes the legacy session epoch monotonic.

## Backchannel logout

### `oidc_backchannel_logout` flag

| Field | Value |
| --- | --- |
| What it does | Revoke federated console sessions from signed IdP logout tokens |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the gateway serves the backchannel logout endpoint registered in the IdP ([step 4](#how-to-turn-it-on), and the [named-provider path](#named-providers-and-the-tested-keycloak-profile)); a valid signed logout token ends the matching sessions on the next request, on any replica; every federated session read queries the primary PostgreSQL |
| When off | the logout endpoints answer `404 feature_disabled` ("Backchannel logout disabled"); a logout at the IdP leaves the console session open until it expires or the user signs out |
| Requires | [`oidc_login`](/docs/features/oidc/#oidc_login-flag), `ui`, `console_users`, an OIDC profile and PostgreSQL; with the legacy `admin.oidc` profile, a new nonempty `session_epoch` |
| Change it | restart only: `oidc_backchannel_logout` is a startup flag; follow [Rollout and rollback](#rollout-and-rollback) |

```yaml
features:
  oidc_backchannel_logout: true
```

### How to turn it on

1. Apply the migration and choose a **new** `session_epoch`, the same on every replica.
2. Turn on the flag:

   ```yaml
   features:
     oidc_login: true
     oidc_backchannel_logout: true    # boot; requires PostgreSQL
   admin:
     oidc:
       # other OIDC login fields
       session_epoch: oidc-bc-rollout-v1
   ```

   `session_epoch` is required: an identifier of 1 to 64 characters (`A-Z`, `a-z`, digits, `_`, `-`). It is not a secret; it marks the generation of federated sessions (see [rollout](#rollout-and-rollback)).

3. Check the configuration and restart every replica:

   ```sh
   gateway validate
   ```

   You should see: `configuration valid`. Federated users have to sign in again.

4. In the IdP client, register the URL:

   ```text
   https://gateway.example.com/api/v1/admin/auth/oidc/backchannel-logout
   ```

5. End a test session at the IdP, then make a request from that console session.

   You should see: the console session is denied on the next request.

In Keycloak, configure the client's backchannel logout URL and include `sid` in the tokens to log out a specific session. If the IdP sends only `sub`, all of that user's sessions drop.

If it fails:

| Error | Fix |
| --- | --- |
| `oidc_backchannel_logout requires oidc_login, ui, console_users and PostgreSQL` | Turn on those flags, configure an OIDC profile and a PostgreSQL `storage.database_url_env` |
| `oidc_backchannel_logout requires a new nonempty admin.oidc.session_epoch` | Set `session_epoch` to 1–64 characters of `A-Z a-z 0-9 _ -` |
| `400` from the logout endpoint | The token is invalid or its `jti` was already used; check signature, audience and dates ([How it works](#how-it-works)) |
| `503` from the logout endpoint | Capacity, JWKS or database unavailable; nothing was treated as done |

Tested with Keycloak 26.4: an administrative logout in Keycloak brought down the console session on the next request. Google sign-in does not imply backchannel support.

### Named providers and the tested Keycloak profile

For a [named provider](/docs/features/oidc-providers/), register `/api/v1/admin/auth/oidc/{id}/backchannel-logout` instead of the legacy singleton URL. Its durable provider generation isolates this client/issuer from other profiles; local and legacy sessions are not implicitly revoked. Named forms are limited to 20 KiB (the legacy form limit is 64 KiB); both keep the 16 KiB token limit.

The validated Keycloak 26.4.0 profile supports two genuine notification shapes:

| Intended action | Keycloak client/operation | Gateway result |
| --- | --- | --- |
| End one SSO session | **Backchannel logout session required** enabled; end that session through its Sessions view or a separate `DELETE /admin/realms/{realm}/sessions/{sid}` request | The signed `sub`+`sid` event revokes that session on both replicas; the other SSO session stays valid |
| End every SSO session for this user/client | **Backchannel logout session required** disabled (`backchannel.logout.session.required=false`); administrative user logout | Keycloak sends a signed `sub`-only event; all matching user sessions in that named provider are revoked, while other profiles remain valid |

Keep this distinction when configuring Keycloak 26.4.0. Its administrative user-logout loop can reuse one logout authentication context and deduplicate notifications by client: with session-required enabled and two SSOs, the observed run removed both IdP sessions but sent only one SID notification. The gateway correctly revoked only the notified session.

The two configurations above were then tested with real signed notifications; no SID was discarded or replaced with a subject wildcard. See the pinned [logout context](https://github.com/keycloak/keycloak/blob/26.4.0/services/src/main/java/org/keycloak/services/managers/AuthenticationManager.java#L320) and [client deduplication](https://github.com/keycloak/keycloak/blob/26.4.0/services/src/main/java/org/keycloak/services/managers/AuthenticationManager.java#L479).

A valid `200` acknowledges processing of a signed notification, including a notification whose session was already absent. It does not assert that the IdP notified every session.

Preserve exact issuer/client/generation and every supplied `sub`/`sid`; never broaden a received SID event to work around missing IdP notifications. Named security changes also have the documented [timestamp/skew fence](/docs/features/oidc-providers/#identity-session-and-logout-isolation); this does not promise provider retries.

### How it works

The IdP sends a `POST` with `Content-Type: application/x-www-form-urlencoded` and a `logout_token` in the body. The signed token is the authentication; there is no cookie or CSRF.

The gateway validates:
- an RS256, ES256 or PS256 signature against the login JWKS (never against keys indicated in the token itself), issuer, audience and `azp`;
- `iss`, `aud`, `iat`, `exp`, `jti`, `events` with the backchannel logout event, and `sub` or `sid`;
- the absence of `nonce`, which distinguishes the logout token from an ID token;
- dates: `iat` at most 5 minutes in the past and at most 30 s in the future, `exp` in the future and up to 5 minutes after `iat`. Keep clocks synchronized.

| Result | Response |
| --- | --- |
| Valid, even for a session that no longer exists | `200` |
| Invalid token or repeated `jti` | `400` |
| Flag off | `404` |
| Capacity, JWKS or database unavailable | `503`; nothing is treated as done |

After the logout:
- the next request from that session is denied on any replica; requests already in progress may finish;
- a login that was in progress at the time of the logout does not recreate the session;
- the session cookie carries neither `sub`, `sid` nor tokens; the database stores only hashes.

The federated session queries the primary PostgreSQL on every request. A lagging read replica does not work for this.

### Limits

| Resource | Limit |
| --- | --- |
| Concurrent logouts per replica | 4; the excess gets 503 |
| Form / token / token header | 64 KiB / 16 KiB / 2 KiB |
| Total logout time | 10 s |
| Sessions, replays and tombstones | up to 100,000 of each in the database |
| Session duration | up to 8 hours |

Cleanup of expired records happens alongside logins and logouts, without a dedicated process. When the ceiling is reached, new sessions fail closed instead of deleting valid protection.

### Rollout and rollback

1. Apply the migration (additive).
2. Enable it with a **new** `session_epoch`, the same on every replica. Federated users have to sign in again.
3. Register the URL in the IdP and test signature, audience, dates, `sid`/`sub` and retry.
4. To turn it off, **preserve** the epoch or advance to another new one. Never remove it or go back to an old value: that could re-enable old cookies still within their 8 hours.
5. When re-enabling, advance the epoch again.

:::danger[Never delete the revocation tables]
Never delete the revocation tables to work around an outage: revoked sessions could become valid again.
:::

### Make the epoch monotonic

`oidc_epoch_guard` (off by default; requires `oidc_login` and PostgreSQL; read at startup) turns step 4 from a procedure into a check.

#### `oidc_epoch_guard` flag

| Field | Value |
| --- | --- |
| What it does | Keeps the legacy OIDC `admin.oidc.session_epoch` monotonic: startup records each new epoch in PostgreSQL and refuses an earlier one or a removed one, which would make retired session cookies valid again |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | startup checks the epoch against `gateway_oidc_session_epochs` and stops with `oidc session epoch check failed` on an earlier epoch, or an empty one after any was recorded; a never-used epoch is recorded and logged as `oidc_session_epoch_advanced` |
| When off | the check is skipped and nothing is recorded; the recorded history stays and applies again when the flag is back on |
| Requires | [`oidc_login`](/docs/features/oidc/#oidc_login-flag) and PostgreSQL (startup error `oidc_epoch_guard requires oidc_login and PostgreSQL`); it acts only on the legacy `admin.oidc` profile |
| Change it | restart only: `oidc_epoch_guard` is a startup flag |

```yaml
features:
  oidc_epoch_guard: true
```

A complete example with backchannel logout:

```yaml
features:
  oidc_login: true
  oidc_backchannel_logout: true
  oidc_epoch_guard: true
admin:
  oidc:
    session_epoch: "2026-11-a" # advance to a never-used value; never go back
```

- At startup the gateway checks the epoch first and records it only after every other startup step has passed, so a startup that fails later never advances the history and never blocks a rollback to the epoch before it.
- It records a SHA-256 digest of `admin.oidc.session_epoch` (never the value) in `gateway_oidc_session_epochs`, in order, under a database lock, so replicas starting together agree on one order.
- The **latest** epoch starts again. A **never-used** epoch becomes the latest and is logged as `oidc_session_epoch_advanced` with its sequence number.
- An **earlier** epoch, or an **empty** one after any was recorded, stops startup with `oidc session epoch check failed`, before the server listens. Advance to a new value instead.
- It covers the legacy `admin.oidc` profile; [named OIDC profiles](/docs/features/oidc-providers/) already keep monotonic database generations.
- Turning the flag off skips the check (and records nothing) until it is on again; the recorded history stays and still applies when it is.
- During a rolling update, replicas already running keep their epoch; a replica restarted with the old epoch after the new one was recorded is refused, which is the point. Roll forward, not back.
- Nothing is written until the flag is on.

## Sign out of the console and the IdP

### `oidc_rp_logout` flag

| Field | Value |
| --- | --- |
| What it does | End the identity provider session too when a federated console user signs out (RP-initiated logout) |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | signing out of a federated session clears the local cookie first, then returns an `end_session_url` that the console navigates to |
| When off | signing out ends only the local console session; the IdP session stays open. The same happens when the IdP's discovery publishes no end-session endpoint |
| Requires | [`oidc_login`](/docs/features/oidc/#oidc_login-flag) (startup error `oidc_rp_logout requires oidc_login`); optionally `post_logout_redirect_url` in the OIDC profile |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/oidc_rp_logout` when `feature_management` is on |

```yaml
features:
  oidc_rp_logout: true
admin:
  oidc:
    # other OIDC login fields
    post_logout_redirect_url: https://gateway.example.com/ui
```

### What the IdP receives

With `oidc_rp_logout`, signing out of a federated session returns an `end_session_url` and the console navigates to it. The URL comes from the IdP's discovery (a trusted origin) and carries the `client_id` and, if configured, a `post_logout_redirect_uri` on the console's origin.

The gateway does not store the ID token, so it does not send `id_token_hint`. Some providers ask for confirmation because of this (Keycloak asks "Do you want to log out?"), and those that require the hint keep their own session.

## General limits

- No front-channel logout. [SAML](/docs/features/saml/) Single Logout is a separate flag, [`saml_single_logout`](/docs/features/saml/#saml_single_logout-flag).
- The log records the request ID and the result, without IdP identifiers; it is not an immutable audit.

## See also

- [SSO](/docs/features/oidc/) and [group-based login](/docs/features/oidc-groups/).
- Specification: [OpenID Connect Back-Channel Logout 1.0](https://openid.net/specs/openid-connect-backchannel-1_0.html).
