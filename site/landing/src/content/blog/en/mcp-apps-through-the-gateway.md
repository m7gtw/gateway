---
title: "MCP Apps, through the gateway."
description: "With mcp_apps on, the MCP ingress serves the interactive ui:// resources of the MCP servers behind it, to the keys whose tools name them, under a content policy."
date: 2026-12-14
author: team
category: article
tags: [mcp, security, feature-flags]
docs:
  - title: MCP Apps
    href: /docs/features/mcp-ingress/#mcp-apps
  - title: Content policy
    href: /docs/features/mcp-ingress/#content-policy
  - title: MCP composition
    href: /docs/features/mcp-composition/#app-resources
draft: false
---

An MCP tool can come with an interface. With the MCP Apps extension, a tool names an HTML resource at a `ui://` address, and the host renders it in a sandboxed frame next to the tool's result: a chart you can filter, a form, a map. Until now the gateway's MCP ingress served tools only, so an app behind the gateway showed up as plain text.

The new flag `mcp_apps` changes that. It is off by default and in the Community edition.

```yaml
features:
  mcp_registry: true
  mcp_execution: true
  mcp_ingress: true
  mcp_apps: true
```

## What the gateway does

With the flag on, the ingress:

1. tells the MCP server that it supports the extension on every call while `mcp_apps` is on, so the server offers its app tools, and lists the same tools whoever calls (a reviewed server is reviewed once, and its drift does not depend on the caller);
2. keeps each tool's `_meta.ui` in `tools/list` for that client, and nothing else of the server's `_meta`;
3. serves `resources/list` and `resources/read` for the app resources.

It works in both protocol revisions the ingress speaks, `2025-11-25` and `2026-07-28`, and follows the MCP Apps specification `2026-01-26`, the wire protocol of the extension's 2.x line.

The gateway renders nothing and does not edit the HTML. The frame and its content security policy belong to the host. The gateway decides which documents reach it.

## Before you turn it on

A server may list different tools to a client that supports MCP Apps: `chart` with an app instead of a plain `chart_text`, say. Turning the flag on or off changes which list every call gets. Test and approve console-managed servers again afterwards, and check that YAML grants name the tools the server lists in the new state, or grant both names.

## Who can read an app

There is no new grant to configure. A key reads a `ui://` resource only when a tool it may run names that resource. Grant a tool and its app comes with it; grant two tools out of five and the key sees the apps of those two.

Everything else gets the same answer: a resource no granted tool names, one that does not exist, a server the key cannot use, an address that is not `ui://`. A refusal never says which case it was.

## A policy for the HTML

A document from an MCP server is code that will run in someone's client. Each one is checked before it is served:

| Check | Default |
| --- | --- |
| Size | at most 1 MiB (`max_resource_bytes`) |
| Type | `text/html;profile=mcp-app`, nothing else |
| Declared domains | none allowed (`allowed_domains`) |
| Browser permissions | removed (`permissions: strip`) |

An app says which origins it wants to reach in `_meta.ui.csp`. By default, an app that declares any external origin is refused. Allow the ones you accept:

```yaml
mcp_execution:
  apps:
    allowed_domains:
      - "https://api.example.com"
      - "https://*.cdn.example.com"
```

The policy can also be changed while the gateway runs, from the console's MCP registry or `PUT /api/v1/admin/mcp/apps/settings`. A change applies from the next request, with no restart.

A refused document is a JSON-RPC error with the reason in `data.code`, such as `mcp_app_domain_refused`. The output guardrails of the server also read the HTML, as they read a tool's result.

## Tools only the app may call

A tool can be app-only: the app's buttons call it, and it must not be offered to a model. The gateway lists and runs such a tool only for a client that declared the extension, on its own server's endpoint. Other clients, the REST facade and code mode never see it, and with `mcp_apps` off nobody does. A tool whose app metadata the gateway cannot read counts as app-only.

## One endpoint, several servers

On the composed endpoint `/v1/mcp`, two servers can use the same `ui://` address. Each resource is therefore offered under its server's name:

```text
ui://dashboard/app.html on server weather  ->  ui://weather/dashboard/app.html
```

The address each tool names is rewritten the same way, and a read is translated back. A composed name such as `weather__refresh` goes to its server alone, as for any client. An app's HTML calls tools by its own server's names, so `/v1/mcp` also accepts a name with no composed reading when exactly one tool matches and every composed server answered.

Two things stay with one server, because the extension scopes them to one: the sandbox origin an app asks for (`_meta.ui.domain`, removed on `/v1/mcp`) and the app-only tools (not served on `/v1/mcp` unless `composed_app_only_tools: allow`). For the full extension, connect the app's server through `/v1/mcp/servers/{id}/mcp`.

## What is recorded

Each listing and read counts in the key's RPM and concurrency. With the execution trail on, it is a record (`resources/list` or `resources/read`), with the refusal code when there is one. The metric `gateway_mcp_app_resources_total` counts them by outcome.

Shipped in [m7gtw 0.1.8](https://github.com/m7gtw/gateway/releases/tag/v0.1.8).
