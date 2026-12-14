---
title: "IdP groups to team membership"
description: "With idp_team_sync, exact group IDs from your identity provider decide part of each user's team memberships: an OIDC claim, a SAML attribute or SCIM groups...."
---

With `idp_team_sync`, exact group IDs from your identity provider decide part of each user's **team memberships**: an OIDC claim, a SAML attribute or SCIM groups. A mapped group makes its members **members** of an existing team.

- Every membership records where it came from, `manual` or `idp:<group id>`.
- A sync adds and removes only `idp:` memberships and never touches manual ones.
- The IdP never grants a console role (admin, viewer, operator, team admin) and never creates a team: groups to roles stay out of scope, as decided in [JIT provisioning](/docs/features/jit-provisioning/).

LDAP or Active Directory groups reach the gateway through the identity provider that reads the directory (Keycloak, Microsoft Entra ID, Okta): see [LDAP and Active Directory groups](/docs/features/ldap-groups/).

## `idp_team_sync` flag

| Field | Value |
| --- | --- |
| What it does | Map exact IdP group IDs (OIDC claim, SAML attribute or SCIM groups) to existing teams as member memberships tagged `idp:<group>`; a sync at sign-in or on a SCIM update adds and removes only those, never manual memberships, and never creates a team or grants a role |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | each sync from the configured `source` adds and removes `idp:` memberships; **Console users → IdP groups to teams** and `/api/v1/admin/idp-team-sync` edit the mapping; a console edit of a synced user keeps its synced memberships |
| When off | the mapping routes answer `404 feature_disabled` ("IdP team sync is disabled") and no sync runs; existing synced memberships stay in force until a console edit or the user's next sync after the flag is back on |
| Requires | `console_users`, `team_management` and `team_scoped_console`; an IdP source, [`oidc_login`](/docs/features/oidc/#oidc_login-flag), [`saml_login`](/docs/features/saml/#saml_login-flag) or [`scim_groups`](/docs/features/scim/#scim_groups-flag); PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/idp_team_sync` when `feature_management` is on |

```yaml
features:
  idp_team_sync: true
```

## How to turn it on

1. Create the teams in the console; the IdP never creates one.
2. Turn on the flags and add the mapping:

   ```yaml
   features:
     console_users: true
     team_management: true
     team_scoped_console: true
     oidc_login: true                 # or saml_login, or scim_groups (source: scim)
     idp_team_sync: true              # operator control, default false; requires PostgreSQL
   admin:
     idp_team_sync:
       source: login                  # login (OIDC claim / SAML attribute at sign-in) or scim
       oidc_groups_claim: groups      # top-level ID-token claim with an array of strings
       saml_groups_attribute: groups  # assertion attribute; its values are merged
       mappings:
         - {group: "gateway-engineering", team: team_platform}
         - {group: "00000000-1111-2222-3333-444444444444", team: team_research}   # Entra object ID
   ```

3. Check the configuration and restart:

   ```sh
   gateway validate
   ```

   You should see: `configuration valid`.

4. Sign in as a `user` or `team_viewer` in a mapped group (with `source: login`).

   You should see: in **Console users**, that user's team shows `team_platform (IdP group gateway-engineering)`, and `memberships[].source` is `idp:gateway-engineering`.

The mapping can also be edited, and reverted to YAML, in **Console users → IdP groups to teams** or with `GET`/`PUT`/`DELETE /api/v1/admin/idp-team-sync` (global admin, `users:manage`, CSRF, versioned).

### `admin.idp_team_sync` parameters

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `source` | `login` | `login`, `scim` | `login`: each console OIDC or SAML sign-in syncs the user from the groups of that sign-in. `scim`: each SCIM group change syncs every user it adds or removes. Only one source drives the sync, so two sources can never undo each other. |
| `oidc_groups_claim` | `groups` | a top-level claim name; identity and protocol claims (`sub`, `email`…) are refused | The ID-token claim with the groups. |
| `saml_groups_attribute` | `groups` | an attribute name of up to 256 characters | The assertion attribute with the groups. |
| `mappings[].group` | — | 1–256 bytes, no control characters | The **exact** group ID, compared byte for byte: no prefixes, globs or case folding. For SCIM, a group is identified by its `externalId`, or by its `displayName` when the IdP sent none. |
| `mappings[].team` | — | an existing team ID | The console and the API refuse a team that is not active; a YAML mapping to a missing or deleted team is skipped at sync time. |

Up to 200 mappings, with no repeated group and team pair. One group may map to several teams and several groups to one team.

If it fails, the gateway refuses to start with one of these errors:

| Error | Fix |
| --- | --- |
| `idp_team_sync requires console_users, team_management and team_scoped_console` | Turn on the missing flags |
| `idp_team_sync requires oidc_login, saml_login or scim_groups` | Turn on an IdP source |
| `idp_team_sync.source must be login or scim` | Fix `source` |
| `idp_team_sync.oidc_groups_claim must be a top-level claim name`, `idp_team_sync.oidc_groups_claim cannot reuse identity or protocol claims` | Pick another claim name |
| `idp_team_sync allows at most 200 mappings` | Shorten the list |
| `idp_team_sync.mappings must not repeat a group and team pair` | Remove the duplicate |

## What a sync does

For one user, from the groups the IdP asserts now:

- **Add:** each mapped team the user does not hold yet becomes a `member` membership tagged `idp:<group>`.
- **Remove:** each `idp:` membership whose group is no longer asserted is deleted. A claim that is missing or malformed counts as no groups, so it can only remove.
- **Keep manual:** a team the user already holds manually stays manual, with its role; a sync never adds, changes or removes it, even when its group disappears.
- **Ignore the unknown:** groups without a mapping are ignored. Nothing creates a team.
- **Retag:** when another asserted group still maps the same team, the membership stays and names that group.
- **Read-only roles only:** only users with the read-only team roles `user` and `team_viewer` are synced. Team administrators and global roles are never synced: without [`membership_roles`](/docs/features/access-control/#membership_roles-flag) every membership of a team administrator administers its team, so a group would grant administration.
- A sync never takes a user above 20 memberships.
- A disabled user loses synced memberships but never gains one, so a group removal made while it was disabled is not undone by its reactivation.

### When a sync runs

**At sign-in.** The sync runs after the identity is verified and before the console checks the user's teams, so a removed group never survives into the new session; a SAML assertion is spent first, so a replayed one cannot restore an old group set. If the sync cannot be stored, the sign-in fails.

**With `source: scim`.** A SCIM group create, update, patch or delete syncs, in the same database transaction as the group change, the members it adds or removes, and every user still holding a membership tagged with the group's externalId or displayName without being a member after it, so a membership an earlier failure left behind is cleared at the group's next change.

A member the change leaves as it was keeps what it has, so a change to a large group stays small. A change of the group's identity, the displayName of a group without an externalId, renames the tag its memberships carry, so it syncs every member.

Each group records the mapping it was last synced under. Its first change under another mapping syncs every member, before and after the change, even an identical re-push that moves no one.

So after an administrator removes or changes a group's mapping, the IdP's next push of the group takes the old team from its members and gives the new one.

A group synced before an upgrade to this release has no recorded mapping, so its next change syncs every member once. A whole sync reads and writes in sets, a fixed number of statements, so the first change of a 10,000-member group fits the default bound.

The change and its sync are one database step under the console and admin bound (`storage.database.admin_timeout`, at least 5 seconds). If the sync fails, or the step does not finish within its bound, the group change is rolled back and the SCIM call answers 503: the IdP's retry finds the group as it was and does the whole change and the sync again, so a member it removed never keeps the team.

When the IdP empties a group with `{"op":"remove","path":"members"}` and no value, every member's `idp:<group>` membership of the mapped team is removed; manual memberships, and memberships another mapped group holds, stay ([SCIM groups](/docs/features/scim/#groups)).

### Console edits of a synced user

While `idp_team_sync` is on, a console edit of a `user` or `team_viewer` replaces only manual memberships: synced ones stay synced, always with the `member` role; remove one by changing the mapping or the IdP group.

Changing the user to `team_admin` or a global role, or any edit while the flag is off, replaces every membership, synced ones included, so turning the flag off never freezes a synced membership.

A retag is audited as `membership.idp_retag`. Sessions reread teams on every request, so a removal applies to the next request.

## Console and API

**Console users** shows, for each team of a scoped user, where it comes from. The API returns the same in `memberships[].source`, which requests never accept.

| Where the team comes from | Console shows | `memberships[].source` |
| --- | --- | --- |
| A mapped IdP group | `team_x (IdP group gateway-engineering)` | `idp:<group>` |
| A [bound SCIM group](/docs/features/scim/#groups) | `(SCIM group)` | `scim_group` |
| Manual | The bare team ID | `manual` |

The user editor leaves synced teams out of the selection and lists them apart:

- While the sync manages the user (`user` or `team_viewer` with the flag on), they are sent back unchanged.
- Otherwise (promotion to `team_admin` or a global role, or the flag off), the edit drops them instead of rewriting them as manual memberships.

```http
PUT /api/v1/admin/idp-team-sync
Content-Type: application/json
X-CSRF-Token: <token>

{"version": 0, "source": "login", "mappings": [{"group": "gateway-engineering", "team": "team_platform"}]}
```

## Audit

Every add and remove is in the identity audit trail (and its hash chain), in the same transaction: `membership.idp_add` and `membership.idp_remove`, with target `<user id>/<team id>` and actor `idp:<group>@<oidc|saml|scim>`. Mapping changes are `idp_team_sync.update` and `idp_team_sync.revert`. Logs record `idp_team_sync` with counts, never the groups.

## Limits

- Membership only, always with the `member` role; groups to roles, including admin, are not supported.
- Named OIDC providers (`oidc_providers`) keep their explicit subject links and do not sync groups: one source drives the sync (`login` is the console's own OIDC or SAML sign-in, or `scim`), and a second login path would remove the memberships the first one added whenever its token carries other groups.
- With `source: login`, a user's teams change only when they sign in again; remove access immediately with SCIM, by disabling the user or by removing the membership in the IdP and asking for a new sign-in.
- Nested groups are not expanded: map each group the IdP actually asserts.
- SCIM groups without an `externalId` are matched by `displayName`, which the IdP can rename; prefer IdPs that send `externalId`.
- A SCIM group replacement that races with another change of the same group may leave one user unsynced until its next group change or sign-in.
- While the flag is off, existing synced memberships stay in force until a console edit or the user's next sync after the flag is turned back on.
