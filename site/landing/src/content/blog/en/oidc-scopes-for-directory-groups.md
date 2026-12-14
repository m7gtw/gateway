---
title: "Directory groups from Dex, through one more scope"
description: "The console's OIDC sign-in can now ask for the scopes a provider needs before it releases a claim, so Dex with LDAP can feed team memberships."
date: 2026-12-14
author: team
category: article
tags: [security, configuration]
docs:
  - title: SSO login scopes
    href: /docs/features/oidc/#scopes
  - title: LDAP groups with Dex
    href: /docs/features/ldap-groups/#dex-with-the-ldap-connector
draft: false
---

Mapping directory groups to teams works when the identity provider puts the groups in the ID token. Keycloak, Entra ID and Okta do it once a mapper or a claim is configured. Dex, with its LDAP connector, does it only when the client asks for the `groups` scope, and the gateway's console sign-in asked for `openid` alone.

## Ask for what the provider needs

The OIDC sign-in now takes a scope list:

```yaml
admin:
  oidc:
    scopes: [openid, profile, email, groups]
```

The list is the whole request and must include `openid`. Leave it out and the request stays what it was: `openid`, plus `email` when JIT provisioning admits by e-mail domain. At most 16 scopes, each a plain token without spaces or quotes, each once.

## Groups to teams, with Dex

With `groups` requested, Dex adds the LDAP groups its `groupSearch` finds to the ID token, and `idp_team_sync` maps them to existing teams at each sign-in:

```yaml
admin:
  idp_team_sync:
    source: login
    mappings:
      - {group: engineers, team: team_platform}
```

A scope is a request, never a grant: the provider decides what it releases, and no claim gives a local role.

## Named providers too

Each named OIDC provider has the same `scopes` key, and it is part of the provider's access policy: **Requested scopes** in the console, or the `scopes` member of `PUT /api/v1/admin/oidc-providers/{id}`. A client that sends the policy without it keeps the default. Changing the scopes ends the provider's sessions, as any client change does.

Shipped in [m7gtw 0.1.8](https://github.com/m7gtw/gateway/releases/tag/v0.1.8).
