---
title: "Request rate limits"
description: "Rate policies cap the requests a key sends: every request of a key counts, whatever the route, unless this page lists it as exempt. They do not count tokens,..."
---

Rate policies cap the requests a key sends: every request of a key counts, whatever the route, unless this page lists it as [exempt](#which-requests-count). They do not count tokens, estimate cost or grant access to a model. [Budgets and TPM](/docs/features/budgets-and-tpm/) cover those separate limits; [access control](/docs/features/access-control/) still applies before model admission.

- The gateway uses shared PostgreSQL counters and the database clock, so replicas share a policy's ceiling.
- A rejected admission consumes no slot in its own transaction; it does not refund an earlier, separate admission phase.
- Concurrency policies remain process-local and are labeled separately in the console.

## Defaults and profiles

No policy means no request ceiling from this subsystem. Every flag below defaults to `false` when omitted; staging a policy does not activate its flag or grant identity/model permission.

The model-scope flags `model_rate_limits` and `key_model_rate_limits` are independent: enabling key×model limits does not require a global model policy. Flags are operator controls; tenant entitlements never turn off an operator's active ceiling. Vendor classification can additionally restrict configuration writes without stopping established inference on license expiry.

### Rate limit flags

#### `rate_limits` flag

| Field | Value |
| --- | --- |
| What it does | Shared per-key, per-team (and, with the flags below, per-end-user and per-organization) inference RPM ceilings |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `rpm` policies count admitted requests in shared PostgreSQL counters on the database clock; a full bucket answers `429 rate_limit_exceeded` with `Retry-After` ([the 429 answer](#the-429-answer)) |
| When off | No `rpm` ceiling is applied; declared policies are kept. `GET /api/v1/admin/rate-policies/status` answers `404 feature_disabled` "Rate limits are disabled" unless `concurrency_limits` is on |
| Requires | PostgreSQL; without it startup fails with `PostgreSQL is required: set ... (storage.database_url_env), or ..._FILE with secret_files, to the database URL` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/rate_limits` when `feature_management` is on |

```yaml
features:
  rate_limits: true
```

#### `model_rate_limits` flag

| Field | Value |
| --- | --- |
| What it does | Shared request ceilings on one canonical public model alias (`subject: model`), in fixed database-clock windows |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Matching `model` policies admit requests after authorized canonical resolution ([what consumes a slot](#what-consumes-a-slot)) |
| When off | `model` policies are kept but staged: they neither admit nor count requests |
| Requires | `rate_limits`, else startup fails with `model_rate_limits requires rate_limits` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_rate_limits` when `feature_management` is on |

```yaml
features:
  rate_limits: true
  model_rate_limits: true
```

#### `key_model_rate_limits` flag

| Field | Value |
| --- | --- |
| What it does | Shared request ceilings on one key calling one canonical alias (`subject: key_model`) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Matching `key_model` policies admit requests in the same group as `model` policies ([a key×model policy](#a-keymodel-policy)) |
| When off | `key_model` policies are kept but staged: they neither admit nor count requests |
| Requires | `rate_limits`, else startup fails with `key_model_rate_limits requires rate_limits` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/key_model_rate_limits` when `feature_management` is on |

```yaml
features:
  rate_limits: true
  key_model_rate_limits: true
```

#### `long_window_rate_limits` flag

| Field | Value |
| --- | --- |
| What it does | Hourly (`1h`) and UTC-day (`1d`) windows for `model` and `key_model` policies |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A `model` or `key_model` policy with `window: 1h` or `window: 1d` counts in that window ([when buckets reset](#when-buckets-reset)) |
| When off | Only `1m` model policies apply; a `1h` or `1d` policy is kept but neither admits nor counts |
| Requires | `rate_limits` (else startup fails with `long_window_rate_limits requires rate_limits`), plus `model_rate_limits` or `key_model_rate_limits` for the policy's profile |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/long_window_rate_limits` when `feature_management` is on |

```yaml
features:
  rate_limits: true
  model_rate_limits: true
  long_window_rate_limits: true
```

#### `rate_limit_observe_mode` flag

| Field | Value |
| --- | --- |
| What it does | Lets a policy with `mode: observe` count requests like an enforced one without ever refusing ([observe-only policies](#observe-only-policies)) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A request past an observed limit is admitted and reported as would-limit |
| When off | A configuration with `mode: observe` is refused: `rate policy "<id>": mode observe requires the rate_limit_observe_mode feature` |
| Requires | `rate_limits`, whose counters the observed policy uses |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/rate_limit_observe_mode` when `feature_management` is on |

```yaml
features:
  rate_limits: true
  rate_limit_observe_mode: true
```

#### `end_user_rate_limits` flag

| Field | Value |
| --- | --- |
| What it does | Requests per minute for each end user declared in `X-Gateway-End-User`, per team (`subject: end_user`, `subject_id` = the team) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each end user of the team gets the policy's `rpm`; a request without the header is not counted per end user ([access control](/docs/features/access-control/#request-limits-rpm)) |
| When off | An enabled `end_user` policy is refused at startup: `rate policy "<id>" with subject end_user requires end_user_rate_limits and end_user_tracking` |
| Requires | `rate_limits` and `end_user_tracking`, else startup fails with `end_user_rate_limits requires rate_limits and end_user_tracking` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/end_user_rate_limits` when `feature_management` is on |

```yaml
features:
  rate_limits: true
  usage_analytics: true
  end_user_tracking: true
  end_user_rate_limits: true
```

#### `rate_policy_management` flag

| Field | Value |
| --- | --- |
| What it does | The versioned rate policy editor: the API writers and the **Rate policies** console screen ([write a policy](#write-a-policy)) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | An authorized administrator creates, edits and removes PostgreSQL overrides of the YAML policies with `PUT /api/v1/admin/rate-policies/{id}` |
| When off | The writers answer `404 feature_disabled` "Rate policy management is disabled"; YAML policies keep applying |
| Requires | `ui` (else `control plane editing requires ui`), `identity_management` and `team_management` (else `rate_policy_management requires identity_management and team_management`), and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/rate_policy_management` when `feature_management` is on |

```yaml
features:
  rate_limits: true
  rate_policy_management: true
```

The process-local concurrency cap has its own flag: [`concurrency_limits`](/docs/features/access-control/#concurrency_limits-flag).

### Policy profiles

| Profile | Required scope fields | Limit | Window |
| --- | --- | --- | --- |
| `tenant` (`organizations`) | Organization ID | `rpm`, one counter for every key of the organization's teams, and optionally `max_concurrent`, one [concurrency ceiling](/docs/features/access-control/#concurrent-requests-per-key-team-and-organization) for all of them | Fixed UTC minute |
| Legacy `key`, `team`, `end_user` | Existing `subject_id` | `rpm` 0–1,000,000; zero requires an applicable nonzero concurrency cap | Fixed UTC minute, unchanged |
| `model` | `subject_id`: canonical exact alias | `requests_per_window` 1–1,000,000 | `1m` default, `1h` or `1d` |
| `key_model` | `subject_id`: key ID; `model_id`: canonical exact alias | `requests_per_window` 1–1,000,000 | `1m` default, `1h` or `1d` |

Rules for these profiles:

- A new model policy has effective RPM and concurrency equal to zero; positive legacy limits cannot be combined with it. Raw zero remains an unset value for existing Go serialization.
- `model_id` is reserved for the compound profile.
- The creation preset shown in the console is not a default ceiling: no policy is created automatically.
- Disabled policies do not admit or charge requests.

Rules for model references:

- A model reference must identify a current canonical exact alias.
- An `alias_of` request resolves to that canonical model, so a transparent alias does not provide another counter.
- Wildcard patterns/dynamic wildcard aliases are outside this profile.
- A key policy applies an additional restriction; it does not authorize the key to use the model.

## What consumes a slot

The two admission groups have explicit ordering:

1. **Key, team, organization and end-user RPM** runs during caller admission, on every route that counts ([below](#which-requests-count)), before parsing the requested model. Process-local concurrency caps are checked just before it, so a request refused for concurrency spends no minute slot.
2. **New matching model/key×model policies** run after authorized canonical resolution, before model work. All matching policies and windows in this group admit atomically; one refusal rolls back every increment in that group.

### Which requests count

Every request a key makes takes one slot in the group 1 counters (key, team, organization and end user) and one slot of each [concurrency cap](/docs/features/access-control/#concurrent-requests-per-key-team-and-organization) that applies to the key. The route does not matter:

| Routes | Counted |
| --- | --- |
| Inference: chat, Messages, Responses, embeddings, images, audio, video, rerank, OCR, moderations, Gemini-native, passthrough, realtime, token counting | Yes |
| Stored responses, conversations, containers, fine-tuning jobs, video jobs, voices | Yes |
| Agents: `POST /a2a/{agent_id}`, the agent card, `POST /ag-ui/{agent_id}`, `GET /v1/agents` | Yes |
| MCP: tool lists and calls (`/v1/mcp/servers/{id}/tools`, `/tools/call`), the MCP endpoint (`/v1/mcp`, `/v1/mcp/servers/{id}/mcp`), code mode, tool search | Yes |
| Files, batches and message batches, vector stores and their files | Yes |
| Prompts, the skill marketplace, asset discovery | Yes |
| Traces, evaluations, evaluators, review queues, comments, datasets, runs, scores, session close | Yes |
| `GET /v1/models`, `GET /v1/models/{id}`, `GET /v1/model/info` | No: SDKs and coding agents list models when they start, and counting the list would spend the key's minute before its first request |
| `GET /v1/mcp/servers` | No: the same kind of list, read from configuration when an MCP client starts |
| `GET /metrics` | No: a scraper's key is the operator's own traffic |
| A2A `tasks/cancel` and `CancelTask`; MCP `notifications/cancelled`, `DELETE` and `GET` on the MCP endpoint; `POST /v1/responses/{id}/cancel` and `POST /v1/interactions/{id}/cancel` (also under `/v1beta`) | In RPM only. They take no concurrency slot: a message that stops the key's own work is never refused by the slot that work holds, and the `GET` always answers `405` and does no work |

The A2A and MCP endpoints read the message first (at most 4 MiB and 72 KiB) to know whether it is a cancellation, then count it. On every route, a request refused for concurrency spends no minute slot.

Three rules keep the count at one per client request:

- **A request is counted once.** A tool call through the MCP endpoint, and each step of a code-mode program, is admitted again inside the request that carries it and is not counted again.
- **Calls made inside your request are part of it.** The embeddings and OCR calls a vector store request makes with your key, the embeddings call of a tool search or of a semantic cache lookup, an auto-route model's embeddings and complexity classifier, and the summary a context overflow policy asks for take no second concurrency slot and no second RPM slot. Their tokens, budget and per-model request limits still apply.
- **A fallback attempt is the exception.** It is a second request to a provider and counts in RPM at its destination, as it always has. It takes no second concurrency slot.
- **The gateway's own calls are not yours.** The moderation guardrail's check, a shadow copy and the staging and replay passes of a provider batch line are not counted in RPM, nor are the calls made inside them with the same key.

Token counting counts as a request and reserves no tokens or budget. The anonymous catalogs (`/hub`, `/registry`), the console and the admin API authenticate no key, so no key limit applies to them. The model policies of group 2 apply only where a request names a model.

:::caution[Upgrading]
Before this release only inference routes counted. A key with an `rpm` or `max_concurrent` policy that also calls agents, MCP tools, files, vector stores, batches, prompts or the evaluation APIs now spends its limits on those calls too. Review the limits of such keys before you upgrade: see the [upgrade note](#upgrade-every-request-counts).
:::

### Upgrade: every request counts

1. List the rate policies in force: **Rate policies** in the console, or `GET /api/v1/admin/rate-policies/status`.
2. For each key or team with a policy, check what else it calls besides inference. An agent client that calls `/a2a/` or MCP tools in a loop is the common case; an application that uploads traces (`POST /v1/traces`) or scores with the key it uses for inference is another.
3. Raise `rpm` and `max_concurrent` by the traffic those calls add, or leave them and let the limit hold the whole key. Nothing else needs to change: no flag, no new field.
4. Watch `429` answers by route after the upgrade. A long agent stream now holds a concurrency slot until it ends.

A key with no rate policy is unaffected.

:::note[The two groups are not one transaction]
A later model refusal can consume a prior legacy RPM slot. This is not an all-or-nothing transaction across the two groups. Use a model policy when the ceiling is specifically about admitted requests to that alias.
:::

### A control request leaves a usage row

A request that counts in a key's limits leaves one usage row, with `usage_analytics` on, so the [usage reads](/docs/features/request-events/) and the request log show it beside the inference calls. Before this release only the inference routes did; files, batches, vector stores, prompts, evaluation and review APIs, scores, traces, the skill feed, the agent list and agent cards, and MCP ingress counted in the limits and left no row.

| Scope | Operation of the row |
| --- | --- |
| `batches:write` | `files` on `/v1/files`, `batches` on the batch routes |
| `prompts:read`, `prompts:render` | `prompts` |
| `evals:read`, `evals:write` | `evals` |
| `evaluations:read` | `evaluations` |
| `evaluators:read`, `evaluators:write` | `evaluators` |
| `reviews:read`, `reviews:write` | `reviews` |
| `scores:write` | `scores` |
| `traces:read`, `traces:write` | `traces` |
| `skills:install` | `skills` |
| `agents:invoke` | `agents` (an agent call names its protocol, `a2a` or `ag_ui`) |
| `mcp:execute` | `mcp` (a tool call or listing names `mcp_tools_call` or `mcp_tools_list`; a listing or read of [app resources](/docs/features/mcp-ingress/#mcp-apps) names `mcp_resources_list` or `mcp_resources_read`) |
| `vector_store:read`, `vector_store:write` | `vector_stores`, as before |

The row carries the key, team and organization like any other, no model and no provider, and zero tokens measured (not "unknown"). It has no valuation: a control request is neither a known nor an unknown cost, so no screen shows a cost of zero for it. A handler that names its own operation keeps it.

An exempt scope (the model list, the MCP server list, the metrics scrape) leaves no row. A request is recorded once however many times it is admitted, and the calls the gateway makes inside a counted request (an embedding for a vector search, a summary) keep the rows they already wrote.

**Upgrade.** Request counts in the usage reads, analytics and the request log rise by the control requests; a dashboard that counts requests by operation shows the new operations. Their tokens and cost stay zero and unvalued.

### What counts as a model admission

| Case | Model admission |
| --- | --- |
| Cache hit | Counts |
| Retries and provider-target fallback within the admitted alias | No additional admission |
| Semantic fallback to another alias | Its own canonical admission |
| Actual internal inference | Its own canonical admission |
| Auto-routing | The public router alias before classification, and the selected destination before that destination does work; the same canonical alias is counted once per request |

A selected-destination refusal can occur after classifier work, so its cost is not promised to be zero.

The existing moderation guardrail exception applies to both rate groups, avoiding a rate refusal that would bypass the guardrail.

### By route

- **Chat, translated/native JSON and multipart inference, native Gemini and token-count operations** use their authorized canonical ingress.
- **Realtime** checks the new group per generated response; it does not add a model slot merely for upgrading the WebSocket or issuing a client secret. The legacy RPM check on the handshake and on each response also applies.
- **Resource-only file/container/conversation/fine-tuning lifecycle operations and video polling/deletion** keep their existing legacy checks; the gateway does not infer a requested model from an account resource.

## Declarative configuration

This fragment assumes that `chat-default` is an existing canonical alias in the same complete configuration. Replace it with your actual alias. The global policies below apply simultaneously; either refusal rolls back the new group's increments.

```yaml
features:
  rate_limits: true
  model_rate_limits: true
  key_model_rate_limits: false
  long_window_rate_limits: true

rate_policies:
  - id: chat-minute
    subject: model
    subject_id: chat-default
    requests_per_window: 60
    window: 1m
    disabled: false

  - id: chat-hour
    subject: model
    subject_id: chat-default
    requests_per_window: 600
    window: 1h
    disabled: false
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `rate_policies[].id` | required | Unique; a lowercase letter then 1–63 of `a-z`, `0-9`, `_`, `-` | Identifies the policy in the console, the API and the `429` answer |
| `rate_policies[].subject` | required | `key`, `team`, `end_user`, `tenant`, `model` or `key_model` (table above) | What the ceiling counts |
| `rate_policies[].subject_id` | required | Nonempty, no whitespace; at most 128 characters for the legacy, `tenant` and `key_model` profiles | The ID of that subject: key, team, organization or canonical alias |
| `rate_policies[].model_id` | empty | A canonical exact alias; `key_model` only | The alias the key is limited on |
| `rate_policies[].rpm` | `0` (unset) | 0–1,000,000; legacy and `tenant` profiles only | Requests per fixed UTC minute; `0` needs a `max_concurrent` cap |
| `rate_policies[].max_concurrent` | `0` (no cap) | 0–100,000; `key`, `team` and `tenant` | Requests in flight per replica, with [`concurrency_limits`](/docs/features/access-control/#concurrent-requests-per-key-team-and-organization) |
| `rate_policies[].requests_per_window` | none | 1–1,000,000; `model` and `key_model` only | Requests per window |
| `rate_policies[].window` | `1m` | `1m`, `1h` or `1d`; `model` and `key_model` only | Window length; the longer windows need `long_window_rate_limits` |
| `rate_policies[].disabled` | `false` | `true` or `false` | `true` keeps the policy without admitting or charging requests through it |
| `rate_policies[].mode` | `enforce` | `enforce` or `observe` | `observe` counts and reports without refusing ([below](#observe-only-policies)); needs `rate_limit_observe_mode`; not with `max_concurrent` |

A policy that breaks these bounds stops startup with `invalid or duplicate rate policy "<id>"`, `invalid rate policy "<id>"`, `invalid model request rate policy "<id>"`, `rate policy "<id>" needs rpm or max_concurrent` or `rate policy "<id>": max_concurrent applies to key and team subjects only`. A `tenant` policy without `organizations` fails with `rate policy "<id>" with subject tenant requires organizations`.

### A key×model policy

1. Select an existing declared or active managed key ID.
2. Set `subject: key_model` and keep the key ID in `subject_id`.
3. Put the canonical alias in `model_id`.
4. Enable `key_model_rate_limits`.

Never use a cleartext API key as `subject_id`.

### YAML base and console overrides

YAML is the base. The authorized versioned API and **Rate policies** console can create/update a validated PostgreSQL override; removing an override explicitly restores its declared YAML base when one exists. This does not revoke a key, change model access or migrate counter history to another identity.

:::caution[An edit can start a new bucket]
A changed policy scope/window/limit has a distinct counter identity; editing it can start a new bucket. Review limit changes as operational changes, rather than treating them as a harmless rename.
:::

## Observe-only policies

Try a limit before enforcing it. With the operator flag `rate_limit_observe_mode` (off by default; requires `rate_limits`), a policy with `mode: observe` takes its slot in the same shared counter as an enforced one, but never refuses: a request past the limit is admitted, and counted as one the policy *would have limited*.

Watch it for a few days, then set `mode: enforce` (or remove the line): the counter and its history stay the same, because the mode is not part of the counter's identity.

```yaml
features:
  rate_limits: true
  model_rate_limits: true
  rate_limit_observe_mode: true

rate_policies:
  - id: chat-hour-trial
    subject: model
    subject_id: chat-default
    requests_per_window: 600
    window: 1h
    mode: observe
```

Where the would-limit requests are reported:

| Where | What |
| --- | --- |
| `GET /api/v1/admin/rate-policies/status?status_version=2` and **Rate policies** | `mode: "observe"`, `would_limit` (this window) and `would_limit_15m` (the windows that started in the last 15 minutes; the current window alone for a `1h` or `1d` policy); `used` can exceed the limit |
| `/metrics` and OTLP | `gateway_rate_limit_would_limit_total{policy}` |
| Logs | A `rate_limit_would_limit` line per policy at most once a minute on each replica, with `policy_id`, `subject`, `window`, `would_limit` (the requests past the limit since the previous line) and the IDs of the request that wrote it |
| The request span | `rate_limit_would_limit`: the observed policies the request went past |
| [Alert channels](/docs/features/alerting/#events) | The `rate_limit_would_limit` event, at most once per policy every 15 minutes, with the subject, the limit and the window (never an end user); a replica offers it once per policy and bucket, so a policy far below real traffic costs no write per request |

- **What it applies to:** request counts (`rpm`, `requests_per_window`) of every profile. A concurrency cap (`max_concurrent`) is always enforced; a policy that has one cannot observe (`422`).
- **Mixed groups:** an enforced policy in the same admission group still refuses; a refused request counts for no policy of its group, observed ones included. The key, team and end-user group is admitted before the model group ([what consumes a slot](#what-consumes-a-slot)): a request past an observed key or team policy and then refused by an enforced model policy has taken its slot and is reported as would-limit by the first group.
- **Without the flag** a configuration with `mode: observe` is refused, so turning the flag off cannot silently start enforcing an observed policy: set the policies to `enforce` or remove them first.
- **Old replicas** do not read `mode` and would enforce the policy: roll every replica to this release before writing `mode: observe`.

## API and console

### Set requests per minute when creating a key

In **Virtual keys → Create key → Limits**, fill in **Requests per minute** for a key-wide cap from 1 to 1,000,000 per UTC minute. Leave it blank to skip the cap. The field requires `rate_limits`, `rate_policy_management` and permission to read configuration and manage rate policies. The key's Overview shows current rate limits to readers with access.

The API uses two writes. After `POST /api/v1/admin/keys`, take `key.id` from the response and retain the one-time secret. Read the current control `version` from `GET /api/v1/admin/config`, then use a session-authenticated, CSRF-protected `PUT /api/v1/admin/rate-policies/key-minute`. Send `{"version":0,"policy":{"id":"key-minute","subject":"key","subject_id":"batch-key","rpm":60}}` with the returned key ID, current version and a unique policy ID. Retry the policy write after checking the current version and policy if the key already exists.

YAML declares the same cap under `rate_policies`, with `features.rate_limits: true` and the ID of an existing key.

```yaml
rate_policies:
  - id: key-minute
    subject: key
    subject_id: batch-key
    rpm: 60
```

### Write a policy

Use the current version from `GET /api/v1/admin/config` when calling `PUT /api/v1/admin/rate-policies/{id}`. The request contains `version` and the typed `policy` (with `mode` for an [observe-only policy](#observe-only-policies)). Session authentication, CSRF, role permissions, current subject/model authority and feature-aware licensing are checked server-side.

A stale version returns 409. Reload and review the change before saving again; the console does not silently adopt a newer version for an old draft.

The following complete example requires `curl`, `jq`, a current console cookie jar/CSRF token and an existing canonical alias. It creates a model-hour override; it does not enable flags automatically.

```sh
BASE_URL="${BASE_URL:-http://localhost:8080}"
: "${COOKIE_JAR:?Set the path to your authenticated console cookie jar}"
: "${CSRF_TOKEN:?Set the CSRF token from that console session}"
: "${MODEL_ID:?Set an existing canonical exact alias}"
POLICY_ID='model-hour'
VERSION=$(curl --fail-with-body -sS --cookie "$COOKIE_JAR" \
  "$BASE_URL/api/v1/admin/config" | jq -er '.version')
jq -n --arg id "$POLICY_ID" --arg model "$MODEL_ID" \
  --argjson version "$VERSION" \
  '{version:$version,policy:{id:$id,subject:"model",subject_id:$model,
    requests_per_window:600,window:"1h",disabled:false}}' |
  curl --fail-with-body -sS --cookie "$COOKIE_JAR" \
    -X PUT "$BASE_URL/api/v1/admin/rate-policies/$POLICY_ID" \
    -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' \
    --data-binary @-
curl --fail-with-body -sS --cookie "$COOKIE_JAR" \
  "$BASE_URL/api/v1/admin/rate-policies/status?status_version=2"
```

### Read the status

`GET /api/v1/admin/rate-policies/status?status_version=2` is the supported mixed-window status contract.

- It identifies the configuration version and each row's scope, unit, limit, start and reset.
- `observed_at` is the database observation time; it is null when shared rate limits are off, without affecting optional process-local concurrency reporting.
- Dynamic per-end-user counters remain excluded instead of being shown as misleading aggregate headroom.
- The console validates that identity against its current configuration before showing usage/remaining.
- Missing, stale, denied or failed observations are unavailable, not zero.

The default V1 response is the minute/concurrency view with identity details; it is not a complete model-window report.

### Form metadata

Parameter metadata V14 defines the new form's typed bounds/defaults and distinguishes a creation preset from an operational default. A missing/malformed descriptor or write-capability projection makes the new controls unavailable; it never grants permission. Existing legacy controls retain their established contract.

The [Swagger contract](/docs/api/) describes request/response fields and the same-origin endpoint explorer provides runnable examples.

## Failure, reset and operations

### The 429 answer

A full matching bucket returns `429 rate_limit_exceeded` with `Retry-After` derived from its fixed UTC reset; the gateway does not sleep or invoke a provider to satisfy admission. The answer names the policy that refused, so the caller knows which ceiling it hit and when to come back:

```json
{"error": {"code": "rate_limit_exceeded", "message": "Request limit exceeded: policy chat-minute allows 60 requests per minute; it resets at 2026-11-26T15:04:00Z"}}
```

The message gives the policy `id`, its limit, its window (`per minute`, `per hour` or `per UTC day`) and the reset in UTC.

It is the same on every route a policy counts:

- chat, Responses, Messages, embeddings, Gemini, token counts and the other inference routes;
- passthrough;
- agent transcript uploads (which count in the key's requests-per-minute policies only);
- each Realtime response (the `error` event's `message`, with `retry_after`).

What the message names, and what it never carries:

- **Only the refusing policy is named**, and it is always one that matched the caller's own key, team, end user, organization or model.
- **No counter, no other subject.** The message never carries a counter, another subject's ID or the end-user value.
- **End-user policies** add `(per end user)`: the limit is each end user's, and the message does not say which end user.
- **Several policies full at once:** one of them is named. The key, team, end-user and organization policies are checked first, then the model policies.

Budget and token refusals name their policy the same way ([budgets and TPM](/docs/features/budgets-and-tpm/)).

Database/repository failure returns 503 when an applicable ceiling cannot be proven. No counter decision depends on an observer, browser clock, Collector or Grafana.

### When buckets reset

| Window | Resets at |
| --- | --- |
| Minute | The UTC minute |
| Hourly | The UTC hour |
| Daily | 00:00 UTC |

These are aligned windows, not rolling durations from the first request. Pruning preserves every active supported bucket. A restart or another replica does not provide extra slots; the database is authoritative.

### Correlating a denial

A model-policy denial records the already-authorized canonical model and the request/trace IDs, without inventing a provider attempt, reported tokens or spend. Use the returned `X-Request-Id` and `traceparent` to correlate the decision with the request explorer/OTLP journey. A counter observation and a provider execution receipt are different evidence.
