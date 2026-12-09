---
title: "Request ceilings"
description: "Request ceilings limit what one request may ask for, per organization, team, key and end user: the output tokens, the reasoning effort, and the model a reque..."
---

Request ceilings limit what one request may ask for, per organization, team, key and end user: the output tokens, the reasoning effort, and the model a request gets when it names none. Flag: [`request_ceilings`](#request_ceilings-flag) (off by default).

- Use them to stop one request from running up the bill (a client that asks for 128,000 output tokens, or `xhigh` reasoning) without changing the application.
- Use the default model so a client can leave `model` out and still be routed and checked like any other request.
- They complement the [request parameter policy](/docs/features/request-parameter-policy/), which shapes the parameters per **target**; ceilings follow the **caller**.

[Access control](/docs/features/access-control/) · [Organizations](/docs/features/organizations/) · [Rate limits](/docs/features/rate-limits/) · [Request parameter policy](/docs/features/request-parameter-policy/)

## The three ceilings

| Ceiling | What it does | Never |
| --- | --- | --- |
| `max_output_tokens` | A larger output limit is lowered to it; a request without one gets it, but never above the model's own maximum when `quotas.rates[].max_output_tokens` of the target names it | Raises a limit the client set lower |
| `reasoning_effort` | A higher effort is lowered to it, and so is each provider's own thinking control (below) | Turns reasoning on: a request that asks for none gets none |
| `default_model` | Fills `model` in a Chat Completions, Responses or Messages request that leaves it out (or sends `""`), and in a Realtime session or client secret that names none; the alias is then resolved, access-checked, rate-limited and budgeted like one the client named | Replaces a model the client named |

Effort words, lowest first: `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`.

## Inheritance: the tightest wins

A request collects the ceilings of its organization, its team, its key and, when it declares one, its end user. For each ceiling:

- **output tokens:** the smallest value set at any level;
- **reasoning effort:** the lowest word set at any level;
- **default model:** the most specific one set (end user, then key, then team, then organization).

So a child never loosens its parent. A team set to 20,000 output tokens inside an organization set to 8,000 gets 8,000; a key set to `high` in a team set to `low` gets `low`. A looser child value is accepted (it may become the tightest when the parent changes) and the console shows the effective result.

The end user is the value of `X-Gateway-End-User`, or the request's `user` field, with `end_user_tracking` on. It is declared by the client, so an end-user ceiling only narrows what that end user's requests get: put hard limits on the key, the team or the organization.

## Turn it on

### `request_ceilings` flag

| Field | Value |
| --- | --- |
| What it does | Applies the request ceilings of organizations, teams, keys and end users to every request, and enables their console and API |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Each chat, Responses, Messages and generateContent request, and every attempt of it (fallbacks included), and each Realtime session event by event, is capped as described here. Native passthrough, which the gateway cannot cap, is refused for a caller with an output or effort ceiling. With a database, the stored ceilings are read once per 30 seconds per replica (at once on the replica that saved one); if they cannot be read and none was read yet, requests answer `503 request_ceilings_unavailable` rather than run uncapped |
| When off | No ceiling applies and the routes answer `404`; `request_ceilings` in the YAML is still validated when the configuration loads |
| Requires | Nothing else; operator control. Stored ceilings (console and API) need PostgreSQL; without it the YAML list applies alone |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_ceilings` when `feature_management` is on; applies to the next request |

```yaml
features:
  request_ceilings: true          # default false (operator control)
request_ceilings:                 # up to 10,000 entries; each names one subject
  - organization: acme
    max_output_tokens: 8000
  - team: support
    reasoning_effort: low
    default_model: chat-default
  - key: ci-runner
    max_output_tokens: 2000
  - team: support                 # one end user of a team: end_user with team
    end_user: alice@example.com
    max_output_tokens: 500
```

| Field | Default | Allowed | Meaning |
| --- | --- | --- | --- |
| `organization`, `team`, `key` | — | an ID (a lowercase letter, then up to 63 lowercase letters, digits, `_` or `-`) | The subject; exactly one of the three, or `end_user` with `team` |
| `end_user` | — | 1–128 printable characters | One end user of `team` |
| `max_output_tokens` | not set | `1`–`10000000` | The output cap |
| `reasoning_effort` | not set | the effort words above | The effort ceiling |
| `default_model` | not set | a model alias of this configuration | The default model |

Each entry sets at least one of the three ceilings; a subject appears once. The configuration is refused when it loads otherwise.

## Set them in the console and the API

In the console, the row menu of **Organizations**, **Teams** and **Virtual keys** has **Request ceilings**: the subject's own ceilings, where they come from (console, YAML or none), and the effective result with the levels it comes from. Saving replaces the YAML entry of that subject; **Remove console ceilings** returns it to the YAML.

| Subject | Route (`GET`, `PUT`, `DELETE`) | Read | Write |
| --- | --- | --- | --- |
| Organization | `/api/v1/admin/organizations/{id}/request-ceiling` | `organizations:read`; an organization admin reads its own | `organizations:manage`, global administrators only |
| Team | `/api/v1/admin/teams/{id}/request-ceiling` | `teams:read`, scoped to the session's teams | `teams:manage`: global administrators and the organization admin of the team's organization |
| Key | `/api/v1/admin/keys/{id}/request-ceiling` | `keys:read`, scoped | `keys:manage`, administering the key's team |
| End user | `/api/v1/admin/teams/{id}/end-users/{user}/request-ceiling` | `keys:read`, scoped | `keys:manage`, administering the team |

```bash
curl -X PUT https://gateway.example.com/api/v1/admin/teams/support/request-ceiling \
  -H "Cookie: $SESSION" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -d '{"version":0,"max_output_tokens":4000,"reasoning_effort":"low"}'
```

- `version` is the stored version, `0` when none is stored; a stale one answers `409 version_conflict`. `DELETE` takes it as `?version=`.
- A subject outside the session (another organization's team or key) answers `404`, like one that does not exist. Every write is audited (`request_ceiling.upsert`, `request_ceiling.delete`).
- End users are set through the API and the YAML; the console edits organizations, teams and keys.

## What each request gets

The response carries `X-Gateway-Request-Ceiling` (for example `max_output_tokens=4000, reasoning_effort=low`) when a ceiling changed the request, and `X-Gateway-Default-Model` when the default model filled it.

| Request | Output cap | Effort ceiling |
| --- | --- | --- |
| Chat Completions (any provider) | `max_tokens` and `max_completion_tokens` lowered; `max_completion_tokens` set when neither is sent | `reasoning_effort` (word or `{effort}`); OpenRouter `reasoning.effort` and `reasoning.max_tokens`; `thinking.budget_tokens` (Claude) and `thinking.token_budget` (Cohere); Gemini `thinking_config` (`thinking_budget`, `thinking_level`); `enable_thinking` and `chat_template_kwargs.enable_thinking` turned off by `none`; all of these also inside `extra_body` |
| Translated to Claude, Gemini, Cohere or Bedrock | the same limit, through the translation | the lowered `reasoning_effort` becomes the provider's thinking setting; `none` and `minimal` send no thinking |
| Native Messages | `max_tokens` lowered | `thinking.budget_tokens` capped; an adaptive `output_config.effort` lowered; below `low`, thinking is `disabled` |
| Native Responses | `max_output_tokens` lowered, or set | `reasoning.effort` lowered |
| Native Gemini generateContent | `generationConfig.maxOutputTokens` lowered, or set | `thinkingConfig.thinkingBudget` capped (a dynamic `-1` too; `none` sets `0`) and `thinkingLevel` lowered |

A thinking token budget is capped at the budget the gateway itself uses for that effort: Claude and Gemini 1,024 (`minimal`, `low`), 2,048 (`medium`), 4,096 (`high`); Cohere 1,024, 4,096, 16,384. `xhigh` and `max` cap effort words only, not budgets.

**Every attempt.** The ceiling is applied to the client's request at admission (so the budget reservation, guardrails and caches see the capped request) and again to each attempt's body after the target's own [request parameter policy](/docs/features/request-parameter-policy/): a `request_overrides` entry, a fallback to another target or a retry cannot raise it. A limit the ceiling added is lowered to the target model's own maximum on each attempt.

A limit the gateway cannot read under a ceiling (a string, a fraction) is refused with `400` before any provider call.

## Batches, Realtime and passthrough

| Route | What happens | Why |
| --- | --- | --- |
| Batches (`/v1/batches`, `/v1/messages/batches`) | Each line is capped like a request of the batch's key, also when the batch runs at the provider (`provider_batches`): the line's body is built per attempt | Lines run through the same pipeline as a single request |
| Realtime (`/v1/realtime`) | Capped inside the session: the session the provider opens, every client `session.update` and every `response.create` (its per-response override too) get `max_output_tokens` / `max_response_output_tokens` (`"inf"` included) and `reasoning.effort` lowered to the ceiling; a session without a model takes the default model. Details in [Realtime](/docs/features/realtime/#request-ceilings-in-a-session) | The gateway reads each event of the session, so it can lower them like a request body |
| Native passthrough | Refused with `422 request_ceiling_unsupported` for a caller with an output or effort ceiling; a default model alone does not refuse it | Passthrough forwards the client's bytes unchanged by contract |

## Common failures

- **`503 request_ceilings_unavailable`**: the database did not answer and this replica has not read the stored ceilings yet. Retry; check the database.
- **`422 request_ceiling_unsupported`**: the caller uses native passthrough under an output or effort ceiling. Use a capped endpoint, or remove the ceiling for that key.
- **`422 request_ceiling_unsupported` with a tool named**: the request carries a tool that calls its own model. The advisor's `max_tokens` follows the output ceiling, but it cannot go below 1,024 tokens and has no effort control; an `image_generation` tool cannot be capped. See [tools that name a model](/docs/features/capabilities/#tools-that-name-a-model).
- **`422` from the Claude translation, "max_tokens must exceed the thinking budget"**: the output cap is below the thinking budget of the effort the client asked for. Lower the effort ceiling too, or raise the cap.
- **`403` with a default model**: the subject's default model is not allowed for the key; it is checked like a named model.
