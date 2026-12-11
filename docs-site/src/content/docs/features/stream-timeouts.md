---
title: "Stream timeouts"
description: "Bound a streaming operation without cutting a healthy answer at the ordinary request timeout. The stream_timeouts flag is disabled by default. Enable it expl..."
---

Bound a streaming operation without cutting a healthy answer at the ordinary request timeout. The `stream_timeouts` flag is disabled by default. Enable it explicitly; otherwise streaming keeps the existing `request_timeout` deadline and these four clocks are inactive.

## Flags for stream timeouts

A flag whose dependency is off makes the configuration invalid, and the gateway refuses it with the message shown under **Requires**.

### `stream_timeouts` flag

| Field | Value |
| --- | --- |
| What it does | Turns on four independent stream clocks; each new request snapshots its first-byte, idle, maximum duration and client-write limits |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A streaming operation is bounded by the [four clocks](#four-clocks) instead of `network.request_timeout`; a model can override them with `models[].stream_timeouts` |
| When off | Streaming keeps the `network.request_timeout` deadline (default `2m`); clock values stay in the configuration but are inactive, and Infrastructure shows Disabled |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/stream_timeouts` when `feature_management` is on; new requests take the change, open streams keep their snapshot |

```yaml
features:
  stream_timeouts: true
```

### `request_timeout_header` flag

| Field | Value |
| --- | --- |
| What it does | Lets a client lower its own deadlines with `X-Gateway-Timeout-Ms` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A whole number from 1 to 86400000 lowers the buffered deadline or the enabled stream ceilings, never extends them; any other value answers `400 invalid_request` ("X-Gateway-Timeout-Ms must be a whole number of milliseconds from 1 to 86400000"); the header is never forwarded to the provider |
| When off | The header is ignored, valid or invalid |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_timeout_header` when `feature_management` is on |

```yaml
features:
  request_timeout_header: true
```

### `stream_timeout_management` flag

| Field | Value |
| --- | --- |
| What it does | Turns on a versioned, audited override of the network stream clocks for new requests, from the console and the API |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | **Providers → Resilience** and `GET`/`PUT`/`DELETE /api/v1/admin/stream-timeouts` read and write a PostgreSQL override; see [Runtime editor](#runtime-editor) |
| When off | The three routes answer `404 feature_disabled` ("Stream timeout management is disabled"); clocks change only in the YAML, and only the YAML applies; a saved console override stays stored, untouched, and applies again when the flag is turned back on |
| Requires | `stream_timeouts` and `ui` (otherwise `stream_timeout_management requires stream_timeouts and ui`), and PostgreSQL (without storage the routes answer `503 storage_unavailable`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/stream_timeout_management` when `feature_management` is on |

```yaml
features:
  stream_timeouts: true
  ui: true
  stream_timeout_management: true
```

The [`stream_settle_on_disconnect` flag](/docs/features/stream-usage/#stream_settle_on_disconnect-flag) changes what the client-write clock does when a measured stream's client goes away.

## Four clocks

| Parameter (under `network`) | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `stream_first_byte_timeout` (first byte) | `60s` | `100ms`–`30m` | Bound from each attempt's response headers to its first body byte |
| `stream_idle_timeout` (idle) | `120s` | `0s`–`30m`; `0s` turns it off | Bound on a blocked read waiting for the provider's next byte |
| `stream_max_duration` (maximum) | `30m` | `1s`–`24h` | Bound on the whole streaming operation |
| `client_write_stall_timeout` (client write) | `60s` | `100ms`–`30m` | Bound on one downstream write and flush |

- **First byte** (`network.stream_first_byte_timeout`): each attempt's response headers to its first body byte. The response-header timeout remains separate.
- **Idle** (`network.stream_idle_timeout`): a blocked read waiting for the provider's next byte. `0s` disables this clock. Keepalive comments count as traffic; time blocked writing to the client does not.
- **Maximum** (`network.stream_max_duration`): the whole streaming operation, including queues, permitted attempts and response consumption. Retries do not receive a fresh duration budget.
- **Client write** (`network.client_write_stall_timeout`): a downstream write and flush. A client that stops reading must release the operation's resources. With [`stream_settle_on_disconnect`](/docs/features/stream-usage/#stream_settle_on_disconnect-flag) the gateway stops writing and reads the provider's answer to its end, still bounded by the idle and maximum clocks.

The maximum starts at the provider-operation boundary, after bounded input parsing and preflight; it is not an upload or whole-listener deadline. The caller's earlier deadline or cancellation still wins. HTTP headers, upload/admission, async jobs and Realtime/WebSocket sessions retain their separate controls. Buffered answers and internal calls that return JSON still use the ordinary request deadline; being called by a stream does not turn them into streams.

Cached SSE replay has no provider first-byte or read-idle clock. With stream clocks enabled, its replay uses the applicable maximum and downstream write bound. Cache lookup and embedding preparation retain their existing deadline policy; cache attribution stays separate from newly billed provider usage. A semantic lookup may call its configured embedding model: a hit avoids a new generation, not necessarily every provider operation. The enabled request-timeout header is validated on a cache hit too.

A timeout before any downstream bytes follows the route's existing fallback policy. It does not enable retries for routes that prohibit them. After streaming starts, the gateway never replays the request or fabricates a successful terminal event. An incomplete usage proof remains unknown under the [quota](/docs/features/quota-protocols/) and [receipt](/docs/features/durable-usage/) contracts.

## Keepalive comments to the client

A load balancer or proxy between the client and the gateway usually closes a connection that carries no bytes for some time (60 seconds is a common default). A reasoning model can think longer than that before its first token, or between two parts of an answer, and the client then loses a stream that was still working. The gateway can send an SSE comment to the client while the provider is silent:

```yaml
network:
  client_keepalive_interval: 15s # off when empty or 0s (the default)
```

| Parameter | Default | Accepted values | When it applies |
| --- | --- | --- | --- |
| `network.client_keepalive_interval` | empty: off | empty or `0s` (off), `1s` to `5m` | At startup; restart each replica |

After the interval passes with nothing written to the client, the gateway writes this comment and flushes it:

```text
: keepalive

```

A line that starts with a colon is a comment in the [SSE format](https://html.spec.whatwg.org/multipage/server-sent-events.html#event-stream-interpretation): parsers ignore it, and the blank line after it dispatches nothing, so the official OpenAI, Anthropic and Gemini SDKs and browser `EventSource` see no event. What it does and does not do:

- It applies to every successful (`200`) `text/event-stream` answer on the inference API (`/v1/*` and `/v1beta/*`) and on the agent routes (`/a2a/*` and `/ag-ui/*`): Chat Completions, Responses, Messages, `streamGenerateContent`, translated streams, MCP progress streams, A2A streams and AG-UI runs alike, never to the console, the admin API, JSON answers or errors. [Passthrough](/docs/features/passthrough/) is left out by default because it relays the provider's bytes unchanged; an alias opts in with `models[].passthrough.client_keepalive: true`, and then gets the same comments on its `200` SSE answers (with this interval unset the flag does nothing).
- It starts when the gateway sends the client its response headers, which is when the provider's response starts. With keepalive on, a streamed answer's headers go out at once instead of with its first event, so the comment also covers the silence before the first token.
  - A consequence for translated streams (Messages, Responses or Gemini clients on another provider): a stream that ends before its first byte reaches the client as a `200` stream with an SSE error event, not a `502` JSON error, because the status is already sent.
  - The wait for the provider's own response headers (`network.response_header_timeout`), and the wait for a first byte held for a retry policy, happen before that and are not covered.
- It is written only between events: before the first byte, or after the blank line that ends an event. If the provider stops in the middle of an event, no comment is written until that event ends, so a line or an event is never split.
- Each write of the answer restarts the interval, so a busy stream gets no comments.
- It is written under everything else the gateway does with the stream: usage metering, budgets and TPM, the [stream usage filter](/docs/features/stream-usage/), the answer cache, translation, content capture, request logs and the time to first byte never see it. It does not reset the provider-side clocks above: a provider silent beyond `stream_idle_timeout` still ends the stream.
- It stops when the answer ends, before the request is recorded, and when the client goes away. A comment blocked by a client that stopped reading fails with the stream's next write deadline (`client_write_stall_timeout`, with stream clocks on); one still blocked when the request ends is abandoned after one second.

**Why it is off by default.** The comment is valid SSE, but it changes the bytes the client receives: a hand-written client that treats every block as JSON would fail on it. Turn it on when a load balancer in the path has an idle timeout shorter than your longest silence, and set the interval well below that timeout (for example `15s` for a 60-second idle timeout). Raising the load balancer's idle timeout is the alternative.

**Inspect it.** **Settings & sources → Infrastructure → Inference HTTP** and `GET /api/v1/admin/config` (`infrastructure.inference_http.client_keepalive`) show the applied interval and its source.

## Declarative configuration

```yaml
features:
  stream_timeouts: true
  request_timeout_header: true
  # Requires the console and PostgreSQL, in addition to stream_timeouts:
  stream_timeout_management: true
network:
  request_timeout: 120s
  stream_first_byte_timeout: 60s
  stream_idle_timeout: 120s
  stream_max_duration: 30m
  client_write_stall_timeout: 60s
```

The four network values use their defaults when omitted. A model can override individual clocks with `models[].stream_timeouts`, using `first_byte`, `idle`, `max_duration` and `write_stall`. An empty field inherits the effective network value; explicit `idle: "0s"` disables idle detection for that model.

| Parameter (under `models[].stream_timeouts`) | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `first_byte` | empty: inherits `network.stream_first_byte_timeout` | `100ms`–`30m` | First-byte clock for this model's streams |
| `idle` | empty: inherits `network.stream_idle_timeout` | `0s`–`30m`; `0s` turns it off | Idle clock for this model's streams |
| `max_duration` | empty: inherits `network.stream_max_duration` | `1s`–`24h` | Maximum clock for this model's streams |
| `write_stall` | empty: inherits `network.client_write_stall_timeout` | `100ms`–`30m` | Client-write clock for this model's streams |

```yaml
models:
  - id: long-reasoning # capabilities and targets as usual
    stream_timeouts:
      first_byte: 5m
      idle: 0s
```

Clock configuration is retained but inactive when `stream_timeouts` is off. The existing versioned Model catalog editor/API owns model overrides.

The independent flag `request_timeout_header` is enabled in the base profile. With it enabled, `X-Gateway-Timeout-Ms` accepts a whole number from 1 to 86400000. It can only lower the buffered/legacy deadline or the four enabled stream ceilings, never extend them. It also bounds an idle clock otherwise disabled with `0s`. Invalid values return `400`; when the flag is disabled the header is ignored, valid or invalid. The gateway does not forward this control header to the provider.

## Runtime editor

Enable `stream_timeout_management` to edit the network clocks in **Providers → Resilience**. It defaults off and requires `stream_timeouts`, the console and PostgreSQL. It does not enable the separate [relay-admission](/docs/operate/network-configuration/#stream-relay-admission) feature or resize its boot limits.

- `GET /api/v1/admin/stream-timeouts` requires `resilience:read`: returns the global version, optional override, four effective values and their sources.
- `PUT /api/v1/admin/stream-timeouts` requires `resilience:manage`: send `version` plus `stream_timeouts` with at least one clock. Empty fields inherit YAML/default values.
- `DELETE /api/v1/admin/stream-timeouts` requires `resilience:manage`: send `version` only. It removes the override and restores YAML/default values; no override returns `404`.

Mutation JSON uses exact field names: `version` and `stream_timeouts` for PUT, and only `version` for DELETE. Case aliases, duplicate fields, null required values and trailing JSON are rejected before a configuration change; version `0` and explicit idle `"0s"` remain valid.

Writes require the same-origin signed session and CSRF token, and record actor and request ID in the administrative audit. Team roles cannot read or edit global clocks. **API access** supplies complete examples with the current configuration version; the [OpenAPI](/docs/api/) is the request/response contract.

The precedence for each network clock is default → YAML → console override; a model override then wins for its stream. API and console report the effective network values and `default`, `yaml` or `console` source. When the parent flag is off, Infrastructure shows Disabled and inactive values are null, with an empty source map. Missing or malformed active data is not shown as a default.

Each operation keeps the snapshot it began with. Edits synchronize across replicas and affect new operations after their configuration refresh; an existing stream keeps its previous clocks. A stale version returns `409` and preserves the draft for review. If a write committed but refresh failed, read the current state before retrying; do not assume `503` means the write was rolled back.

## Diagnose an interruption

Use `request_id` and `trace_id` in **Request logs**, structured logs and OTLP. `timeout_kind` identifies the clock that ended the operation: `first_byte`, `idle`, `max_duration`, `client_stall`, `request`, or `attempt` when the last provider attempt exceeded the alias's [attempt timeout](/docs/operate/network-configuration/#attempt-timeout) and no target was left. Empty means no timeout was established. A failed attempt followed by a successful fallback does not turn the successful operation into a timeout; inspect its child attempt for the earlier failure. Historical timeout values remain readable under the same permissions after a flag is disabled.

Before headers, administrative stop remains `503 gateway_panic` and client cancellation remains `499`. Neither becomes a provider timeout. After headers, wire and recorded status preserve what was already sent, often `200`, including interrupted delivery; inspect termination, timeout kind, usage coverage and receipt state rather than status alone. A timeout label does not prove that a provider charged or authorize releasing an unknown financial reservation.

## Runbook

1. Choose clocks for the provider/model and the caller's deadlines; keep load balancer, ingress and orchestrator limits compatible with the expected stream lifetime.
2. Enable the parent flag, and optionally the runtime editor. Check effective values and sources in Infrastructure; admission sizes still require rollout.
3. Verify a successful stream, a silent provider, keepalives and a client that stops reading in an isolated environment. Check IDs and resource release after cancellation.
4. Change one clock and confirm the old stream keeps its snapshot while a new stream sees the new value on each replica. Test viewer denial, stale-version conflict and revert.
5. On rollback, revert the override/flags and verify new operations. Reverting clocks does not replay requests or change already-running operations.

## See also

- [Network and admission](/docs/operate/network-configuration/), [console](/docs/features/console/) and [configuration parity](/docs/reference/configuration-parity/).
- [Observability](/docs/features/observability/), [durable receipts](/docs/features/durable-usage/) and [resilience](/docs/features/resilience/).

## Shared policy definitions

The [parameter registry](/docs/reference/parameter-registry/) supplies the existing four network-clock defaults and bounds and the four model-clock inheritance rules to Go validation, default resolution and trusted console constraints. Clock text retains its existing 16-byte UTF-8 limit. Idle zero remains an actual off switch; an empty model clock inherits the effective network clock.

These definitions do not start a clock, change the parent or management flags, or grant editing permission. YAML changes need a rollout. The existing versioned runtime editor affects new operations after refresh, while each admitted operation keeps its snapshot.
