---
title: "SSO login (OIDC)"
description: "Console users sign in with their corporate account (Google, Keycloak, Okta, authentik, Auth0, or any OpenID Connect provider), with no new password to manage..."
---

Console users sign in with their corporate account (Google, Keycloak, Okta, authentik, Auth0, or any OpenID Connect provider), with no new password to manage. The gateway never sees the user's password and never returns provider tokens to the browser. Flag: `oidc_login`.

What SSO does **not** do: grant a role or access. Whoever signs in is a local gateway user, with the role and teams an admin assigned. The provider's email, domain, groups, and roles do not promote anyone.

:::note[SSO by itself is not MFA]
Optional [federated MFA policy](/docs/features/federated-mfa/) adds signed assurance and login-time freshness checks to configured legacy or named providers. Policies and their durable epochs are managed separately from issuer/client trust; local login paths retain their own controls.
:::

| Related feature | Flag | Guide |
| --- | --- | --- |
| Restrict login to IdP groups | [`oidc_group_policy`](/docs/features/oidc-groups/#oidc_group_policy-flag) | [Groups](/docs/features/oidc-groups/) |
| End the console session when the IdP logs out | [`oidc_backchannel_logout`](/docs/features/oidc-logout/#oidc_backchannel_logout-flag) | [Logout](/docs/features/oidc-logout/) |
| Also sign out of the IdP when signing out of the console | [`oidc_rp_logout`](/docs/features/oidc-logout/#oidc_rp_logout-flag) | [Logout](/docs/features/oidc-logout/#sign-out-of-the-console-and-the-idp) |
| Create and deactivate users from the IdP | [`scim`](/docs/features/scim/#scim-flag) | [SCIM](/docs/features/scim/) |
| Create a pending user on the first federated login | [`federated_jit`](/docs/features/jit-provisioning/#federated_jit-flag) | [JIT provisioning](/docs/features/jit-provisioning/) |

The existing `admin.oidc` profile remains supported unchanged. [Named providers](/docs/features/oidc-providers/) add an opt-in multi-provider path; its explicit mapping does not inherit the legacy SCIM externalId or JIT lookup.

Their [Google/Microsoft setup](/docs/features/oidc-vendors/) has separate named-vendor admission switches and exact trust requirements; those switches do not disable this legacy singleton.

## `oidc_login` flag

| Field | Value |
| --- | --- |
| What it does | Federated OIDC login bound to existing named console users |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the login screen shows the SSO button with the configured `label`, and `GET /api/v1/admin/auth/providers` lists the provider; the gateway calls the provider's discovery, token and JWKS endpoints during a login |
| When off | `GET /api/v1/admin/auth/providers` returns an empty list, and the start and callback routes answer `404 feature_disabled` ("OIDC login disabled"); local login and the admin bootstrap token keep working |
| Requires | `ui`, `console_users` and an `admin.oidc` profile (or [named providers](/docs/features/oidc-providers/)); otherwise startup stops with `oidc_login requires ui, console_users and admin.oidc`. PostgreSQL comes with `console_users`, which refuses to start without a database (`PostgreSQL is required: set GATEWAY_DATABASE_URL ...`) |
| Change it | restart only: `oidc_login` is a startup flag; set it in the YAML and roll the gateway out |

```yaml
features:
  oidc_login: true
```

## How to turn it on

This legacy profile uses one issuer. To offer several providers side by side, use [named OIDC providers](/docs/features/oidc-providers/); each profile has its own trust and explicit local-user links.

1. Register a confidential client at the provider, with the exact callback `https://<console host>/api/v1/admin/auth/oidc/callback` as its redirect URI (provider notes are [below](#keycloak)).
2. Put the client secret in an environment variable or Secret, never in the YAML or the browser. The value must be at least 8 bytes.

   ```sh
   export GATEWAY_OIDC_CLIENT_SECRET='<client secret from the provider>'
   ```

3. Find the `usr_…` ID of each local user who may sign in (it appears in **Console users**), and the provider's immutable `sub` for that person.
4. Turn on the flags and add the `admin.oidc` block:

   ```yaml
   features:
     ui: true
     console_users: true
     oidc_login: true          # boot
   admin:
     oidc:
       label: Corporate SSO
       issuer_url: https://identity.example.com/realms/company
       client_id: m7gtw
       client_secret_env: GATEWAY_OIDC_CLIENT_SECRET
       redirect_url: https://gateway.example.com/api/v1/admin/auth/oidc/callback
       allowed_endpoint_origins: []
       allow_loopback_http: false
       subject_users:
         immutable-idp-subject: usr_0123456789abcdef0123456789abcdef
   ```

5. Check the configuration, then restart or roll out the gateway (`oidc_login` is a boot flag; PostgreSQL is required through `console_users`).

   ```sh
   gateway validate
   ```

   You should see: `configuration valid`.

6. Open the console login screen.

   You should see: the SSO button with the configured `label`.

About the links and recovery:

- `subject_users` links the provider's `sub` to a local user. With [SCIM](/docs/features/scim/), the link comes from provisioning and the map can stay empty; the SCIM link wins over the map.
- Local login and the admin bootstrap token keep working, for recovery.

If it fails, the most common errors are:

| Error | Cause and fix |
| --- | --- |
| `oidc_login requires ui, console_users and admin.oidc` | Turn on `ui` and `console_users`, and add the `admin.oidc` block (or named providers) |
| `OIDC requires label, client ID and client secret environment variable` | Set `label` (1–80 bytes) and `client_id` (at most 512 bytes); the variable named in `client_secret_env` must hold at least 8 bytes |
| `OIDC redirect must use canonical callback path` | The `redirect_url` path must be exactly `/api/v1/admin/auth/oidc/callback` |
| `OIDC requires HTTPS except explicit loopback development` | Use `https://` URLs, or follow [Local development](#local-development) |
| `OIDC URL must be absolute and have no credentials, query or fragment` | Remove the user, `?query` or `#fragment` part from the URL |
| `OIDC requires 1–1000 explicit subject mappings (or scim, or federated_jit)` | Add at least one `subject_users` entry, or turn on `scim` or `federated_jit` |
| `OIDC scopes must include openid` (or `must be unique`, `allow at most 16 entries`, `an OIDC scope is 1–64 RFC 6749 scope-token characters`) | Fix `scopes`: name `openid`, list each scope once, at most 16, without spaces or quotes |
| `OIDC mapping requires immutable subject and existing usr_ ID` | Each value must be a `usr_` followed by 32 lowercase hex characters, and each subject 1–255 bytes |
| `400 invalid_origin` ("OIDC origin does not match configured redirect") | Open the console on the host of `redirect_url` |

### `admin.oidc` reference

Every key is boot trust: set it in the YAML and roll the gateway out.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `label` | required | 1–80 bytes, not blank | Text of the SSO button |
| `issuer_url` | required | absolute HTTPS URL; no credentials, query or fragment | The provider's issuer, compared byte for byte with the token's `iss` (keep a trailing slash if the provider publishes one) |
| `client_id` | required | 1–512 bytes | The confidential client registered at the provider |
| `client_secret_env` | required | name of an environment variable (or Secret key) whose value is at least 8 bytes | Holds the client secret |
| `redirect_url` | required | absolute URL whose path is `/api/v1/admin/auth/oidc/callback`, on the console origin | The callback registered at the provider |
| `post_logout_redirect_url` | empty | absolute URL with the same scheme and host as `redirect_url` | Where the provider sends the browser after an RP-initiated logout; must be on the console origin |
| `allowed_endpoint_origins` | `[]` | up to 8 exact HTTPS origins, no path | Extra origins the discovery document may point token and JWKS endpoints to |
| `allow_loopback_http` | `false` | `true`, `false` | Allows `http://localhost` for local development only; also requires `admin.allow_insecure_http: true` and a loopback redirect |
| `subject_users` | `{}` | 1–1000 entries of subject (1–255 bytes) to `usr_` + 32 hex; may be empty when `scim` or `federated_jit` links users | Map of the provider's immutable `sub` to an existing `usr_…` ID |
| `session_epoch` | empty | 1–64 characters of `A-Z a-z 0-9 _ -` | Changing it ends every console session this provider created |
| `scopes` | `[]`, which asks for `openid` | up to 16 unique [scope tokens](#scopes) of 1–64 printable ASCII characters without space, `"` or `\`; must include `openid` | The whole scope request of the sign-in. Changing it ends every console session this provider created |

The `group_policy` key of `admin.oidc` is described in [Groups](/docs/features/oidc-groups/).

### Scopes

By default the sign-in asks for the `openid` scope alone, plus `email` when [JIT provisioning](/docs/features/jit-provisioning/) admits by e-mail domain. Some providers put a claim in the ID token only when its scope is asked for: Dex sends `groups` only for the `groups` scope, which [IdP groups to teams](/docs/features/idp-team-sync/) and [group restrictions](/docs/features/oidc-groups/) read. List the whole request in `scopes`:

```yaml
admin:
  oidc:
    scopes: [openid, profile, email, groups]
```

- **The list is the whole request.** It must include `openid`, without which the provider issues no ID token. `email` is still added when JIT admits by e-mail domain and the list lacks it.
- **Bounds.** At most 16 scopes, each 1–64 characters of RFC 6749's scope-token syntax (printable ASCII without space, `"` or `\`), each once. `gateway validate` refuses anything else.
- **A scope is a request, not a grant.** The provider decides what it releases; no claim gives a local role.
- **It is part of the client.** Changing it ends the console sessions this provider created, as a client change does.
- **Where to set it.** `admin.oidc` is boot trust: the YAML, then a rollout. A [named provider's](/docs/features/oidc-providers/#what-can-change-without-restart) `scopes` can also be replaced from the console or the API.

### Keycloak

- A confidential OIDC client, with Standard Flow and PKCE S256 required.
- Only the exact redirect URI above, no wildcard.
- The realm's exact issuer, with `/realms/<realm>`.

Keycloak can broker Google social login; in that case the gateway trusts Keycloak's issuer.

### Google directly

A web-type OAuth client, with the exact callback:

```yaml
issuer_url: https://accounts.google.com
allowed_endpoint_origins:
  - https://oauth2.googleapis.com
  - https://www.googleapis.com
```

Allow only the origins that discovery publishes (token and JWKS live on other hosts). Domain wildcards are not accepted. The gateway requests only the `openid` scope unless [`scopes`](#scopes) says otherwise.

### authentik and Auth0

The issuer may end in `/` (`…/application/o/<slug>/` in authentik, `https://tenant/` in Auth0). In authentik, configure an **RSA signing key** on the OAuth2 provider: without it, the ID token is signed with HS256, which the gateway refuses.

### Local development

HTTP only with `allow_loopback_http: true`, `admin.allow_insecure_http: true`, and a callback on `localhost` or a loopback IP. A private-network host is not an exception. Never in production.

## How it works

- **Flow:** Authorization Code with PKCE S256, `state` and `nonce`, discovery, and JWKS. The code is exchanged on the backend.
- **Identity:** the issuer + `sub` pair. The `sub` is immutable; the email is not used as a shortcut.
- **ID token validation:** RS256, ES256, or PS256 signature via JWKS, exact issuer, audience, expiration, subject, and nonce.
- **Session:** the user's role, teams, and status are reread from PostgreSQL on every request. Deactivating the user or changing the role takes effect on the next request.
- **Configuration change:** changing the issuer, client, endpoints, redirect, secret, or links invalidates federated sessions.
- **Failure:** the browser goes back to `/ui/#login=failed`, with a generic message; API calls get a JSON 401. Provider details do not leak.

Endpoints:

| Endpoint | What it does |
| --- | --- |
| `GET /api/v1/admin/auth/providers` | Minimal public list `{providers:[{id,label,login_url}]}`; empty with the flag off |
| `GET /api/v1/admin/auth/oidc/start` | Starts the login and redirects to the provider |
| `GET /api/v1/admin/auth/oidc/callback` | Receives `code` and `state`, creates the session, and returns to `/ui` |

The flow cookie is encrypted (AES-GCM), HttpOnly, SameSite=Lax, valid for five minutes, and contains no tokens. No provider token is stored.

## Limits

- Up to four simultaneous callbacks per process; the excess gets 503 and the user tries again.
- Discovery, token, and JWKS: HTTPS on the issuer's origin or on the explicit list, no redirects, 8 s per HTTP call, 10 s in total, up to 1 MiB.
- Signing out of the console ends the local session. To reflect a logout done in the IdP, turn on [backchannel logout](/docs/features/oidc-logout/); to also sign out of the IdP, [RP logout](/docs/features/oidc-logout/#sign-out-of-the-console-and-the-idp).
- This legacy singleton was tested against real Keycloak 26.4 and authentik 2025.10. The separate [named Google/Microsoft profiles](/docs/features/oidc-vendors/) have real Web-client/account qualification; that does not retrospectively certify this singleton or Okta.
- First-login user creation is opt-in: [JIT provisioning](/docs/features/jit-provisioning/) creates a pending user, with the user role and no teams, for allowlisted identities; or use [SCIM](/docs/features/scim/). For a SAML-only IdP, see [SAML](/docs/features/saml/).

## See also

- [Access control](/docs/features/access-control/): roles and permissions.
- [Security](/docs/security/security/).
- References: [Google OpenID Connect](https://developers.google.com/identity/openid-connect/openid-connect), [Keycloak OIDC](https://www.keycloak.org/securing-apps/oidc-layers), [RFC 9700](https://www.rfc-editor.org/rfc/rfc9700.html).
