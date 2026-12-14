---
title: "Just-in-time user provisioning"
description: "With federated_jit, the first OIDC or SAML login of a person who has no local user creates one, as long as the identity is on an allowlist. The new user wait..."
---

With `federated_jit`, the first [OIDC](/docs/features/oidc/) or [SAML](/docs/features/saml/) login of a person who has no local user creates one, as long as the identity is on an allowlist. The new user waits for an administrator: until approved, the login says the account is pending and nothing else.

It is created with the `user` role and **no teams**, exactly as [SCIM](/docs/features/scim/) creates users; nothing the identity provider sends grants a role or a team. Team memberships from IdP groups, including LDAP and Active Directory groups the provider reads, come from [`idp_team_sync`](/docs/features/idp-team-sync/) ([LDAP and Active Directory groups](/docs/features/ldap-groups/)).

## `federated_jit` flag

| Field | Value |
| --- | --- |
| What it does | Create a pending local user, user role and no teams, on the first federated login of an allowlisted identity |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | a first OIDC or SAML login of an allowlisted identity with no local user creates one (pending approval unless `require_approval: false`); the OIDC and SAML `subject_users` maps may then be empty |
| When off | an identity without a static link or SCIM link is refused at login; users already created stay as they are |
| Requires | `console_users`, `granular_rbac`, `team_scoped_console` and [`oidc_login`](/docs/features/oidc/#oidc_login-flag) or [`saml_login`](/docs/features/saml/#saml_login-flag); an `admin.jit` allowlist; PostgreSQL |
| Change it | restart only: `federated_jit` is a startup flag |

```yaml
features:
  federated_jit: true
```

## How to turn it on

1. Start from a working OIDC or SAML login.
2. Turn on the flag and set the allowlist:

   ```yaml
   features:
     federated_jit: true        # boot; requires console_users, granular_rbac, team_scoped_console and oidc_login or saml_login
   admin:
     jit:
       allowed_email_domains: [example.com]     # a verified e-mail of one of these domains, or
       allowed_groups: [/gateway-users]         # one of these groups
       # require_approval: true                 # default; false creates the user active (still without teams)
       # oidc_groups_claim: groups              # ID-token claim with the groups
       # saml_email_attribute: email            # assertion attribute with the e-mail
       # saml_groups_attribute: groups          # assertion attribute with the groups
       # saml_email_verified_attribute: ''      # optional attribute whose value must be "true" for the e-mail to count
       # max_pending: 1000                      # users waiting for approval; past it, new first logins are refused
   ```

3. Check the configuration, then restart the gateway:

   ```sh
   gateway validate
   ```

   You should see: `configuration valid`.

4. Sign in once with an allowlisted test identity that has no local user.

   You should see: the login says the account is pending, and **Console users** lists the new user as **Pending approval** ([Approving](#approving)).

### `admin.jit` parameters

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `allowed_email_domains` | `[]` | up to 50 unique lowercase DNS names | A verified e-mail of one of these domains admits the identity. The e-mail domain must match exactly: `sub.example.com` is not `example.com` |
| `allowed_groups` | `[]` | up to 50 unique groups, up to 256 bytes each, no control characters | One of these groups admits the identity, compared exactly (case-sensitive) |
| `require_approval` | `true` when omitted | `true`, `false` | `true`: a first login creates a pending user that an administrator approves; `false` creates the user active, still without teams |
| `oidc_groups_claim` | `groups` | a top-level claim name; identity, role and protocol claims are reserved | ID-token claim with the groups |
| `saml_email_attribute` | `email` | attribute `Name` of 1 to 256 characters from `A-Z a-z 0-9 _ : . / -` | Assertion attribute with the e-mail |
| `saml_groups_attribute` | `groups` | same as above, distinct from the other attributes | Assertion attribute with the groups |
| `saml_email_verified_attribute` | empty (optional) | same as above, distinct from the other attributes | Attribute whose value must be `true` for the e-mail to count |
| `max_pending` | `1000` when omitted | 1 to 100000 | A bound on the users waiting at once, not exact under concurrent first logins; past it, new first logins are refused |

With JIT enabled, the configured OIDC issuer must fit within 2048 UTF-8 bytes. SAML entity IDs have the same 2048-byte bound.

At least one domain or group is required; without an allowlist the gateway refuses to start. PostgreSQL holds the users and their links.

If it fails, the gateway refuses to start with one of these errors:

| Error | Fix |
| --- | --- |
| `federated_jit requires console_users, granular_rbac, team_scoped_console and oidc_login or saml_login` | Turn on the missing flags |
| `federated_jit requires admin.jit with at least one allowed e-mail domain or group` | Add `allowed_email_domains` or `allowed_groups` |
| `federated_jit requires an OIDC issuer of at most 2048 bytes` | Shorten `admin.oidc.issuer_url` |
| `admin.jit allows at most 50 e-mail domains and 50 groups` | Shorten the lists |
| `admin.jit.allowed_email_domains must be unique lowercase DNS names` | Lowercase the domains and remove duplicates |
| `admin.jit.allowed_groups must be unique nonempty UTF-8 strings up to 256 bytes without controls` | Remove duplicate, empty or oversized groups |
| `admin.jit.oidc_groups_claim must be a top-level claim name`, `admin.jit.oidc_groups_claim cannot reuse identity, role or protocol claims` | Pick another claim name |
| `admin.jit SAML attribute names must be distinct names of up to 256 characters` | Give each SAML attribute a different valid name |
| `admin.jit.max_pending must be 1-100000 (0 or omitted is 1000)` | Fix `max_pending` |

## What the identity provider must send

- **OIDC:** an e-mail counts only with `email_verified: true`.
  - When domains are listed, the gateway also asks for the `email` scope, which providers such as Google need to send it; enabling this changes the OIDC configuration and requires a new login.
  - Groups come from `oidc_groups_claim`; a claim that is not a list of up to 128 strings counts as no groups.
- **SAML:** the e-mail is the single value of `saml_email_attribute` and the groups the values of `saml_groups_attribute` (values of a repeated name merge), both from the signed assertion.
  - Values that do not fit (more than one e-mail, more than 128 groups, an invalid group) count as absent, so they only narrow admission.
  - Attributes are read only for JIT: a statically mapped login never depends on them.
  - The assertion is spent before anything is created, so a replayed response never creates a user.
  - The NameID must be persistent, as for every SAML login.

:::caution[SAML carries no standard verified flag]
**The IdP must release only verified or administrator-managed e-mails**, because SAML carries no standard verified flag: an e-mail a user can change unverified would let them match a domain. If the IdP sends one, set `saml_email_verified_attribute` and only `true` counts.
:::

The identity is the protocol, the issuer (OIDC) or IdP entity (SAML), and the subject (OIDC `sub` or SAML NameID). A static `subject_users` entry and a SCIM link take precedence over JIT.

## Approving

**Console users** lists the new user as **Pending approval**, created on first OIDC or SAML login. The same person signing in through both protocols is two identities, so two users, each decided on its own.

- **Approve** enables it.
- **Reject** keeps it disabled for good: JIT never recreates that identity and SCIM cannot reactivate the user.

A static `subject_users` entry or a SCIM link for the same subject still takes precedence, as everywhere else. The API is `POST /api/v1/admin/users/{id}/approve` and `/reject`, with the `users:manage` permission.

Approval alone does not open the console: like every `user`, the account needs a team, which an administrator assigns in **Console users**. The display name is the e-mail the IdP asserted, so check it against the IdP before approving: names are not unique. Disabling it later ends its sessions as for any user.

## Limits

- No role, team or permission comes from the identity provider, by design; use [SCIM groups](/docs/features/scim/#groups) for teams that follow the IdP.
- A person removed from the group or domain in the IdP keeps the local user; disable it in the console, or use SCIM.
- Decision 3 (the IdP never grants a team) is revised for team membership only by [IdP groups to team membership](/docs/features/idp-team-sync/) ([`idp_team_sync`](/docs/features/idp-team-sync/#idp_team_sync-flag)): mapped groups add and remove `idp:` member memberships. The IdP still never grants a role.
- Real acceptance covered Keycloak; other providers follow the same claims and attributes but have not been certified.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `POST /api/v1/admin/users/{id}/reject` | Rejects a pending user created by a first SSO login |
