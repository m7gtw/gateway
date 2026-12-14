---
title: "MCP composition"
description: "Composition publishes one governed MCP endpoint, /v1/mcp, over several upstream MCP servers. A client configures a single server and sees, under one session,..."
---

Composition publishes one governed MCP endpoint, `/v1/mcp`, over several upstream MCP servers. A client configures a single server and sees, under one session, every tool its gateway key may run on the servers the operator listed.

It extends the [MCP ingress](/docs/features/mcp-ingress/): same protocol revision (2025-11-25), transport, sessions, errors and [execution trail](/docs/features/mcp-execution-audit/).

## Feature flags for composition

### `mcp_composition` flag

| Field | Value |
| --- | --- |
| What it does | Serves one MCP ingress endpoint, `/v1/mcp`, over the servers listed in `mcp_execution.composition`, with tools namespaced `server__tool` and each call under that server's own grants |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `POST`, `GET`, `DELETE /v1/mcp` and its protected-resource metadata are served; under plan entitlements it is a public resource right (`mcp_composition`), needed besides `mcp_execution` and `mcp_ingress` |
| When off | `/v1/mcp` answers `404 feature_disabled`; each server's own ingress endpoint keeps working |
| Requires | `mcp_ingress` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_composition` when `feature_management` is on |

```yaml
features:
  mcp_ingress: true
  mcp_composition: true
```

### `mcp_composition_snapshot` flag

| Field | Value |
| --- | --- |
| What it does | Labels each composed tool of a console-managed server with the reviewed snapshot its approval pins, in `_meta["m7gtw/snapshot_id"]` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | composed tools of [console-managed servers](/docs/features/mcp-discovery-history/) carry the field, as described under [Names](#names) |
| When off | no tool carries `m7gtw/snapshot_id` |
| Requires | `mcp_composition` and `mcp_connect` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/mcp_composition_snapshot` when `feature_management` is on |

```yaml
features:
  mcp_composition_snapshot: true
```

## What is composed

Only the servers listed in `mcp_execution.composition.servers` are composed, boot (YAML) or console-approved.

Listing a server grants nothing: each still needs its execution trust and per-tool grants, and composition applies exactly those, server by server. A key therefore sees in `/v1/mcp` the same tools it would see on each server's own endpoint, and nothing more.

- A server the key cannot use contributes no tool and is not named.
- `initialize` answers 404 when the key can use none of the listed servers.

With `management_mcp` or `artifacts` on, the list may also name `m7gtw`, the gateway's own server: its tools are composed as `m7gtw__<tool>` for keys bound to a console user, each under that user's permissions. No upstream server may take that ID then. See [Management MCP](/docs/features/management-mcp/) and [Artifacts](/docs/features/artifacts/).

## Names

A composed tool is named `<server>__<tool>`, for example `weather__forecast`. The server part never contains `__` (configuration refuses such an ID), so a name splits at its first `__` without ambiguity, even when the tool's own name contains `__`.

- A name longer than 128 characters once namespaced is never shortened, which could collide: it is left out and reported.
- Two identical composed names (only possible through a misconfiguration) are both left out.

Each tool also carries its provenance in `_meta`:

```json
{
  "name": "weather__forecast",
  "description": "Forecast for a city",
  "inputSchema": {"type": "object", "properties": {"city": {"type": "string"}}},
  "_meta": {"m7gtw/server": "weather", "m7gtw/tool": "forecast"}
}
```

### The snapshot label

With `mcp_composition_snapshot`, a tool of a console-managed server also carries `"m7gtw/snapshot_id"`: the reviewed discovery snapshot its approval pins. A client can compare it across listings to notice a re-approval. Servers declared in YAML have no snapshot and carry no field.

The snapshot is read right after that server's discovery, within the listing's 30-second budget, so a re-approval in between can label the page with the newer snapshot.

## Discovery

`tools/list` discovers the listed servers one at a time, each through its own per-server path and bounded by `discovery_timeout_seconds`, the whole listing within 30 seconds. A composed listing therefore holds at most one of the gateway's bounded MCP operation slots and never starves other tenants.

Discovery is partial by design:

- a server that fails, times out or is not reached within the 30-second budget is left out of that page and named in `_meta["m7gtw/unavailable_servers"]`;
- tools left out are named in `_meta["m7gtw/omitted_tools"]`: a name over 128 characters once namespaced, and a duplicate;
- for a client that declared MCP Apps, `_meta["m7gtw/shadowed_own_names"]` names the listed tools whose own name reads as another composed server's tool (see [MCP Apps on the composed endpoint](/docs/features/mcp-ingress/#on-the-composed-endpoint));
- both name tools of every page, not only those of the page they come with;
- a console-managed tool whose schema drifted since approval stays quarantined, as on its own endpoint.

Tools are sorted by name and paged by `page_size`; `nextCursor` is bound to the session (another session's cursor is refused with -32602). Each page discovers again, so a page reflects grants and quarantine at that moment.

## Calls

`tools/call` takes the composed name, finds the server prefix in the configured list and runs exactly the per-server call: that server's grants, credentials, schema validation and execution record, sent once and never retried. An `Idempotency-Key` header applies as on the REST route.

These names answer -32602 and nothing is sent:

- a name with an unlisted server;
- a listed server the key cannot use;
- an unknown tool;
- a tool the key may not run;
- a composed name over 128 characters.

The first two answer identically, so the list cannot be probed.

## App resources

With [`mcp_apps`](/docs/features/mcp-ingress/#mcp-apps) on, `/v1/mcp` also serves the `ui://` app resources of the composed servers, each under an address that starts with its server (`ui://<server>/...`), and rewrites the address each composed tool names to match.

A composed name goes to its server alone, as for any client. A client that declared the extension may also call a tool by its server's own name, when that name has no composed reading, only one composed server has the tool and every composed server answered the lookup. App-only tools and each app's `_meta.ui.domain` stay with their own server's endpoint by default (`mcp_execution.apps.composed_app_only_tools`). See [MCP Apps on the composed endpoint](/docs/features/mcp-ingress/#on-the-composed-endpoint).

## Configuration

Boot configuration lives under `mcp_execution.composition`. A restart applies a change.

It is read-only in `GET /api/v1/admin/config` (`mcp_execution.composition`; it was a top-level `mcp_composition`) and in the console, which shows `page_size` and `discovery_timeout_seconds`.

```yaml
features:
  mcp_ingress: true
  mcp_composition: true
mcp_execution:
  composition:
    servers: [weather, tickets]   # explicit; empty composes nothing
    discovery_timeout_seconds: 10 # 1-30
    page_size: 100                # 1-500
```

| Field | Default | Bounds | Meaning |
| --- | --- | --- | --- |
| `servers` | `[]` | at most 64 unique IDs of `[A-Za-z0-9_.-]{1,64}`, no `__`, no trailing `_` | Servers composed behind `/v1/mcp` |
| `discovery_timeout_seconds` | `10` | 1-30 | Bound of one server's discovery |
| `page_size` | `100` | 1-500 | Tools per `tools/list` page |

:::tip[Clients that read one page]
Some clients read only the first page of `tools/list`; keep `page_size` above the composed tool count for them.
:::

## Console

**MCP registry → Connect an MCP client** offers **All approved servers (composed)** with the endpoint, the composed servers and a client configuration with a key placeholder.
