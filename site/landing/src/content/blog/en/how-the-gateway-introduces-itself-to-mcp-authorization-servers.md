---
title: "How the gateway introduces itself to MCP authorization servers."
description: "Per-user MCP OAuth now uses a Client ID Metadata Document where the authorization server accepts one, with a name, site and logo you configure."
date: 2026-12-05
author: team
category: article
tags: [mcp, security, configuration]
docs:
  - title: How the gateway identifies itself
    href: /docs/features/mcp-execution/#how-the-gateway-identifies-itself
  - title: The OAuth client identity
    href: /docs/features/mcp-execution/#the-oauth-client-identity
  - title: OAuth client credentials
    href: /docs/features/mcp-execution/#oauth-client-credentials
draft: true
---

When a user connects an MCP server that acts on their behalf, the server's authorization server has to know which client is asking. Until now the gateway either used a client you registered by hand or registered itself (RFC 7591) under the fixed name `m7gtw`. It now also speaks the way the MCP authorization specification prefers, and the name is yours.

## A Client ID Metadata Document

An authorization server that advertises `client_id_metadata_document_supported` accepts an HTTPS URL as `client_id`. The gateway sends `https://<your console origin>/mcp/oauth/client-metadata.json`, and the authorization server fetches that document from the gateway:

```json
{"client_id":"https://gateway.example.com/mcp/oauth/client-metadata.json","client_name":"Acme Platform","client_uri":"https://gateway.example.com","redirect_uris":["https://gateway.example.com/api/v1/admin/mcp/oauth/callback"],"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_method":"none","application_type":"web"}
```

Nothing is registered or stored. The gateway is a public client and PKCE protects the code exchange, so the document holds no secret. It is built from configuration only, never from the request's host, and the same configuration serves the same bytes.

The order is: a client you pre-registered, then a registration the gateway already stored (so existing grants keep refreshing), then the document, then dynamic registration.

## Your name on the consent screen

```yaml
mcp_execution:
  oauth_redirect_url: https://gateway.example.com/api/v1/admin/mcp/oauth/callback
  client_identity:
    name: Acme Platform
    logo_uri: https://gateway.example.com/static/acme.png
```

Without a name, the gateway uses the console branding's product name, else `m7gtw`. `client_uri` defaults to the gateway's own origin and there is no default logo. The defaults stay on the gateway's host on purpose: Keycloak's default registration policy refused a client URL on any other host in our test.

The MCP registry page shows the identity in effect under **Execution settings**, with the source of each value and the document's address.

## An audience for client credentials

Some identity providers issue a token for an API only when the request names it. `client_credentials.audience` sends the `audience` parameter, next to `resource` when both are set.

:::reproduce
Both were run against real authorization servers in disposable containers. `TestMCPUserOAuthKeycloak` connects through Keycloak 26.8 started with `--features=cimd`: Keycloak fetched the document from the gateway over HTTPS and issued the token to that client, then the same test registers dynamically with the configured identity. `TestMCPClientCredentialsAudienceHydra` mints tokens at Ory Hydra and checks `aud` on the MCP server. Both live in `internal/gateway/`.
:::
