---
title: "MCP credential reuse"
description: "Credential reuse lets an MCP server use a user's per-user OAuth grant of another server, so the user does not connect the same account twice. It applies only..."
---

Credential reuse lets an MCP server use a user's per-user OAuth grant of another server, so the user does not connect the same account twice. It applies only where:

- the operator declared it;
- the binding still matches;
- the user consented.

With [per-user OAuth](/docs/features/mcp-execution/#per-user-oauth), each user connects their own account on every MCP server that acts as them. When several MCP servers sit behind the same authorization server and accept the same tokens, connecting each one separately is redundant.

## `mcp_credential_reuse` flag

| Field | Value |
| --- | --- |
| What it does | With `mcp_credential_reuse` on, the gateway uses a user's consented per-user OAuth grant of one MCP server for another that declares `reuse_from` it, with the same pre-registered client, audience and issuer and a subset of its scopes; an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the [consent](#consent) routes are served and a consented binding is used as described below |
| When off | the consent routes answer `404 feature_disabled` |
| Requires | `mcp_user_oauth` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_credential_reuse` when `feature_management` is on |

```yaml
features:
  mcp_credential_reuse: true
```

:::caution[A shared audience is a trust decision]
A grant is never shared because hosts, teams or issuers happen to match. A token issued for a shared audience is valid at every resource server that accepts that audience, so the target can act at the source with the user's rights. Declare it only for servers operated under the same trust.
:::

## Declaring a reusable pair

Both servers are boot (YAML) servers with `auth: per_user_oauth` and declare:

- the **same pre-registered** `oauth.client_id` (a dynamic registration is per server and never shared);
- the **same** `oauth.audience`: the RFC 8707 resource the grants are bound to, which both resource servers accept. With an audience set, it is sent as `resource` instead of the server URL on authorization, token and refresh requests;
- on the target, `oauth.reuse_from` naming the source, and explicit `oauth.scopes` that are a subset of the source's.

```yaml
mcp_execution:
  servers:
    - id: docs
      endpoint_url: https://docs.example.com/mcp
      auth: per_user_oauth
      oauth:
        client_id: gateway-mcp
        client_secret_env: MCP_DOCS_CLIENT_SECRET
        scopes: [tools, read]
        audience: https://api.example.com
      tools: [...]
    - id: search
      endpoint_url: https://search.example.com/mcp
      auth: per_user_oauth
      oauth:
        client_id: gateway-mcp
        client_secret_env: MCP_DOCS_CLIENT_SECRET
        scopes: [tools]
        audience: https://api.example.com
        reuse_from: docs
      tools: [...]
```

| Field | Default | Rules |
| --- | --- | --- |
| `oauth.audience` | empty (the server URL is the resource) | absolute `https` URI without query or fragment, compared exactly (plain `http` only on loopback with `allow_loopback_http`); not combined with `omit_resource` |
| `oauth.reuse_from` | empty | a per-user OAuth server with an oauth client, not itself, not itself reusing (no chains); same `client_id` and `audience`; explicit `scopes` within the source's |

The configuration is refused at startup when any rule fails.

Declaring `audience` changes the resource of future authorizations of that server: existing grants keep working until they need a new authorization, which then uses the audience.

## Consent

In **MCP connections** the user sees each server offering reuse, the connection it would use, its audience and scopes, and **Allow** / **Revoke**.

Allowing requires an active grant on the source that includes the target's scopes, and the target's authorization server (discovered from its RFC 9728 metadata) must be the issuer of that grant. Otherwise the consent is refused with `409`:

| Code | Cause |
| --- | --- |
| `mcp_reuse_source_not_connected` | No active grant on the source |
| `mcp_reuse_scope_not_granted` | The source grant does not include the target's scopes |
| `mcp_reuse_issuer_mismatch` | The target's authorization server is not the grant's issuer |
| `mcp_reuse_resource_mismatch` | The source grant was obtained before its `audience` was declared |

The consent records the binding, which the panel shows: source, issuer, client, audience, scopes and the target endpoint the token will be sent to.

Every grant records the resource it was obtained for. A source grant obtained before its `audience` was declared cannot be reused until the user reconnects the source. Reconnecting the source is a new grant and clears its consents.

## Every use checks again

A call to the target with no grant of its own uses the source grant only if:

- the consent still names the declared source, client, audience and the target's endpoint (repointing the target needs a new consent);
- the source grant was obtained for the consented audience;
- the target's scopes are within the consented scopes (an expanded declaration needs a new consent) and within the scopes granted to the source;
- the source grant's issuer is the consented issuer, and the target's discovered authorization server is that issuer: a server that trusts another authorization server never receives the token (confused deputy);
- the source grant is active, refreshed when needed under its cross-replica claim.

Otherwise the call answers `401 mcp_auth_required`, as a call with no grant does; it never falls back to a team or boot credential. The checks run again on the grant that is actually sent, after any refresh. The token is never copied, logged or shown: the source grant stays the only encrypted copy, and the [execution trail](/docs/features/mcp-execution-audit/) records the credential class `user_oauth_reused`.

The issuer check compares the target's own RFC 9728 metadata with the grant's issuer: it stops a server that honestly trusts another authorization server, but a resource server can advertise any issuer, so the endpoint binding in the consent and the operator's declaration remain the controls against an untrusted target.

A grant whose resource no longer matches its server's configuration (an `audience` added or changed) is not sent to that server either; the user reconnects.

## Revocation

- **Revoke** (`DELETE /api/v1/admin/mcp/servers/{id}/oauth/reuse`) removes one binding; the source connection and other bindings stay.
- Disconnecting the source revokes every binding built on it in the same transaction.
- Deleting the user removes their bindings.
- Revoking a binding does not revoke the token at the provider: a token the target already received stays valid there until it expires. Disconnect the source to revoke the grant at the provider.

Each consent and revocation is in the identity audit (`mcp_oauth.reuse_consent`, `mcp_oauth.reuse_revoke`).

## Routes

All require a named console user and `mcp_oauth:self`.

| Route | Behavior |
| --- | --- |
| `GET /api/v1/admin/mcp/oauth/reuse` | Offers: `server_id`, `source_server_id`, `audience`, `scopes`, `source_connected`, `consent` and `current` (false when the declaration changed since the consent) |
| `POST /api/v1/admin/mcp/servers/{id}/oauth/reuse` | Consent for the caller |
| `DELETE /api/v1/admin/mcp/servers/{id}/oauth/reuse` | Revoke the caller's consent |
