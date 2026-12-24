---
title: "Realtime"
description: "Real-time voice conversations (the OpenAI and Azure Realtime API) go through the gateway like any other model, over WebSocket at /v1/realtime."
---

Real-time voice conversations (the OpenAI and Azure Realtime API) go through the gateway like any other model, over WebSocket at `/v1/realtime`.

- The key is checked before the connection; it needs the `route:realtime` scope.
- The provider credential stays on the server.
- **Every response of the session is admitted, reserved, metered and settled on its own**, like an HTTP request.

## How to turn it on

### `realtime` flag

| Field | Value |
| --- | --- |
| What it does | Serves OpenAI Realtime over WebSocket at `/v1/realtime`: the key and alias are checked before the upgrade, then frames pass through to the target with the provider credential |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | sessions open for aliases with the `realtime` capability, under the checks and limits on this page |
| When off | `/v1/realtime` answers `404 feature_disabled` |
| Requires | nothing else; budgets and TPM inside a session need `budget_limits` or `tpm_limits` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/realtime` when `feature_management` is on |

```yaml
features:
  realtime: true
```

### The alias and the session settings

The alias declares the `realtime` capability; the `realtime` block is optional and the values below are its defaults. The bounds of each setting are under [Inspect the boot policy](#inspect-the-boot-policy).

```yaml
models:
  - id: voice
    capabilities: [realtime]
    targets: [{provider: azure, model: rt-mini}]   # on Azure, the deployment name
realtime:                       # optional; these are the defaults
  max_session: 30m              # 1m to 24h
  max_sessions_per_key: 100     # across every replica
  key_session_limits: {}        # per key ID, e.g. {key_voice_app: 500}
  default_max_output_tokens: 4096
```

Each session captures the loaded `realtime` settings when it connects.

- An administrative refresh or an unrelated API/console edit preserves all four settings, including the per-key limits and the default output reservation.
- YAML baseline edits require a rollout.
- The optional [runtime editor](#manage-policy-without-reconnecting-existing-sessions) creates a separate persisted override; it never replaces the settings of an already connected session.

## How to use it

```python
client = AsyncOpenAI(base_url="https://gateway.example/v1", api_key=gateway_key)
async with client.realtime.connect(model="voice") as conn:
    ...
```

## Before the upgrade

The gateway checks, in order, and refuses before the provider is called:

| Check | Refusal |
| --- | --- |
| Key, scope, RPM (the upgrade counts as one request) | `401`, `403`, `429 rate_limit_exceeded` |
| Alias, capability, OpenAI-compatible provider | `403`, `404`, `422` |
| An enforcing [guardrail](/docs/features/guardrails/#routes-and-fields-each-stage-reads) (`mask` or `block`, local or provider) covers the alias, one a key adds with `X-Gateway-Add-Guardrails` included | `400 guardrail_input_unsupported` (input stage) or `400 guardrail_output_unsupported` (output stage) |
| A slot of the instance's inference limit, held for the whole session | `503 overloaded` with `Retry-After` |
| Quota storage, when `budget_limits` or `tpm_limits` is on | `503 quota_unavailable` |
| A budget applies but the realtime model's approved rate has no audio prices | `422 quota_profile_unsupported` |
| The key's concurrent sessions, across replicas | `429 realtime_session_limit` with `Retry-After` |
| The session limit storage | `503 realtime_session_limit_unavailable` |

A key under a budget or TPM policy **gets a session**: the limits are applied to each response inside it, below.

**Guardrails do not run inside a session.** It carries audio and incremental events in both directions, which no guardrail reads, so a session on an alias an enforcing guardrail covers is refused rather than relayed unchecked. Monitors alone do not refuse it. To serve realtime on an alias, keep enforcing guardrails off it with their `models` list.

### What the client receives from the provider's handshake

When the provider refuses the upgrade (an invalid model, its own rate limit, an outage), the client gets the provider's status and body, with the same headers as any HTTP inference answer and no other:

- `Content-Type` of the body, and `X-Gateway-Provider`;
- the provider's `Retry-After` on 429 and 503;
- what [`server.response_headers`](/docs/features/response-headers/) turns on (the provider's rate-limit budget, the served model, the attempts).

When the provider accepts, the client gets the `101` with the handshake headers (`Upgrade`, `Connection`, `Sec-WebSocket-Accept`), the `realtime` subprotocol when the client offered it, and the same opt-in headers.

Every other header the provider sent stays inside the gateway in both cases: its cookies, its organization, project and request identifiers, its edge's headers. The client always gets the gateway's own `X-Request-Id`.

## Inside the session

The gateway reads both directions as WebSocket messages and forwards each one whole and unchanged, except the client events a [request ceiling](#request-ceilings-in-a-session) lowers. That lets it see the events it accounts for, drop a client event, and add its own events between two others. Compression (`permessage-deflate`) is never negotiated: the client's offer is not forwarded.

A close frame passes through as it came, in both directions. When the provider ends the session, the client receives the provider's own close code and reason (`1008` policy violation, an application code such as `4000`), not one the gateway made up; only when the provider drops the connection without a close frame does the client get `1011` "Provider closed the connection".

### Each response is admitted on its own

A response is admitted in the same order as an HTTP request: **RPM** (each response counts as one request), then the **budget/TPM reservation**, then the **durable receipt**.

- **Client `response.create`:** admitted before it is forwarded. When it is refused, the event is dropped, the client gets an `error` event, and the session stays open.
- **Response the provider starts by itself** (server VAD, or a request the gateway let through): admitted at `response.created`. When it is refused, the gateway sends `response.cancel` to the provider and an `error` event to the client. What the provider produced before the cancel is recorded in the usage, without a reservation.
- **One response at a time:** while a response is in flight, a second `response.create` is forwarded **without** a second reservation; the provider answers it with its own error. If the provider starts it anyway, it is admitted at `response.created`, so no response runs unmetered.
- **Refused by the provider:** when the provider answers a `response.create` with an `error` that names its `event_id`, the reservation is released. Set `event_id` on `response.create` for this; without it, the admission waits for the next response the provider starts.

The `error` event follows the provider's format:

```json
{"type": "error", "event_id": "evt_gw_…",
 "error": {"type": "invalid_request_error", "code": "budget_exceeded",
           "message": "Quota policy team-acme has no room for this response",
           "param": null, "event_id": "<your event_id>", "retry_after": 3600}}
```

| `code` | Meaning |
| --- | --- |
| `budget_exceeded`, `tpm_exceeded`, `tpd_exceeded` | A quota policy has no room; `retry_after` in seconds |
| `quota_request_exceeds_limit` | The response's reservation alone is larger than the whole limit of a quota policy on the caller's own key, team, user or end user, so no window admits it unless that limit is raised; no `retry_after`. Lower `max_output_tokens` (or `max_response_output_tokens`) in the session or the response. Over another subject's limit the response gets `budget_exceeded`, `tpm_exceeded` or `tpd_exceeded` with `retry_after` instead ([why](/docs/features/budgets-and-tpm/#over-the-whole-limit)) |
| `rate_limit_exceeded` | A [request rate policy](/docs/features/rate-limits/#failure-reset-and-operations) is full; `message` names it (ID, limit, window and UTC reset), `retry_after` in seconds |
| `quota_profile_unsupported` | The response cannot be reserved (input estimate above the profile limit, rate missing) |
| `quota_unavailable`, `rate_limit_unavailable`, `durable_usage_unavailable` | Storage failed; nothing was sent (`type: server_error`) |
| `session_closing` | The session is closing (ceiling or drain); no new response is admitted |
| `invalid_event` | Under a limit, a client event that is not valid JSON is dropped |
| `session_unmetered` | The session is being closed because it could no longer be metered or capped (below) |

### The reservation

| Part | Estimate |
| --- | --- |
| Input | The last response's `input_tokens` + `output_tokens` (the whole conversation is billed again on each response) + what was added since + 4096 for what the gateway does not see (default instructions, tools) |
| Audio added | Decoded bytes of `input_audio_buffer.append` (and audio in `conversation.item.create`), converted by the session's input format (pcm16 24 kHz: 48,000 bytes/s; G.711: 8,000 bytes/s; an unknown format counts as G.711) at **20 tokens per second**, twice the provider's documented one token per 100 ms |
| Text added | One token per byte of `conversation.item.create`, `session.update` and `response.create`, the same upper bound as the HTTP estimate |
| Output | The response's `max_output_tokens`, else the session's (`max_output_tokens`, or `max_response_output_tokens` in the beta API); `"inf"` or absent takes `realtime.default_max_output_tokens` (4096, the provider's documented maximum). Under an output [request ceiling](#request-ceilings-in-a-session), never more than the ceiling |

A limit the client asks for in `session.update` applies at once only when it makes the estimate larger; a smaller one waits for the provider's `session.updated`.

**Price:** the reservation charges every input token at the higher of the approved text and audio input prices, and every output token at the higher of the output prices, so it is never below any mix of the two. A budget on a realtime model needs an approved rate with audio prices:

```yaml
quotas:
  rates:
    - provider_id: openai
      model: gpt-realtime
      connection: "<hash shown in the console>"
      input_usd_per_million: "4"
      output_usd_per_million: "16"
      audio_input_usd_per_million: "32"
      audio_output_usd_per_million: "64"
      revision: rt-1
```

TPM alone needs no rate.

### Settlement

On `response.done`, also with status `cancelled`, `failed` or `incomplete` (they carry usage), the reservation is swapped for the reported usage:

- TPM takes the token totals;
- the budget prices `input_token_details` (text, audio) and `output_token_details` (text, audio) each at its own approved price;
- cached input is charged at the full price: the gateway does not assume a discount it cannot price.

A `response.done` with counters that do not add up, or with image input tokens, keeps the reservation held instead of charging it as text.

### Session end with a response in flight

If the session ends while a response is running (client disconnect, provider close, ceiling, drain, emergency stop), the outcome of that response is unknown: **its reservation stays held** (not released, not zeroed), and its durable receipt becomes `indeterminate`, exactly like an HTTP request cut mid-answer.

### What the gateway cannot read

A frame outside the supported profile (compression bits, wrong masking, unknown opcode), a message above 16 MiB, or a provider event that is not valid JSON:

- **with a limit in force** (a budget, TPM or RPM policy applies to the key, or an output or effort [request ceiling](#request-ceilings-in-a-session) applies to the session): the client gets an `error` event (`session_unmetered`) and the session closes with `1011`, so it never runs unmetered; responses in flight are held;
- **with no limit:** that direction is relayed byte for byte from then on, metering stops (`realtime_metering_stopped` in the log, at Warn) and the session goes on.

### Request ceilings in a session

With the [`request_ceilings`](/docs/features/request-ceilings/#request_ceilings-flag) flag on, a session gets the output and reasoning-effort ceilings of its organization, team, key and end user, the tightest of each, exactly like an HTTP request. The ceiling is the one in force when the session connects; a ceiling saved later applies to the next session. A value above the ceiling is lowered, never refused.

1. **The session the provider opens.** When the provider announces it (`session.created`), the gateway sends its own `session.update` (an `event_id` starting with `evt_gw_`) that lowers the output limit to the ceiling, `"inf"` (the provider's default) included, and lowers a reasoning effort above the ceiling. Client events wait for it (at most 10 seconds; with no `session.created` by then, the gateway sends that `session.update` itself before the client's first event). The client then sees the provider's `session.updated` with the capped values. A session already within the ceiling gets no `session.update`.
2. **Every client `session.update`.** `max_output_tokens` (GA) and `max_response_output_tokens` (beta, Azure preview) above the ceiling are lowered to it; `"inf"`, `null` or an unreadable value becomes the ceiling; `reasoning.effort` above the ceiling is lowered. A lower value is kept. Each new `session.update` is checked again.
3. **Every `response.create`.** The same fields of its `response` object (the per-response override) are lowered. Until the provider confirms a session limit within the ceiling, a `response.create` that names no limit gets one: the ceiling, or the lower session limit the client asked for.

A limit the gateway adds is also kept under the target model's own maximum when `quotas.rates[].max_output_tokens` names it. An effort is only lowered: a session that asks for none gets none. The 101 answer carries `X-Gateway-Request-Ceiling` (for example `max_output_tokens=2000, reasoning_effort=low`), and the reservation of every response is never above the output ceiling.

A session that names no model (`/v1/realtime` without `?model=`, or a [client secret](#issue-and-use-a-token) without `session.model`) takes the ceiling's default model, which is access-checked like a named one; the answer carries `X-Gateway-Default-Model`.

While an output or effort ceiling applies, an event the gateway cannot read is dropped (`invalid_event`) and an unreadable direction closes the session (`session_unmetered`), because what it cannot read it cannot cap.

## Session limits

- **Per key:** `realtime.max_sessions_per_key` (default 100) or `realtime.key_session_limits` per key ID. The count is shared by every replica through a lease in PostgreSQL, renewed every 10 s; a replica that dies stops renewing and its sessions stop counting after 30 s. Ephemeral tokens count against the key that issued them.
- **Duration:** `realtime.max_session` (default 30 minutes). On the ceiling or a drain, the gateway stops admitting responses, waits up to 5 s for the response in flight to finish, then closes with `1001`. On shutdown the gateway waits for its sessions to settle before closing the database.
- **Inference slot:** a session holds one slot of the instance's inference limit for its whole life.
- **Fallback:** only the first target is used; a session cannot fall back after the upgrade.

## Usage records

- One usage event per response, operation `realtime`, with the response's tokens and cached input; its status is 200 (completed, incomplete), 499 (cancelled, or the client left), 502 (failed, or the provider closed), 504 (session ceiling), 503 (drain, stop), 429/503/422 (refused by the gateway).
- One event for the session itself (status 101, no tokens), so nothing is counted twice.
- All of them carry the upgrade's `request_id` and `trace_id`: the request ID finds every response of a session. Logs add `realtime_session_id` (`realtime_session_started`, `realtime_response`, `realtime_session_ended`), with the reservation ID and the text/audio split of each response.
- With `durable_usage`, each admitted response has its own durable receipt.

### Find a realtime session in Request logs

The gateway adds two reserved top-level string fields to the WebSocket events `session.created` and `response.done`. The provider's own fields, including its session and response IDs, stay intact.

| Field | Value |
| --- | --- |
| `gateway_request_id` | The upgrade's `X-Request-Id`, also stored as `request_id` on the session and its response records |
| `gateway_trace_id` | The trace ID from the upgrade's `traceparent`, also stored as `trace_id` on those records |

In Playground, select **Open in logs** after a turn ends to open the request journey. The link requires `request_journey`, `request_logs`, `usage_analytics` and permission to read logs. You can also copy the request ID and search for it in **Request logs** to find the session and its recorded turns.

All turns in a session currently share the same request and trace IDs. Each recorded turn has its own internal usage event ID, which also identifies its durable receipt when one exists.

## Browser: ephemeral gateway tokens

With `realtime_client_secrets`, the application's backend exchanges the gateway key for a short-lived token and hands only the token to the browser.

### `realtime_client_secrets` flag

| Field | Value |
| --- | --- |
| What it does | Serves `POST /v1/realtime/client_secrets`, which issues short-lived gateway tokens bound to one realtime model and key, usable by browsers in the WebSocket subprotocol |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | tokens are issued and accepted as described below |
| When off | `POST /v1/realtime/client_secrets` answers `404 feature_disabled` |
| Requires | `realtime` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/realtime_client_secrets` when `feature_management` is on |

```yaml
features:
  realtime: true
  realtime_client_secrets: true
```

### Issue and use a token

```bash
curl https://gateway.example.com/v1/realtime/client_secrets \
  -H "Authorization: Bearer $GATEWAY_KEY" -H 'Content-Type: application/json' \
  -d '{"expires_after":{"anchor":"created_at","seconds":600},"session":{"type":"realtime","model":"voice"}}'
```

```js
new WebSocket("wss://gateway.example.com/v1/realtime?model=voice",
  ["realtime", "openai-insecure-api-key." + token]);
```

- **Scope:** the token (`ek_gw1.…`) is valid only for `/v1/realtime`, only for the model it was issued for, for 10 s to 2 h.
- **Revocation:** revoking the key that issued it revokes the token, because each use resolves the key again.
- **Subprotocol:** only ephemeral tokens are accepted there; a long-lived key is refused (401). The gateway responds by selecting `realtime`, without which the browser drops the connection.
- **Metering:** unlike the OpenAI secret, which takes the browser straight to the provider, the session goes through the gateway, so per-response admission, quotas, session limits, logs and panic still apply.
- **Session configuration:** instructions and voice are sent with `session.update` after connecting.

## Limits

- Input audio transcription (`input_audio_transcription`) is billed by the provider separately and is not reserved.
- A response the provider starts by itself is reserved when it starts, not before: if it is refused, what it produced up to the cancel is recorded but not charged to the budget.
- Out-of-band responses (`conversation: "none"`) are estimated as if they used the whole conversation.
- Gemini Live is not supported.
- Guardrails are not applied inside a session; an enforcing guardrail on the alias refuses the session (above).

## See also

- [Budgets and TPM](/docs/features/budgets-and-tpm/) and [protected profiles](/docs/features/quota-protocols/).
- [Durable receipts](/docs/features/durable-usage/).
- [Capabilities and routes](/docs/features/capabilities/).
- [Keys, teams and roles](/docs/features/access-control/).

## Inspect the boot policy

With `boot_settings_view` and authorized global configuration access, **Settings & sources → Inspect session, vector and integration policies** shows the four Realtime policies. The same bounded view is returned as `infrastructure.realtime_settings` by `GET /api/v1/admin/config`.

The view is read-only and remains separate from the operational `realtime` flag; inspecting a policy does not activate sessions.

| YAML parameter | Default | Inspection |
| --- | --- | --- |
| `realtime.max_session` | `30m` | Maximum session duration; accepted range `1m`–`24h` |
| `realtime.max_sessions_per_key` | `100` | Default concurrent-session ceiling per key, across replicas; up to 100,000 |
| `realtime.key_session_limits` | `{}` | Only the number of overrides, up to 1,024; never key IDs or their individual limits |
| `realtime.default_max_output_tokens` | `4096` | Existing output reservation fallback; up to 100,000 |

Every row includes its default, decoded `default`/`yaml` origin and rollout requirement.

- Explicit default values and numeric zero (which selects the fallback) retain YAML provenance; an empty session duration selects the default.
- Unknown programmatic factories show unavailable value/source rather than inferred provenance.
- These are loaded boot policies, not live session counts, a provider capability claim, or an update to an already connected session.
- The per-key map is never exported through this summary.

## Shared limits and per-key schema

The session duration, global session limit and output-token fallback share [parameter definitions](/docs/reference/parameter-registry/) with validation and the safe console view.

The per-key map is YAML policy: at most `1024` entries, key IDs of `1`–`256` UTF-8 bytes, and each limit `1`–`100000`.

- Its readonly schema exposes these bounds with a null default for the nil/omitted map; an explicit empty map also has no overrides.
- The safe applied row reports only the configured entry count, whose default is zero. It does not list key IDs or create another count setting.
- An empty map uses the global policy.
- Global raw zero selects the defaults, while a map entry must have a positive limit.

Boot changes require rollout and connected sessions retain their snapshots.

## Manage policy without reconnecting existing sessions

### `realtime_management` flag

| Field | Value |
| --- | --- |
| What it does | Versioned, audited policy changes for new Realtime sessions |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Settings & sources → Realtime policy** and `GET`, `PUT`, `DELETE /api/v1/admin/realtime-policy` share the same global configuration version and audit; a saved policy applies to new sessions only |
| When off | the policy routes answer `404 feature_disabled`; new requests use the local YAML/default baseline, and a saved override stays dormant for re-enable. Existing sessions are not terminated |
| Requires | `realtime`, `ui` and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/realtime_management` when `feature_management` is on |

```yaml
features:
  realtime: true
  ui: true
  realtime_management: true
```

`realtime:read` belongs to global admin/viewer; `realtime:manage` belongs only to global admin. The flag grants no permission. The dedicated read response includes nonsecret per-key policy IDs; the general startup inspector continues to expose only their count.

### Save a policy

PUT replaces all four fields, with no partial merge:

```json
{"version":4,"realtime":{"max_session":"1h","max_sessions_per_key":100,"key_session_limits":{},"default_max_output_tokens":4096}}
```

Use the version just returned by GET.

| Field | Bounds | Sentinel |
| --- | --- | --- |
| `max_session` | 1 minute–24 hours | Empty selects the compiled 30-minute default |
| `max_sessions_per_key` | 1–100000 | Zero selects the default 100 |
| `default_max_output_tokens` | 1–100000 | Zero selects the default 4096 |
| `key_session_limits` | Up to 1024 distinct nonempty IDs of at most 256 UTF-8 bytes, each with a positive session limit | An empty map clears per-key overrides |

These sentinels select defaults, not the previous YAML value. API fields are required with exact canonical names; nulls, duplicates, unknown fields and invalid types are rejected.

DELETE accepts only `{"version":4}` and restores YAML; deleting a missing override returns 404.

### Read the policy

GET distinguishes the raw saved override from normalized effective values, with a source for each field, `restart_required:false` and `applies_to:"new_sessions"`. A complete override has source `console` even when a sentinel chooses a compiled default. Runtime policy is separate from the immutable startup summary and does not depend on `boot_settings_view`.

### When a saved policy applies

Each new upgrade request captures its replica's current snapshot before admission. Replicas converge asynchronously; a handshake already in progress can retain the old policy even if its upgrade completes after a save.

- Connected sessions keep their duration, output-reservation fallback and leases.
- Lowering a limit denies new leases until the live population falls below that limit; it does not disconnect existing sessions.
- `default_max_output_tokens` sizes quota reservations when a session/response supplies no numeric cap: it does not impose a generation limit on the provider or rewrite its session messages.

### Conflicts and failures

- A 409 keeps the original console draft; reload, review and explicitly adopt the current version before saving.
- Denied access clears the draft and requires refreshed parent permissions before editing can return.
- A database/read-validation failure preserves each replica's last valid snapshot.
- A post-commit refresh failure returns `503 configuration_sync_pending`; reload before retrying because the write may have committed.

Turning off management restores the local YAML/default baseline for new requests while preserving the dormant override for re-enable. Changing this management flag does not terminate existing sessions.
