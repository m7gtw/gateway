---
title: "AG-UI agents"
description: "The gateway puts your AG-UI agents, the agents that stream their work to a user interface, behind the same access control as models:"
---

The gateway puts your [AG-UI](https://docs.ag-ui.com/) agents, the agents that stream their work to a user interface, behind the same access control as models:

- the frontend calls `/ag-ui/{id}` with a gateway key instead of the agent's address;
- the gateway checks whether the key's team can use that agent and forwards the run with the agent's credential, which never leaves the server;
- a kill switch turns an agent off immediately.

AG-UI itself has no authentication: whoever reaches an agent's URL can run it. The gateway adds the key, the team check and the record of each run.

## `ag_ui_agents` flag

| Field | Value |
| --- | --- |
| What it does | Serves the AG-UI agent gateway: `POST /ag-ui/{id}` takes a `RunAgentInput` and relays the agent's event stream, with per-team access, threads kept with the team that started them and agent credentials kept server side |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | the routes under [How to use it](#how-to-use-it) are served and the console **Agents** menu offers the AG-UI protocol; under plan entitlements it is a public resource right (`ag_ui_agents`) |
| When off | `/ag-ui/{id}` answers `404 feature_disabled`; AG-UI agents stay registered and are left out of `GET /v1/agents` |
| Requires | nothing else ([A2A agents](/docs/features/a2a-agents/) is a separate flag; either one serves the agent registry) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/ag_ui_agents` when `feature_management` is on |

```yaml
features:
  ag_ui_agents: true
```

## How to enable it

1. Turn the flag on.
2. Declare the agent with `protocol: ag_ui` and the teams that may call it.
3. Give the frontend the gateway URL and a gateway key.

```yaml
features:
  ag_ui_agents: true
agents:
  - id: assistant
    name: Support assistant
    protocol: ag_ui
    url: https://agents.internal.example/agui   # the agent's AG-UI endpoint
    auth_header: Authorization                  # optional; Authorization gets "Bearer "
    secret_env: ASSISTANT_AGENT_TOKEN
    teams: [platform]                           # empty = nobody
```

| Key | Default | What it does |
| --- | --- | --- |
| `agents[].id` | required | Unique lower-case identifier (up to 63 characters); clients call the agent at `/ag-ui/<id>` |
| `agents[].name` | required | Display name, up to 120 bytes |
| `agents[].description` | empty | Up to 1000 bytes, shown in the agent list |
| `agents[].protocol` | `a2a` | `ag_ui` for an AG-UI agent, `a2a` for an [A2A agent](/docs/features/a2a-agents/). An agent speaks one protocol |
| `agents[].url` | required | The agent's AG-UI endpoint: the URL that takes the `RunAgentInput` |
| `agents[].auth_header` | empty | Header that carries the agent's credential, up to 64 letters, digits or dashes; `Authorization` gets a `Bearer ` prefix |
| `agents[].secret_env` | empty | Variable holding that credential; required together with `auth_header`. From the console or API, a new name starts with `AGENT_CREDENTIAL_` (see below) |
| `agents[].teams` | `[]` | Teams whose keys may call the agent; empty means nobody |
| `agents[].disabled` | `false` | Turns the agent off without removing it |

`agents[].card_url` belongs to A2A and is refused on an AG-UI agent, which has no card.

**In the console:** open **Agents**, choose **Add agent** and the **AG-UI** protocol. The agent's card then shows the gateway URL to hand to the frontend, with a client snippet to copy. If the flag is off, the page says so and names the flag to turn on.

**Test connection** checks the endpoint. Its result stays on the card until that agent is changed from this page (saved, switched off or removed). A change to another agent leaves it, and so does a change made elsewhere (a configuration reload from YAML, or another administrator's edit), so test again after one.

**Through the API:** `PUT` and `DELETE /api/v1/admin/agents/{id}` with `"protocol": "ag_ui"`, and `POST /api/v1/admin/agents/{id}/kill_switch`. The credential is always referenced by the environment variable's name, never by its value.

**Credential variable from the console or API.** The gateway sends the variable's value to the agent's URL, so a console or API write names it only within limits. It may:

- keep the variable the agent already uses (its current version or its YAML declaration);
- clear it;
- name a new one whose name starts with `AGENT_CREDENTIAL_`, such as `AGENT_CREDENTIAL_SUPPORT`.

Any other name answers `422 agent_secret_env_refused`, so whoever may edit agents cannot have another variable of the gateway, such as the database URL, sent to an address they choose.

To give a console agent a credential, set `AGENT_CREDENTIAL_<NAME>` in the gateway's environment (or its `_FILE` or secret manager entry) and name it in the agent.

## How to use it

The client key needs the `agents:invoke` scope, and its team must be in `teams`. If the team has a [team policy](/docs/features/access-control/#teams-and-team-policy), the policy's `scopes` must list `agents:invoke` too; otherwise the call answers `403 scope_forbidden`.

| Route | What it does |
| --- | --- |
| `GET /v1/agents` | Lists the agents the key can call, each with its `protocol` and gateway URL |
| `POST /ag-ui/{id}` | Starts a run: the body is the AG-UI `RunAgentInput`, the answer is the agent's event stream (`text/event-stream`) |

With the AG-UI client in TypeScript:

```ts
import { HttpAgent } from "@ag-ui/client";

const agent = new HttpAgent({
  url: "https://gateway.example/ag-ui/assistant",
  headers: { Authorization: `Bearer ${gatewayKey}` },
});
```

Keep the gateway key on your server. A browser application calls its own backend, which adds the key; never ship a gateway key in page code.

### What the gateway relays

- The `RunAgentInput` reaches the agent byte for byte: messages, tools, state, context and forwarded properties are the client's, and the gateway does not rewrite them, except where a guardrail masks a message or a context value (see [guardrails on runs](#guardrails-on-runs)).
- Events come back as the agent sends them. The gateway does not interpret event types, so types a newer protocol revision adds pass unchanged.
- The gateway asks the agent for Server-Sent Events. The binary event encoding the protocol also defines is not relayed.
- An input is limited to 4 MiB and must be one JSON object in valid UTF-8, with a `threadId` string of at most 256 bytes, without control characters or surrounding spaces.

### Answers that come from the gateway

| Status | Code | When |
| --- | --- | --- |
| `400` | `invalid_run_input` | The body is not one JSON object in valid UTF-8, or its `threadId` is missing, empty, not a string, too long, holds control characters or surrounding spaces, or is named more than once or in another spelling; or, while an input guardrail covers the agent, a member the guardrails read (`messages`, `context`, a message's `content`, a part's `type` or `text`, a context item's `value`) is named twice or in another spelling |
| `400` | `guardrail_blocked` | An input guardrail blocked the run; the agent was not called |
| `400` | `guardrail_output_unsupported` | A `mask` or `block` output guardrail covers the agent: a run answers with a stream of events, which is not inspected, so it is refused before the agent is called |
| `401`, `403` | | The key is missing, lacks `agents:invoke`, or its plan does not include AG-UI agents |
| `404` | `agent_not_found` | No such agent for this key: unknown, turned off, of another team, or an A2A agent |
| `404` | `thread_not_found` | The thread belongs to another team (see below) |
| `404` | `feature_disabled` | The flag is off |
| `429` | `rate_limit_exceeded`, `concurrency_limit_exceeded` | The key, its team or its organization is over a requests-per-minute or `max_concurrent` policy; `Retry-After` says when to send again. The run was not sent |
| `413` | `request_too_large` | The input is over 4 MiB |
| `502` | `agent_unavailable` | The agent could not be reached, redirected, answered a run without an event stream, failed (`5xx`) or refused the gateway's credential (`401`, `403`, `407`) |
| `503` | `storage_unavailable` | The thread's owner could not be recorded or read, or charged usage records of earlier requests are still waiting for the database (as on every route that reaches a provider); the run was not sent |

Any other `4xx` the agent answers (for example `422` for an input it does not accept) is relayed with the agent's status and up to 64 KiB of its body, as JSON when the agent says it is JSON and the body is whole, and as plain text otherwise. An answer that quotes the agent's credential, or that the agent does not finish sending within 10 seconds, is replaced by `502`. A `404` from a wrong `agents[].url` is relayed like any other: use **Test connection** after registering an agent.

## Threads belong to the team that started them

An AG-UI agent keeps a conversation's state by `threadId`, and the client chooses that ID. The gateway calls the agent with the agent's own credential, so the agent cannot tell its callers apart: without a check, a team that learned another team's thread ID could continue that conversation and read its state. The gateway keeps threads apart instead.

- The first team to name a thread on an agent owns it. The gateway records that before the run reaches the agent; if it cannot be recorded, the run is not sent.
- Thread IDs that differ only in letter case (Unicode case, as in `A` and `a`) are one thread.
- With [organization admins](/docs/features/organization-admins/) on, a run that names another team's thread answers `404 thread_not_found` and never reaches the agent.
- The same thread ID on another agent is another thread.
- Single-tenant mode forwards every run. Threads are still recorded, so turning organization admins on later keeps each thread with the team that started it.
- A record unused for 90 days is removed; the thread can then be claimed again, so agents should expire their own state within that time.

Three things follow for whoever builds the agent and its clients:

- **Use thread IDs nobody else will choose**, such as a random UUID. A fixed name like `default` belongs to the first team that uses it, and every other team then gets `404` on it.
- **The agent must treat `threadId` as an exact string.** The gateway compares IDs as written (apart from letter case). An agent that rewrites IDs before looking them up, for example by stripping dashes or ignoring accents, could map two IDs the gateway holds apart to one conversation.
- **Register each agent endpoint once.** Threads are kept per registered agent, so the same endpoint registered under two IDs has two separate sets of owners. Records also stay with the ID: an agent whose protocol or URL you change keeps its recorded threads for up to 90 days.

The thread is read from the top-level `threadId` member (or `thread_id`, which the protocol's Python SDK also accepts). An input that names it twice or in another spelling answers `400`, since the agent might read a different thread than the one the gateway checked.

## What is recorded

- Each run is one row of the request log, with operation `ag_ui` and model `agent:<id>`, for the key, its team and organization. It appears in the console's request log like any other request.
- The request's `traceparent` and `X-Request-Id` are sent to the agent, so the agent's own spans join the gateway's trace.
- Message content, state and events are not stored or logged.
- A run carries no token count and is not a model call. It counts in the key's [limits on runs](#limits-on-runs) and, under a budget, at the agent's per-call rate. The model calls your agent makes are limited and metered where they happen; point the agent's model client at this gateway to have them under the key's limits and budgets too.
- A run's stream is relayed for as long as the agent and the client keep it open; the gateway adds no keepalive of its own to it, so set your load balancer's idle timeout above the longest silence your agent has between events.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/agents` | Lists the declared agents of every protocol, each with `protocol` and `protocol_enabled` (whether that protocol's flag is on) |
| `PUT /api/v1/admin/agents/{agent_id}` | Creates or overrides an agent; `"protocol": "ag_ui"` makes it an AG-UI agent |
| `POST /api/v1/admin/agents/{agent_id}/test` | For an AG-UI agent, checks the endpoint without starting a run: a `GET` with the agent's credential. `ok` is true when the endpoint answers `405` (it only takes `POST`) or `2xx`; otherwise `error` says whether the address, the path or the credential failed, with the `status` received |

The agent's `url` is listed without its query string or fragment; saving an edit keeps them, as [A2A agents](/docs/features/a2a-agents/#editing-an-agent-whose-url-has-a-hidden-part) explains.

## Limits on runs

A run is a request of the key, like an inference request ([which requests count](/docs/features/rate-limits/#which-requests-count)). It takes one slot in the RPM policies of the key, its team and its organization, and holds one slot of each `max_concurrent` cap until its event stream ends.

Under a budget, a run is priced at the agent's approved `agent_call` rate (`variant: ag_ui`): reserved before the agent is called and settled as one call when its event stream completes. A refusal by the agent (a 4xx other than 408) is a known zero; a stream that breaks, a server error or no answer is held as unknown. Without an approved rate the run answers `422 quota_profile_unsupported`, and a spent budget `429 quota_exceeded`, before the agent is called. See [per-call rates](/docs/features/budgets-and-tpm/#per-call-rates).

A run that stays silent while the agent works gets [keepalive comments](/docs/features/stream-timeouts/#keepalive-comments-to-the-client) when `network.client_keepalive_interval` is set. The comment is an SSE comment line, which AG-UI clients ignore.

## Guardrails on runs

With `guardrails` on, a run passes the input guardrails that cover `agent:<agent_id>` (a guardrail with an empty `models` list covers every agent) before the agent is called. They read `messages[].content` (a string, the `text` of its content parts, a tool message's result, every string of an object content) and `context[].value`, which agents add to their prompt. A mask rewrites what the agent receives; a block answers `400 guardrail_blocked`.

`state` and `forwardedProps` are not read: they are the application's structured state and the frontend's configuration, which the agent keeps or passes on as data, and text meant for the model travels in `messages` or `context`.

A run always answers with a stream of events the gateway relays unread, so a `mask` or `block` output guardrail on the agent refuses every run with `400 guardrail_output_unsupported` before the agent is called. Output monitors alone let runs through. Details: [Guardrails: agents and MCP tools](/docs/features/guardrails/#agents-and-mcp-tools).

## Upgrade notes

- Runs now pass the guardrails. A guardrail with an empty `models` list covers every agent, and an output guardrail with an empty list refuses every run: list model aliases in `models` to keep a guardrail to models.
- Under a budget, runs now need an approved `agent_call` rate, or they answer `422 quota_profile_unsupported`. Approve one per agent, `unit_usd: "0"` for an agent that costs nothing ([per-call rates](/docs/features/budgets-and-tpm/#upgrade-note)).
- Runs now count in the key's request rate and concurrency policies. A key with a rate policy spends it on runs too: raise the policy by that traffic, or keep it as the ceiling of everything the key sends.
- Existing agents have no `protocol` and stay A2A agents. Nothing changes for them.
- `GET /v1/agents` now returns `protocol` on every agent. `card_url` is present on A2A agents only.
- The agent registry (the console **Agents** menu and the admin routes) is served when `a2a_agents` or `ag_ui_agents` is on.

## See also

- [A2A agents](/docs/features/a2a-agents/): agents that talk to other agents.
- [MCP and agents](/docs/features/feature-mcp-agents/): overview.
- Interactive reference at `/docs/swagger/`, tag **Agents**.
