---
title: "MCP token exchange"
description: "Token exchange (RFC 8693) lets an agent or other workload call MCP tools for an end user: the tool's server sees the user, with only the rights the call need..."
---

Token exchange (RFC 8693) lets an agent or other workload call MCP tools for an end user: the tool's server sees the user, with only the rights the call needs, and knows the call came through the gateway.

1. The workload presents the user's token.
2. The gateway verifies it and exchanges it at the identity provider for a short, downscoped token of the server's audience.
3. The gateway sends only that token upstream.

The profile is explicit and finite: access tokens (JWT) in, access tokens out, one identity provider per server, verified through its JWKS. Other token types, actor tokens, refresh tokens and impersonation are not supported. Console OIDC sign-in and inference JWT mapping are separate features and do not enable this one.

## `mcp_token_exchange` flag

| Field | Value |
| --- | --- |
| What it does | With `mcp_token_exchange` on, the gateway executes servers declared `auth: token_exchange`: an allowed workload key presents the end user's token and the gateway exchanges it for a token of the server's audience; an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | calls run the checks and the exchange described below |
| When off | the tools of a server declared `auth: token_exchange` answer `503 mcp_token_exchange_disabled` |
| Requires | `mcp_execution` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_token_exchange` when `feature_management` is on |

```yaml
features:
  mcp_token_exchange: true
```

## Principals

| Principal | Who | Proven by |
| --- | --- | --- |
| Actor (workload) | The gateway key making the call | The key itself, live on every call; it must be in `allowed_key_ids` |
| Subject (end user) | The user the call is for | The access token in `X-MCP-Subject-Token`, verified by the gateway |
| Gateway client | The gateway at the identity provider | Its client credentials on the token request; the issued token's `azp` |
| Resource | The MCP server | The issued token's `aud` (`audience`) |

## What the gateway checks

Before contacting the identity provider:

1. the calling key is one of `allowed_key_ids` (otherwise `403 mcp_delegation_forbidden`), and it has the usual scopes and tool grant;
2. `X-MCP-Subject-Token` holds one JWT (otherwise `401 mcp_subject_token_required`);
3. its signature verifies against `jwks_url`, its issuer is `issuer` and it has not expired (otherwise `401 mcp_subject_token_invalid`);
4. it is an access token whose `aud` contains `subject_audience`: the token was issued for the gateway (otherwise `401 mcp_subject_token_invalid`).
   - An access token has a JOSE `typ` that is empty, `JWT` or `at+jwt`, and a provider `typ` claim, when present, of `Bearer`.
   - A token already delegated (with an `act` claim) is not delegated again.
   - A token issued for another client is never exchanged, which stops a confused deputy from turning someone else's token into access.
5. its `scope` contains every scope in `scopes`: the exchange can narrow rights, never widen them (`403 mcp_subject_scope_insufficient`).

Then one RFC 8693 request (`grant_type=urn:ietf:params:oauth:grant-type:token-exchange`, the subject token as an access token, `audience`, `scope`), authenticated with `client_id` and `client_secret_env`.

| Identity provider answer | Gateway answer |
| --- | --- |
| A refusal | `403 mcp_token_exchange_denied`; the OAuth error code is logged |
| A refusal of the gateway's own client (`invalid_client`, for example a rotated secret) | `503 mcp_token_exchange_misconfigured`, an operator setting |
| Unreachable or failing | `503 mcp_token_exchange_unavailable` |

None of these falls back to another credential, and nothing is sent to the server.

The issued token is verified before use; otherwise the call answers `502 mcp_token_exchange_invalid`. It must be an access token with:

- the same issuer and signature, and the same subject as the subject token;
- `aud` exactly `audience` (so it is valid nowhere else, not even as a new subject token);
- `azp` equal to `client_id`, and an `act` claim, if any, naming the gateway client;
- an expiry no later than the subject token's;
- every requested scope and no scope beyond `scopes` and the identity scopes `openid`, `profile` and `email`. `scopes` is therefore a ceiling, not only a request.

The issued token is used for this call only. It is not cached, logged, returned or sent anywhere else; the subject token is never forwarded upstream. The [execution trail](/docs/features/mcp-execution-audit/) records the call with the actor key, team, credential class `token_exchange` and the end user it acted for (`subject_issuer`, `subject`).

## Configuration

Boot configuration on the server's `mcp_execution.servers[]` entry. The token and JWKS endpoints must be in `mcp_execution.allowed_origins`; the egress guard applies to them as to the server.

```yaml
features:
  mcp_execution: true
  mcp_token_exchange: true
mcp_execution:
  protocol_version: "2025-11-25"
  allowed_origins: ["https://tickets.example.com", "https://idp.example.com"]
  servers:
    - id: tickets
      endpoint_url: https://tickets.example.com/mcp
      auth: token_exchange
      token_exchange:
        token_endpoint: https://idp.example.com/realms/corp/protocol/openid-connect/token
        issuer: https://idp.example.com/realms/corp
        jwks_url: https://idp.example.com/realms/corp/protocol/openid-connect/certs
        subject_audience: m7gtw
        client_id: m7gtw
        client_secret_env: MCP_EXCHANGE_CLIENT_SECRET
        audience: mcp-tickets
        scopes: [tickets-read]
        allowed_key_ids: [key-support-agent]
      tools:
        - name: search_tickets
          allowed_team_ids: [support]
```

| Field | Rules |
| --- | --- |
| `token_endpoint`, `issuer`, `jwks_url` | absolute `https` (plain `http` only on loopback with `allow_loopback_http`); endpoint origins in `allowed_origins` |
| `subject_audience` | required; the audience a subject token must have |
| `client_id`, `client_secret_env` | required; the secret is an environment reference, never inline |
| `audience` | required; different from every server's `subject_audience`, so an issued token can never be exchanged again as a subject |
| `scopes` | 1-32 explicit scopes requested; each must already be in the subject token |
| `allowed_key_ids` | 1-128 explicit key IDs (no wildcard) allowed to act for users |

`credential_env` and `oauth` are refused on such a server. Changes apply on restart.

## Calling

```http
POST /v1/mcp/servers/tickets/tools/call
Authorization: Bearer <workload gateway key>
X-MCP-Subject-Token: <the user's access token issued for m7gtw>
Content-Type: application/json

{"name": "search_tickets", "arguments": {"query": "printer"}}
```

The same header works on the [MCP ingress](/docs/features/mcp-ingress/) and the [composed endpoint](/docs/features/mcp-composition/).

## Identity provider setup

Verified with Keycloak 26.7.5 standard token exchange (`standard.token.exchange.enabled` on the gateway's confidential client):

- the client the user signs in with adds the gateway client to the token audience (an audience mapper), so the user's token is issued for `m7gtw`;
- an optional client scope carries an audience mapper for the resource (`mcp-tickets`) and is requested as the exchange `scope`, which downscopes the issued token;
- the resource server accepts tokens whose `aud` contains its audience and whose `azp` is the gateway client.

Keycloak refuses the exchange for a disabled user (`403 mcp_token_exchange_denied`) and for a rotated client secret (`503 mcp_token_exchange_misconfigured` until `client_secret_env` holds the new secret). Other identity providers are not certified by this profile.

## Health checks

An explicit [health check](/docs/features/mcp-execution/) of a token-exchange server has no end user to act for, so it runs without a credential and the server is expected to refuse it.
