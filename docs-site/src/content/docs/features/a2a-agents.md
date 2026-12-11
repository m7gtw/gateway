---
title: "A2A agents"
description: "The gateway publishes your agents (A2A protocol) behind one access control:"
---

The gateway publishes your agents ([A2A](https://a2a-protocol.org/) protocol) behind one access control:

- clients call `/a2a/{id}` with the gateway key;
- the gateway checks whether the team can use that agent and forwards the call with the agent's credential, which never leaves the server;
- a kill switch turns an agent off immediately.

## `a2a_agents` flag

| Field | Value |
| --- | --- |
| What it does | Serves the A2A agent gateway: `/a2a/{id}` JSON-RPC (`message/send`, `message/stream`, tasks) and agent cards rewritten to the gateway, with per-team access and agent credentials kept server side |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | the routes under [How to use it](#how-to-use-it) and the console **Agents** menu are served |
| When off | the agent routes answer `404 feature_disabled` |
| Requires | nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/a2a_agents` when `feature_management` is on |

```yaml
features:
  a2a_agents: true
```

## How to enable it

```yaml
features:
  a2a_agents: true
agents:
  - id: support
    name: Support agent
    url: https://agents.internal.example/rpc   # the agent's JSON-RPC endpoint
    auth_header: Authorization                 # optional; Authorization gets "Bearer "
    secret_env: SUPPORT_AGENT_TOKEN
    teams: [platform]                          # empty = nobody
```

| Key | Default | What it does |
| --- | --- | --- |
| `agents[].id` | required | Unique lower-case identifier (up to 63 characters); clients call the agent at `/a2a/<id>` |
| `agents[].name` | required | Display name, up to 120 bytes |
| `agents[].description` | empty | Up to 1000 bytes, shown in the agent list |
| `agents[].protocol` | `a2a` | `a2a` for an A2A agent; `ag_ui` makes it an [AG-UI agent](/docs/features/ag-ui-agents/), served at `/ag-ui/<id>` under its own flag |
| `agents[].url` | required | The agent's A2A JSON-RPC endpoint |
| `agents[].card_url` | `<url origin>/.well-known/agent-card.json` | Where the gateway reads the agent's card |
| `agents[].auth_header` | empty | Header that carries the agent's credential, up to 64 letters, digits or dashes; `Authorization` gets a `Bearer ` prefix |
| `agents[].secret_env` | empty | Variable holding that credential; required together with `auth_header`. From the console or API, a new name starts with `AGENT_CREDENTIAL_` (see below) |
| `agents[].teams` | `[]` | Teams whose keys may call the agent; empty means nobody |
| `agents[].disabled` | `false` | Turns the agent off without removing it |

**In the console:** the **Agents** menu lists, creates, edits, turns off (kill switch) and removes agents, and reads the agent's card on the spot. An agent from the YAML can be overridden through the console and reverted.

**Through the API:** `PUT` and `DELETE /api/v1/admin/agents/{id}`, and `POST /api/v1/admin/agents/{id}/kill_switch`. The credential is always referenced by the environment variable's name, never by its value.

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
| `GET /a2a/{id}/.well-known/agent-card.json` | The agent's card, rewritten to point to the gateway |
| `POST /a2a/{id}` | A2A JSON-RPC, versions 0.3 and 1.0: `message/send`, `message/stream` and tasks |

With the A2A SDK in Python:

```python
async with httpx.AsyncClient(headers={"Authorization": f"Bearer {gateway_key}"}) as http:
    client = await create_client("https://gateway.example/a2a/support", ClientConfig(httpx_client=http))
```

An agent call carries no token count and is not a model call: it is recorded in the request log (operation `a2a`, model `agent:<id>`).

### Limits on agent calls

Every call on this page is a request of the key, like an inference request ([which requests count](/docs/features/rate-limits/#which-requests-count)):

- **Requests per minute.** A call, a card read and the agent list each take one slot in the RPM policies of the key, its team and its organization. Over the limit the call answers `429 rate_limit_exceeded` with `Retry-After`, and the agent is not called.
- **Concurrency.** A call holds one slot of each `max_concurrent` cap of the key, its team and its organization until its answer or its stream ends. Over a cap it answers `429 concurrency_limit_exceeded`.
- **Cancelling is never refused by a full cap.** `tasks/cancel` (`CancelTask` in 1.0) takes no concurrency slot, so a key at its cap can always stop the task that holds the slot. It counts in RPM like any call. A call whose body names a member twice, or in another spelling, takes its slot whatever its method.
- **Budgets.** Under a budget, a message (`message/send`, `message/stream`, `SendMessage`, `SendStreamingMessage`) is priced at the agent's approved `agent_call` rate: reserved before it is sent and settled as one call when the agent's answer, or its stream, completes. Without an approved rate it answers `422 quota_profile_unsupported`; a spent budget answers `429 quota_exceeded`. Reading or cancelling a task and reading the card are not priced. See [per-call rates](/docs/features/budgets-and-tpm/#per-call-rates).

A stream that stays silent while the agent works gets [keepalive comments](/docs/features/stream-timeouts/#keepalive-comments-to-the-client) when `network.client_keepalive_interval` is set, so a load balancer's idle timeout does not cut it.

**Upgrading.** Earlier releases did not count agent calls. A key with a rate policy now spends it on agent calls too: raise the policy by that traffic, or keep it as the ceiling of everything the key sends.

### Guardrails on agent calls

With `guardrails` on, a call passes the guardrails that cover `agent:<agent_id>` (a guardrail with an empty `models` list covers every agent):

- The input stage reads the text and data parts of the message a call sends, before the agent is called.
- The output stage reads the messages in an answer that is not streamed (a Message, a Task's status message, artifacts and history).

A mask rewrites what the agent receives or what the client gets; a block answers a JSON-RPC error `-31003` whose `data` names the guardrail and the stage.

While a `mask` or `block` output guardrail covers the agent, a stream (`message/stream`, `SendStreamingMessage`, `tasks/resubscribe`, `SubscribeToTask`) is refused before the agent is called, with JSON-RPC error `-32004` and `data.code: guardrail_output_unsupported`: the gateway relays stream events unread, so it cannot hold them.

What is read, what is not and why, and every refusal are on [Guardrails: agents and MCP tools](/docs/features/guardrails/#agents-and-mcp-tools).

**Upgrading.** Agent calls passed no guardrail before this release. A guardrail with an empty `models` list now covers every agent: list its model aliases in `models` to keep it to models.

## Tasks belong to the team that created them

The gateway calls the agent with the agent's own credential, so the agent cannot tell its callers apart. The gateway keeps that apart instead.

Every task and context ID the agent returns in its answer to a message (`message/send`, `message/stream`, `SendMessage`, `SendStreamingMessage`) is recorded for the calling key's team, before the answer, or the stream event, reaches the client.

Only the answer's own fields count: the task's `id` and `contextId`, and the `taskId` and `contextId` of a message or stream event. IDs inside the history, parts, artifacts or metadata, which a client could have written, never count.

### Calls that name another team's task

With [organization admins](/docs/features/organization-admins/) on, a call that names a task or context of another team answers `404` with JSON-RPC error `-32001 Task not found`, the same answer as an unknown task, and never reaches the agent. This covers:

- `tasks/get`, `tasks/cancel`, `tasks/resubscribe`;
- `GetTask`, `CancelTask`, `SubscribeToTask`;
- a message whose `taskId`, `contextId` or `referenceTaskIds` names another team's.

A task ID the gateway never handed to the team answers the same way. A `contextId` the client names first becomes its team's. Single-tenant mode forwards every call as before.

`ListTasks` returns only the team's tasks and leaves out `totalSize`, which would count every team's. A page can therefore hold fewer tasks than asked, and an answer the gateway cannot read (a stream, or one over 16 MiB) answers `502` instead.

IDs are read in the JSON names and the protobuf names (`taskId` and `task_id`, `params.message` and `params.request`). Params that repeat a member or spell one of these names another way (another case, or a Unicode character that folds to it) answer `-32600 Invalid Request`, since the agent might read them differently.

A record unused for 90 days is removed; the task then answers like an unknown one.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/agents` | Lists the declared agents (`Agent`: the YAML names `id`, `name`, `description`, `protocol`, `url`, `card_url`, `auth_header`, `secret_env`, `teams`, `disabled`, with URLs stripped of credentials and query strings) and whether the credential is set |
| `POST /api/v1/admin/agents/{agent_id}/test` | Reads the agent's card now, with its credential and without the cache, to check the connection |

### Editing an agent whose URL has a hidden part

The list never returns the query string or fragment of an agent's `url` and `card_url` (a query string may hold a secret); `url_redacted` is `true` when something was left out. An edit saves the URL as the list showed it, and the gateway then keeps the stored URL, hidden part included. A URL you change replaces the stored one whole. To remove the hidden part on purpose, tick **Remove the hidden part** in the console's edit form, or send `"replace_hidden_url": true` beside `version` and `agent`.

## See also

- [AG-UI agents](/docs/features/ag-ui-agents/): agents that stream to a user interface.
- [MCP and agents](/docs/features/feature-mcp-agents/): overview.
- [MCP tools](/docs/features/mcp-execution/).
- Interactive reference at `/docs/swagger/`, tag **Agents**.
