---
title: "First administrator with a setup token"
description: "With setup_token, a new gateway gets its first administrator from the console, with nothing prepared on your machine. Your deploy platform generates one rand..."
---

With `setup_token`, a new gateway gets its first administrator from the console, with nothing prepared on your machine. Your deploy platform generates one random secret, `GATEWAY_SETUP_TOKEN`. The console's first visit asks for it and a name, creates the administrator, shows their personal access token once, and the setup token stops working for good.

Use it where a platform can generate a secret but cannot hash one: Render, Railway, DigitalOcean App Platform and similar. The other way to start, the SHA-256 of an admin token in `GATEWAY_UI_ADMIN_SHA256`, keeps working unchanged ([console sign-in](/docs/features/console/#signing-in)).

## Set it up

1. Give the gateway a random secret of 32 characters or more in `GATEWAY_SETUP_TOKEN`, and leave `GATEWAY_UI_ADMIN_SHA256` unset. On a platform, let it generate the value: Render's `generateValue: true`, Railway's `${{secret(64, "abcdef0123456789")}}`. By hand:

   ```sh
   openssl rand -hex 32
   ```

2. Start the gateway and open `https://<your address>/ui/`. Instead of the sign-in form you see **Set up your gateway.**
3. Copy the value of `GATEWAY_SETUP_TOKEN` from the platform's environment page into **Setup token**, type your name, and choose **Create administrator**.
4. The console shows your personal access token once. Store it in a password manager, then choose **Open console**.

**Expected:** the console opens with you as a named global administrator. From now on you sign in with that personal token; **Console users** creates everyone else.

After that, `GATEWAY_SETUP_TOKEN` is dead: the gateway answers `409 setup_unavailable` to any use of it. Delete the variable from the platform; the gateway starts without it once an administrator exists.

:::caution[Before setup is done, the token is the administrator]
Until the first administrator exists, whoever reads `GATEWAY_SETUP_TOKEN` can become it. Run setup right after the first deploy, and give access to the platform's environment page only to people who may administer the gateway.
:::

## `setup_token` flag

| Field | Value |
| --- | --- |
| What it does | Creates the first named administrator from the console's first-visit screen, in exchange for the one-use secret in the variable named by `admin.setup_token_env` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | While the variable holds a usable token, no shared admin token is configured and no administrator was ever created, the console shows the setup screen and `POST /api/v1/admin/setup` accepts the token once. With the variable unset, nothing changes |
| When off | The setup screen never shows, `GET /api/v1/admin/setup` answers `required: false` and `POST` answers `409 setup_unavailable`; the variable is not read, and a gateway without `GATEWAY_UI_ADMIN_SHA256` refuses to start |
| Requires | `ui`, [`console_users`](/docs/features/access-control/#console_users-flag) and `admin.setup_token_env`, else startup fails with `setup_token requires ui, console_users and admin.setup_token_env`; PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/setup_token` when `feature_management` is on |

```yaml
features:
  ui: true
  console_users: true
  setup_token: true
admin:
  setup_token_env: GATEWAY_SETUP_TOKEN
```

| Field | Shipped value | What it does |
| --- | --- | --- |
| `admin.setup_token_env` | `GATEWAY_SETUP_TOKEN` | Names the environment variable that holds the setup token. The token itself is never in the YAML. |

## What the token must be

The gateway checks the token when it starts and stops with a message that names the variable, never the value:

| Rule | Bound |
| --- | --- |
| Length | 32 to 512 characters |
| Characters | Printable ASCII, no spaces or line breaks |
| Variety | At least 10 different characters, so a repeated letter or a short pattern is refused |

A value from `openssl rand -hex 32`, Render or Railway passes. The rules stop placeholders and typed patterns; they do not make a phrase you invent safe, so let a tool generate the value.

An unset variable is not an error. With no `GATEWAY_UI_ADMIN_SHA256` either, the gateway asks its database at startup: when no administrator was ever created it stops with `ui has no administrator credential` and names both variables; when setup was already done it starts.

## When setup is offered

The first-visit screen shows only while all of these hold. Otherwise the ordinary sign-in form shows, and the API answers `409 setup_unavailable`.

- The `setup_token` flag is on and the variable holds a token that passes the rules above.
- `GATEWAY_UI_ADMIN_SHA256` is not set. A gateway with a shared admin token already has an administrator.
- No named global administrator was ever created, by setup or any other way, including one that was later disabled.

## How it is protected

- **One use, across replicas.** The use is recorded in PostgreSQL in the same transaction that creates the administrator. Of several requests at the same moment, on one replica or many, exactly one succeeds, and a restart or a new replica does not bring the token back. The record lives in the database: a gateway pointed at an empty database, or at a backup taken before setup, with the variable still set, offers setup again. Deleting the variable after setup closes that.
- **Nothing to learn from a refusal.** Once setup is done, a right token and a wrong one get the same `409`. Before that, every wrong value gets the same `401`; the comparison takes the same time whatever the value shares with the real one.
- **Guesses are limited per client address.** A wrong token counts as a failed console sign-in under [`admin.login_lockout`](/docs/features/console/#lockout-after-failed-sign-ins): 10 failures in 10 minutes lock the address out for 15 minutes, the right token included (`429 login_locked_out` with `Retry-After`). Setup keeps these defaults even when the lockout is turned off for sign-in. The count is kept by each replica.
- **Behind a platform's proxy, every client is one address** until [`server.trusted_proxies`](/docs/security/source-ip-controls/) names the proxy. Someone sending wrong tokens can then lock setup and token sign-in for everyone for 15 minutes, another reason to run setup right after the first deploy.
- **Never logged, echoed or stored.** The token is not written to logs, traces, the audit trail or the database, and no answer repeats it. The audit trail records `console_setup.complete` with the new user's ID and the request ID.
- **Same origin only.** A page on another site cannot call setup, and the request is bounded in size and time like a sign-in.

The administrator's personal token is shown once, in the answer to setup, with `Cache-Control: no-store`; only its SHA-256 is stored.

## Keeping an administrator

A gateway started this way has no shared admin token to fall back on, and setup is never offered twice. So it protects its last administrator:

- **The only active global administrator cannot be disabled or demoted.** The console, `PUT` and `DELETE /api/v1/admin/users/{id}`, and an identity provider's SCIM deactivation or delete all answer `409 last_administrator`. Create a second administrator first. With `GATEWAY_UI_ADMIN_SHA256` set, this check does not apply.
- **At startup the gateway says when nobody can administer it.** With no shared admin token and no active administrator it logs `console_without_administrator` at error level and keeps serving inference.

To get back in after losing the personal token, or after that log line, set `GATEWAY_UI_ADMIN_SHA256` to the SHA-256 of a new admin token (`gateway keygen`), restart, sign in with that token and create a named administrator.

## The API

The console calls two public, same-origin routes; you can call them yourself.

```sh
curl -sS https://gateway.example.com/api/v1/admin/setup
# {"required":true}

curl -sS https://gateway.example.com/api/v1/admin/setup \
  -H 'Content-Type: application/json' \
  -d "{\"setup_token\":\"$GATEWAY_SETUP_TOKEN\",\"name\":\"Ann Admin\"}"
# 201 {"user":{"id":"usr_...","name":"Ann Admin","role":"admin",...},"secret":"gw_console_..."}
```

| Route | Answer |
| --- | --- |
| `GET /api/v1/admin/setup` | `200` with `required`: whether the console must run setup before any sign-in |
| `POST /api/v1/admin/setup` | `201` with `user` and `secret` (once), and no session; `400 invalid_request` for a malformed body or a name outside 2 to 128 characters; `401 unauthorized` for a wrong token; `409 setup_unavailable` when setup is not offered; `429 login_locked_out` during a lockout; `503 storage_unavailable` when the database did not answer |

The `secret` is a console sign-in: send it to `POST /api/v1/admin/login` as `token`.

## Upgrade notes

Upgrading adds one table, `gateway_console_setup` (schema migration 435), which holds at most one row. An older binary refuses the newer schema, as with every migration ([upgrading and rolling back](/docs/operate/operations/#upgrading-and-rolling-back)). An existing install that sets `GATEWAY_UI_ADMIN_SHA256` is unchanged: setup is never offered there, and `GATEWAY_SETUP_TOKEN` is not needed.
