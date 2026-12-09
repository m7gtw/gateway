---
title: "AG-UI agents behind a gateway key"
description: "The gateway now fronts AG-UI agents: a key and a team check in front of a protocol that has no authentication, with each conversation thread kept with its team."
date: 2026-12-07
author: team
category: article
tags: [agents, security, feature-flags]
docs:
  - title: AG-UI agents
    href: /docs/features/ag-ui-agents/
  - title: A2A agents
    href: /docs/features/a2a-agents/
  - title: MCP and agents
    href: /docs/features/feature-mcp-agents/
  - title: Organization admins
    href: /docs/features/organization-admins/
draft: false
---

AG-UI is the protocol agents use to stream their work to a user interface: the client posts a `RunAgentInput`, and the agent answers with a stream of typed events (text, tool calls, state). The gateway now puts those agents behind the same keys, teams and kill switch it already gives A2A agents. The feature is behind the `ag_ui_agents` flag, off by default, in the Community edition.

## Why an agent needs a gateway in front

AG-UI has no authentication. Whoever can reach an agent's URL can run it, and the agent cannot tell one caller from another. Two things follow.

- The agent's address has to be hidden or protected by something else.
- An agent keeps each conversation by `threadId`, and the client chooses that ID. A caller who learns another team's thread ID can continue that conversation and read its state.

The gateway closes both. Clients call `/ag-ui/{id}` with a gateway key; the gateway checks that the key's team may use the agent, and calls the agent with the agent's own credential, which never leaves the server. Each thread belongs to the first team that names it, so use thread IDs nobody else will choose, such as a random UUID. With organization admins on, a run that names another team's thread answers `404` before the agent is called.

## Set it up

Declare the agent next to your A2A agents, with its protocol:

```yaml
features:
  ag_ui_agents: true
agents:
  - id: assistant
    name: Support assistant
    protocol: ag_ui
    url: https://agents.internal.example/agui
    auth_header: Authorization
    secret_env: ASSISTANT_AGENT_TOKEN
    teams: [platform]
```

Or use the console: **Agents**, **Add agent**, protocol **AG-UI**. The agent's card shows the gateway URL to hand to the frontend and a client setup to copy. **Test connection** checks the endpoint without starting a run.

The frontend then points the AG-UI client at the gateway:

```ts
import { HttpAgent } from "@ag-ui/client";

const agent = new HttpAgent({
  url: "https://gateway.example/ag-ui/assistant",
  headers: { Authorization: `Bearer ${gatewayKey}` },
});
```

The key needs the `agents:invoke` scope, and its team must be in the agent's `teams`. An empty `teams` list means nobody.

## What the gateway does not touch

The input reaches the agent byte for byte, and the events come back as the agent sent them. The gateway reads one member, the top-level `threadId`, and interprets no event type, so event types a later protocol revision adds pass unchanged.

Two limits in this version. The gateway asks the agent for Server-Sent Events; the binary event encoding the protocol also defines is not relayed. A run carries no token count and is not a model call, so the key's rate limits and budgets do not count it. Point the agent's own model client at the gateway to have its model calls under the key's limits and budgets.

## What is recorded

Each run is one row of the request log, with operation `ag_ui` and model `agent:<id>`, for the key, its team and its organization. The request's `traceparent` goes to the agent, so the agent's spans join the gateway's trace. Message content, state and events are not stored.

:::reproduce
The gateway's tests run a fake AG-UI agent and check the relay, the team check and the thread rule on PostgreSQL:

```sh
go test ./internal/gateway/ -run 'AGUI' -count=1
```

`TestOrganizationIsolationAGUIThreadsPostgres` is the two-organization case: one organization's run on the other's thread answers `404` and never reaches the agent.
:::

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
