---
title: "MCP and agents"
description: "The gateway puts MCP servers, A2A agents and AG-UI agents behind the same access control as models. Agents call tools and other agents, and every tool is a d..."
---

The gateway puts MCP servers, A2A agents and AG-UI agents behind the same access control as models. Agents call tools and other agents, and every tool is a door into your systems, so:

- only approved tools run, per team;
- credentials are stored in the gateway;
- every call is logged.

Each feature below is behind its own flag, documented on the page in **Learn more**.

## What exists

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **MCP registry** | Catalog of MCP servers visible by scope | `mcp_registry` | [MCP](/docs/features/mcp-execution/) |
| **Tool execution** | Lists and calls tools on trusted servers, with per-tool permission | `mcp_execution` | [MCP](/docs/features/mcp-execution/) |
| **OpenAPI tools** | Turns the operations of an OpenAPI document into reviewed tools, with an explicit HTTP mapping and per-team approval | `mcp_openapi_tools` | [OpenAPI tools](/docs/features/mcp-openapi-tools/) |
| **Tool search** | Ranks only the tools a key may run, lexically or through an embeddings alias charged to that key | `mcp_tool_search` | [Tool search](/docs/features/mcp-tool-search/) |
| **Argument conditions** | A tool grant restricts named arguments to a list of exact values or a numeric ceiling, so a team may call `create_issue` only on its own repositories | `mcp_argument_conditions` | [Argument conditions](/docs/features/mcp-execution/#argument-conditions) |
| **Tool listing scan** | Reads each tool's name and whole description when a listing is recorded and shows injection phrasing, hidden instructions, invisible characters and credential paths in the review screen, before anyone approves the tool | `mcp_tool_scan` | [Tool listing scan](/docs/features/mcp-discovery-history/#tool-listing-scan) |
| **Connect and import** | Registers a server from the console: tests it, records the schema, and approves tool by tool, per team | `mcp_connect` | [MCP](/docs/features/mcp-execution/) |
| **Per-team credentials** | Each team brings its own server credential (BYOK), encrypted | `mcp_team_credentials` | [MCP](/docs/features/mcp-execution/) |
| **Per-user OAuth** | OAuth 2.1 with PKCE on behalf of each user | `mcp_user_oauth` | [MCP](/docs/features/mcp-execution/) |
| **Health check** | Checks a server's reachability and tools on demand | `mcp_health_checks` | [MCP](/docs/features/mcp-execution/) |
| **A2A agents** | Remote agents behind the gateway, with a key and a trace | `a2a_agents` | [A2A agents](/docs/features/a2a-agents/) |
| **AG-UI agents** | Agents that stream to a user interface, behind a gateway key, with threads kept per team | `ag_ui_agents` | [AG-UI agents](/docs/features/ag-ui-agents/) |
| **Skills** | Private catalog of skills to distribute to teams | `skill_registry` | [Skills](/docs/features/skill-registry/) |
| **Skill submissions** | Members propose skills; a built-in content scan runs on every submission and publication, and an admin other than the submitter approves (publishing) or rejects; a failed scan blocks publication | `skill_submissions` | [Submissions](/docs/features/skill-submissions/) |
| **Installable skills feed** | Plugin marketplace of the published skills granted to the key's team, with per-revision archives and SHA-256, for a coding-agent client; never anonymous | `skill_marketplace` | [Skills feed](/docs/features/skill-marketplace/) |
| **Provider-native skills** | Messages requests that name skills the provider runs in its own container (`container.skills`), on native Anthropic targets only; refused before any send otherwise | `native_skills` | [Native skills](/docs/features/native-skills/) |

## Guarantees

- **Network:** each server's address is pinned, and the gateway refuses redirects and special internal addresses (SSRF).
- **Permissions:** a server is trusted only through operator configuration; approving it in the console does not grant trust on its own.
- **Logs:** they record the tool and the HTTP result, never the arguments or the content.
- **Guardrails:** tool calls and agent calls pass the [guardrails](/docs/features/guardrails/#agents-and-mcp-tools) that cover `mcp:<server_id>` or `agent:<agent_id>`, on the arguments or message and on the answer.
