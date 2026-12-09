---
title: "JWT for inference"
description: "Instead of distributing virtual keys, your applications can call the gateway with a JWT access token issued by your identity provider. The gateway checks the..."
---

Instead of distributing virtual keys, your applications can call the gateway with a **JWT access token** issued by your identity provider. The gateway checks the signature and binds the token's `sub` to an existing virtual key, which defines models, scopes and team. Flag: [`jwt_inference`](#jwt_inference-flag).

The gateway does not issue tokens and does not turn claims (`roles`, `scope`, `groups`, `team`) into permissions: everything comes from the bound key.

## How to turn it on

```yaml
features:
  identity_management: true
  jwt_inference: true              # boot; requires PostgreSQL
jwt_auth:
  issuer_url: https://identity.example.com
  audience: m7gtw-inference
  jwks_url: https://identity.example.com/keys
  algorithms: [RS256, ES256]
  allowed_origins: [https://identity.example.com]
  allowed_private_cidrs: []
  allow_loopback_http: false
  max_ttl_seconds: 900
  clock_skew_seconds: 30
  bindings: []
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `jwt_auth.issuer_url` | required | HTTPS URL (HTTP only with `allow_loopback_http`) | The trusted issuer, compared exactly with the token's `iss` |
| `jwt_auth.audience` | required | Exact string of up to 255 bytes, no line breaks; different from the client ID of the [console SSO](/docs/features/oidc/) | Compared with the token's `aud` |
| `jwt_auth.jwks_url` | required | A fixed URL, with no query or fragment, whose origin is in `allowed_origins` | Where the signing keys are fetched. The gateway never discovers keys from the token |
| `jwt_auth.algorithms` | required | `RS256` and/or `ES256`, each once | The signature algorithms the gateway accepts; any other `alg` is refused |
| `jwt_auth.allowed_origins` | required | Exact origins, no wildcards | The origins the JWKS fetch may reach |
| `jwt_auth.allowed_private_cidrs` | `[]` | Private networks (RFC 1918 or ULA), listed explicitly | Allowed private networks for the JWKS fetch |
| `jwt_auth.allow_loopback_http` | `false` | `true`, `false` | HTTP only for localhost, in development |
| `jwt_auth.max_ttl_seconds` | required | 60 to 3,600 | `exp - iat` cannot exceed this |
| `jwt_auth.clock_skew_seconds` | `0` | 0 to 60 | Seconds of tolerance for the identity provider's clock when the gateway checks `exp`, `nbf` and `iat` |
| `jwt_auth.bindings` | `[]` | Up to 1,000 unique `subject` (1–255 characters, no control characters) → `key_id` (up to 128 characters) pairs | `subject` → `key_id` bindings to an existing managed key |

**If the gateway does not start.** The block is checked at startup, also while `jwt_inference` is off, and these are the messages it stops with:

- `jwt_inference requires jwt_auth boot trust` (the flag without the block);
- `jwt_inference requires identity management`;
- `jwt_auth requires exact issuer and audience`;
- `JWT inference audience must differ from console OIDC client ID` (or from a named console OIDC client ID);
- `jwt_auth TTL must be 60–3600 seconds and clock skew 0–60 seconds`;
- `jwt_auth requires RS256 and/or ES256`, or `jwt_auth algorithms must be unique RS256/ES256`;
- `jwt_auth JWKS network trust is invalid`, or `jwt_auth requires a fixed JWKS URL in allowed origins`;
- `jwt_auth bindings exceed 1000 entries`, or `jwt_auth bindings require unique subjects and explicit managed key IDs`.

### `jwt_inference` flag

| Field | Value |
| --- | --- |
| What it does | Inference JWT access tokens bound to existing managed identities |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | A bearer value shaped like a JWT is verified against `jwt_auth` and resolved to the bound managed key on every request; **Inference JWT bindings** and `/api/v1/admin/jwt-bindings` work |
| When off | JWT authentication stops; ordinary keys keep working and the bindings are kept; `/api/v1/admin/jwt-bindings` answers `404 feature_disabled` |
| Requires | `identity_management`, a `jwt_auth` block and PostgreSQL (`503 storage_unavailable` on the bindings routes without it) |
| Change it | YAML, restart only (startup flag) |

```yaml
features:
  identity_management: true
  jwt_inference: true
```

Changing the issuer, audience, JWKS, algorithms, limits or network is a trust change: it requires a rollout and a review of the bindings.

The issuer must produce this format on purpose: a generic JWT or an IdP's default configuration is not automatically compatible.

## Bind subjects to keys

**In the console:** **Virtual keys → Inference JWT bindings**, for the global admin only (`jwt:manage`). It shows the issuer, audience, trust fingerprint and up to 1,000 subjects.

**Through the API:**

| Endpoint | Body |
| --- | --- |
| `GET /api/v1/admin/jwt-bindings` | — |
| `PUT /api/v1/admin/jwt-bindings` | `{subject, key_id, disabled, version, trust_fingerprint}` |
| `DELETE /api/v1/admin/jwt-bindings` | `{subject, version, trust_fingerprint}`; reverts to the YAML or removes the binding |

- What is edited in the console takes precedence over the YAML. `disabled: true` denies the subject even if the YAML has a binding.
- A stale version, changed trust or exceeded capacity return `409`; a key that does not exist returns `404`.
- `key_id` is the real ID of a managed key, as it appears in **Virtual keys**. YAML keys cannot be bound.
- Every change goes into the audit log; tokens are never stored.

## How to use it

```bash
curl http://localhost:8080/v1/models \
  -H "Authorization: Bearer $ACCESS_TOKEN"
```

On every request, the gateway resolves the binding and checks the key (expiry, revocation, active team) in the database. It then applies the same models, scopes and team policy as an ordinary key. Disabling the binding, revoking the key or changing the policy takes effect on the next request.

## What is validated

- **Format:** compact JWS of up to 16 KiB; a header with only `alg`, `kid` and `typ`; `typ` equal to `at+jwt` or `application/at+jwt`. ID tokens (`typ: JWT`) are refused.
- **Refused:** `none`, HMAC, JWE, embedded keys, key URLs (`jku`, `x5u`) and JSON with duplicate keys.
- **Claims:** exact `iss`; `aud` equal to the audience (or a list containing only it); `sub` required; `exp`, `iat` and `nbf` required.
- **JWKS:** up to 32 keys and 256 KiB, unique `kid`, `use: sig`. RSA from 2,048 to 8,192 bits or EC P-256. Private and symmetric keys are refused.

| Situation | Response |
| --- | --- |
| Invalid token, signature or subject; expired or revoked key | `401` |
| JWKS, trust or database unavailable; more than 32 concurrent verifications | `503` |

Errors do not expose the token, the claims or the JWKS.

### Key cache

- The JWKS is cached for 5 minutes. After that, if the refresh fails, no old key authorizes anything.
- At most one refresh every 30 seconds. An unknown `kid` within that interval is refused: when you rotate the signing key, publish it with a new `kid`.
- The JWKS fetch connects only to approved IPs, with no proxy or redirect, and a 5 s timeout.

## Separation from the console

Console SSO and inference JWT have independent issuers, audiences, JWKS and caches. A console session does not become an inference token, and an access token does not open the console. `route:*` covers only inference routes: it grants no access to MCP or administration. The token is never sent to the provider.

## Limits

- A token can be replayed while it is valid: there is no replay protection by `jti`, no proof of possession (DPoP) and no revocation of an individual token. To cut off access, disable the binding or revoke the key.
- Removing a signing key from the JWKS can take up to 5 minutes to take effect; revocation in the database is immediate.
- It is not an OAuth authorization server: no issuance, no introspection and no full RFC 9068 conformance.
- Turning the flag off stops JWT authentication; ordinary keys keep working and the bindings are kept.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/jwt-bindings` | Lists the subject-to-key bindings (`bindings`) with the trust fingerprint writes must name |
| `PUT /api/v1/admin/jwt-bindings` | Binds one subject to an existing managed key, or changes that binding |

## See also

- [Access control](/docs/features/access-control/).
- [Console SSO](/docs/features/oidc/).
- References: [RFC 8725](https://www.rfc-editor.org/rfc/rfc8725.html), [RFC 9068](https://www.rfc-editor.org/rfc/rfc9068.html), [RFC 7519](https://www.rfc-editor.org/rfc/rfc7519.html), [RFC 7517](https://www.rfc-editor.org/rfc/rfc7517.html).

## Boot policy constraints

`max_ttl_seconds` is required when a JWT trust block is present and accepts 60–3,600 seconds; zero is invalid. `clock_skew_seconds` accepts 0–60 seconds, with omitted or explicit zero allowing no clock skew. These constraints share the typed backend policy and still validate a present block when inference JWT is disabled. They are not new public scalar catalog entries or console trust controls. Binding management retains its own authorization and versioning; changing boot trust requires rollout.
