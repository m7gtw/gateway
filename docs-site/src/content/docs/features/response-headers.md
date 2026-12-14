---
title: "Response headers for clients"
description: "This page lists the response headers the gateway can add to inference answers and how to turn each one on. Every inference answer carries X-Request-Id, trace..."
---

This page lists the response headers the gateway can add to inference answers and how to turn each one on. Every inference answer carries `X-Request-Id`, `traceparent` and `X-Gateway-Provider`, and a provider's `Retry-After` on 429 and 503.

An application that paces itself, or reports what a call cost, can also receive:

- the provider's rate-limit budget;
- the target that answered;
- the number of provider sends;
- the cost;
- what its own quota policies have left.

Each of these is opt-in under `server.response_headers`, because each tells the client something about the operator rather than about its own request.

## How to enable it

```yaml
server:
  response_headers:
    provider_rate_limits: true # relay the provider's x-ratelimit-* budget
    attempts: true             # X-Gateway-Attempts
    served_target: true        # X-Gateway-Served-Model
    cost: true                 # X-Gateway-Cost-USD, when known
    stream_cost: true          # also gateway_cost_usd in a stream's final usage event
    body_cost: true            # also gateway_cost_usd in the JSON body of a buffered answer
    quota_remaining: true      # X-Gateway-Quota-Remaining-*: the caller's own quota left
```

| Parameter | Default | What the client receives | Why it is off by default |
| --- | --- | --- | --- |
| `server.response_headers.provider_rate_limits` | `false` | The provider's `x-ratelimit-limit-requests`, `x-ratelimit-limit-tokens`, `x-ratelimit-remaining-requests`, `x-ratelimit-remaining-tokens`, `x-ratelimit-reset-requests` and `x-ratelimit-reset-tokens`, as the provider sent them on the answer being relayed | They describe the operator's provider account, which every key and team on that connection shares: one tenant would see the others' consumption |
| `server.response_headers.attempts` | `false` | `X-Gateway-Attempts`: how many provider sends the answer took, retries and fallbacks included | It reveals retries and fallbacks |
| `server.response_headers.served_target` | `false` | `X-Gateway-Served-Model`: the model of the alias target that answered, such as `gpt-4o-mini` | It reveals how an alias is routed |
| `server.response_headers.cost` | `false` | `X-Gateway-Cost-USD`: the valued cost of the request in USD, such as `0.000017` | It reveals the operator's prices |
| `server.response_headers.stream_cost` | `false` | The same cost as `gateway_cost_usd` on a stream's final usage event ([in-band cost](#in-band-cost-on-streams)); requires `cost` | Same as `cost` |
| `server.response_headers.body_cost` | `false` | The same cost as `gateway_cost_usd` in the JSON body of a buffered answer, named by `X-Gateway-Body-Cost` ([in-band cost](#in-band-cost-on-buffered-answers)); requires `cost` | Same as `cost`; it also adds a member to the provider's body |
| `server.response_headers.quota_remaining` | `false` | `X-Gateway-Quota-Remaining-*`: per dimension, what the caller's own [quota policies](/docs/features/budgets-and-tpm/) have left after this request's reservation ([below](#quota-remaining)) | It reveals the ceilings the operator set for that caller |

## Change it at run time

The YAML block is the base. **Settings & sources → Response headers** (a check box per part, with its source) and the admin API replace the whole block at run time, with no restart: every replica applies the change from its next request after its configuration refresh. **Revert to YAML** removes the override.

| Method | Path | Permission | What it does |
| --- | --- | --- | --- |
| `GET` | `/api/v1/admin/response-headers/settings` | `config:read` | The block in force (`response_headers`), the stored `override` or `null`, the `yaml` block, each part's `sources` (`console`, `yaml`, or `default` for a part left `false`) and the `version` to send back |
| `PUT` | `/api/v1/admin/response-headers/settings` | `features:manage`, CSRF | `{"version": N, "response_headers": {…every part…}}`: all seven parts, each `true` or `false`; `stream_cost` and `body_cost` require `cost` (`400 invalid_response_headers_settings`) |
| `DELETE` | `/api/v1/admin/response-headers/settings` | `features:manage`, CSRF | `{"version": N}`: back to the YAML block |

A save is audited as `response_headers.set`, a revert as `response_headers.revert`, each with its actor and request ID. Writes are idempotent: saving the block already stored, or reverting with none stored, changes nothing and answers `204`, whatever version it carries; a different block at a stale version answers `409 version_conflict`.

```bash
curl -s -X PUT "$GATEWAY/api/v1/admin/response-headers/settings" \
  -H "Cookie: $SESSION" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -d '{"version":42,"response_headers":{"provider_rate_limits":false,"attempts":false,"served_target":false,"cost":false,"stream_cost":false,"body_cost":false,"quota_remaining":true}}'
```

**Settings & sources → Infrastructure → Inference HTTP** lists the parts in force (`infrastructure.inference_http.response_headers`). It applies to the inference API (`/v1/*` and the native Gemini `/v1beta/*`), never to the console or the admin API.

A [realtime](/docs/features/realtime/#what-the-client-receives-from-the-providers-handshake) upgrade gets the rate-limit budget, the served model and the attempts on its handshake answer, accepted or refused. It has no cost header: a WebSocket session has no trailer, and each response inside it is valued in the request log.

## What each header contains, and when it is absent

**Provider rate limits.** Only the six names above are relayed; other provider headers (organization, project, processing time and so on) never are. A value is relayed only when the provider sent it once and it looks like a budget (a number, a duration such as `6m0s`, or a timestamp). They come from the provider response the gateway relays, so after a fallback they describe the target that answered. Providers that use other names, such as Anthropic's `anthropic-ratelimit-*`, are not relayed.

**Attempts.** The number of provider sends for this request, counted as in the [request events](/docs/features/request-events/); after a [semantic fallback](/docs/features/routing-strategies/#semantic-fallbacks) it adds the refused first send to the fallback's own. It is absent when no provider was called (a cache hit, or a refusal before dispatch).

**Served model.** The `model` of the target that answered, from the alias configuration. It is sent only when it is a plain model name: a path or an ARN (for example a Bedrock inference profile, which contains the AWS account number) is not sent. The header never carries a provider credential or internal identifier.

**Cost.** The same exact decimal the request log and request events value, without trailing zeros. It needs `usage_valuation` and a price for the model that answered, and for streams the [`stream_usage` flag](/docs/features/stream-usage/#stream_usage-flag), which meters them. It is never estimated: when the cost is unknown (no price, no reported usage, an error answer, several provider sends, an indeterminate durable outcome) the header is absent, never `0`.

A buffered answer that the gateway holds until the request is recorded (with budgets, TPM or usage analytics on) gets the cost as an ordinary header. A stream, or an answer already on its way, is sent before its cost is known, so the cost follows it as an HTTP trailer: the response announces `Trailer: X-Gateway-Cost-USD` and the value arrives after the body, or not at all when unknown.

```http
HTTP/1.1 200 OK
Content-Type: text/event-stream
X-Gateway-Attempts: 1
X-Gateway-Served-Model: gpt-4o-mini
X-Ratelimit-Remaining-Requests: 9999
Trailer: X-Gateway-Cost-USD

data: ...

X-Gateway-Cost-USD: 0.0000027
```

Trailers arrive after the body; many HTTP clients do not expose them (Go's `net/http` does, in `Response.Trailer` once the body is read; a browser's `fetch` does not), and some proxies drop them. Turn on the [in-band cost](#in-band-cost-on-streams), or read it from the [request events](/docs/features/request-events/) or usage analytics instead.

An application that keeps only the parsed body of a buffered answer, as most SDKs return it, can get the cost there too: see the [in-band cost on buffered answers](#in-band-cost-on-buffered-answers).

### In-band cost on streams

`server.response_headers.stream_cost: true` (default `false`; requires `cost: true`) also writes the cost on the stream itself, for clients that cannot read trailers, such as a browser's `fetch`. The stream's final usage event gains one top-level member, a decimal string:

```text
data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13},"gateway_cost_usd":"0.000017"}

data: [DONE]
```

| API | Final usage event |
| --- | --- |
| Chat Completions | The last chunk that carries `usage`: the usage-only chunk (the client asks for it with `stream_options.include_usage: true`), or the finishing chunk of a provider that puts usage there |
| Responses | `response.completed` or `response.incomplete` |
| Messages | The `message_delta` that carries `usage` |

- The value is the trailer's, from the same valuation, and the unknown rule is the same: when the cost is not known the member is absent, never `0`. The trailer is still sent.
- Responses that may carry it say so with `X-Gateway-Stream-Cost: gateway_cost_usd` (also exposed to browsers under [CORS](/docs/operate/cors/)), sent when `stream_cost` is on and `stream_usage` meters streams. A `gateway_cost_usd` the upstream itself put on the final usage event is removed, so a client that sees the header can trust the member on a stream; without the header, ignore any member of that name. The header says nothing about a buffered JSON body, which has [its own](#in-band-cost-on-buffered-answers).
- The member is written only once the provider's end has been seen: the provider closed the stream, or it sent its terminal event and the stream then stopped.
  - To do that, the gateway holds the final usage event and the closing events after it (the `[DONE]` line; `ping` and `message_stop`) until then, within 512 KiB.
  - Any other event after it shows it was not the final one: what was held goes at once, unchanged.
  - Past the 512 KiB bound, or when the stream is cut, the held events are released unchanged and without the member.
  - Nothing else in the stream changes, and the framing (line endings, event names) is kept.
- If the request is cancelled (the client leaves, a stream deadline, a gateway stop) after the provider's last event but before it closed the stream, the held events cannot be written any more: the request event records the stream as cut by the client instead of delivered.
- A usage event whose JSON spans several `data:` lines is relayed unchanged. Gemini `generateContent` streams are not covered.

### In-band cost on buffered answers

`server.response_headers.body_cost: true` (default `false`; requires `cost: true`) also writes the cost in the JSON body of a buffered (non-streaming) answer. Use it when the application cannot read response headers: an SDK that returns only the parsed body, or a pipeline that stores bodies and drops headers.

| Field | Value |
| --- | --- |
| Default | `false` |
| Allowed values | `true`, `false` |
| Requires | `server.response_headers.cost: true`; the gateway refuses to start otherwise (`server.response_headers.body_cost requires server.response_headers.cost`), and a run-time change without it answers `400` |
| Where to set it | YAML, or at run time in the console and the API ([above](#change-it-at-run-time)) |
| Applies | From the next request after a run-time change; at startup for the YAML |
| When on | A buffered answer whose cost is known gains `gateway_cost_usd` as its last top-level member and the header `X-Gateway-Body-Cost: gateway_cost_usd` |
| When off | Bodies are relayed byte for byte; no extra work is done |

The body gains one top-level member, a decimal string, after the provider's own members:

```http
HTTP/1.1 200 OK
Content-Type: application/json
Content-Length: 259
X-Gateway-Cost-USD: 0.000017
X-Gateway-Body-Cost: gateway_cost_usd

{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o-mini","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13},"gateway_cost_usd":"0.000017"}
```

It covers every buffered inference route whose cost the gateway values. These are tested:

| API | Route |
| --- | --- |
| Chat Completions | `POST /v1/chat/completions` |
| Responses | `POST /v1/responses` |
| Messages | `POST /v1/messages` |
| Gemini | `POST /v1beta/models/{model}:generateContent` |
| Embeddings | `POST /v1/embeddings` |
| Images | `POST /v1/images/generations` |
| Audio transcriptions | `POST /v1/audio/transcriptions`, when the answer is JSON |

The rule is applied where the answer leaves the gateway, not per route: any other buffered inference answer that carries `X-Gateway-Cost-USD` and meets the conditions below is written the same way.

- **Same value, same unknown rule.** The member is the `X-Gateway-Cost-USD` header's value, from the same valuation. When the cost is not known (no price, no reported usage, an error answer, several provider sends) the member is absent, never `0`, and the body is unchanged.
- **Trust it only with the header.** `X-Gateway-Body-Cost: gateway_cost_usd` (also exposed to browsers under [CORS](/docs/operate/cors/)) is sent only on an answer whose body the gateway wrote. Without the header, ignore any member of that name. `X-Gateway-Stream-Cost` is about streams only, and with `body_cost` on it is not sent on a buffered JSON answer.
- **A provider's own member is never overwritten.** If the provider's body already has a top-level `gateway_cost_usd`, in any letter case, the body is relayed unchanged and the header is not sent; the cost is still in `X-Gateway-Cost-USD`.
- **Nothing else changes.** The provider's `usage` and every other byte of the body stay as they were, and `Content-Length` is the new body's length.
- **Only a whole JSON object is written.** The answer must be a success (2xx) with `Content-Type: application/json`, no `Content-Encoding`, and a body that is exactly one JSON object. Audio, compressed bodies, arrays and streams are relayed unchanged; a stream gets its cost from [`stream_cost`](#in-band-cost-on-streams).
- **Answers over 64 KiB are relayed unchanged.** The gateway holds an answer in memory until its cost is known, up to 64 KiB; a larger one is sent as it arrives, without the member or the header. One 3,072-dimension embedding vector or a base64 image is already about that size, so read the header or trailer on those routes.
- **The cost arrives as a header.** With `body_cost` on, every successful JSON answer to a `POST` on the inference API is held, up to 64 KiB, until its handler returns, valued or not. It leaves with a `Content-Length`, and `X-Gateway-Cost-USD` is an ordinary header instead of a trailer.
:::caution[Clients that refuse unknown fields]
The member is a field the provider's API does not define. A client that validates answers against a strict schema may refuse it; test your clients before turning the option on for them.
:::

- **Not covered:** [native passthrough](/docs/features/passthrough/) answers, which keep the provider's raw bytes, and the copies kept by the response cache and by content capture, which hold the provider's answer without the member.

## Quota remaining

`server.response_headers.quota_remaining: true` (default `false`) lets a client pace itself against its own [budgets and token limits](/docs/features/budgets-and-tpm/), as it does against a provider's `x-ratelimit-remaining-*`. Every answer the quota admitted carries one header per dimension that one of the caller's own policies limits:

| Header | Dimension | Value |
| --- | --- | --- |
| `X-Gateway-Quota-Remaining-Tokens-Minute` | Tokens per minute (`tpm`) | Tokens, an integer |
| `X-Gateway-Quota-Remaining-Tokens-Day` | Tokens per UTC day (`tpd`) | Tokens, an integer |
| `X-Gateway-Quota-Remaining-USD-Day`, `-Week`, `-Month`, `-Quarter`, `-Year`, `-Lifetime` | A budget of that period | US dollars, an exact decimal such as `0.749981` |

```http
HTTP/1.1 200 OK
X-Gateway-Quota-Reservation: 3f2a…
X-Gateway-Quota-Remaining-Tokens-Minute: 4480
X-Gateway-Quota-Remaining-USD-Day: 0.999479
```

- **Only the caller's own policies.** A counter of the caller's key, team, user or end user, or a per-child counter of a [per-child template](/docs/features/budgets-and-tpm/#per-child-templates), is reported: the same ones a refusal names the limit of. A global, provider, model, organization or customer budget, and the counter of one client of a clients policy, are the operator's inventory and never appear. A soft budget has no ceiling to report.
- **The least of them.** When several of the caller's policies limit the same dimension (a key's and its team's tokens per minute), the header holds the smallest amount left.
- **After this request's reservation.** The value counts this request's reservation (its input estimate plus its output limit) as spent. Settlement then returns what the provider did not use, so the next answer can report more. It never goes below `0`.
- **Read in the admission.** The values come from the admission's own transaction, with no extra database query. With the option off nothing is read or sent.
- **Where it applies.** Inference routes the quota reserves (Chat Completions, Responses, Messages, Gemini and the others in [budgets and TPM](/docs/features/budgets-and-tpm/)) and priced calls (agents, MCP tools on `POST /v1/mcp/servers/{id}/tools/call`, the gateway's own server `m7gtw` included, fine-tuning jobs, containers). An answer refused before admission, a request no quota policy covers and a [realtime](/docs/features/realtime/) session carry none, nor does the MCP endpoint (`/v1/mcp/servers/{id}/mcp`, `/v1/mcp`), whose HTTP answer may already be an event stream when a call is admitted.
- **It is a snapshot.** Other requests of the same key or team change the counters at once; use the headers to slow down, not as a guarantee.

| Field | Value |
| --- | --- |
| Default | `false` |
| Allowed values | `true`, `false` |
| Requires | Nothing; it reports only when `tpm_limits` or `budget_limits` enforce a policy for the caller |
| Where to set it | YAML, or at run time in the console and the API ([above](#change-it-at-run-time)), like every part of this block |
| Applies | From the next request after a run-time change; at startup for the YAML |

## Inspect it

**Settings & sources → Infrastructure → Inference HTTP** and `GET /api/v1/admin/config` (`infrastructure.inference_http.response_headers`) show which parts are on; **Settings & sources → Response headers** and `GET /api/v1/admin/response-headers/settings` add where each comes from.

## See also

- [Request events](/docs/features/request-events/): the per-request record with tokens, attempts and cost.
- [Routing strategies](/docs/features/routing-strategies/): fallbacks and the `X-Gateway-Fallback` header.
