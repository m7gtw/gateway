---
title: "MCP tools"
description: "The gateway lists and calls MCP tools for API keys under the same access control as models. Every MCP tool is a door into your systems (internal search, tick..."
---

The gateway lists and calls MCP tools for API keys under the same access control as models. Every MCP tool is a door into your systems (internal search, tickets, databases), so:

- a key only lists and calls the tools approved for its team;
- the server credential stays in the gateway;
- every call has a log and a trace, without arguments or results.

| Flag | What it turns on |
| --- | --- |
| [`mcp_registry`](#mcp_registry-flag) | The server catalog, visible by scope |
| [`mcp_management`](#mcp_management-flag) | Creating, editing, and deactivating catalog entries |
| [`mcp_execution`](#mcp_execution-flag) | Listing and calling tools (boot) |
| [`mcp_connect`](#mcp_connect-flag) | Registering and approving servers from the console, with quarantine on schema change |
| [`mcp_catalog`](#mcp_catalog-flag) | Searching for servers in the official MCP Registry |
| [`mcp_team_credentials`](#mcp_team_credentials-flag) | Per-team server credential (BYOK) |
| [`mcp_user_oauth`](#mcp_user_oauth-flag) | Per-user OAuth |
| [`mcp_health_checks`](#mcp_health_checks-flag) | On-demand health check |
| [`mcp_client_credentials`](#mcp_client_credentials-flag) | The gateway's own OAuth client credentials toward a server |
| [`mcp_aws_sigv4`](#mcp_aws_sigv4-flag) | AWS SigV4-signed requests toward a server |

Each flag is described in full under [Feature flags for MCP tools](#feature-flags-for-mcp-tools).

The shipped profile enables the MCP registry and its inventory editor. To run your first tool, enable MCP execution at startup, register a server, review its tools and grant the calling team access. Enable [MCP ingress](/docs/features/mcp-ingress/) to connect an MCP client.

## Two ways to register a server

| | YAML (boot trust) | Console (`mcp_connect`) |
| --- | --- | --- |
| Who defines the endpoint and grants | The operator, in the YAML, with a rollout | The admin, in the console, without restarting |
| Approval | Tool by tool, in the YAML | Tool by tool, pinned to the hash of the reviewed schema |
| Schema change | Shows up in the health check | The tool goes into quarantine until approved again |

### From the YAML

```yaml
features:
  mcp_registry: true
  mcp_execution: true
mcp_servers:
  - id: knowledge
    name: Knowledge
    transport: streamable_http
    url: https://mcp.example.com/mcp
    scopes: [team:platform]
mcp_execution:
  protocol_version: '2025-11-25'
  allowed_origins: [https://mcp.example.com]
  allowed_private_cidrs: []
  allow_loopback_http: false
  servers:
    - id: knowledge
      endpoint_url: https://mcp.example.com/mcp
      credential_env: MCP_KNOWLEDGE_TOKEN   # optional; bearer sent to the server
      tools:
        - name: search
          allowed_team_ids: [platform]
          allowed_key_ids: [key_from_existing_inventory]
```

The `mcp_servers` registry entry names and scopes the server:

| Key | Default | What it does |
| --- | --- | --- |
| `mcp_servers[].id` | required | Unique server ID, also the `mcp_execution.servers[].id` of its execution settings |
| `mcp_servers[].name` | required | Display name in the console and the server list |
| `mcp_servers[].transport` | required | `streamable_http`, the only transport the gateway speaks |
| `mcp_servers[].url` | required | The server's address as listed to clients |
| `mcp_servers[].scopes` | `[]` | Who sees the server: `team:<id>`, `group:<id>` and similar scopes |
| `mcp_servers[].disabled` | `false` | Hides the server without removing it |

The execution trust:

| Key | Default | What it does |
| --- | --- | --- |
| `mcp_execution.protocol_version` | `2025-11-25` | MCP revision used toward servers: `2025-11-25`, `2026-07-28` or `auto` ([protocol 2026-07-28](/docs/features/mcp-protocol-2026-07-28/)) |
| `mcp_execution.allowed_origins` | `[]` | Up to 64 exact origins the gateway may call |
| `mcp_execution.allowed_private_cidrs` | `[]` | Up to 32 private networks (RFC 1918/ULA) a server address may resolve to; any other private address is refused |
| `mcp_execution.allow_loopback_http` | `false` | Allows `http://` to loopback, for development only |
| `mcp_execution.servers[].id` | required | The `mcp_servers` entry these execution settings belong to (at most 64) |
| `mcp_execution.servers[].endpoint_url` | required | The server's Streamable HTTP endpoint the gateway calls; its origin must be in `allowed_origins` |
| `mcp_execution.servers[].credential_env` | empty | Variable holding the bearer token sent to the server |
| `mcp_execution.servers[].tools[].name` | required | The upstream tool name the grant allows |
| `mcp_execution.servers[].tools[].allowed_team_ids` | `[]` | Up to 128 teams whose keys may call the tool |
| `mcp_execution.servers[].tools[].allowed_key_ids` | `[]` | Up to 128 key IDs that may call the tool; a grant needs teams, keys or both |
| `mcp_execution.servers[].tools[].description` | empty | Your reviewed description of the tool for [tool search](/docs/features/mcp-tool-search/); the upstream's own text is never copied |
| `mcp_execution.servers[].tools[].arguments` | none | Up to 8 [argument conditions](#argument-conditions) that narrow the grant by the values of named arguments (`name` with `allowed_values` or `max`); needs `mcp_argument_conditions` |
| `mcp_execution.oauth_redirect_url` | empty | The callback registered at every authorization server for [per-user OAuth](#per-user-oauth): exactly `<console origin>/api/v1/admin/mcp/oauth/callback` |
| `mcp_execution.client_identity` | see [the OAuth client identity](#the-oauth-client-identity) | How the gateway names itself to authorization servers: `name`, `uri`, `logo_uri` and `metadata_document` |

- Endpoint, origins, networks, credential, and grants are boot settings: the console does not widen that boundary.
- `GET /api/v1/admin/config` serves the rest of the block, effective and read-only, as `mcp_execution`. The MCP servers page lists them under **Execution settings**.
  - Served: `protocol_version`, `tool_search`, `openapi`, `audit`, `ingress`, `composition`, `scheduled_health`, `servers` and `client_identity` (effective, with the source of each value and the public URL of the client metadata document).
  - Each `servers` entry carries only `id`, `auth`, `protocol_version`, `allow_user_credential` and `scheduled_health`.
  - Never served: endpoint URLs, OAuth and token-exchange profiles, tool grants, credential names, `allowed_origins`, `allowed_private_cidrs` and `oauth_redirect_url`.
- `allowed_origins` are exact origins (`https://host[:port]`), with no wildcard. The URL does not accept a user, query, fragment, or redirect.
- Private networks (RFC 1918/ULA) only with an explicit CIDR; loopback only with `allow_loopback_http`, for development.
- Within each grant list, **OR** applies; with both lists filled in, **AND** applies. Both empty is refused.

### From the console

With `mcp_connect` (requires `mcp_execution`, `mcp_registry`, `ui`, and PostgreSQL), the **MCP servers** screen and the `/api/v1/admin/mcp/managed-servers` API follow a cycle:

1. **Register or import.** Every server starts as `draft`. The import reads `mcpServers` from Claude Desktop, Cursor, or VS Code: entries with a `url` become drafts; stdio entries are refused, because the gateway does not execute commands; static headers are not imported.
2. **Test.** `initialize` + `tools/list` records a snapshot with the hash of each tool's `inputSchema`. Tools with a schema outside the [supported subset](#supported-schemas) become `unsupported` and cannot be approved. With [`mcp_request_replay`](/docs/features/trace-explorer/#mcp_request_replay-flag) on, the snapshot also records each tool's `readOnlyHint` and `destructiveHint`, which the approval pins for [replay](/docs/features/trace-explorer/#replay-an-mcp-operation).
3. **Approve** tools from that snapshot for explicit teams (no `*`).
4. **Execute.** Only `active` servers, and only for keys of teams with an approval.
5. **Drift.** If the served schema changes, the tool disappears from the listing and the call responds `409 mcp_tool_quarantined`; the server stays `drift_pending` until a new test and a new approval. Turning [`mcp_apps`](/docs/features/mcp-ingress/#mcp_apps-flag) on or off changes what every test and call declares to the server, and a server may list other tools then: test and approve again after changing it.

Changing the endpoint or the authentication sends the server back to `draft` and deletes the approvals. An `active` server must be deactivated before it can be deleted. The network of a console server reaches only the endpoint's origin; private networks and loopback still depend on the boot policy.

**Discover** (`mcp_catalog`) lists servers from the [official MCP Registry](https://registry.modelcontextprotocol.io) live, with a 10 min cache. **Use** fills in a draft with the remote HTTPS endpoint; nothing runs before the cycle above. Package-only servers (npm, PyPI, OCI) show up as local, because the gateway does not run stdio.

## How to use it

```bash
curl http://localhost:8080/v1/mcp/servers/knowledge/tools \
  -H "Authorization: Bearer $GATEWAY_API_KEY"

curl http://localhost:8080/v1/mcp/servers/knowledge/tools/call \
  -H "Authorization: Bearer $GATEWAY_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"name": "search", "arguments": {"query": "refund policy"}}'
```

A key needs all of the following at once:
1. the `mcp:read` **and** `mcp:execute` scopes (`route:*` does not cover them);
2. all of the server's scopes in the catalog (`team:<id>` compares the key's team);
3. a grant or approval for the tool;
4. and, with [plans](/docs/features/entitlements/), the `mcp_execution` entitlement.

`team_admin` does not issue keys with MCP scopes. A forbidden tool is denied before any connection; a nonexistent one never receives `tools/call`.

These routes serve models and scripts, so a tool whose `_meta.ui.visibility` leaves out `"model"` (an app-only tool of [MCP Apps](/docs/features/mcp-ingress/#visibility-and-app-only-tools)) is never listed here, and a call answers `404` as for a tool that does not exist. That holds with `mcp_apps` on or off, and a tool whose `_meta.ui` the gateway cannot read counts as app-only.

While `mcp_apps` is on these routes declare MCP Apps to the server, as every operation does, so a server lists the same tools here as to an app host; a listed tool carries no `_meta.ui`, and a tool with an app that models may see is listed and called as any other, its result carrying the text fallback the extension requires.

**In the console:** the **MCP tools** panel lists and calls tools with a key that lives only in the page's memory, and asks you to confirm each call after you review the name and arguments. Nothing is called when the screen opens. Results appear as escaped text.

## Credentials

- **Server (boot):** `credential_env`, a bearer of 16 to 8,192 bytes in the environment or a Secret.
- **Per team (BYOK):** with `mcp_team_credentials`, `PUT /api/v1/admin/mcp/servers/{id}/credentials/{team}` stores, encrypted, the credential used by that team's keys. Admin and operator manage any team; `team_admin`, their own. The listing shows only the teams, never the value.
- **Per user (OAuth):** see below.
- **Gateway identity, OAuth client credentials:** `auth: client_credentials`, see [OAuth client credentials](#oauth-client-credentials).
- **Gateway identity, AWS SigV4:** `auth: aws_sigv4`, see [AWS SigV4](#aws-sigv4).

The gateway never passes the client's bearer, cookies, or administrative headers to the MCP server, only the configured credential and `X-Request-Id`/`traceparent`.

### OAuth client credentials

Use this when the MCP server's authorization server issues tokens to services, with the OAuth 2.0 client credentials grant. The gateway gets one token for the server and uses it for every caller its grants admit; the tool grants still decide who may call what.

```yaml
features:
  mcp_execution: true
  mcp_client_credentials: true
mcp_execution:
  allowed_origins: [https://mcp.example.com, https://auth.example.com]
  servers:
    - id: knowledge
      endpoint_url: https://mcp.example.com/mcp
      auth: client_credentials
      client_credentials:
        token_endpoint: https://auth.example.com/oauth/token
        client_id: m7gtw
        client_secret_env: MCP_KNOWLEDGE_CLIENT_SECRET
        scopes: [tools.read, tools.call]
      tools:
        - name: search
          allowed_team_ids: [platform]
```

| Key | Default | What it does |
| --- | --- | --- |
| `client_credentials.token_endpoint` | required | The token endpoint; an absolute `https` URL whose origin is in `allowed_origins` |
| `client_credentials.client_id` | required | The gateway's client ID, up to 256 characters without spaces |
| `client_credentials.client_secret_env` | required | Variable holding the client secret |
| `client_credentials.client_auth` | `client_secret_basic` | How the client authenticates: `client_secret_basic` (HTTP Basic) or `client_secret_post` (in the form) |
| `client_credentials.scopes` | `[]` | Up to 32 scopes sent as `scope`; none sends no `scope` |
| `client_credentials.resource` | empty | An RFC 8707 `resource` indicator (absolute `https` URL); empty sends none |
| `client_credentials.audience` | empty | Sent as the `audience` parameter, which some identity providers require before they issue a token for an API; 1 to 512 visible ASCII characters, no spaces. With `resource` set too, both are sent; empty sends none |

How the token is used:

- It is cached per server, replica and token request (endpoint, client, scopes, `resource`, `audience`), and renewed one minute before `expires_in` ends. Without `expires_in` it is kept 5 minutes; at most 24 hours.
- Concurrent calls share one token request.
- A `400`, `401` or `403` from the token endpoint answers `503 mcp_client_credentials_refused`. The gateway then waits 30 seconds before asking again, doubling up to 10 minutes, so a wrong secret does not hammer the authorization server.
- An unreachable or failing endpoint answers `503 mcp_client_credentials_unavailable`, and the gateway waits 5 seconds before asking again. In both cases nothing is sent to the MCP server.
- If the MCP server refuses a cached token before it expires (it was revoked), that call fails and the next one gets a new token.
- The execution trail records the credential as `boot`, the gateway's own configured identity. Health checks use the same token.
- `private_key_jwt` client authentication is not supported.

### AWS SigV4

Use this for an MCP server behind AWS IAM, such as Amazon Bedrock AgentCore Gateway. The gateway signs every request with its own AWS identity, so no bearer token exists.

```yaml
features:
  mcp_execution: true
  mcp_aws_sigv4: true
mcp_execution:
  allowed_origins: [https://example-gateway.gateway.bedrock-agentcore.us-east-1.amazonaws.com]
  servers:
    - id: agentcore
      endpoint_url: https://example-gateway.gateway.bedrock-agentcore.us-east-1.amazonaws.com/mcp
      auth: aws_sigv4
      aws_sigv4:
        region: us-east-1
      tools:
        - name: search
          allowed_team_ids: [platform]
```

| Key | Default | What it does |
| --- | --- | --- |
| `aws_sigv4.region` | required | The signing region, such as `us-east-1` |
| `aws_sigv4.service` | `bedrock-agentcore` | The SigV4 signing name of the service |
| `aws_sigv4.credential` | `auto` | Where the AWS credentials come from: `auto`, `env`, `web_identity` (IRSA), `container` (EKS Pod Identity, ECS), `instance` (EC2 role) or `process`/`cli` (AWS CLI, local development) |
| `aws_sigv4.profile` | empty | The AWS CLI profile, only with `process` or `cli` |

- `auto` reads, in order, `AWS_ACCESS_KEY_ID`, then `AWS_WEB_IDENTITY_TOKEN_FILE`, then the container credentials variables, then the AWS CLI.
- The credentials are loaded once per server and identity, and again only shortly before temporary ones expire.
- The signature covers the host, `X-Amz-Date`, the session token when there is one, and the body.
- To assume another role, give the gateway that role through IRSA or Pod Identity; the gateway does not call `AssumeRole` itself.

### Per-user OAuth

With `mcp_user_oauth`, a server declared with `auth: per_user_oauth` uses **only the user's own token**. Without a token, the call responds `401 mcp_auth_required` with a `connect_url`; it never falls back to the team or boot credential.

```yaml
mcp_execution:
  allowed_origins: [https://mcp.example.com, https://login.example.com]  # include the authorization server
  oauth_redirect_url: https://gateway.example.com/api/v1/admin/mcp/oauth/callback
  servers:
    - id: docs
      endpoint_url: https://mcp.example.com/mcp
      auth: per_user_oauth
      oauth:                       # optional; without client_id, see "How the gateway identifies itself"
        client_id: gateway-mcp
        client_secret_env: MCP_DOCS_CLIENT_SECRET
        scopes: [openid]
        # omit_resource: true      # only for servers that reject RFC 8707
      tools: [{name: search, allowed_team_ids: [platform]}]
```

| Key | Default | What it does |
| --- | --- | --- |
| `mcp_execution.servers[].oauth.client_id` | empty (the gateway [identifies itself](#how-the-gateway-identifies-itself)) | The client pre-registered at the server's authorization server; at most 256 characters, no spaces |
| `mcp_execution.servers[].oauth.client_secret_env` | empty (a public client with PKCE) | The variable holding that client's secret; needs `client_id`. The secret is read from the environment and never stored or returned |
| `mcp_execution.servers[].oauth.scopes` | the `scopes_supported` of the server's RFC 9728 metadata | The scopes each user's authorization asks for; up to 32 |
| `mcp_execution.servers[].oauth.omit_resource` | `false` | Drops the RFC 8707 `resource` parameter, only for authorization servers that reject it |
| `mcp_execution.servers[].oauth.metadata_document` | inherits `client_identity.metadata_document` | Overrides it for this server: `false` registers dynamically even when the authorization server accepts the client metadata document, `true` uses the document while it is off globally |

- Each user connects their own account in **MCP connections**.
- The gateway discovers the authorization server (RFC 9728, RFC 8414/OIDC), requires PKCE S256, sends `resource` (RFC 8707), and uses single-use `state`.
- The token is stored encrypted; refresh is serialized across replicas by a short claim on the grant, without holding a database transaction during the call to the authorization server.
- A refresh, once sent, runs to its end (at most 20 seconds) even when the request that started it goes away, and its answer is stored: an authorization server that rotates refresh tokens has already spent the old one by then, so dropping the answer would end the user's connection on every replica.
- Disconnecting revokes at the provider when it publishes a `revocation_endpoint`.
- Only a refusal from the token endpoint (HTTP 400/401, such as `invalid_grant`) ends the connection and asks the user to connect again. A timeout, network error, 5xx, or 429 keeps the grant: the current access token is used while it is still valid, and otherwise the call answers `503 mcp_credentials_unavailable` and can be retried.
- Discovery of the authorization server is cached for ten minutes per server, endpoint, and network policy, so changing a server's URL or the trusted origins takes effect on the next call.
- At execution, the token of the **user who owns the key** applies ([owners](/docs/features/identity-ownership/)). A key without a human owner gets 401.
- Tested against a real Keycloak 26.8: the client metadata document (Keycloak fetching it from the gateway over HTTPS), dynamic registration with the configured identity, refresh and revocation.

#### How the gateway identifies itself

Each authorization server needs to know which client is asking. The gateway picks the first of these that applies, per server and authorization server:

1. **A pre-registered client:** `oauth.client_id` (and `oauth.client_secret_env`) from the YAML.
2. **The client already recorded** for this server and authorization server: an earlier registration, or the metadata document when an earlier connection used it. Every grant of the pair keeps one client, so grants keep refreshing on every replica.
3. **Its client metadata document**, when the authorization server advertises `client_id_metadata_document_supported` (the MCP authorization specification's preferred way): the gateway sends the document's HTTPS URL as `client_id`, and the authorization server fetches the document from the gateway. Nothing is registered at the authorization server; the gateway is a public client, PKCE protects the code exchange, and the gateway records the choice for the pair.
4. **Dynamic registration** (RFC 7591), which the gateway stores encrypted per server and authorization server. When two users connect the same server at the same moment, both continue with the client recorded first.

Turn the third option off with `client_identity.metadata_document: false`, or for one server with `oauth.metadata_document: false`, when an authorization server advertises it but cannot reach the gateway or does not trust its host. `oauth.metadata_document: true` turns it on for one server while it is off globally.

:::note[When users connect again]
A grant belongs to the client and the authorization server that issued it. The connection shows **needs re-authorization**, and the user connects again, when:

- the metadata document is turned off for the server, or the console origin in `oauth_redirect_url` changes, and the grant came through the document;
- the MCP server starts naming another authorization server. The grant's tokens are never sent to the new one, for refresh or revocation;
- during a rollout that changes `metadata_document`, replicas with different values replace each other's client for a server on each new connection, until the rollout ends.
:::

#### The OAuth client identity

```yaml
mcp_execution:
  oauth_redirect_url: https://gateway.example.com/api/v1/admin/mcp/oauth/callback
  client_identity:
    name: Acme Platform                         # default: the console branding's product name, else m7gtw
    uri: https://gateway.example.com              # default: the origin of oauth_redirect_url
    logo_uri: https://cdn.example.com/acme.png    # default: none
    metadata_document: true                       # default: true
```

| Key | Default | What it does |
| --- | --- | --- |
| `client_identity.name` | the product name of the [console branding](/docs/features/console-branding/) when `console_branding` is on, else `m7gtw` | The `client_name` authorization servers show on their consent screen; 1 to 64 characters, no surrounding spaces or control characters |
| `client_identity.uri` | the origin of `oauth_redirect_url` | The `client_uri`, a page about the client; an absolute `https` URL of at most 512 bytes, without credentials or fragment |
| `client_identity.logo_uri` | none | The `logo_uri`; same rules as `uri` |
| `client_identity.metadata_document` | `true` | Use the client metadata document with authorization servers that advertise it; a server's `oauth.metadata_document` overrides it. It also needs an `https` `oauth_redirect_url`: the document's URL must be HTTPS |

- The identity goes into the metadata document and into every dynamic registration. A registration already stored keeps the identity it was made with; the document always shows the current one.
- The defaults never point at another host than the gateway: many authorization servers accept a registration only when its URLs are on a trusted host (Keycloak's default **Trusted Hosts** policy refuses any other), so set `uri` and `logo_uri` only to URLs your authorization servers accept.
- The name rejects control characters and invisible format characters (such as a right-to-left override), which could disguise it on a consent screen.
- All four are boot settings (restart to change). The name follows the console branding at run time when the YAML sets none.
- The **MCP registry** page shows the effective identity under **Execution settings**, with the source of each value and the document's URL; `GET /api/v1/admin/config` serves it as `mcp_execution.client_identity`.

#### The client metadata document

The gateway serves its document at `<origin of oauth_redirect_url>/mcp/oauth/client-metadata.json`, without a session, while `mcp_user_oauth` and `mcp_execution` are on and the metadata document is on globally or for at least one server:

```json
{"client_id":"https://gateway.example.com/mcp/oauth/client-metadata.json","client_name":"Acme Platform","client_uri":"https://gateway.example.com","logo_uri":"https://cdn.example.com/acme.png","redirect_uris":["https://gateway.example.com/api/v1/admin/mcp/oauth/callback"],"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"token_endpoint_auth_method":"none","application_type":"web"}
```

- It is built from the configuration only, never from the request's `Host`, so the same configuration always serves the same bytes. It never holds a secret.
- `Cache-Control: public, max-age=300` and an `ETag`; a matching `If-None-Match` gets `304`.
- The path is outside `/api/` and `/v1/`, so [source-IP controls](/docs/security/source-ip-controls/) for the console and the API never hide it from an authorization server. The authorization server must reach the gateway's public origin over HTTPS.
- At the authorization server, allow the gateway's host for metadata documents. In Keycloak (tested with 26.8, where the feature is experimental and needs `--features=cimd`): a client profile with the **client-id-metadata-document** executor listing the host in its trusted domains, and a client policy with the **client-id-uri** condition on `https` and that host.

## Groups and toolsets

- A server that requires `group:<id>` in its scopes shows up for keys that reference the group, if the group lists it in `mcp_servers` and the team policy also references the group.
- `access_groups[].mcp_tools` (`server/tool`) restricts the tools for whoever comes in through the group, always within the boot grants.

See [access groups](/docs/features/access-control/#access-groups).

## Argument conditions

A grant says which teams may call a tool. Sometimes that is too wide: a team should open issues with `create_issue`, but only in its own repositories; a team may run `export_rows`, but never more than a thousand at a time. With `mcp_argument_conditions` on, a grant can restrict **named arguments of the call**:

```yaml
features:
  mcp_argument_conditions: true
mcp_execution:
  servers:
    - id: tracker
      endpoint_url: https://tracker.example.com/mcp
      tools:
        - name: create_issue
          allowed_team_ids: [team_web]
          arguments:
            - name: repo
              allowed_values: [acme/web, acme/design-system]
        - name: export_rows
          allowed_team_ids: [team_web]
          arguments:
            - name: limit
              max: 1000
```

For a console-managed server, the same conditions are set per tool in **MCP servers → Review**, under **Argument conditions**, and sent with the approval (`tools[].arguments` of `POST /api/v1/admin/mcp/managed-servers/{id}/approve`). They are part of what the reviewer approves: the server's `approvals` list them and, with [discovery history](/docs/features/mcp-discovery-history/), every grant revision keeps the conditions before and after.

| Field | Default | Bounds | What it does |
| --- | --- | --- | --- |
| `tools[].arguments` | none | Up to 8 conditions per grant, one per argument name | Every condition must hold for the call to go through |
| `tools[].arguments[].name` | required | 1 to 128 bytes, no control characters | The top-level argument the condition reads |
| `tools[].arguments[].allowed_values` | none | 1 to 32 strings of up to 256 bytes each | The exact strings the argument may be, compared byte for byte |
| `tools[].arguments[].max` | none | A finite number | The highest number the argument may be |

A condition takes `allowed_values` or `max`, exactly one.

**A call must prove it is inside the condition.** It is refused when the conditioned argument:

- is absent (the tool's own default could be anything);
- appears twice in the arguments object, or beside a member whose name differs only in letter case (`repo` and `Repo`): a server may read the first where another reader takes the last, or read both names as one;
- is of another JSON type: a list, an object or a number where a string is listed, a numeric string where a ceiling is set;
- is a string outside the list, also when it differs only in case or has a listed value as its prefix;
- is a number above the ceiling. The comparison is exact, also for integers too large for a floating-point number. A ceiling has no floor: a negative number is under it.

The refusal is `403 mcp_argument_denied`. It names the argument, which is your own word from the grant, and never the value sent. Nothing reaches the server, and under a [budget](/docs/features/budgets-and-tpm/) the call's reservation is released without a charge.

- Through the [MCP ingress](/docs/features/mcp-ingress/) it is JSON-RPC `-32001` with `data.code: mcp_argument_denied`.
- It is a different answer from a schema error (`invalid_arguments`) and from a guardrail block (`guardrail_blocked`), so a client and an auditor can tell an authorization refusal from the other two.
- With the [execution audit](/docs/features/mcp-execution-audit/), the call's record ends with `403` and the code `mcp_argument_denied`, like every refusal before sending.

**An approval replaces the whole grant.** A tool approved again without `arguments` has none afterwards, exactly as a team left out of `allowed_team_ids` loses the tool. The console sends the stored conditions back with every approval; an API client must send them too.

What a condition is **not**:

- **Not an expression.** There is no operator to choose, no pattern, no wildcard and no path into nested values: the name is a top-level argument and the comparison follows from the field you set. [Why m7gtw has no policy language](/docs/features/conditional-routing/#why-there-is-no-policy-language) gives the reasons.
- **Not a grant.** A condition only narrows: a key outside `allowed_team_ids` and `allowed_key_ids` never reaches the tool, whatever it sends.
- **Not a guardrail.** [Guardrails](/docs/features/guardrails/#agents-and-mcp-tools) read every string of the arguments for content (a secret, personal data); a condition reads one named argument for authorization. A guardrail's mask runs first, and the condition reads what the server would get.
- **Not checked against the tool's schema.** The gateway does not verify that the tool has the argument. A condition on a name the tool never receives refuses every call, which is the safe direction: test the grant after you set it.

Listing tools is not a call: a tool with conditions stays in `tools/list` and in [tool search](/docs/features/mcp-tool-search/) for the teams that may call it.

## Health check

With `mcp_health_checks`, admin and operator check a boot server at `POST /api/v1/admin/mcp/servers/{id}/health` or on the catalog card. The check runs `initialize` + `tools/list`, without calling tools, within 10 s.

The result shows reachability, tool count, present and missing grants, latency, and error class. It compares names and schema hashes with the previous check (tools added, removed, or changed). It lives in process memory and becomes `stale` after 5 min.

Nothing is checked automatically (see [scheduled health checks](/docs/features/mcp-scheduled-health/) for background checks); servers with per-user OAuth have no health check.

A failure can trigger the `mcp_health_failed` alert ([alerts](/docs/features/alerting/)).

## Errors

| Code | HTTP | Cause |
| --- | --- | --- |
| `rate_limit_exceeded` | 429 | A requests-per-minute policy of the key, its team or its organization is spent; `Retry-After` says when to send again |
| `concurrency_limit_exceeded` | 429 | A `max_concurrent` cap of the key, its team or its organization is full in this replica |
| `mcp_busy` | 503 | All 4 concurrent operations were busy for more than 3 s |
| `mcp_upstream_timeout` | 504 | The server did not respond within 30 s |
| `mcp_upstream_unauthorized` | 502 | The server responded 401/403 to the gateway's credential |
| `mcp_upstream_unreachable` | 502 | Connection refused, host unreachable, or name not resolved |
| `mcp_upstream_failed` | 502 | Another failure or a profile violation |
| `mcp_tool_quarantined` | 409 | The schema changed since approval |
| `mcp_argument_denied` | 403 | The tool grant has [argument conditions](#argument-conditions) and the call's arguments are outside them; nothing was sent |
| `mcp_auth_required` | 401 | The user's OAuth is missing |
| `guardrail_blocked` | 400 | An input guardrail of the server blocked the arguments; nothing was sent |
| `guardrail_blocked_output` | 502 | An output guardrail of the server blocked the answer; the tool ran. With the guardrail's `refusal`, the answer is instead `200` with a result marked `isError` whose only content is the refusal |
| `guardrail_unavailable` | 503 | A guardrail service with `on_error: block` could not check the arguments or the answer |

**Guardrails.** With `guardrails` on, a tool call passes the guardrails that cover `mcp:<server_id>` (a guardrail with an empty `models` list covers every server):

- The input stage reads every string of `arguments` before anything is sent, and a mask rewrites what the server gets.
- The output stage reads the result's text items, an embedded resource's text and every string of `structuredContent`. Images, audio and blobs are not text.
- While a `mask` or `block` output guardrail covers the server, relayed progress notifications lose their `message`.
- A listing (`tools`) is not inspected.

Details: [Guardrails: agents and MCP tools](/docs/features/guardrails/#agents-and-mcp-tools).

**Upgrading:** tool calls passed no guardrail before this release; list model aliases in a guardrail's `models` to keep it to models.

**A call is never repeated.** An error, timeout, or dropped connection does not trigger a retry, because a tool may have side effects. Canceling sends `notifications/cancelled`, but the effect may already have happened: check the target system before calling again.

## Supported schemas

The gateway validates arguments locally with a subset of JSON Schema 2020-12: a `type: object` root, simple types (and a union with `null`), `properties`, `required`, `additionalProperties`, `items`, `minItems`/`maxItems`, `minLength`/`maxLength`, `minimum`/`maximum`, and `enum`. `title`, `description`, and `default` are annotations only.

At the root only, one `oneOf`, `anyOf` or `allOf` over `type: object` schemas of this same subset may take the place of the root type, for tools that accept one of several argument shapes: `oneOf` needs exactly one branch to match, `anyOf` at least one, `allOf` all of them. The tool is listed with its schema as the server sent it.

Not accepted: `$ref`, `$defs`, regex, `format`, and combinators anywhere but the root. Tools with these constructs are left out. The `outputSchema` is not validated: the result is treated as untrusted data.

## Network protections and limits

- Every resolved IP must be allowed, and the connection goes straight to the validated IP (protecting against DNS rebinding). The environment proxy is turned off. Link-local, cloud metadata, and special ranges are refused.
- Each operation opens its own session with the server; nothing is shared between keys.
- Responses that echo the credential or the session are refused. This does not replace trusting the server.

| Limit | Value |
| --- | --- |
| Concurrent operations | 4 per process, after the key's own limits |
| Time per operation | 30 s |
| Response / session | 1 MiB / 2 MiB |
| Tools per server | 256, in up to 8 pages |
| Arguments / schema | 64 KiB each |

## Limits

- Protocol **2025-11-25** with Streamable HTTP by default. Revision 2026-07-28 is spoken to an upstream server only with the [`mcp_protocol_2026_07_28`](/docs/features/mcp-protocol-2026-07-28/#mcp_protocol_2026_07_28-flag) flag on and `mcp_execution.protocol_version` (or the server's own override) set to `2026-07-28` or `auto`.
- This page's routes are a REST facade over an MCP client. A client that speaks MCP itself (JSON-RPC over Streamable HTTP) uses the [MCP ingress](/docs/features/mcp-ingress/) (`mcp_ingress`) and [composition](/docs/features/mcp-composition/) (`mcp_composition`) instead.
- No stdio, resources, prompts, sampling, elicitation, tasks, or SSE resumption.
- A tool list or a tool call is a request of the key ([which requests count](/docs/features/rate-limits/#which-requests-count)): it takes one slot in the RPM policies of the key, its team and its organization and holds one slot of each `max_concurrent` cap while it runs. The key's limits are checked first; the 4 operations per process above stay as the gateway's own bound, shared by all keys.
- Under a budget, a tool call is priced at the tool's approved `tool_call` rate (`provider_id` the server's ID, `model` the tool's name): reserved before the server is contacted, through the REST route, the [MCP ingress](/docs/features/mcp-ingress/), [composition](/docs/features/mcp-composition/) and [code mode](/docs/features/mcp-code-mode/) alike. A result settles one call, a tool error included; a refused credential is a known zero; any other failure after the call left is held as unknown. See [per-call rates](/docs/features/budgets-and-tpm/#per-call-rates).
- Without an approved rate, a budgeted tool call answers `422 quota_profile_unsupported`, and a spent budget `429 quota_exceeded` (JSON-RPC `-32001` through the ingress). Listing tools is never priced.
- **Upgrading:** under a budget, tool calls now need an approved `tool_call` rate per tool, `unit_usd: "0"` for a free tool.
- **Upgrading:** earlier releases did not count MCP calls in the key's limits. A key with a rate policy now spends it on tool calls too.
- Logs and spans record request ID, server, tool, key, team, duration, and status, never arguments or results.

### MCP calls in the request log and usage reports

Each authorized call or listing is also a row of the request log (with `usage_analytics`), operation `mcp_tools_call` or `mcp_tools_list` (`mcp_resources_list` or `mcp_resources_read` for the [app resources](/docs/features/mcp-ingress/#mcp-apps) of the ingress). Its request ID opens its journey and, with the [span store](/docs/features/traces/), its trace: a `tool` span under the request, which names the server.

It calls no model provider: the row has no provider, zero model tokens and no valuation. It counts as a request and as `not_valued` in usage and customer reports, never as an unknown cost.

For a durable per-execution record, turn on the [execution audit trail](/docs/features/mcp-execution-audit/) (`mcp_execution_audit`).

### Replay an MCP operation

With [`mcp_request_replay`](/docs/features/trace-explorer/#mcp_request_replay-flag) on, an operator can [replay](/docs/features/trace-explorer/#replay-an-mcp-operation) a recorded MCP operation from its request log row or trace. A listing or a resource read replays always. A tool call replays only when the server declares the tool read-only and not destructive, when it was called and now; otherwise the replay is refused before the server sees a call. The replay runs through this same path, as the operator's request in the team.

## Feature flags for MCP tools

The flags below build on each other: `mcp_registry` first, then `mcp_execution`, then the others. The gateway refuses to start when a flag is on without the ones it requires.

### `mcp_registry` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the MCP server catalog, visible to each key by scope |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `GET /v1/mcp/servers` lists the servers whose scopes the key holds (with `mcp:read`) |
| When off | `GET /v1/mcp/servers` answers `404 feature_disabled` |
| Requires | nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_registry` when `feature_management` is on |

```yaml
features:
  mcp_registry: true
```

### `mcp_management` flag

| Field | Value |
| --- | --- |
| What it does | Lets admins create, edit and disable MCP registry entries from the console and the admin API |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `PUT /api/v1/admin/mcp/servers/{id}` and `DELETE /api/v1/admin/mcp/servers/{id}` create, override and remove registry entries |
| When off | those routes answer `404 feature_disabled`; the YAML entries stay in force |
| Requires | `ui`, `mcp_registry` and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_management` when `feature_management` is on |

```yaml
features:
  mcp_management: true
```

### `mcp_execution` flag

| Field | Value |
| --- | --- |
| What it does | Lists and calls explicitly authorized tools over pinned Streamable HTTP trust, from the YAML (boot) settings above |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Gateway keys can use `/v1/mcp/servers/{id}/tools` and `/v1/mcp/servers/{id}/tools/call` for tools explicitly granted to them, subject to the [network protections and limits](#network-protections-and-limits). The shipped profile starts with no servers or tool grants. |
| When off | those routes answer `404 feature_disabled` |
| Requires | `mcp_registry` and `mcp_execution.protocol_version` (shipped as `"2025-11-25"`) |
| Change it | restart only (a startup flag) |

```yaml
features:
  mcp_registry: true
  mcp_execution: true

mcp_execution:
  protocol_version: "2025-11-25"
```

### `mcp_connect` flag

| Field | Value |
| --- | --- |
| What it does | Adds MCP servers at run time or imports `mcp.json` as drafts, executable only after an admin approves tools from a versioned snapshot, with drift quarantine |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Authorized admins can use **MCP servers** and `/api/v1/admin/mcp/managed-servers` to register remote servers and test them within the boot egress policy. Keys can run tools only after an admin approves the tool and grants access. |
| When off | the managed-server routes answer `404 feature_disabled`; console-managed servers are not called |
| Requires | `mcp_execution`, `mcp_registry`, `ui` and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_connect` when `feature_management` is on |

```yaml
features:
  mcp_connect: true
```

### `mcp_catalog` flag

| Field | Value |
| --- | --- |
| What it does | Browses the [official MCP Registry](https://registry.modelcontextprotocol.io) live to find servers to connect |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Discover** and `GET /api/v1/admin/mcp/catalog` query the public registry from the gateway, with a 10 min cache; nothing becomes executable |
| When off | `GET /api/v1/admin/mcp/catalog` answers `404 feature_disabled` |
| Requires | nothing else; **Use** needs `mcp_connect` to fill in a draft |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_catalog` when `feature_management` is on |

```yaml
features:
  mcp_catalog: true
```

### `mcp_team_credentials` flag

| Field | Value |
| --- | --- |
| What it does | Stores a per-team upstream credential (BYOK), encrypted, used instead of the boot credential for that team's keys |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `PUT /api/v1/admin/mcp/servers/{id}/credentials/{team}` stores the team's credential; the listing shows only the teams, never the value |
| When off | the credential routes answer `404 feature_disabled` and stored team credentials are not used: the team's keys use the boot credential; the stored credentials stay encrypted and are used again when the flag is turned back on |
| Requires | `mcp_execution` and the control-plane encryption key (`storage.provider_encryption_key_env`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_team_credentials` when `feature_management` is on |

```yaml
features:
  mcp_team_credentials: true
```

### `mcp_user_oauth` flag

| Field | Value |
| --- | --- |
| What it does | Per-user OAuth 2.1 (PKCE, RFC 9728/8414 discovery, `resource`) to servers declared `auth: per_user_oauth`, as described in [per-user OAuth](#per-user-oauth) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | each user connects in **MCP connections**; tokens are stored encrypted per console user and never fall back to team credentials |
| When off | a call to a `per_user_oauth` server answers `503 mcp_user_oauth_disabled`; the OAuth connection routes answer `404 feature_disabled` |
| Requires | `mcp_execution`, `console_users` and the control-plane encryption key (`storage.provider_encryption_key_env`); a `per_user_oauth` server also needs `mcp_execution.oauth_redirect_url` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_user_oauth` when `feature_management` is on |

```yaml
features:
  mcp_user_oauth: true
```

### `mcp_health_checks` flag

| Field | Value |
| --- | --- |
| What it does | Runs the explicit reachability and tool discovery [health check](#health-check) against trusted servers from the API and console |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `POST /api/v1/admin/mcp/servers/{id}/health` and the catalog card run a check within 10 s; results stay in process memory |
| When off | the health routes answer `404 feature_disabled` |
| Requires | `mcp_execution` and `ui` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_health_checks` when `feature_management` is on |

```yaml
features:
  mcp_health_checks: true
```

### `mcp_client_credentials` flag

| Field | Value |
| --- | --- |
| What it does | Lets servers declared `auth: client_credentials` run with a token the gateway mints through the OAuth client credentials grant; an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | calls to such a server carry the cached token described in [OAuth client credentials](#oauth-client-credentials) |
| When off | the tools of a server declared `auth: client_credentials` answer `503 mcp_client_credentials_disabled`, and nothing is requested from the token endpoint |
| Requires | `mcp_execution` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_client_credentials` when `feature_management` is on |

```yaml
features:
  mcp_execution: true
  mcp_client_credentials: true
```

### `mcp_aws_sigv4` flag

| Field | Value |
| --- | --- |
| What it does | Lets servers declared `auth: aws_sigv4` run, with every request signed by the gateway's AWS identity; an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | requests to such a server are signed as described in [AWS SigV4](#aws-sigv4) |
| When off | the tools of a server declared `auth: aws_sigv4` answer `503 mcp_aws_sigv4_disabled`, and no AWS credential is loaded |
| Requires | `mcp_execution` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_aws_sigv4` when `feature_management` is on |

```yaml
features:
  mcp_execution: true
  mcp_aws_sigv4: true
```

### `mcp_argument_conditions` flag

| Field | Value |
| --- | --- |
| What it does | Lets a tool grant restrict named arguments of a call to a bounded list of exact values or a numeric ceiling ([argument conditions](#argument-conditions)); an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | a YAML grant and a console approval may carry `arguments`; a call outside them answers `403 mcp_argument_denied` before anything is sent |
| When off | a configuration with `tools[].arguments` does not load (`arguments requires the mcp_argument_conditions feature`) and an approval that carries them answers `404 feature_disabled`: a condition is refused, never ignored. **Conditions already stored with a console approval stay enforced**: turning the flag off never widens a grant. To lift a condition, approve the tool again without it |
| Requires | `mcp_execution` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_argument_conditions` when `feature_management` is on |

```yaml
features:
  mcp_execution: true
  mcp_argument_conditions: true
```

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/mcp/catalog` | Searches the public MCP Registry for servers to add |
| `GET /api/v1/admin/mcp/health` | The cached results of the explicit health checks this replica ran |
| `PUT /api/v1/admin/mcp/servers/{id}` | Creates or overrides the registry entry of a Streamable HTTP server |
| `DELETE /api/v1/admin/mcp/servers/{id}` | Removes a console server, or reverts its override to the YAML |
| `GET /api/v1/admin/mcp/servers/{id}/credentials` | Lists the teams that have their own upstream credential for a server |
| `POST /api/v1/admin/mcp/managed-servers/import` | Imports the `mcpServers` of Claude Desktop, Cursor or VS Code as drafts; nothing becomes executable |
| `PUT /api/v1/admin/mcp/managed-servers/{id}` | Edits a console-managed server; a new endpoint or auth returns it to draft and clears its approvals |
| `DELETE /api/v1/admin/mcp/managed-servers/{id}` | Deletes a disabled managed server with its snapshots and approvals |
| `POST /api/v1/admin/mcp/managed-servers/{id}/disable` | Stops a managed server at the next request, keeping its approvals for audit |
| `POST /api/v1/admin/mcp/managed-servers/{id}/reject` | Marks a draft or pending server as rejected |
| `POST /api/v1/admin/mcp/managed-servers/{id}/test` | Connects through the egress guard, lists the tools and records a new snapshot when something changed |
| `GET /api/v1/admin/mcp/oauth/connections` | The session user's OAuth status on each per-user server: active, needs re-authorization or not connected |
| `POST /api/v1/admin/mcp/servers/{id}/oauth/connect` | Starts the session user's OAuth 2.1 authorization for a server |
| `GET /mcp/oauth/client-metadata.json` | The gateway's OAuth client metadata document, for authorization servers; the one route here without a session ([details](#the-client-metadata-document)) |
| `DELETE /api/v1/admin/mcp/servers/{id}/oauth` | Revokes the session user's grant at the provider, then deletes it |
| `PUT /api/v1/admin/mcp/servers/{id}/credentials/{team}` | Stores a team's own upstream credential for the server, encrypted |
| `DELETE /api/v1/admin/mcp/servers/{id}/credentials/{team}` | Removes the team credential; the team's keys fall back to the boot credential |

## See also

- [MCP and agents](/docs/features/feature-mcp-agents/): overview.
- [A2A agents](/docs/features/a2a-agents/).
- MCP specification: [transports](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports), [tools](https://modelcontextprotocol.io/specification/2025-11-25/server/tools), [cancellation](https://modelcontextprotocol.io/specification/2025-11-25/basic/utilities/cancellation).


## Registry schema and execution trust

The existing registry requires explicit `streamable_http` transport. Its creation form may seed that value, but the backend field has no default. Shared [parameter definitions](/docs/reference/parameter-registry/) consolidate this consumed choice without adding SSE, stdio, a protocol version or a client capability. Registry names, URLs and scopes remain typed domain data; execution keeps its separate origin/DNS/CIDR/authentication trust and cumulative key/team/tool/plan checks. Credentials, OAuth references and actual tool grants never become safe parameter metadata.
