---
title: "Provisioning with SCIM"
description: "The IdP (Entra ID, Okta, authentik, Keycloak with an extension) creates and deactivates console users on its own. When someone leaves the company and is deac..."
---

The IdP (Entra ID, Okta, authentik, Keycloak with an extension) creates and deactivates console users on its own. When someone leaves the company and is deactivated in the IdP, their console session drops on the next request and that person's keys stop working.

With SCIM groups, teams can also come from the IdP, once an admin links each group to a team.

| Resource | Flag |
| --- | --- |
| Users (`/scim/v2/Users`) | [`scim`](#scim-flag) |
| Groups linked to teams (`/scim/v2/Groups`) | [`scim_groups`](#scim_groups-flag) (requires `scim` and `team_management`) |

:::note[No SCIM attribute grants a role]
`roles`, `title` and similar attributes are accepted and discarded. Roles and teams are decided in the console.
:::

## SCIM flags

### `scim` flag

| Field | Value |
| --- | --- |
| What it does | SCIM 2.0 provisioning of console users by the identity provider (never grants roles or teams) |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the IdP creates, reads and deactivates users at `/scim/v2/Users` with the provisioning token; on OIDC login the SCIM `externalId` link wins over `subject_users`, which may then be empty |
| When off | the `/scim/v2` routes answer `404` ("SCIM provisioning is disabled"); users already provisioned keep their state |
| Requires | `console_users`, `granular_rbac` and `admin.scim_token_sha256_env` naming a SHA-256 digest distinct from the admin and viewer tokens (startup errors `scim requires console_users, granular_rbac and admin.scim_token_sha256_env` and `scim requires a distinct SHA-256 provisioning token`); PostgreSQL holds the users |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/scim` when `feature_management` is on |

```yaml
features:
  scim: true
```

### `scim_groups` flag

| Field | Value |
| --- | --- |
| What it does | SCIM 2.0 groups from the identity provider; a group grants member access to a team only after an administrator binds it in the console |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the IdP manages groups and members at `/scim/v2/Groups`; **Console users → SCIM groups** and `PUT /api/v1/admin/scim-groups/{id}/team` bind a group to a team |
| When off | `/scim/v2/Groups` answers `404` ("SCIM groups are disabled") and the console routes answer `404 feature_disabled`; an IdP that still pushes groups fails its group sync |
| Requires | `scim` and [`team_management`](/docs/features/access-control/#team_management-flag) (startup error `scim_groups requires scim and team_management`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/scim_groups` when `feature_management` is on |

```yaml
features:
  scim_groups: true
```

## How to enable it

1. Generate a random provisioning token for the IdP and store only its SHA-256 hex digest in the gateway's environment:

   ```sh
   TOKEN=$(openssl rand -hex 32)
   export GATEWAY_SCIM_SHA256=$(printf %s "$TOKEN" | shasum -a 256 | cut -d' ' -f1)
   ```

2. Turn on the flags and name the variable:

   ```yaml
   features:
     console_users: true
     granular_rbac: true   # the user role only exists with granular RBAC
     scim: true
     scim_groups: true     # optional
   admin:
     scim_token_sha256_env: GATEWAY_SCIM_SHA256
   ```

3. Check the configuration and restart:

   ```sh
   gateway validate
   ```

   You should see: `configuration valid`.

4. In the IdP, point the base URL to `https://gateway.example.com/scim/v2` and give it the token.
5. Ask the gateway for its SCIM capabilities with the token:

   ```sh
   curl -s -H "Authorization: Bearer $TOKEN" https://gateway.example.com/scim/v2/ServiceProviderConfig
   ```

   You should see: a `200` JSON document with `"schemas": ["urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"]`, `"patch": {"supported": true}` and `"bulk"` not supported.

   If it fails: `404` ("SCIM provisioning is disabled") means the flag is off; `401` ("Invalid provisioning token") means the token's digest does not match `GATEWAY_SCIM_SHA256`; `503` ("SCIM provisioning needs storage") means PostgreSQL is not configured.

About the token and the flag:

- The IdP authenticates with `Authorization: Bearer <token>`. The gateway stores only the token's SHA-256: put its hex digest in `GATEWAY_SCIM_SHA256`, the variable `admin.scim_token_sha256_env` names in the shipped YAML (or in a file, with `GATEWAY_SCIM_SHA256_FILE`). It must be different from the admin and viewer tokens.
- The flag can be turned on and off without a restart, in **Settings & sources**. When it is off, the routes respond 404.

## Users

| Route | Support |
| --- | --- |
| `GET /scim/v2/ServiceProviderConfig` and `/ResourceTypes` | Yes |
| `GET /scim/v2/Users` | Filters `userName eq "..."` and `externalId eq "..."`; `startIndex`/`count` up to 200 |
| `POST /scim/v2/Users` | Creates an active user, with the `user` role and **no teams** |
| `GET /scim/v2/Users/{id}` | Yes |
| `PATCH` / `PUT /scim/v2/Users/{id}` | Only `active` (`true`/`false`, or Entra ID's `"True"`/`"False"`) |
| `DELETE /scim/v2/Users/{id}` | Deactivates; history and audit are kept |

Any other filter is refused with `invalidFilter`, because an ignored filter would return every user.

- **`externalId` = the IdP's `sub`.** On [OIDC](/docs/features/oidc/) login, the SCIM link wins over the `subject_users` map, which can stay empty.
- A provisioned user can only sign in through SSO: their local token is random and is never returned.
- **Without a team, login is denied.** Assign a team in the console or use groups.
- **Deactivate** (`active=false` or `DELETE`): sessions drop on the next request, and the keys the user [owns](/docs/features/identity-ownership/) are refused. One case is refused with `409` and a `detail` starting with `last_administrator`: the user is the gateway's only active global administrator and no shared admin token is configured ([keeping an administrator](/docs/features/setup-token/#keeping-an-administrator)).
- **Reactivate** (`active=true`): only users deactivated through SCIM come back, with the same role, teams and keys.
  - Keys revoked by an admin and old sessions stay invalid.
  - A user deactivated by an admin in the console gets `400 mutability`.
  - The keys work again at once on the replica that handled the request, and within 5 seconds on the others (a replica briefly remembers a key it found unusable).
- `userName` and `externalId` are unique and immutable; creating again returns `409 uniqueness`, including for simultaneous creations.

In the console, **Console users** marks users managed by the IdP with "Provisioned by SCIM".

## Groups

With `scim_groups`, the IdP manages groups and members at `/scim/v2/Groups` (list with the `displayName eq` and `externalId eq` filters, create, read, `PUT`, `PATCH` of members and name, delete), in the Entra ID, Okta and authentik formats.

The effect is decided in the console:
1. The group arrives from the IdP and is stored **without granting anything**.
2. A global admin links the group to a team in **Console users → SCIM groups** (or `PUT /api/v1/admin/scim-groups/{id}/team`).
3. From then on, the group's members are **members** of that team. A group never grants the admin role.

- Removing someone from the group in the IdP revokes access immediately, without touching teams assigned by hand.
- A `PATCH` applies its operations in order, as RFC 7644 specifies. `{"op":"remove","path":"members"}` with no `value` (or `"value": null`) removes every member: `remove` then `add` of a member keeps only that member, and `add` then `remove` with no value leaves none. Sending the same `PATCH` again leaves the same members.
- Teams assigned by hand take precedence over group teams; an `admin` membership only exists when assigned by hand.
- A group does not bring into the team a user created by hand in the console (`400 invalidValue`).
- A group links to one team.

## Audit

Creation and deactivation go into the identity audit with `actor = scim` and the call's `X-Request-Id`.

## Tested with authentik 2025.10

With authentik's native SCIM client and the default user and group mappings:
- the created user arrived through `POST /Users`, with `externalId` equal to the OIDC provider's `sub`;
- login only worked after the user had a team;
- deactivating in authentik dropped the open session (401 on the next request), and reactivating restored the role, team and keys;
- the group arrived and only granted access after it was linked; removing and adding members in authentik revoked and granted access immediately.

Things to watch for in authentik:
- it rejects emails on reserved domains (`.test`, `.example`) before calling the gateway;
- it does not propagate group deletion: remove the members or unlink the group in the console before deleting it;
- without `scim_groups`, remove the group mapping, or the sync fails on `/Groups` (404).

## Limits

- No Bulk, sorting, ETag, password or nested groups.
- SCIM does not create users on first login; that is [JIT provisioning](/docs/features/jit-provisioning/) ([`federated_jit`](/docs/features/jit-provisioning/#federated_jit-flag)), where an administrator approves each new federated user. SCIM-provisioned users can sign in with [OIDC](/docs/features/oidc/); [SAML](/docs/features/saml/) needs an explicit NameID binding.
- Entra ID and Okta have not been connected; the tests use requests in their formats.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/scim-groups` | The groups the identity provider pushed, with their team binding |

## See also

- [SSO](/docs/features/oidc/).
- [Access control](/docs/features/access-control/).
