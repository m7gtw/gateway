---
title: "MCP ingress"
description: "The MCP ingress makes the gateway an MCP server, so any MCP client connects to /v1/mcp/servers/{id}/mcp with a gateway key and uses the tools that key may ru..."
---

The MCP ingress makes the gateway an MCP server, so any MCP client connects to `/v1/mcp/servers/{id}/mcp` with a gateway key and uses the tools that key may run on that server.

- **Clients:** anything that speaks protocol revision **2025-11-25** over **Streamable HTTP** (an IDE, an agent framework, the official SDKs).
- **Same rules as REST:** it is the standard-protocol counterpart of the [REST tool facade](/docs/features/mcp-execution/). The ingress adds sessions and the protocol, never authorization of its own.
- **Newer revision:** with `mcp_protocol_2026_07_28` the same endpoint also serves revision 2026-07-28 statelessly; see [MCP protocol revision 2026-07-28](/docs/features/mcp-protocol-2026-07-28/).
- **Interactive apps:** with `mcp_apps` the ingress also serves the HTML resources of [MCP Apps](#mcp-apps), which a host renders beside a tool's result.
- **The gateway's own tools:** with `management_mcp` the ingress also serves the server `m7gtw`, the admin API as tools for keys bound to a console user; see [Management MCP](/docs/features/management-mcp/). With `artifacts` the same server offers the artifact tools, which publish pages people open in a sandboxed viewer; see [Artifacts](/docs/features/artifacts/).

Every listing and call goes through the same handler as the REST facade, with the same:

- grants and approvals;
- drift quarantine;
- upstream credentials;
- admission limit;
- [execution trail](/docs/features/mcp-execution-audit/).

## `mcp_ingress` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the ingress routes and their PostgreSQL sessions |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `/v1/mcp/servers/{id}/mcp` accepts gateway keys and opens key-owned sessions. Tool grants still limit what keys can list and call. Under plan entitlements the key also needs the `mcp_ingress` public resource right alongside `mcp_execution`. The bare `/v1/mcp` route requires [MCP composition](/docs/features/mcp-composition/). |
| When off | the ingress routes answer `404 feature_disabled` |
| Requires | `mcp_execution`, `mcp_registry` and PostgreSQL (without control storage a message answers `503 storage_unavailable`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_ingress` when `feature_management` is on |

```yaml
features:
  mcp_registry: true
  mcp_execution: true
  mcp_ingress: true

mcp_execution:
  protocol_version: "2025-11-25"
```

## What is supported

| Message | Behavior |
| --- | --- |
| `initialize` | Opens a session owned by the calling key and returns its token in the `Mcp-Session-Id` header. The answer always names `2025-11-25`; a client that cannot speak it disconnects. Capabilities: `tools` only (`listChanged: false`); with [`mcp_apps`](#mcp-apps), also `resources` and the `io.modelcontextprotocol/ui` extension |
| `notifications/initialized` | Accepted (202) |
| `ping` | Empty result |
| `tools/list` | The tools the key may run on the server, exactly as `GET /v1/mcp/servers/{id}/tools`. One page; a `cursor` is refused with -32602 |
| `tools/call` | Exactly as `POST /v1/mcp/servers/{id}/tools/call`: arguments validated against the reviewed schema, sent once, never retried. An `Idempotency-Key` header on the HTTP request is honored as on the REST route |
| `notifications/cancelled` | Cancels an in-flight `tools/call` of the same session on the same replica; the call answers -32800 and, if it was already sent, its record is `uncertain` |
| `resources/list`, `resources/templates/list`, `resources/read` | Only with [`mcp_apps`](#mcp-apps): the `ui://` app resources the key's tools name. Without the flag, -32601 like any other method |
| anything else | JSON-RPC error -32601. Prompts, sampling, completion, logging, elicitation and resources other than app resources are not advertised and not served |

### Transport rules

- One JSON-RPC message per POST (batches are refused), at most 72 KiB.
- Every answer is one `application/json` message, except a `tools/call` that asks for progress while [`mcp_progress_relay`](#mcp_progress_relay-flag) is on.
- `GET` answers 405 (no server-initiated stream).
- `DELETE` with `Mcp-Session-Id` ends the session.
- The `Origin` header, when present, must match the host, which protects local clients from DNS rebinding.

## Progress notifications

A long tool call can report progress. Put a `progressToken` in the call's `_meta`, and send an `Accept` header that takes `text/event-stream` (every Streamable HTTP client does):

```json
{"jsonrpc": "2.0", "id": 2, "method": "tools/call",
 "params": {"name": "export", "arguments": {}, "_meta": {"progressToken": "job-7"}}}
```

With `mcp_progress_relay` on, the gateway asks the upstream server for progress under a token of its own and relays each `notifications/progress` it gets, under your token, before the result. The answer is then a `text/event-stream` with one `message` event per notification and a last event holding the JSON-RPC response:

```text
event: message
data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"job-7","progress":1,"total":2,"message":"part 1"}}

event: message
data: {"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"done"}]}}
```

- The server never sees your token, and you never see the gateway's.
- Only notifications for this call's token are relayed. A progress that does not increase, is not a finite number, or holds the server credential is dropped; the call itself goes on.
- At most 256 notifications are relayed per call, with messages cut to 1,024 characters and control characters replaced by spaces.
- If no notification arrives, the answer stays one `application/json` message. Errors after the stream started travel inside it as the last event, with HTTP status 200.
- The same applies to `/v1/mcp` ([composition](/docs/features/mcp-composition/)) and to stateless 2026-07-28 calls.
- While a `mask` or `block` output [guardrail](/docs/features/guardrails/#agents-and-mcp-tools) covers the server, notifications are relayed without their `message`: a message arrives before the answer it describes and cannot be held for the guardrail. The progress and total still flow.

### `mcp_progress_relay` flag

| Field | Value |
| --- | --- |
| What it does | Relays upstream `notifications/progress` on `tools/call` to a caller that sent `_meta.progressToken`; an operator control |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | a call with a progress token and an `Accept` that takes `text/event-stream` may answer as a stream, as described above |
| When off | no token is sent upstream, upstream progress is read and dropped, and every answer is one JSON message |
| Requires | `mcp_ingress` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_progress_relay` when `feature_management` is on |

```yaml
features:
  mcp_ingress: true
  mcp_progress_relay: true
```

## MCP Apps

MCP Apps is the MCP extension for interactive interfaces. A tool names an HTML resource with a `ui://` address in its `_meta.ui.resourceUri`, and a host that supports the extension reads that resource and renders it in a sandboxed frame beside the tool's result. With `mcp_apps` on, the gateway passes this through for the MCP servers behind it:

1. It tells every upstream server that it supports the extension, on every operation and whoever calls: the [REST facade](/docs/features/mcp-execution/), [code mode](/docs/features/mcp-code-mode/), ingress clients that declared the extension and those that did not, the resource methods, the review of [console-managed servers](/docs/features/mcp-execution/#from-the-console), and the health checks of every server. A server may list other tools to a host that declares the extension; this way it lists the same ones to everyone, chosen by the flag alone, and a reviewed server's tools and drift do not depend on the caller.
2. For a client that declared the extension, it keeps each tool's `_meta.ui` in `tools/list` (the resource address and the visibility), and nothing else of the server's `_meta`. Every other caller gets no tool `_meta.ui` and no [app-only tools](#visibility-and-app-only-tools). A tool with an app that models may see stays listed to them as an ordinary tool: the extension says its result should carry a text fallback, and the gateway passes the result's `structuredContent` and `_meta` on as the server wrote them.
3. It serves `resources/list` and `resources/read` for the app resources the calling key may see, after checking each document against a [content policy](#content-policy). The rule of item 2 is about tools: an ingress client whose plan includes `mcp_apps` gets each resource's `_meta.ui` in `resources/list` and `resources/read` whether it declared the extension or not.

Supported versions:

| What | Version |
| --- | --- |
| MCP Apps specification | `2026-01-26` (extension `io.modelcontextprotocol/ui`), the wire protocol of the extension's 2.x SDK line |
| MCP protocol revisions | `2025-11-25` (sessions) and, with `mcp_protocol_2026_07_28`, `2026-07-28` (stateless) |
| Document type | `text/html;profile=mcp-app` only |

The gateway does not render anything and does not change the HTML. The sandboxed frame and its content security policy are the host's; the gateway decides which documents, and which of their declarations, reach the host.

The official SDKs are exercised by an opt-in test outside the hermetic gate, `TestMCPAppsOfficialSDK`: an upstream server built with `@modelcontextprotocol/server` 2.5.0 and the server helpers of `@modelcontextprotocol/ext-apps` 2.1.0, and a host built with `@modelcontextprotocol/client` 2.5.0 and the ext-apps `AppBridge` and `App`, on the per-server and the composed endpoint, in both revisions. The versions are pinned by `internal/gateway/testdata/mcp-apps-sdk/package-lock.json`; set `GATEWAY_MCP_APPS_SDK_MODULES` to a `node_modules` installed from it with `npm ci --ignore-scripts`.

### `mcp_apps` flag

| Field | Value |
| --- | --- |
| What it does | Serves MCP Apps through the ingress: tool `_meta.ui` is kept and the `ui://` HTML resources of the upstream servers are listed and read, under the content policy in `mcp_execution.apps` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | every operation declares the extension to the upstream server, whoever calls; `initialize` and `server/discover` advertise `resources` and the extension; `tools/list` carries `_meta.ui` for a client that declared the extension; `resources/list`, `resources/templates/list` and `resources/read` are served; app-only tools follow the [visibility rule](#visibility-and-app-only-tools). Under plan entitlements all of this also needs the public resource right `mcp_apps` in the team's (and, with organization plans, the organization's) plan: a caller whose plan leaves it out gets the ingress exactly as with the flag off. The plan decides only what reaches the caller: the extension is declared upstream for its calls too |
| When off | the ingress advertises `tools` only, drops every tool's `_meta` and answers the resource methods with -32601, as before the flag existed; nothing is declared to upstream servers. Nobody gets app-only tools: they stay hidden from every client, REST and code mode, so turning the flag off never offers a model more tools |
| Requires | `mcp_ingress` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_apps` when `feature_management` is on |

```yaml
features:
  mcp_registry: true
  mcp_execution: true
  mcp_ingress: true
  mcp_apps: true
```

:::caution[Turning mcp_apps on or off can show drift]
A server may list other tools, or other schemas, to a host that declares the extension. Turning `mcp_apps` on or off changes what the gateway declares, and so which variant every server lists:

- A [console-managed server](/docs/features/mcp-execution/#from-the-console) may list tools that differ from its approved snapshot: they are quarantined and the server shows `drift_pending` until it is tested and approved again. After changing the flag, test each console-managed server and review it again. The test's answer says what it declared (`mcp_apps_declared`), and the review screen says so while the flag is on.
- A server from YAML keeps its grants, which name tools. A server that lists `chart` to a host that declares the extension and `chart_text` to any other, granted `chart_text`, stops offering it once the flag is on: a [REST](/docs/features/mcp-execution/) call by that name answers `404` `not_found`, MCP clients no longer see it, and the [health check](/docs/features/mcp-execution/#health-check) lists it in `missing_tools`.
- Before changing the flag, grant both names to such a server, or update its grants to the names it lists in the new state.
:::

### Which resources a key can read

A key reads a `ui://` resource of a server only when a tool that the key may run on that server names it. There is no separate grant for resources:

- granting a tool grants the app it renders its results in;
- a key granted two of a server's five tools sees the resources of those two;
- a resource no granted tool names, a resource that does not exist, a server the key cannot use and an address that is not `ui://` all answer the same error, so a refusal never tells which one it was.

`resources/list` shows the granted resources that the server lists. A server may leave its app resources out of its own listing; those stay readable, because the tool names them. `resources/templates/list` answers an empty list: an app resource is a fixed document, not a template.

:::note[Reviewed servers]
The approval of a console-managed server pins each tool's input schema. A tool's `_meta.ui` is not part of the reviewed snapshot, so a server can start naming an app for an approved tool later; the content policy applies to it either way. While `mcp_apps` is on, the test that records a snapshot declares the extension, as every call does, so the review sees the tools a host that renders apps gets: a tool a server offers only to such a host can be approved.
:::

### Visibility and app-only tools

A tool may limit who sees it with `_meta.ui.visibility`. A tool without `"model"` in that list is app-only: the app calls it, and it must never be offered to a model. The gateway cannot tell an app's call from a model's, because the host forwards both in the same way, so it goes by what the client declared:

| Client | App-only tools |
| --- | --- |
| Declared the extension (`capabilities.extensions["io.modelcontextprotocol/ui"]` in `initialize`, or in the client capabilities of each 2026-07-28 request) | Listed with their `visibility`, and callable. The host keeps them out of its model's tool list, as the extension requires |
| Did not declare it | Not listed, and a call answers -32602 as for an unknown tool |
| The [REST tool facade](/docs/features/mcp-execution/) and [code mode](/docs/features/mcp-code-mode/) | Not listed, and a call answers `404` |

A tool with the default visibility, or with `"model"` in the list, is listed and called everywhere as before. A `ui://` resource that only app-only tools name follows them: a client they do not reach can neither list nor read it.

The visibility is read with `mcp_apps` on or off. With the flag off no client counts as having declared the extension, so app-only tools are listed nowhere.

A tool whose `_meta.ui` the gateway cannot read is app-only too, with the flag on or off: the gateway cannot tell whether the server meant to keep it from models, so it never offers it to one. That covers a `_meta.ui` that is not an object, has a member of the wrong type or a `visibility` that is not a list of strings, or is larger than 8 KiB, and a `_meta` that is not an object.

- A client that declared the extension gets such a tool with `visibility: ["app"]`, so the host keeps it from its model too.
- The rest of the server's tools are served as usual.
- A [reviewed server's](#which-resources-a-key-can-read) tools, and its drift, are the same whoever calls it: every operation declares the extension to the server while `mcp_apps` is on and none does while it is off, so the server lists one variant, and a caller's plan or capabilities change only what the gateway passes on.

On the composed endpoint, app-only tools also depend on [`composed_app_only_tools`](#app-only-tools-on-the-composed-endpoint).

:::note[Sessions keep what they declared]
A 2025-11-25 session records whether its client declared the extension when it initialized. A session opened while `mcp_apps` was off, or by a key whose plan did not include it, keeps that answer until the client initializes again, even after the flag or the plan changes. Turning the flag off takes effect at once: no session is served app metadata or app-only tools while it is off. A 2026-07-28 request declares its capabilities each time, so it follows the current state.
:::

### On the composed endpoint

On `/v1/mcp` ([composition](/docs/features/mcp-composition/)) two servers may use the same `ui://` address, so each resource is offered under an address that starts with its server:

| The server's own address | On `/v1/mcp` |
| --- | --- |
| `ui://dashboard/app.html` on server `weather` | `ui://weather/dashboard/app.html` |
| `ui://dashboard/app.html` on server `billing` | `ui://billing/dashboard/app.html` |

- `tools/list` rewrites each tool's `_meta.ui.resourceUri` (and the deprecated flat `_meta["ui/resourceUri"]`) to the composed address, and `resources/read` translates it back. A query string is passed to the server as written.
- Each listed resource names its origin in `_meta["m7gtw/server"]` and `_meta["m7gtw/resource"]`. Listings are paged like composed tools, and a server that fails or times out is named in `_meta["m7gtw/unavailable_servers"]`.
- `/v1/mcp/servers/{id}/mcp` keeps the server's own addresses.
- `_meta.ui.domain`, the dedicated sandbox origin an app may ask for, is removed from listed and read resources on `/v1/mcp`. That origin belongs to one server's app, and `/v1/mcp` is one connection to several servers; the per-server endpoint passes it on as the server wrote it.

:::tip[Use the per-server endpoint for full MCP Apps]
An app host gets the whole of MCP Apps from `/v1/mcp/servers/{id}/mcp`: the server's own addresses and `domain`, its app-only tools, and calls by the server's own tool names with no lookup. `/v1/mcp` serves apps too, under the limits in this section.
:::

The HTML of an app calls tools by the names its own server gave them, such as `refresh`, not `weather__refresh`. For a client that declared the extension, `/v1/mcp` therefore reads a name that has no composed reading as a server's own name:

| The name | What the gateway does |
| --- | --- |
| `<server>__<tool>`, where `<server>` is a composed server the key can use | Calls that server alone, as for any client: one upstream session, and that server's own answer (an unknown tool, a server that failed, `mcp_auth_required` with its `connect_url`). The other composed servers are not asked, so one that is down blocks only its own tools |
| Any other name | Lists the tools of every composed server the key can use, and looks for a tool of that own name among the tools this endpoint offers |

The lookup of an own name answers:

| What it finds | Answer |
| --- | --- |
| Exactly one tool | The call goes to that server |
| No tool | -32602 `Unknown tool` |
| Tools of that name on two or more servers | -32602 with `data.code` `mcp_tool_ambiguous` and the composed names in `data.tools`, each of which can be called; the gateway never picks one |
| A composed server that could not be asked: its listing failed (it is down, or the user has not connected a per-user server), or the discovery budget ran out first | -32002 (-31002 on 2026-07-28 calls) with `data.code` `mcp_tool_unresolved` and the servers in `data.unavailable_servers`. The server that did not answer could be the other owner, so the gateway does not choose among those that did |

A tool whose own name reads as a composed name, such as a tool `billing__export` on server `weather` while `billing` is a composed server, is still listed and called by its composed name, `weather__billing__export`. Its own name is shadowed: `billing__export` reaches `billing`, never `weather`, so an app of `weather` that calls it by that name does not reach it.

The listing a client that declared the extension gets names such tools by their composed names in `_meta["m7gtw/shadowed_own_names"]`. Like `_meta["m7gtw/omitted_tools"]`, it names the tools of every page, not only those of the page it comes with. A client that did not declare the extension has no own-name reading, and its listing has no such member.

:::note[Cost of a call from an app host on /v1/mcp]
A composed name costs what it costs any client. An own name costs a listing of each composed server, one after the other, and fails while any of them cannot be listed. A host that connects an app's server through `/v1/mcp/servers/{id}/mcp` calls own names with no lookup.
:::

#### App-only tools on the composed endpoint

The extension lets an app call its app-only tools on its own server's connection only: "cross-server tool calls are always blocked for app-only tools" (MCP Apps specification, 2026-01-26). The gateway cannot tell which server's app sent a call on `/v1/mcp`, so by default that endpoint neither lists nor calls app-only tools, by either name, even for a client that declared the extension. The per-server endpoint serves them.

| `mcp_execution.apps.composed_app_only_tools` | On `/v1/mcp` |
| --- | --- |
| `refuse` (default) | App-only tools are not listed, and a call answers -32602 as for an unknown tool. A resource only app-only tools name is neither listed nor read |
| `allow` | Listed to, and callable by, a client that declared the extension, as on the per-server endpoint |

:::caution[What allow risks]
With `allow`, an app rendered from one server can call the app-only tools of every other composed server the key may run, through the same connection: one server's HTML reaches tools that another server meant for its own app alone. Choose `allow` only when every composed server and its apps are trusted alike.
:::

### Content policy

Every document read through the gateway passes these checks, in this order. A refused document is never served, in part or in whole.

| Check | Rule | Refusal (`data.code`) |
| --- | --- | --- |
| Type | The `mimeType` is `text/html;profile=mcp-app` | `mcp_app_mime_refused` |
| Form | Exactly one of `text` or a base64 `blob`; a blob that decodes to more than `max_resource_bytes` is refused as too large before it is decoded | `mcp_app_content_invalid` (`mcp_app_too_large` for the blob) |
| Size | The decoded HTML is at most `max_resource_bytes` | `mcp_app_too_large` |
| Content | The HTML is non-empty UTF-8; a blob is served as `text` | `mcp_app_content_invalid` |
| Domains | Every origin the document declares in `_meta.ui.csp` (`connectDomains`, `resourceDomains`, `frameDomains`, `baseUriDomains`) falls within `allowed_domains` | `mcp_app_domain_refused` |
| Permissions | `_meta.ui.permissions` (camera, microphone, geolocation, clipboard write) is removed unless `permissions` is `pass` | not a refusal |

A refusal is JSON-RPC error -32001 (-31001 on stateless 2026-07-28 calls) with the code above in `data.code`. In `resources/list`, a resource whose declared domains would be refused is left out. Other members of `_meta.ui`, such as `prefersBorder`, are passed on as the server wrote them; `domain` too, except on [the composed endpoint](#on-the-composed-endpoint).

Before any of these checks, the answer on the wire is bounded at six times `max_resource_bytes` plus 64 KiB: a server's JSON encoder may write each `<`, `>` and `&` of the HTML as a six-byte escape, so a document under the limit is never refused for its escaping.

Set the policy under `mcp_execution.apps` in the YAML, and change it at run time, with no restart, from the console (**MCP registry**, the **MCP Apps content policy** form under the ingress panel) or the admin API:

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/mcp/apps/settings` | The policy in force (`apps`), the stored override or `null`, the YAML block with its defaults (`yaml`), the source of each setting (`default`, `yaml` or `console`) and the configuration `version`. Needs `config:read` |
| `PUT /api/v1/admin/mcp/apps/settings` | `{"version": <read>, "apps": {...}}` replaces the whole policy: every setting is required, with the bounds below; a missing, extra, null or out-of-bound one answers `400 invalid_mcp_apps_settings` and names it. Needs `features:manage` and the CSRF token |
| `DELETE /api/v1/admin/mcp/apps/settings` | `{"version": <read>}` returns to the YAML block |

- **When it applies.** From the next request on every replica, after its configuration refresh. A request already running keeps the policy it started with: a read is never checked against two policies.
- **Writes.** Each change is audited (`mcp_apps.set`, `mcp_apps.revert`) and raises the configuration version. A write needs the version it read: another policy saved since answers `409 version_conflict`, and the console form then loads the current policy and says so, for you to review and save again. Saving the policy already stored, or reverting when none is stored, changes nothing and answers `204`, whatever version it carries, so a retried write is recorded once.
- **The flag.** The routes answer `404 feature_disabled` while `mcp_apps` is off, and a stored policy applies only while it is on; turning the flag off keeps it for the next time.
- `GET /api/v1/admin/config` serves the policy in force as `mcp_execution.apps`.

```yaml
mcp_execution:
  apps:
    max_resource_bytes: 1048576        # 1024-2097152
    allowed_domains:                   # default: none
      - "https://api.example.com"
      - "https://*.cdn.example.com"
    permissions: strip                 # strip or pass
    composed_app_only_tools: refuse    # refuse or allow
```

| Field | Default | Bounds | Meaning |
| --- | --- | --- | --- |
| `max_resource_bytes` | `1048576` (1 MiB) | 1024-2097152 | Largest HTML document served, measured on the decoded text. All the documents of one read share the bound. It also sets the memory a read may hold (below) |
| `allowed_domains` | empty | at most 64 origins | Origins a document may declare in its `_meta.ui.csp`. Empty allows none: a document that declares any external origin is refused, and a document that declares none is served |
| `permissions` | `strip` | `strip` or `pass` | `strip` removes the browser permissions a document asks for; `pass` relays them to the host, which still decides |
| `composed_app_only_tools` | `refuse` | `refuse` or `allow` | Whether `/v1/mcp` lists and calls [app-only tools](#app-only-tools-on-the-composed-endpoint). The per-server endpoint always does, for a client that declared the extension |

**Memory.** A read holds the server's answer in memory, up to the wire bound above (six times `max_resource_bytes` plus 64 KiB), before it decodes it; the decoded document, at most `max_resource_bytes`, comes on top.

A gateway process runs at most four MCP operations at once (its MCP operation slots), so the answers held at once stay under four times the wire bound: about 24 MiB at the default 1 MiB, and about 48 MiB at the 2 MiB maximum. Size the gateway's memory for that before you raise `max_resource_bytes`.

An entry of `allowed_domains` is one origin: a scheme (`https`, `http`, `wss` or `ws`), a host and an optional port, with no path. The host may start with `*.` to cover every subdomain (not the domain itself). A declared origin must match an entry exactly, or fall under a wildcard entry of the same scheme and port.

The server's output [guardrails](/docs/features/guardrails/#agents-and-mcp-tools) read the HTML as they read a tool's result: a `mask` rewrites the text it finds, and a `block` withholds the document with error -32003 (`data.guardrail`, `data.stage` `output`).

### Records, metrics and limits

- **Execution trail.** With [`mcp_execution_audit`](/docs/features/mcp-execution-audit/), each listing and each read of a server is a record with operation `resources/list` or `resources/read`, the server, key, team and session. A refused read records its refusal code. The document and its address are not stored.
- **Request log.** Each is also a request log row, operation `mcp_resources_list` or `mcp_resources_read`, with no tokens and no cost, and nothing of the document or its address.
- **Traces.** The caller's `traceparent` reaches the server, whose request is a child of the gateway's span of the operation, in both revisions. That span, exported over OTLP and kept by the [span store](/docs/features/traces/) as a tool span of the server, is named `resources/list` or `resources/read` and carries the server, the outcome below and the size served (resources listed, or document bytes read); see [tool spans](/docs/features/observability/#tool-spans).
- **Metric.** `gateway_mcp_app_resources_total{operation,outcome}` counts the resource operations of the ingress. `operation` is `list` or `read`:

  - **A read** counts once, whatever ends it, under the outcome below. A read without a `uri` counts as `not_found`.
  - **A listing on a server's own endpoint** counts once.
  - **A composed listing** on `/v1/mcp` counts once per composed server it reaches. A server that fails counts `upstream_failed` while the listing is still served, with the server named in `_meta["m7gtw/unavailable_servers"]`. A server the discovery budget did not reach is named there too, and not counted.
  - **A composed listing that reaches no server** counts nothing on a 2025-11-25 session: the key can no longer use any composed server. On 2026-07-28 the same request is refused before any server is asked, and counts one `not_found`.
  - **Not counted:** `resources/templates/list`, which reaches no server, and a listing refused for its parameters (they are not an object, or the cursor is unknown).

  `outcome` is one of a fixed set:

  | Outcome | Meaning |
  | --- | --- |
  | `served` | The listing or the document was served |
  | `not_found` | No tool granted to the key names the resource, it does not exist, or the key cannot reach the server (also a 2026-07-28 request to a server the key cannot reach) |
  | `too_large`, `mime_refused`, `content_invalid`, `domain_refused` | The [content policy](#content-policy) refused the document |
  | `guardrail_blocked` | An output guardrail of the server blocked the document |
  | `upstream_failed` | The server failed or timed out, at initialize, tool discovery or the resource method |
  | `auth_required` | The server acts as the user, who has not connected it (`mcp_auth_required`) |
  | `cancelled` | The client went away before the operation ended |
  | `header_mismatch` | A 2026-07-28 read whose `Mcp-Name` header is missing or does not match its URI; nothing is read |
  | `refused` | The gateway refused before asking the server: no free MCP operation slot (`mcp_busy`), the execution record unavailable (`mcp_audit_unavailable`), the server's credential unavailable (`mcp_credentials_unavailable` and the per-user or exchanged credential services), or the plan or scope of the key |

  A message the key's [limits](/docs/features/rate-limits/#which-requests-count) refuse (`429`) is refused before any operation starts and is not counted here.
- **Limits.** A resource message is one request of the key: it counts in its RPM and takes a concurrency slot, like `tools/list`. Reads are not priced under a tool budget.

### Try it

With an MCP server that has an app tool behind the gateway, and a client that declares the extension:

```json
{"jsonrpc": "2.0", "id": 1, "method": "initialize",
 "params": {"protocolVersion": "2025-11-25", "clientInfo": {"name": "host", "version": "1"},
  "capabilities": {"extensions": {"io.modelcontextprotocol/ui": {"mimeTypes": ["text/html;profile=mcp-app"]}}}}}
```

`tools/list` then shows the tool with its app, and `resources/read` returns the document:

```json
{"jsonrpc": "2.0", "id": 3, "method": "resources/read", "params": {"uri": "ui://dashboard/app.html"}}
```

```json
{"jsonrpc": "2.0", "id": 3, "result": {"contents": [
  {"uri": "ui://dashboard/app.html", "mimeType": "text/html;profile=mcp-app", "text": "<!doctype html>..."}]}}
```

Common failures:

| What you see | Why |
| --- | --- |
| -32601 on `resources/read` | `mcp_apps` is off, or the team's plan does not include `mcp_apps` |
| -32002 `MCP resource unavailable` (-32602 on 2026-07-28 calls) | No tool granted to the key names that address, or it does not exist |
| -32001 with `mcp_app_domain_refused` | The app declares an origin that is not in `allowed_domains` |
| The app renders, then its buttons fail on `/v1/mcp` | The client did not declare the extension, the tool is app-only (`composed_app_only_tools` is `refuse`), two servers have a tool of that own name, or a composed server could not be listed (`mcp_tool_unresolved`). Connect the app's server through `/v1/mcp/servers/{id}/mcp` |

## Sessions and ownership

A session belongs to the key that opened it and to one server. After `initialize` each message must carry `Mcp-Session-Id`, `MCP-Protocol-Version: 2025-11-25` and the same key; the key is authenticated again on every message.

A session answers HTTP 404, which tells a client to initialize again, when it is presented:

- with another key (so a leaked session token is useless without its key);
- for another server;
- after it was terminated or expired.

Revoking or deleting the key stops its sessions at the next message (401). Initialize is refused with 404 for a server the key cannot reach, so it never reveals other servers.

A session also ends 24 hours after `initialize`, however active it is; the client then initializes again. Ending a session with `DELETE` cancels its calls running on that replica. The ingress serves servers whose ID matches `[A-Za-z0-9_.-]{1,128}`; any other path answers 404.

Sessions are stored in PostgreSQL as the SHA-256 of their token, with a public ID (`mcs_…`) that the execution trail records. Replicas share them, so a client may land on any replica.

:::note[Cancellation stays on one replica]
Cancellation reaches only a call running on the replica that receives the notification; elsewhere the call runs to its 30-second bound.
:::

## Errors

| Situation | JSON-RPC error |
| --- | --- |
| Invalid params, invalid arguments, a tool the key may not run | -32602 |
| Refused before sending: per-user OAuth not connected (`data.connect_url`), quarantined tool, repeated `Idempotency-Key`, busy gateway (`mcp_busy`), unwritable execution record | -32001 |
| Server unavailable to the key; with [`mcp_apps`](#mcp-apps), an app resource the key cannot read (-32602 on stateless 2026-07-28 calls) | -32002 |
| With `mcp_apps`, a document the [content policy](#content-policy) refused; `data.code` names the check | -32001 (-31001 on stateless 2026-07-28 calls) |
| A [guardrail](/docs/features/guardrails/#agents-and-mcp-tools) of the server blocked the arguments (nothing was sent) or the answer (the tool ran); `data.guardrail` names it and `data.stage` is `input` or `output` | -32003 (-31003 on stateless 2026-07-28 calls) |
| Upstream failure or timeout (not retried) | -32603 |
| Cancelled | -32800 |

A request over the key's limits is refused before anything reaches the MCP server, with HTTP `429` and the problem code `rate_limit_exceeded` or `concurrency_limit_exceeded` ([which requests count](/docs/features/rate-limits/#which-requests-count)). A request to the MCP endpoint counts once: the tool call it carries is not counted again. Three messages take no concurrency slot, so a key at its cap can always stop its own work and a client can always connect: `notifications/cancelled`, the `DELETE` that ends a session and the `GET` that answers `405`. They count in RPM like any request.

`data` carries `code` (the REST problem code), `http_status`, for a guardrail block `guardrail` and `stage`, and, with the trail on, `execution_id`. Messages are the gateway's own text, never upstream content.

## Authentication discovery

A 401 carries `WWW-Authenticate: Bearer`. When `public_url` is set it names the RFC 9728 protected-resource metadata, served at `/.well-known/oauth-protected-resource/v1/mcp/servers/{id}/mcp`:

```json
{"resource": "https://gateway.example.com/v1/mcp/servers/weather/mcp", "bearer_methods_supported": ["header"], "resource_name": "m7gtw MCP ingress"}
```

The bearer is a gateway key issued by the gateway's own administration, so no authorization server is advertised. Without `public_url` nothing is published: the request `Host` never becomes an authority.

## Configuration

Boot configuration lives under `mcp_execution.ingress`. A restart applies a change.

It is read-only in the console and in `GET /api/v1/admin/config` (`mcp_execution.ingress`, with `protocol_versions` and `session_retention_days`; it was a top-level `mcp_ingress`).

```yaml
features:
  mcp_execution: true
  mcp_ingress: true
mcp_execution:
  protocol_version: "2025-11-25"
  ingress:
    session_ttl_seconds: 3600     # 60-86400
    max_sessions_per_key: 16      # 1-256
    session_retention_days: 7     # 1-365
    public_url: "https://gateway.example.com"   # optional origin
```

| Field | Default | Bounds | Meaning |
| --- | --- | --- | --- |
| `session_ttl_seconds` | `3600` | 60-86400 | Idle lifetime; every message extends it, up to 24 hours after creation |
| `max_sessions_per_key` | `16` | 1-256 | Open sessions per key; a further `initialize` answers 429 |
| `session_retention_days` | `7` | 1-365 | Ended sessions are kept this long for review, then deleted in bounded batches |
| `public_url` | empty | https origin, or http on loopback | Origin for protected-resource metadata |

## Client configuration

The console (**MCP registry → Connect an MCP client**) shows each endpoint and a configuration with a key placeholder; it never holds a key. For example:

```json
{
  "mcpServers": {
    "weather": {
      "type": "http",
      "url": "https://gateway.example.com/v1/mcp/servers/weather/mcp",
      "headers": {"Authorization": "Bearer <gateway key with mcp:read and mcp:execute>"}
    }
  }
}
```

With the official Python SDK (`mcp` 1.30.0, the release line for 2025-11-25):

```python
from mcp import ClientSession
from mcp.client.streamable_http import streamablehttp_client

async with streamablehttp_client(url, headers={"Authorization": f"Bearer {key}"}) as (read, write, _):
    async with ClientSession(read, write) as session:
        await session.initialize()
        tools = await session.list_tools()
        result = await session.call_tool("lookup", {"city": "Lisbon"})
```
