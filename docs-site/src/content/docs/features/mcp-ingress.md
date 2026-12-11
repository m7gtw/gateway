---
title: "MCP ingress"
description: "The MCP ingress makes the gateway an MCP server, so any MCP client connects to /v1/mcp/servers/{id}/mcp with a gateway key and uses the tools that key may ru..."
---

The MCP ingress makes the gateway an MCP server, so any MCP client connects to `/v1/mcp/servers/{id}/mcp` with a gateway key and uses the tools that key may run on that server.

- **Clients:** anything that speaks protocol revision **2025-11-25** over **Streamable HTTP** (an IDE, an agent framework, the official SDKs).
- **Same rules as REST:** it is the standard-protocol counterpart of the [REST tool facade](/docs/features/mcp-execution/). The ingress adds sessions and the protocol, never authorization of its own.
- **Newer revision:** with `mcp_protocol_2026_07_28` the same endpoint also serves revision 2026-07-28 statelessly; see [MCP protocol revision 2026-07-28](/docs/features/mcp-protocol-2026-07-28/).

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
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `/v1/mcp/servers/{id}/mcp` speaks MCP as described below; under plan entitlements it is a public resource right (`mcp_ingress`), needed besides `mcp_execution` |
| When off | the ingress routes answer `404 feature_disabled` |
| Requires | `mcp_execution`, `mcp_registry` and PostgreSQL (without control storage a message answers `503 storage_unavailable`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_ingress` when `feature_management` is on |

```yaml
features:
  mcp_registry: true
  mcp_execution: true
  mcp_ingress: true
```

## What is supported

| Message | Behavior |
| --- | --- |
| `initialize` | Opens a session owned by the calling key and returns its token in the `Mcp-Session-Id` header. The answer always names `2025-11-25`; a client that cannot speak it disconnects. Capabilities: `tools` only (`listChanged: false`) |
| `notifications/initialized` | Accepted (202) |
| `ping` | Empty result |
| `tools/list` | The tools the key may run on the server, exactly as `GET /v1/mcp/servers/{id}/tools`. One page; a `cursor` is refused with -32602 |
| `tools/call` | Exactly as `POST /v1/mcp/servers/{id}/tools/call`: arguments validated against the reviewed schema, sent once, never retried. An `Idempotency-Key` header on the HTTP request is honored as on the REST route |
| `notifications/cancelled` | Cancels an in-flight `tools/call` of the same session on the same replica; the call answers -32800 and, if it was already sent, its record is `uncertain` |
| anything else | JSON-RPC error -32601. Resources, prompts, sampling, completion, logging and elicitation are not advertised and not served |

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
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | a call with a progress token and an `Accept` that takes `text/event-stream` may answer as a stream, as described above |
| When off | no token is sent upstream, upstream progress is read and dropped, and every answer is one JSON message |
| Requires | `mcp_ingress` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_progress_relay` when `feature_management` is on |

```yaml
features:
  mcp_ingress: true
  mcp_progress_relay: true
```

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
| Server unavailable to the key | -32002 |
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
