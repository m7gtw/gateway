---
title: "Management MCP"
description: "Management MCP lets an MCP client such as Claude Code or Cursor read the gateway's own administration: models, providers, flags, keys, teams, usage, request..."
---

Management MCP lets an MCP client such as Claude Code or Cursor read the gateway's own administration: models, providers, flags, keys, teams, usage, request logs, MCP servers, guardrails and provider health. It is the admin API as MCP tools, served by the gateway itself on the [MCP ingress](/docs/features/mcp-ingress/).

- **Who gets it:** only a key bound to a console user that also holds the scope `mcp:management`, which a global administrator grants. Each tool acts as that user and reads what the user's console reads, nothing more.
- **Read only by default.** With `management_mcp.writes: propose` a client can also propose a small set of changes. A proposal never runs by itself: you confirm it in the console.
- **No secret leaves:** no provider credential, header value or key value is ever in a result.
- **One server, several tool sets:** the same server `m7gtw` offers the [artifact tools](/docs/features/artifacts/) to keys that hold `mcp:artifacts`; each scope opts a key into its own set.

## `management_mcp` flag

| Field | Value |
| --- | --- |
| What it does | Serves the management tools on the MCP ingress as the gateway's own server, `m7gtw` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `/v1/mcp/servers/m7gtw/mcp` lists and runs the tools a key's user may use; with `m7gtw` in `mcp_execution.composition.servers` they are also on `/v1/mcp` as `m7gtw__<tool>`; the settings and proposal routes answer; no upstream server may use the ID `m7gtw` |
| When off | the ID `m7gtw` answers like any unknown server, nothing is listed for it, and the settings and proposal routes answer `404 feature_disabled`; a stored console override is kept for when it is turned back on |
| Requires | `mcp_ingress`, `console_users` and `identity_ownership` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/management_mcp` when `feature_management` is on |

```yaml
features:
  mcp_registry: true
  mcp_execution: true
  mcp_ingress: true
  console_users: true
  identity_ownership: true
  management_mcp: true
```

## Connect a client

1. Turn on the flags above and restart, or turn them on in **Settings & sources**.
2. A global administrator creates the key on the **Keys** page: owner the console user it acts as, a team that user belongs to, **MCP discovery and execution**, and **Management MCP (mcp:management)**. With the API, `POST /api/v1/admin/keys` with `"owner": {"kind": "user", "id": "<user ID>"}` and the scopes `mcp:read`, `mcp:execute` and `mcp:management`. Hand the secret to the user; it is shown once.
3. Add the server to your client. For Claude Code:

   ```sh
   claude mcp add --transport http m7gtw https://gateway.example.com/v1/mcp/servers/m7gtw/mcp \
     --header "Authorization: Bearer $M7GTW_KEY"
   ```

   Any MCP client that speaks Streamable HTTP takes the same URL and header. The **MCP** page of the console shows the line with your gateway's address under **Management MCP**.
4. Ask the client "who am I on the gateway?". It calls `whoami` and answers with your role and teams.

If the client says the server is unavailable, the key has no user or no `mcp:management` (step 2), or the user's role may run none of the tools. A key stops at once when its user is disabled, or, for a team-scoped user, when the user leaves the key's team. Signing the user out everywhere does not stop a key: revoke the key.

## What a key gets

Each tool runs one admin route of the console, in process, with the session your console sign-in would have now: your role, custom role, teams and organization. A tool is listed only where that session passes the route's role check and, under team plans (`feature_plan_entitlements`), where the plan of one of your teams, or of your organization for an organization admin, includes the route, as the route itself would decide.

The route then applies its own team and organization scope, flags and plan. So a tool never reads more than the route it wraps:

- a team viewer reads its own teams' keys and requests, never another organization's;
- an organization admin reads its organization;
- a global viewer or admin reads everything the console shows them.

Owning a key grants nothing by itself: the scope `mcp:management` is the explicit opt-in. Only a global administrator without a custom role grants it, and only such an administrator changes the owner of a key that holds it or rotates it (now, on a schedule, or by a member to whom the team delegated `keys:rotate`; anyone else gets `403 rotation_forbidden`), so nobody can point an existing key at someone else's console or take a secret of it.

That refusal comes after the usual reach check: a key outside the caller's teams answers `404`, whatever it holds, so the refusal never tells anyone what such a key holds.

A team-scoped user (a team viewer, a team or organization admin) acts only through a key of one of its own teams.

That session has no CSRF token: it can run no write route at all. Console MFA applies to a console sign-in, not to a key, as for every key; the key is the credential, so keep it like a password and give it an expiry.

The gateway's own server is a server like any other on every MCP surface: besides the ingress, the [REST tool facade](/docs/features/mcp-execution/) (`/v1/mcp/servers/m7gtw/tools` and `/tools/call`) and [code mode](/docs/features/mcp-code-mode/) reach the same tools under the same rules.

## Tools

| Tool | Route it runs | Needs |
| --- | --- | --- |
| `whoami` | `GET /api/v1/admin/session` | every role |
| `list_models` | `GET /api/v1/admin/config` (models) | `config:read` |
| `list_providers` | `GET /api/v1/admin/config` (providers, without credentials) | `config:read` |
| `list_feature_flags` | `GET /api/v1/admin/config` (features) | `config:read` |
| `list_keys` | `GET /api/v1/admin/keys` (never a key's value) | `keys:read`, `identity_management` |
| `list_teams` | `GET /api/v1/admin/teams` | `teams:read`, `team_management` |
| `usage_report` | `GET /api/v1/admin/analytics` | `analytics:read`, `usage_analytics` |
| `usage_query` | `GET /api/v1/admin/analytics/query` | `analytics:read`, `usage_analytics` |
| `search_request_logs` | `GET /api/v1/admin/logs` (metadata) | `logs:read`, `request_logs`, `usage_analytics` |
| `get_request` | `GET /api/v1/admin/requests/{id}` (content only where your content permissions allow) | `logs:read`, `usage_analytics` |
| `list_mcp_servers` | `GET /api/v1/admin/mcp/catalog` | `mcp:read`, `mcp_catalog` |
| `list_guardrails` | `GET /api/v1/admin/guardrails` | `guardrails:read`, `guardrails` |
| `provider_health` | `GET /api/v1/admin/routing-status` | `providers:read`, a routing control on |

The tools are chosen by hand, not generated from the OpenAPI document: generating them would offer several hundred operations, among them routes that answer a secret once, licences, exports and the flag catalog. Each result is the route's JSON with secret-named fields and every provider header value replaced by `[redacted]`, as m7 ai's results are, within `management_mcp.max_result_bytes`.

The read tools are annotated `readOnlyHint: true`. `list_*` tools take an optional `match`, an RE2 pattern that keeps the list items whose JSON matches. `usage_query`, `usage_report` and `search_request_logs` take the same arguments as [m7 ai's](/docs/features/ask-ai/) tools of the same name.

## Proposed changes

With `management_mcp.writes: propose` six proposal tools are offered, each only where your role passes the route the change runs:

| Tool | Change | Route |
| --- | --- | --- |
| `propose_create_key` | create a key for a team (its secret is shown once, in the console, to you) | `POST /api/v1/admin/keys` |
| `propose_revoke_key` | revoke a managed key | `POST /api/v1/admin/keys/{id}/revoke` |
| `propose_create_team` | create a team | `POST /api/v1/admin/teams` |
| `propose_set_budget` | set the USD budget of a team or a key | `PUT /api/v1/admin/quota-policies/{id}` |
| `propose_add_team_member` | add a console user to a team | `PUT /api/v1/admin/users/{id}` |
| `propose_remove_team_member` | remove a console user from a team | `PUT /api/v1/admin/users/{id}` |

Nothing that touches secrets, licences, feature flags or these settings is offered. The gateway builds the exact request from the tool's typed arguments, reads the current state as you, and stores a proposal. The tool answers with `proposal_id`, the change as a card (each field with its current and new value), `expires_at` and, when `mcp_execution.ingress.public_url` is set, `confirm_url`.

To decide it:

1. Open the console (or `confirm_url`). **Changes your agents proposed** lists it at the top of every page.
2. Review the card and choose **Confirm change** or **Cancel**.
3. On confirm the stored request runs once through its admin route, with your session as it is then, your CSRF token and the request ID `<request_id>.ask-action`. If you lost the permission since, the route refuses and nothing changes.

Only you decide your keys' proposals, from a console sign-in: not another administrator, not an admin bearer, not a key. A retried tool call returns the proposal already waiting (`reused: true`), never a second one. A proposal expires after `management_mcp.proposal_ttl_seconds`; an expired one never runs. Your keys hold at most 20 waiting proposals together; m7 ai's proposals count apart.

The audit log records `management_mcp.<action>.propose` (the tool call's request ID), `management_mcp.<action>.confirm` or `.cancel` (yours), and the change's own row, such as `key.revoke`.

## Configuration

The `management_mcp` block is the base of a runtime policy. The console (**MCP** page, **Management MCP**) or `PUT /api/v1/admin/management-mcp/settings` replaces it as a whole; it applies from the next request on every replica, with no restart, and `DELETE` returns to the YAML. `GET /api/v1/admin/management-mcp/settings` shows the policy in force, the source of each value (`default`, `yaml` or `console`) and which tools it offers.

| Field | Default | Bounds | What it does |
| --- | --- | --- | --- |
| `tools` | `[read, propose]` | groups `read`, `propose` and tool names, each once | The allowlist. `[]` offers none, and the server then answers as unavailable |
| `writes` | `off` | `off`, `propose` | `propose` offers the proposal tools that `tools` allows |
| `max_result_bytes` | `65536` | 4096 to 1048576 | JSON bytes of one result; a larger one has its longest lists halved and says `truncated_for_size` |
| `calls_per_minute` | `60` | 1 to 10000 | Management tool calls per key per minute, every replica together, on top of the key's own limits |
| `proposal_ttl_seconds` | `900` | 60 to 86400 | How long a proposal waits for your decision |

```yaml
management_mcp:
  tools: [read, propose]
  writes: propose
  max_result_bytes: 65536
  calls_per_minute: 60
  proposal_ttl_seconds: 900
```

Reading the settings needs `config:read`; changing them needs `features:manage`, CSRF and the version read. Saving the policy already stored changes nothing and is not audited again; a save is audited as `management_mcp.set`, a revert as `management_mcp.revert`.

### Admin API

| Route | What it does | Needs |
| --- | --- | --- |
| `GET /api/v1/admin/management-mcp/settings` | the policy in force, its sources, the offered tools and the endpoint | `config:read` |
| `PUT /api/v1/admin/management-mcp/settings` | replace the policy as a whole (`version`, `management_mcp`) | `features:manage`, CSRF |
| `DELETE /api/v1/admin/management-mcp/settings` | return to the YAML block (`version`) | `features:manage`, CSRF |
| `GET /api/v1/admin/management-mcp/proposals` | your keys' proposals waiting for you | a console sign-in |
| `POST /api/v1/admin/management-mcp/proposals/{id}/confirm` | run one proposal, once, as you | a console sign-in, CSRF, and the change's own route |
| `POST /api/v1/admin/management-mcp/proposals/{id}/cancel` | decline one; nothing runs | a console sign-in, CSRF |

## On the composed endpoint

To offer the tools on `/v1/mcp` beside your upstream servers, list `m7gtw` in `mcp_execution.composition.servers`. They are then named `m7gtw__<tool>`, so `m7gtw__whoami` never meets an upstream server's `whoami`. A composed name goes to its server alone. A client that declared MCP Apps may also call a tool by its own name: a name two servers share is refused, never sent to either. A key without a user gets the upstream servers' tools and nothing of `m7gtw`.

## Usage report as an MCP App

With [`mcp_apps`](/docs/features/mcp-ingress/#mcp-apps) on, `usage_report` names an MCP App, `ui://management/usage-report.html` (`ui://m7gtw/management/usage-report.html` on `/v1/mcp`), which a host that declared the extension renders beside the result: a small table of the report's totals. The gateway serves the document itself, under the same content policy (`mcp_execution.apps`) and output guardrails as any server's app; it declares no external origin and asks no browser permission.

## Limits, records and telemetry

A management tool call is a request of the key like any MCP call:

- one count in the key's RPM, a slot of its concurrency and one of the process's MCP operation slots; a refused call runs nothing;
- `management_mcp.calls_per_minute` per key, counted in the database (a JSON-RPC refusal, `-32001` with code `rate_limit_exceeded`); listings do not count in it;
- a tool call is priced under a budget like any MCP tool call (`mcp_execution`), a listing is free;
- one row in the [request log](/docs/features/request-events/) (operation `mcp_tools_call` or `mcp_tools_list`);
- one [execution record](/docs/features/mcp-execution-audit/) with server `m7gtw` and server kind `gateway`, written before the tool runs;
- a span `execute_tool <tool>` with `gen_ai.tool.name`, under the caller's `traceparent`, and an `mcp_operation` log line with `kind=gateway`;
- `gateway_mcp_gateway_tool_calls_total{tool,outcome}` (outcome `ok`, `proposed`, `refused`, `failed`, `invalid_arguments` or `rate_limited`).

The admin route a tool runs logs its own request line with `admin_auth=key` and the request ID `<request_id>.mcp-tool`, in the same trace. The server's input and output guardrails apply as to any MCP server: a guardrail whose models name `mcp:m7gtw` reads the arguments and the result.

## Replay

With [`mcp_request_replay`](/docs/features/trace-explorer/#replay-an-mcp-operation) on, a management tool call is recorded and replayed like any MCP operation, as the operator who replays it: that user's console role and teams, never the key's user, and no `mcp:management` scope. Read tools declare `readOnlyHint: true` and replay; proposal tools declare `readOnlyHint: false` and are never replayed ([the gateway's own MCP server](/docs/features/trace-explorer/#the-gateways-own-mcp-server)).

## Errors

| Answer | Meaning |
| --- | --- |
| `initialize` 404, "MCP server unavailable" | the flag is off, the key has no user, the user is disabled, or the user's role may run none of the tools |
| `isError: true` with `role_forbidden` or `team_forbidden` | the route refused the user; nothing was read |
| JSON-RPC refusal, `rate_limit_exceeded` | `management_mcp.calls_per_minute` or the key's RPM |
| JSON-RPC `-32602`, "MCP tool unavailable" | the tool is not offered to this key now |
| `isError: true` with `too_many_pending_proposals` | you already have 20 proposals waiting |
