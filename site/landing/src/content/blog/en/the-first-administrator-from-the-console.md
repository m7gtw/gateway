---
title: "The first administrator, from the console."
description: "A deploy platform generates one secret; the console's first visit takes it once, creates the administrator and the secret stops working."
date: 2026-12-07
author: team
category: article
tags: [deploy, security, configuration]
docs:
  - title: First administrator with a setup token
    href: /docs/features/setup-token/
  - title: Signing in to the console
    href: /docs/features/console/#signing-in
draft: false
---

Until now a gateway started with the SHA-256 of an admin token, and only the hash. That keeps the token off the server, but something has to compute the hash, and a hosted platform's deploy form cannot: it can generate a random value, not hash one. So a deploy on such a platform began with a script on your machine and several pasted values.

The `setup_token` flag removes that step.

## How it works

1. The platform generates one random secret and gives it to the gateway as `GATEWAY_SETUP_TOKEN`. No admin token hash is set.
2. You open the console. With no administrator yet, it shows **Set up your gateway.** instead of the sign-in form.
3. You paste the secret from the platform's environment page, type your name, and choose **Create administrator**.
4. The console shows your personal access token once. That token is your sign-in from then on.

The setup token is spent at step 3. The gateway answers `409 setup_unavailable` to every later use, and you may delete the variable.

```yaml
features:
  setup_token: true          # on in the shipped configuration; idle while the variable is unset
admin:
  setup_token_env: GATEWAY_SETUP_TOKEN
```

## What protects it

A secret that can create an administrator deserves suspicion, so its life is short and its use is narrow.

- **One use, on every replica.** The use is a row in PostgreSQL, written in the transaction that creates the administrator. Two replicas that receive the right token at the same moment create one administrator; the other request is refused.
- **Only while nobody is administrator.** A gateway with an admin token hash, or with any named administrator, never offers setup, and refuses the token without comparing it.
- **A refusal says nothing.** Every wrong value gets the same answer, compared in constant time. After setup, the right value gets the same answer as a wrong one.
- **Guesses are limited per client address.** A wrong token counts as a failed console sign-in: 10 failures in 10 minutes lock the address out for 15 minutes, the right token included. Setup keeps that limit even when the sign-in lockout is turned off.
- **A weak token stops the start.** The gateway refuses to start with a token under 32 characters, or with fewer than 10 different characters, and the message names the variable, never the value.
- **It is never logged or stored.** Only the new administrator's token is kept, as a SHA-256.

The hash-based start is unchanged. Set `GATEWAY_UI_ADMIN_SHA256` and the setup screen never shows.

## One token less by default

The shipped configuration also stops asking for a second hash. `admin_viewer`, the read-only session opened with a shared viewer token, is now off by default, so `GATEWAY_UI_VIEWER_SHA256` is needed only if you turn the flag on. Named users with a viewer role are not affected.

:::reproduce
`TestConsoleSetupIsSpentOnceAcrossReplicasPostgres` in `internal/store/` sends 24 concurrent requests through two connection pools and checks that one administrator, one setup row and one audit entry exist. `TestSetupTokenCreatesTheFirstAdministratorOncePostgres` and `TestSetupTokenWrongGuessesAreRefusedAndLimitedPostgres` in `internal/gateway/` run the HTTP journey on two gateways over one database: the wrong values, the reuse, the lockout and the log. The console's screen is covered by `web/tests/browser/first-admin-setup.spec.mjs`.
:::

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
