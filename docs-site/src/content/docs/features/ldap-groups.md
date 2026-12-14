---
title: "LDAP and Active Directory groups"
description: "Sync LDAP or Active Directory groups to team memberships through the identity provider that already reads your directory: the provider passes the groups on,..."
---

Sync LDAP or Active Directory groups to team memberships through the identity provider that already reads your directory: the provider passes the groups on, and [`idp_team_sync`](/docs/features/idp-team-sync/) maps them to teams. The gateway has no LDAP connection of its own. The provider sends them in one of two ways, and the gateway reads both:

- **a groups claim** in the OIDC ID token at each console sign-in (`source: login`), or a SAML attribute;
- **SCIM group pushes** to `/scim/v2/Groups` whenever a group changes (`source: scim`), with [`scim_groups`](/docs/features/scim/#groups).

The rules of `idp_team_sync` stay the same whatever the directory behind the provider:

- A group only adds its members to a team that **already exists**; nothing creates a team.
- Each synced membership is tagged `idp:<group>` and has the `member` role.
- **Manual memberships are never touched**, even when the group that maps their team disappears.

## Choose the path

| Identity provider | How it reads the directory | Groups claim at sign-in | SCIM group push |
| --- | --- | --- | --- |
| Keycloak | LDAP user federation with a group mapper | Yes | Only with a third-party extension |
| Microsoft Entra ID | Entra Connect (or Cloud Sync) from Active Directory | Yes | Yes (enterprise application provisioning) |
| Okta | The Okta AD agent (or the LDAP agent) | Yes, from the org authorization server (the app's groups claim filter) or a custom authorization server | Yes (Push Groups) |
| Dex | The LDAP connector | Yes, with the `groups` scope, see [Dex](#dex-with-the-ldap-connector) | No |

**Prefer SCIM when the provider offers it.** A groups claim changes a user's teams only when that user signs in again, so a person removed from an AD group keeps the team until their next sign-in. A SCIM push applies the removal when the provider sends it.

## The gateway side

Whatever the provider, the gateway's part is the same:

1. Create the teams in the console. Note each team ID (`team_...`).
2. Turn on the flags and write the mapping. `group` is the exact value the provider sends, compared byte for byte:

   ```yaml
   features:
     console_users: true
     team_management: true
     team_scoped_console: true
     oidc_login: true        # for source: login; or saml_login
     scim: true              # for source: scim
     scim_groups: true       # for source: scim
     idp_team_sync: true     # default false; Enterprise; requires PostgreSQL
   admin:
     idp_team_sync:
       source: login         # default login; or scim
       oidc_groups_claim: groups
       mappings:
         - {group: "/engineering", team: team_platform}
   ```

3. Run `gateway validate` and restart. You should see `configuration valid`.

| Parameter | Default | Allowed values |
| --- | --- | --- |
| `source` | `login` | `login` (OIDC claim or SAML attribute at sign-in) or `scim` |
| `oidc_groups_claim` | `groups` | A top-level ID-token claim holding a list of strings; identity and protocol claims are refused |
| `saml_groups_attribute` | `groups` | An assertion attribute name of up to 256 characters |
| `mappings[].group` | none | 1 to 256 bytes, no control characters; exact match, no prefixes or case folding |
| `mappings[].team` | none | An existing team ID |

Up to 200 mappings. Only one source drives the sync. The mapping can also be edited in **Console users → IdP groups to teams** or with `PUT /api/v1/admin/idp-team-sync`; see [IdP groups to team membership](/docs/features/idp-team-sync/) for every field, error and limit.

A claim must be a **top-level** member of the **ID token**: the gateway does not read the access token or the userinfo endpoint. It requests the `openid` scope unless [`admin.oidc.scopes`](/docs/features/oidc/#scopes) lists more, which a provider that releases groups only for a scope needs. A claim that is missing, is not a list of strings or holds more than 128 groups counts as no groups, so it can only remove memberships. Have the provider send only the groups the gateway maps.

## Keycloak with LDAP user federation

1. In the realm, open **User federation → Add LDAP providers**, set the connection URL, bind DN and users DN of your directory, and save.
2. In the provider's **Mappers** tab, add a mapper of type **group-ldap-mapper**: the LDAP groups DN, `cn` as the group name attribute and `member` as the membership attribute (for Active Directory, `memberOf` works as the user's groups attribute). Click **Sync LDAP groups to Keycloak**.
3. In **Clients → your gateway client → Client scopes → the dedicated scope**, add a mapper **By configuration → Group Membership**: token claim name `groups`, **Add to ID token** on.
4. Choose **Full group path**. On, the claim holds `/engineering`; off, `engineering`. Use the same spelling in `mappings[].group`.

You should see: after a sign-in, the user's team in **Console users** reads `team_platform (IdP group /engineering)`.

Keycloak has no built-in SCIM client, so use `source: login`.

## Microsoft Entra ID with Entra Connect

Entra Connect (or Cloud Sync) copies the Active Directory groups into Entra ID. The gateway then reads them like any other Entra group.

**Groups claim (`source: login`).**

1. In **App registrations → your gateway app → Token configuration**, choose **Add groups claim**.
2. Select **Groups assigned to the application**, and assign the AD groups to the application in **Enterprise applications → Users and groups**. This keeps the token small.
3. For the ID token, keep **Group ID**, or choose **sAMAccountName** (or `NetBIOSDomain\sAMAccountName`), which Entra emits only for groups synchronized from Active Directory.
4. Map the value Entra sends: an object ID such as `00000000-1111-2222-3333-444444444444`, or the sAMAccountName.

:::caution[Groups overage]
When a user belongs to more groups than fit in the token (200 in a JWT), Entra ID replaces the `groups` claim with a pointer to Microsoft Graph; and the gateway reads a claim of more than 128 groups as none. Either way the user's synced memberships are removed. Emit only the groups assigned to the application, or use SCIM.
:::

**SCIM provisioning (`source: scim`).** In **Enterprise applications → your gateway app → Provisioning**, set the mode to **Automatic**, the tenant URL to `https://<gateway>/scim/v2` and the secret token to the gateway's SCIM token ([SCIM](/docs/features/scim/)). Keep groups in **Mappings**, and assign the groups to the application. Check under **Mappings → Provision Microsoft Entra ID Groups** which attribute fills `externalId`, and map that value: the gateway identifies a SCIM group by its `externalId`, or by its `displayName` when the provider sends none.

## Okta with the AD agent

The Okta AD agent imports the Active Directory users and groups into Okta. The groups then work like Okta groups.

**Groups claim (`source: login`).** Either authorization server works.

- **The org authorization server** (issuer `https://<your-org>.okta.com`, no custom server needed). In the gateway's OIDC app, on the **Sign On** tab, edit **OpenID Connect ID Token**: set the **Groups claim type** to **Filter**, the claim name to `groups` and a filter, for example **Starts with** `gateway-`. Okta sends the claim when the sign-in asks for the `groups` scope: add it to the provider's [`scopes`](/docs/features/oidc/#scopes), for example `[openid, groups]`.
- **A custom authorization server** (**Security → API → Authorization Servers**), with the gateway's OIDC issuer pointed at it. In its **Claims** tab, add a claim named `groups`, included in the **ID Token**, **Always**, with value type **Groups** and the same kind of filter.

Then map the group names Okta sends, such as `gateway-engineering`.

**SCIM (`source: scim`).** In the gateway's SCIM application, turn on provisioning to `https://<gateway>/scim/v2` and use **Push Groups** for the imported AD groups. Map the group as the gateway stores it: open **Console users → SCIM groups** after the first push to read it.

## Dex with the LDAP connector

Dex's LDAP connector reads groups with its `groupSearch` settings (`baseDN`, `filter`, `userMatchers`, `nameAttr`). Dex then puts them in a `groups` claim **only when the client asks for the `groups` scope**, so ask for it with [`admin.oidc.scopes`](/docs/features/oidc/#scopes). Dex has no SCIM client, so use `source: login`.

1. In Dex's configuration, give the LDAP connector a `groupSearch` and register the gateway as a static client with its exact callback:

   ```yaml
   # Dex
   issuer: https://dex.example.com
   connectors:
     - type: ldap
       id: ldap
       name: Directory
       config:
         host: ldap.example.com:636
         bindDN: cn=dex,ou=services,dc=example,dc=com
         bindPW: $DEX_LDAP_BIND_PASSWORD
         userSearch:
           baseDN: ou=people,dc=example,dc=com
           username: uid
           idAttr: uid
           emailAttr: mail
           nameAttr: cn
         groupSearch:
           baseDN: ou=groups,dc=example,dc=com
           filter: "(objectClass=groupOfNames)"
           userMatchers:
             - userAttr: DN
               groupAttr: member
           nameAttr: cn        # the group name the claim carries
   staticClients:
     - id: gateway
       name: m7gtw console
       secretEnv: DEX_GATEWAY_CLIENT_SECRET
       redirectURIs:
         - https://gateway.example.com/api/v1/admin/auth/oidc/callback
   ```

2. Point the gateway at Dex and ask for the `groups` scope, then map the group names `nameAttr` produces:

   ```yaml
   features:
     console_users: true
     team_management: true
     team_scoped_console: true
     oidc_login: true
     idp_team_sync: true
   admin:
     oidc:
       label: Directory
       issuer_url: https://dex.example.com
       client_id: gateway
       client_secret_env: GATEWAY_OIDC_CLIENT_SECRET
       redirect_url: https://gateway.example.com/api/v1/admin/auth/oidc/callback
       scopes: [openid, profile, email, groups]
     idp_team_sync:
       source: login
       oidc_groups_claim: groups
       mappings:
         - {group: engineers, team: team_platform}
   ```

3. Run `gateway validate` and restart. You should see `configuration valid`.

You should see: after a sign-in, the user's team in **Console users** reads `team_platform (IdP group engineers)`. Without `groups` in `scopes`, Dex sends no groups and a sync with `source: login` only removes memberships. Dex signs its tokens with RS256, which the gateway accepts; link the Dex subject to a local user with `subject_users`, [SCIM](/docs/features/scim/) or [JIT provisioning](/docs/features/jit-provisioning/) as for any provider.

## Check it

1. Sign in as a member of a mapped group (`source: login`), or change the group in the directory and wait for the provider's next sync or push (`source: scim`).
2. Open **Console users**. The user's team shows `(IdP group <group>)`, and the API returns `memberships[].source` as `idp:<group>`.
3. Remove the user from the group in the directory. After the provider's sync and the next sign-in (or push), the membership is gone; a team assigned by hand stays.

Every add and remove is in the identity audit as `membership.idp_add` or `membership.idp_remove`, with actor `idp:<group>@<oidc|saml|scim>`.

## Limits

- Nested groups are not expanded by the gateway. Keycloak, Entra ID and Okta each decide whether a nested group's members are listed; map the groups the provider actually sends.
- The gateway never creates a team or grants a role from a group, including the admin role.
- These paths were written from each provider's documentation; the gateway's own tests use Keycloak for OIDC, a provider that releases `groups` only for the `groups` scope as Dex does, and requests in the Entra ID and Okta formats for SCIM.
