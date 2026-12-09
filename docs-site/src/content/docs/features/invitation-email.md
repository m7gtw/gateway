---
title: "Invitations by e-mail"
description: "With invitation_email, a console invitation can go straight to the invitee over SMTP. The message carries only the single-use invitation link: never an API k..."
---

With `invitation_email`, a [console invitation](/docs/features/access-control/#invitations-and-import) can go straight to the invitee over SMTP. The message carries only the single-use invitation link: never an API key, a console token or a password.

When console single sign-on is configured, an invitation only **pre-provisions** the user, who then signs in through SSO; no console token is ever issued.

## `invitation_email` flag

| Field | Value |
| --- | --- |
| What it does | Send console invitations by e-mail over SMTP (STARTTLS or implicit TLS) with settings in YAML or the console; with SSO configured an invitation only pre-provisions the user, who signs in through SSO |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | an invitation with `email` is sent over SMTP and its answer carries no token or link; with console OIDC or SAML configured every new invitation is SSO-only; **Console users → Invitation e-mail** and `/api/v1/admin/invitation-email` manage the settings |
| When off | the settings routes answer `404 feature_disabled` ("Invitation e-mail is disabled"); an invitation with `email` answers `400 invalid_invitation` ("E-mail delivery requires invitation_email"); sign-ins through links that invitations created stop, and resume when the flag is back on |
| Requires | [`user_invitations`](/docs/features/access-control/#user_invitations-flag) (startup error `invitation_email requires user_invitations`) and PostgreSQL; `storage.provider_encryption_key_env` to store a password from the console |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/invitation_email` when `feature_management` is on |

```yaml
features:
  invitation_email: true
```

## How to turn it on

1. Put the SMTP password in an environment variable:

   ```sh
   export GATEWAY_SMTP_PASSWORD='<SMTP password>'
   ```

2. Turn on the flags and add the delivery block:

   ```yaml
   features:
     console_users: true
     user_invitations: true
     invitation_email: true          # operator control, default false; requires user_invitations and PostgreSQL
   admin:
     invitation_email:
       host: smtp.example.com
       port: 587
       tls: starttls                 # starttls (default) | implicit | plaintext
       username: gateway
       password_env: GATEWAY_SMTP_PASSWORD
       from: "m7gtw <gateway@example.com>"
       console_url: https://gateway.example.com
       default_expiry_hours: 72
       # Boot-only network trust, never editable from the console:
       allow_plaintext_loopback: false
       allowed_private_cidrs: []     # e.g. [10.0.0.0/8] for an internal relay
   ```

3. Check the configuration and restart:

   ```sh
   gateway validate
   ```

   You should see: `configuration valid`.

4. Send a [test message](#test-message) from **Send test**, or with `POST /api/v1/admin/invitation-email/test` and `{"to": "ops@example.com"}`.

   You should see: `{"delivered": true}`. On `{"delivered": false, "error_class": "…"}`, the class names the cause (see the classes in [Sending an invitation](#sending-an-invitation)).

The delivery settings can also be set, replaced and reverted in the console (**Console users → Invitation e-mail**) or through the API. A console override replaces the whole YAML delivery block; **Revert to YAML** drops it, together with its stored password.

### `admin.invitation_email` parameters

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `host` | — | DNS name or IP address | The SMTP server. It passes the same IP guard as alert webhooks: loopback, link-local and other private addresses are refused unless allowed below. |
| `port` | — | 1–65535 | Usually 587 for STARTTLS and 465 for implicit TLS. |
| `tls` | `starttls` | `starttls`, `implicit`, `plaintext` | `starttls`: the server **must** offer STARTTLS; if it does not, the send fails with `tls_required` before any credential or address is sent. `implicit`: TLS from the first byte. `plaintext`: accepted only for a loopback host with `allow_plaintext_loopback: true` (a local relay or a test). Certificates are verified against the system roots, TLS 1.2 or later. |
| `username` | empty | up to 256 characters, no control characters | With a username the gateway authenticates with `AUTH PLAIN`, always after TLS. |
| `password_env` (YAML) / `password` (console, API) | empty | an environment variable name (YAML) | In YAML, the name of the environment variable that holds the password. Set from the console, the password is encrypted and **write-only**; see [the stored password](#the-stored-password). |
| `from` | — | one address, with an optional display name | The sender. |
| `console_url` | — | absolute `https` URL without credentials, query or fragment; `http` only for a loopback host with `allow_plaintext_loopback` | The console the link opens; an optional path prefix is kept. The gateway never builds the link from the request's `Host` header. |
| `default_expiry_hours` | 72 | 1–168 | Used when an invitation omits `expires_in_hours`. |
| `allow_plaintext_loopback` (YAML only) | `false` | `true`, `false` | Allows `tls: plaintext` and an `http` console URL for loopback hosts. |
| `allowed_private_cidrs` (YAML only) | `[]` | up to 32 private canonical prefixes | The private ranges the SMTP host may resolve to. |
| `require_verified_email` (YAML only) | `true` | `true`, `false` | An SSO claim needs a verified e-mail from the identity provider (step 3 below); `false` restores claims by link possession alone when the IdP sends no e-mail. The settings API returns it under `trust`, and the console shows it. |

Changes apply on every replica at the next send: the settings are read from PostgreSQL each time. A block that only declares the boot trust is valid; the delivery settings can then come from the console alone.

A YAML value out of bounds stops the gateway at startup with an error that names the key, for example `invitation_email.port must be 1-65535`, `invitation_email.tls must be starttls, implicit or plaintext` or `invitation_email.console_url must be an absolute https URL without credentials, query or fragment`.

### The stored password

Set from the console, the password is encrypted with the control-plane provider key (`storage.provider_encryption_key_env`) and is **write-only**: the API and the console only say whether one is stored.

- An empty password on save keeps the stored one, but only while `host`, `port`, `tls` and `username` stay the same.
- Changing any of them answers `400 password_required` until the password is typed again or cleared, so a stored password can never be steered to another server.
- `clear_password` removes it.

## Sending an invitation

In **Console users → Invitations**, fill in the e-mail field and press **Send invitation**. Through the API, add `email`:

```http
POST /api/v1/admin/invitations
Content-Type: application/json
X-CSRF-Token: <token>

{"name": "Alice Example", "role": "team_viewer", "team_ids": ["team_platform"], "email": "alice@example.com"}
```

```json
{"invitation": {"id": "inv_…", "name": "Alice Example", "role": "team_viewer", "email": "alice@example.com", "status": "pending", "expires_at": "…"}, "emailed": true}
```

- The answer has **no token and no link**: an e-mailed invitation reaches only its recipient. Without `email`, the answer is unchanged (token and `accept_path` once).
- `expires_in_hours` is optional while `invitation_email` is on; it defaults to `default_expiry_hours`.
- The token is 32 random bytes. Only its SHA-256 is stored; it is single use, expires to the second and can be revoked from the list.
- If the SMTP server refuses or cannot be reached, the answer is `502 invitation_email_failed` with the class (`destination_rejected`, `tls_required`, `tls_failed`, `upstream_rejected`, `upstream_retryable`, `timeout`, `network`, `settings_invalid`) and the invitation is **revoked** in the same step, so no token that never arrived stays usable. Create it again once the cause is fixed.
- Bulk import does not send e-mail; it keeps returning links.

The message is plain text: a greeting with the invitee's name, the role, the link `<console_url>/ui/#invite=<token>`, the expiry in UTC and a warning not to forward it. The token travels in the URL fragment, which browsers never send to a server.

### The mail system sees the link

Anyone who can read the message can accept the invitation until it is used or expires: the sending relay, the recipient's mail provider, a forwarding rule, a mail archive or a security scanner that opens links. Keep the expiry short, revoke an invitation that went to a wrong address, and prefer SSO pre-provisioning (below), where the link alone is not enough to sign in.

## Test message

**Send test** (or `POST /api/v1/admin/invitation-email/test` with `{"to": "ops@example.com"}`) sends one fixed message, without any link, with the saved effective settings. The answer is `{"delivered": true}` or `{"delivered": false, "error_class": "…"}`. Only a global administrator (`users:manage`) can read, change or test the settings; operators, viewers and team roles are refused.

## With single sign-on: pre-provisioning

When console OIDC ([`oidc_login`](/docs/features/oidc/#oidc_login-flag) with `admin.oidc`) or SAML ([`saml_login`](/docs/features/saml/#saml_login-flag) with `admin.saml`) is configured, every invitation created while `invitation_email` is on is **SSO-only** (`"sso_only": true`, for e-mailed and link invitations alike):

1. The invitee opens the link. Accepting it creates no user and no token: the gateway answers `202 {"sso_required": true}` and sets a 15-minute claim cookie (`HttpOnly`, `Secure`, `SameSite=None`, sealed with the session key) that binds this browser to the invitation.
2. The console offers the console OIDC or SAML sign-in. At that sign-in, if the verified identity has no local user yet, the gateway creates the invited user with the invitation's role and teams (checked again at that moment), links that identity to it and marks the invitation accepted, in one transaction.
3. With `require_verified_email` (the default), a sign-in without a verified e-mail never claims an invitation.
   - For an e-mailed invitation, when the identity provider sends an e-mail at all (OIDC `email`; for SAML the e-mail attribute, `email` or `admin.jit.saml_email_attribute`), it must be verified and equal to the invited address.
   - Verified means OIDC `email_verified: true`; for SAML one value and, if configured, `admin.jit.saml_email_verified_attribute` set to `true`.
   - An unverified, multi-valued or different e-mail refuses the claim and the invitation stays pending.
   - Only with `require_verified_email: false` and no e-mail sent does possession of the link plus the federated sign-in complete it.
4. Later sign-ins resolve the user through that link, like a [JIT](/docs/features/jit-provisioning/) user. Role, teams and deactivation stay with the console.

What happens around a claim:

- An identity that already has a user ignores the claim.
- A refused or expired claim fails the sign-in with the generic federated failure, never falls through to JIT, and the invitation stays pending until it expires or is revoked.
- Every OIDC and SAML callback clears the claim cookie, whatever its outcome.
- The claim runs under the same federated MFA fence as a JIT creation.

Links created by an invitation are honored only while `invitation_email` is on, and links created by JIT only while [`federated_jit`](/docs/features/jit-provisioning/#federated_jit-flag) is on: turning one feature on never revives the users the other one's flag cut off.

Named OIDC providers ([`oidc_providers`](/docs/features/oidc-providers/#oidc_providers-flag)) keep their explicit subject links and do not claim invitations: they resolve a user only through a subject link an administrator declared and never create a user or a federated link, while a claim creates both. Invite such users directly and declare their subject link.

## Audit

Every step is in the identity audit trail (and its hash chain):

- `invitation.create`
- `invitation.email_sent`
- `invitation.email_failed` (which also revokes)
- `invitation.revoke`
- `invitation.accept` (with `:oidc` or `:saml` in the actor for an SSO claim)
- `invitation.expire` (recorded once by a sweep that runs every minute on each replica, actor `system`)
- `invitation_email.update` / `invitation_email.revert` for the settings

Logs record `invitation_email_sent`, `invitation_email_failed` with the class, `invitation_sso_accepted` and `invitation_sso_refused`, never the token, the address list or the password.

## Limits

- One recipient per invitation; no HTML, branding or localization of the message.
- No API mail providers yet, only SMTP.
- Delivery is synchronous (up to 20 seconds) and not retried: a temporary SMTP failure revokes the invitation, which you create again.
- The SSO claim needs the console's own OIDC or SAML login; named OIDC providers do not claim invitations (see above).
- An [organization admin](/docs/features/organization-admins/) sends invitations for its organization with the same settings.
- Turning `invitation_email` off stops sign-ins through the links it created, even with `federated_jit` on; turning it back on restores them.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/invitation-email` | The effective SMTP settings, their source and the YAML base; the password is never returned |
| `PUT /api/v1/admin/invitation-email` | Replaces the console override of the delivery settings at the current version |
| `DELETE /api/v1/admin/invitation-email` | Drops the console override and its stored password, so the YAML applies |
