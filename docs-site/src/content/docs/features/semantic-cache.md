---
title: "Chat answer cache"
description: "A chat question that was already answered can come back from the cache, without calling the provider."
---

A chat question that was already answered can come back from the cache, without calling the provider.

- **Exact or by meaning.** The comparison is exact or, with an embeddings alias, by meaning of the user's last message: "what is the capital of France?" and "tell me the capital of France" get the same answer.
- **Strict isolation.** Only the final question is compared by meaning; the rest of the conversation must be identical. The cache is separated per key (or per team).
- **Flag.** `semantic_cache`, plus a `semantic_cache` policy on each alias.

## Feature flags

| Flag | What it adds | Documented in |
| --- | --- | --- |
| `semantic_cache` | The chat answer cache itself | [`semantic_cache` flag](#semantic_cache-flag) |
| `exact_chat_cache` | Stricter key, per-request lifetime and zero-cost hits | [Exact chat cache rules](#exact-chat-cache-rules) |
| `chat_cache_cross_tenant` | Honors `share` past the team | [Exact chat cache rules](#exact-chat-cache-rules) |
| `cache_only_requests` | Requests and keys that are answered from the cache or refused, never sent to a provider | [Cache-only requests](#cache-only-requests) |
| `cache_groups` | Named groups that store and replay their answers apart from everything else | [Cache groups](#cache-groups) |
| `cache_hit_savings` | Records what each hit saved: the cost, tokens and latency of the call that produced the stored answer | [Savings of a hit](#savings-of-a-hit) |
| `distributed_semantic_cache` | Keeps the cache in Redis instead of PostgreSQL | [Shared across replicas on Redis](#shared-across-replicas-on-redis) |

### `semantic_cache` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the per-alias chat answer cache: exact, or by meaning of the last user message through an embeddings alias |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | An alias with an enabled `semantic_cache` policy answers repeated questions from the cache; a hit records no new tokens; each miss with `embedding_model` costs one extra embedding; answers are stored encrypted in PostgreSQL (or in Redis with `distributed_semantic_cache`) |
| When off | Chat requests proceed without the cache and carry no `X-Gateway-Cache` header; `GET` and `DELETE /api/v1/admin/semantic-cache` answer `404 feature_disabled` |
| Requires | A `semantic_cache` policy on a chat alias that is not auto-routed; PostgreSQL, or the Redis cache backend with `distributed_semantic_cache`; an embeddings alias only for matching by meaning |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/semantic_cache` when `feature_management` is on |

```yaml
features:
  semantic_cache: true
```

## How to turn it on

```yaml
features:
  chat_completions: true
  embeddings: true
  semantic_cache: true
models:
  - id: gpt
    targets: [{provider: openai, model: gpt-4o-mini}]
    semantic_cache:
      enabled: true
      ttl: 1h               # 1s to 24h
      embedding_model: nomic  # without it, the cache is exact only
      threshold: 0.9        # required with embedding_model; no default
      scope: key            # key (default) or team
      max_input_chars: 2000 # longer questions only match exactly
  - id: nomic
    capabilities: [embeddings]
    targets: [{provider: llama, model: nomic}]
```

### Alias policy parameters

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `semantic_cache.enabled` | `false` | `true`, `false` | Turns the alias's cache policy on or off without removing it |
| `semantic_cache.ttl` | none; required whenever the policy block is present | `1s` to `24h` | How long an answer is kept; `1h` is the console’s creation preset, not a gateway default |
| `semantic_cache.embedding_model` | none | An embeddings alias | Adds matching by meaning; without it, the cache is exact only |
| `semantic_cache.threshold` | none; required with `embedding_model` | Finite, between `0.5` and `1` | Lowest cosine similarity that counts as a hit; its editor preset is not a backend default |
| `semantic_cache.scope` | `key` | `key`, `team` | Who may receive an answer stored by another request |
| `semantic_cache.max_input_chars` | `2000` (omitted or zero) | Up to `8000` | Longer questions only match exactly |
| `semantic_cache.share` | none | `organization`, `all` | Shares answers past the team; only with `chat_cache_cross_tenant` ([sharing past the team](#the-key-begins-with-the-organization-and-team)) |

These constraints are shared with the existing backend and console consumers; see [parameter definitions](/docs/reference/parameter-registry/).

### Where the policy is edited

The same fields are in the API (`PUT /api/v1/admin/models/{id}`) and in the model editor in the console.

In **Providers**, the "Chat answer cache" panel shows the backend, the policies and the live entries, and deletes an alias's entries.

## How an answer is found

1. The last message must be from the user and contain only text. A conversation that ends in a tool result, or a question with an image, proceeds without the cache.
2. The **bucket** is an HMAC of:
   - the scope (key, or team with `scope: team`);
   - the alias and the configuration of the alias and of the embeddings model;
   - the connection of every provider those two aliases name (protocol, base URL, API version, fixed headers and auth type, never the credential), so repointing a provider never serves what the previous endpoint answered;
   - the alias's output guardrails;
   - every parameter (except `stream`) and every previous message.

   Changing any of them leads to a different bucket.
3. Within the bucket, the same question matches without an embedding.
4. With `embedding_model`, the question is embedded as the calling key itself, through the normal `/v1/embeddings` route: quota, ledger and logs see the call. The most similar entry with cosine similarity at or above `threshold` wins, among the 500 newest in the bucket.
5. If the key cannot call the embeddings alias, or if the embedding fails, the lookup is exact only and the chat proceeds normally.

Input guardrails, quota and usage recording run before the lookup. A blocked prompt never receives an answer from the cache. The key and the text sent to the embedding model are the request as the input guardrails left it: a masked value reaches neither, and two requests that differ only in a masked value share an entry.

## Response

| Header | Value |
|---|---|
| `X-Gateway-Cache` | `hit` or `miss` (absent when the policy does not apply, except on the `504` of a [cache-only request](#cache-only-requests), which always says `miss`) |
| `X-Gateway-Cache-Kind` | `exact` or `semantic` |
| `X-Gateway-Cache-Similarity` | similarity of the semantic hit, to 4 decimal places |
| `X-Gateway-Provider` | provider that generated the stored answer |
| `X-Gateway-Cache-Group` | with `cache_groups`: the [cache group](#cache-groups) the lookup ran in; absent for a request without a group |

- **id:** a hit gets a new `id` and `created`.
- **Stream:** with `stream: true`, the answer comes back as SSE chunks, with `usage` when `stream_options.include_usage` asks for it, and ends in `[DONE]`.
- **Usage:** the recorded usage has no new tokens, and valuation uses the reason `cache_hit`.

### Which answers are stored

Only 200 responses with a non-empty `choices`, up to 256 KiB, read to the end, are stored. With an output guardrail, the already-masked response is stored, the same one the client received.

A **streamed** response is stored too. The gateway reassembles the `chat.completion` from the chunks the client received: text, `reasoning_content`, tool calls with concatenated arguments, `finish_reason` and `usage`.

It is only stored if the stream ends in `[DONE]`, with every choice closed and no field it cannot reassemble (`refusal`, audio, logprobs).

:::note[Streams and output guardrails]
Aliases with an output guardrail do not store streams: the stream does not go through the mask, and the entry could later be served as JSON without it.
:::

## Client control

| Request | Effect |
|---|---|
| `Cache-Control: no-cache` | does not look up, but stores the new answer |
| `Cache-Control: no-store` | looks up, but does not store |
| `X-Gateway-Cache: bypass` | neither looks up nor stores |
| `Cache-Control: only-if-cached` | with `cache_only_requests`: answers from the cache or with `504`, never calls a provider ([cache-only requests](#cache-only-requests)) |
| `X-Gateway-Cache-Group: <name>` or body `"cache": {"group": "<name>"}` | with `cache_groups`: looks up and stores in that group alone ([cache groups](#cache-groups)) |
| body `"cache": {"no-cache": true}` or `{"no-store": true}` | the field is removed before the provider |

## Storage

### With PostgreSQL

- Entries live in `gateway_semantic_cache` and apply to every replica.
- The vector is `REAL[]` and the dot product is computed in SQL.
- The answer is encrypted with AES-GCM, with a key derived from `admin.session_key_env` and the bucket as associated data.
- The database stores neither the question nor the answer in readable form.
- Replicas with different secrets cannot open each other's entries and treat that as a miss.

Writes stay off the request path:

- An answer is written after the response, with at most 16 writes in flight per process.
- When all 16 are busy (a slow database), the answer is not stored and the write is counted as `dropped`.
- On shutdown the process waits up to 6 seconds for the writes in flight.
- Each write trims the bucket to its newest 500 entries and removes up to 100 expired ones. It skips rows another replica is already deleting, so concurrent writers never wait on or deadlock with each other.

### With Redis

With `distributed_semantic_cache`, see [Shared across replicas on Redis](#shared-across-replicas-on-redis) below. PostgreSQL then carries no chat cache reads or writes.

### Status, metric and purge

- **Routes.** `GET /api/v1/admin/semantic-cache` (`providers:read`) and `DELETE /api/v1/admin/semantic-cache?model=` (`providers:manage`). With `cache_groups`, `DELETE /api/v1/admin/semantic-cache?team=&group=` [purges one group](#purge-a-group).
- **Savings metrics.** With `cache_hit_savings`, three more counters add [what hits saved](#counters).
- **Metric.** `gateway_semantic_cache_total{model,result}`, with `result` = `exact_hit`, `semantic_hit`, `miss`, `bypass`, `store`, `dropped`, `error`, `only_if_cached_miss` (a [cache-only request](#cache-only-requests) that found nothing, counted instead of `miss` or `bypass`) or, on Redis only, `skipped` (lookup not attempted while the breaker below is open).

`?model=` takes any name a configured model serves. Answers are stored under the served name: the model, the canonical model of an `alias_of` name, or the concrete name a wildcard alias resolved (`openai/gpt-4o` through `openai/*`).

| Purge | What it removes |
| --- | --- |
| `?model=openai/gpt-4o` | That name's answers |
| `?model=openai/*` (what the console sends) | Every name under that prefix, including names a more specific alias under the same prefix served |
| A name no configured model serves | Nothing: it answers 404 `model_not_found` |
| Without `?model=` | Every entry; use it to remove the answers of a model you deleted from the configuration |

## Exact chat cache rules

The exact chat cache is this cache without `embedding_model`: an identical conversation gets the stored answer.

The operator flag `exact_chat_cache` (off by default, requires `semantic_cache`) applies stricter rules to every chat cache policy, exact or semantic, instead of adding a second cache:

```yaml
features:
  semantic_cache: true
  exact_chat_cache: true
  chat_cache_cross_tenant: false  # share past the team; off by default
models:
  - id: gpt
    semantic_cache:
      enabled: true
      ttl: 1h          # the longest an answer is kept; clients can only shorten it
      scope: team      # key (default) or team
      # share: organization   # or all; only with chat_cache_cross_tenant
```

The `share` field is in YAML, the model API (`semantic_cache.share`) and the console model editor (**Cache sharing past the team**). Both flags are operator controls.

### `exact_chat_cache` flag

| Field | Value |
| --- | --- |
| What it does | Applies the exact chat cache rules below to every chat cache policy, exact or semantic |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Keys begin with the organization and team and cover the whole normalized request; a client may ask a shorter lifetime; a hit has a known valuation of zero and is logged as `chat_cache_hit`; a new key space starts, so entries stored before are not read |
| When off | The cache works as described in the sections above; a hit is valued `unknown/cache_hit`; `X-Gateway-Cache-TTL` and `cache.ttl` do not apply |
| Requires | `semantic_cache` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/exact_chat_cache` when `feature_management` is on |

```yaml
features:
  semantic_cache: true
  exact_chat_cache: true
```

### `chat_cache_cross_tenant` flag

| Field | Value |
| --- | --- |
| What it does | Lets a chat cache policy share answers past the team with `semantic_cache.share` |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `share: organization` serves every team of the caller's organization and `share: all` every organization; a shared bucket also shares its trimming and tells one tenant that another asked the same thing |
| When off | `share` is saved but ignored, and every key begins with the organization and team |
| Requires | `exact_chat_cache` (which requires `semantic_cache`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/chat_cache_cross_tenant` when `feature_management` is on |

```yaml
features:
  semantic_cache: true
  exact_chat_cache: true
  chat_cache_cross_tenant: true
```

### The key begins with the organization and team

| Policy | Key begins with |
| --- | --- |
| `scope: key` | Organization, team and key |
| `scope: team` | Organization and team |

Answers never cross teams unless the policy sets `share` **and** the operator flag `chat_cache_cross_tenant` is on:

- `share: organization` serves every team of the caller's organization;
- `share: all` serves every organization.

A key without an organization (organizations off, or a team in none) is not one tenant: `share: organization` keeps it within its scope. Without the flag `share` is saved but ignored.

:::caution[Share only between tenants that trust each other]
A shared bucket also shares its trimming (the newest 500 entries) and tells one tenant, through `X-Gateway-Cache: hit`, that another asked the same thing.
:::

### The key covers the whole normalized request

The key covers:

- every parameter that reaches the provider (model configuration, `tools`, `tool_choice`, `response_format`, `temperature`, `seed`, `max_tokens` and the rest);
- every earlier message;
- the last message's fields besides its text (`name`, for example);
- the provider connections, output guardrails and forwarded client headers, as before.

How the request is normalized:

- Object keys are sorted and insignificant whitespace removed at every level, so two requests that differ only in key order or spacing share an entry. Numbers keep their exact text.
- A value with a repeated member name, or with a surrogate escape, is keyed by its exact bytes instead, since a provider may read either duplicate.
- Without an embedding model the last message's content itself is in the key, so text parts never match one string joined by newlines.
- Only `stream` and `stream_options` are left out, so a streamed and a JSON request share an entry.

Turning the flag on starts a new key space: entries stored before it are not read (they expire with their TTL).

### Per-request lifetime, capped by the admin

A client can ask a shorter lifetime for the answer it stores:

| Where | Value |
| --- | --- |
| Header `X-Gateway-Cache-TTL: 30` | Seconds, up to 86400, or a Go duration such as `2m` |
| Body field `"cache": {"ttl": 30}` | The same |

The answer is stored for that long, never longer than the alias `ttl`. An unreadable value is ignored and the alias `ttl` applies.

`Cache-Control: no-cache` / `no-store`, `X-Gateway-Cache: bypass` and `cache.no-cache` / `cache.no-store` work as described in [client control](#client-control).

### Streams are replayed, not refused

A streamed answer is stored when the stream ends cleanly and every part can be reassembled, as described in [response](#response). A hit on a `stream: true` request is replayed as chunks ending in `[DONE]`.

Streams on an alias with an output guardrail are not stored.

### A hit costs nothing and is visible

- **Usage event.** It has the cache kind (`cache_kind`, the `cache_kind` analytics dimension, the request journey), no tokens, and a **known valuation of zero** with reason `cache_hit`. Without the flag a hit is `unknown/cache_hit`.
- **RPM.** A hit still counts toward RPM, since admission runs before the lookup.
- **Savings.** What the hit saved is recorded apart from this valuation, with [`cache_hit_savings`](#savings-of-a-hit).
- **Log.** The gateway logs `chat_cache_hit` with the request ID, alias, kind, provider and whether it was a stream (never the question or the answer).

## Cache-only requests

A cache-only request is answered from the chat answer cache or refused. It never reaches a provider, so it never spends. Use it to replay recorded answers in CI: record once with an ordinary key, then run the suite with a key that can only replay.

There are two ways to make a request cache-only, both behind the operator flag `cache_only_requests` (off by default, requires `semantic_cache`):

| Way | Who decides | How |
| --- | --- | --- |
| Per request | The client | Send `Cache-Control: only-if-cached` ([RFC 9111, section 5.2.1.7](https://www.rfc-editor.org/rfc/rfc9111.html#section-5.2.1.7)) |
| Per key | An administrator | Set `cache_only` on the key; the client cannot opt out |

### `cache_only_requests` flag

| Field | Value |
| --- | --- |
| What it does | Honors `Cache-Control: only-if-cached` on a request and `cache_only` on a key: the answer comes from the chat answer cache or is a `504` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A cache-only request that finds an answer gets it as any hit; one that finds none gets `504 cache_miss_only_if_cached` and no provider is called, so it has no provider cost; rate limits, concurrency, quota admission and input guardrails still apply |
| When off | `only-if-cached` is ignored and the request is served as any other; a key's stored `cache_only` is kept but not read |
| Requires | `semantic_cache`; to get hits, a `semantic_cache` policy on the alias |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/cache_only_requests` when `feature_management` is on |

```yaml
features:
  semantic_cache: true
  cache_only_requests: true
```

### Record once, replay in CI

1. Turn the flags on and give the alias a cache policy with `scope: team`, so one key of the team can replay what another recorded:

   ```yaml
   features:
     semantic_cache: true
     exact_chat_cache: true      # keys begin with organization and team
     cache_only_requests: true
   models:
     - id: gpt
       targets: [{provider: openai, model: gpt-4o-mini}]
       semantic_cache: {enabled: true, ttl: 24h, scope: team}
   ```

2. Run the suite once with an ordinary key of the team. Each answer is stored (`X-Gateway-Cache: miss`).
3. Run it again cache-only, with the same requests:

   ```sh
   curl -sS http://localhost:8080/v1/chat/completions \
     -H "Authorization: Bearer $GATEWAY_KEY" \
     -H "Cache-Control: only-if-cached" \
     -H "Content-Type: application/json" \
     -d '{"model":"gpt","messages":[{"role":"user","content":"hello"}]}'
   ```

   A recorded request answers `200` with `X-Gateway-Cache: hit`. Anything else answers `504`.

For a CI key that cannot spend even by mistake, set `cache_only` on the key instead of sending the header, and give it only the route scopes it needs (`scopes: [route:chat]`).

### A miss answers 504

```json
{"error": {"code": "cache_miss_only_if_cached", "message": "No cached answer for model \"gpt\" and the request sent Cache-Control: only-if-cached; no provider was called"}}
```

- **Status.** `504`, as RFC 9111 asks. The code `cache_miss_only_if_cached` tells a replay miss from a real upstream timeout (`request_timeout`).
- **Headers.** `X-Gateway-Cache: miss`, always, and `Cache-Control: private, no-store`.
- **Streams.** A `stream: true` request gets the same JSON `504` before any byte; a hit is replayed as chunks, as for any request.
- **No other way to an answer.** The alias's other targets and its retries are not tried, and a request moved to a fallback alias is cache-only there too.

### Directives together

| Request | Result |
| --- | --- |
| `only-if-cached` and an answer is stored | The stored answer (`200`, JSON or replayed stream) |
| `only-if-cached` and the entry expired, by the alias `ttl` or by the shorter lifetime its recording asked for (`X-Gateway-Cache-TTL`) | `504` |
| `only-if-cached, no-cache` | Always `504`: `no-cache` forbids the stored answer and the gateway does not revalidate |
| `only-if-cached, no-store` | A lookup only (a cache-only request never stores anyway) |
| `only-if-cached` with `X-Gateway-Cache: bypass` | Always `504` |

`max-age` on a request is not read: an answer's lifetime is fixed when it is stored.

### The key setting

| Parameter | Default | Values | Effect | Where to set it |
| --- | --- | --- | --- | --- |
| `keys[].cache_only` | `false` | `true`, `false` | Every inference request of the key is cache-only, whatever the client sends | YAML for a declared key; for a console key, `PUT /api/v1/admin/keys/{id}/cache-only` or **Virtual keys → Manage → Cache-only** |

```yaml
keys:
  - id: ci-replay
    principal: ci
    team: platform
    kind: service_account
    sha256_env: CI_REPLAY_KEY_SHA256
    allowed_models: [gpt]
    scopes: [route:chat]
    cache_only: true
```

The server decides: with `cache_only` on, a client `Cache-Control: no-cache`, `X-Gateway-Cache: bypass` or body `"cache": {"no-cache": true}` yields `504`, not a provider call. The setting is read only while `cache_only_requests` is on; it can be stored with the flag off and starts to apply when the flag is turned on.

**A console key.** `GET /api/v1/admin/keys/{id}/cache-only` returns `cache_only`, its `version` and `enabled` (the flag is on). `PUT` takes `{"cache_only": true, "version": 0}` with the current version; a stale version answers `409 version_conflict`, a declared key `409 yaml_owned`. The change is audited (`key.cache_only`) and applies to the key's next request; other replicas follow within the managed-key cache's lifetime.

**Who may change it.** The key's other policies' rule applies: `keys:read` to read, `keys:manage` to write, as a global administrator or a team administrator of the key's team. Another team's key answers `404`.

### What still runs, and what never does

- **Still runs, before the lookup.** Authentication, the key's and team's model rights, rate limits (RPM), concurrency, quota admission and input guardrails. A cache-only request counts in each of them like any other: one over its RPM answers `429`, not `504`.
- **Never runs.** The provider call, and any model call the gateway would make for the request: the question's embedding (so a cache-only request matches **exactly**, never by meaning), a context-overflow summary, an auto-route decision that needs a model. Each of those is refused inside the gateway instead.
- **Exception.** A moderation guardrail that calls a model runs as for any request, because input guardrails are not skipped.

### When there is nothing to replay from

A cache-only request must not reach a provider even where no cache exists, so each of these answers the same `504`:

- the alias has no `semantic_cache` policy, or the policy is disabled;
- the cache does not apply to the alias or request (a mandatory system prompt, target conditions, a credential pool, a conversation that ends in a tool result or an image);
- the route has no chat answer cache: Messages, Responses, generateContent, embeddings, moderations, images, audio, rerank, OCR and the other JSON inference routes.

An embeddings or moderations request that hits the [exact cache](/docs/features/exact-cache/) is still served from it.

:::caution[Routes it does not cover]
Realtime sessions, passthrough aliases, subscription passthrough and quota-reserved video jobs do not read `cache_only` or `only-if-cached`. Give a key that must never spend only the route scopes it needs.
:::

### Tenant isolation

A cache-only request reads the same keys as any request: with `exact_chat_cache` they begin with the organization and team, so one organization's recording never answers another's, nor another team's unless the policy shares it ([the key begins with the organization and team](#the-key-begins-with-the-organization-and-team)).

### What is recorded

- **Usage event.** Status `504`, error code `cache_miss_only_if_cached`, no provider, no tokens and no provider cost. In [request events](/docs/features/request-events/) its `result` is `client_error`, not `timeout` or `server_error`: the client asked for a stored answer only.
- **Metric.** `gateway_semantic_cache_total{result="only_if_cached_miss"}`, counted instead of `miss` or `bypass`, so replay misses are visible on their own.
- **Log.** `chat_cache_only_miss` with the request ID, alias, `source` (`request` for the header, `key` for the key setting) and whether it was a stream; never the question.
- **Spans.** The request span keeps HTTP status `504` and is not an error, in the stored trace and over OTLP, and the "keep errors" sampling rule does not keep it for that status.

### A miss does not count against availability

A suite that replays recordings will miss now and then, and that is not the gateway failing. The `504` of a cache-only miss:

- is subtracted from the 5xx rate of the [SLO rules](/docs/features/observability/#slo-rules) (`deploy/observability/slo-rules.yml`), so it burns no error budget and fires neither burn-rate alert;
- is not a provider error: no provider was called, so `gateway_provider_errors_total`, the operational alerts, circuit breakers and adaptive routing see nothing;
- does not open the breaker of an auto route's classifier, whose call the gateway refuses for a cache-only request.

`gateway_http_requests_total` still counts it under `status="504"`, because that is the status the client received. A dashboard or rule of your own that reads `status=~"5.."` should subtract `gateway_semantic_cache_total{result="only_if_cached_miss"}` the same way.

### Evaluators are not covered

Cache-only stops the calls made to answer the request. It does not stop what you configured to judge requests afterwards:

- Live evaluation capture samples a provider's answer, so a cache hit is never captured and no judge runs for it.
- An evaluator, experiment or monitor that reads stored traces or the request log can still pick a replayed request and call its judge model. That spend follows the evaluator's own configuration and budget, not the key's `cache_only`.

## Cache groups

A cache group is a named space of the chat answer cache. A request in a group stores its answer there and replays only what that group holds, so a test suite keeps its recordings apart from other suites and from ordinary traffic.

There are two ways to put a request in a group, both behind the operator flag `cache_groups` (off by default, requires `semantic_cache`):

| Way | Who decides | How |
| --- | --- | --- |
| Per request | The client | Send `X-Gateway-Cache-Group: <name>`, or the body field `"cache": {"group": "<name>"}` |
| Per key | An administrator | Set `cache_group` on the key; the client cannot choose another |

A cache group is not the Redis `cache_backend.namespace`. The namespace is one operator setting that separates whole deployments on a shared Redis; a group is chosen per request or per key, inside one deployment and inside one team.

### `cache_groups` flag

| Field | Value |
| --- | --- |
| What it does | Honors `X-Gateway-Cache-Group`, the body field `cache.group` and `cache_group` on a key: the request reads and writes the chat answer cache in that group alone |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A request in a group never reads the default space or another group, and a request without a group never reads a group; an invalid name answers `400`; `DELETE /api/v1/admin/semantic-cache?team=&group=` purges one group. No extra provider cost |
| When off | The header, the body field and a key's stored `cache_group` are not read, and every request uses the default space as before; a purge with `team` or `group` answers `404 feature_disabled` |
| Requires | `semantic_cache`; to get hits, a `semantic_cache` policy on the alias |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/cache_groups` when `feature_management` is on |

```yaml
features:
  semantic_cache: true
  cache_groups: true
```

### Send a request in a group

```sh
curl -sS -D - http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $GATEWAY_KEY" \
  -H "X-Gateway-Cache-Group: checkout-suite" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt","messages":[{"role":"user","content":"hello"}]}'
```

The first call answers `X-Gateway-Cache: miss` and stores the answer in `checkout-suite`. The same call again answers `X-Gateway-Cache: hit`. Both carry `X-Gateway-Cache-Group: checkout-suite`, the group the lookup ran in.

| Parameter | Default | Values | Effect |
| --- | --- | --- | --- |
| Header `X-Gateway-Cache-Group` | none | A [group name](#group-names) | The group of this request; wins over the body field |
| Body `cache.group` | none | A [group name](#group-names), as a JSON string | The same, for clients that cannot set headers; the `cache` object is removed before the provider |

An empty header, or a `null` body field, is no group. A header sent twice answers `400`.

### Group names

A name is 1 to 100 characters of letters, digits, `.`, `_`, `/` and `-`. Names are case-sensitive: `Suite` and `suite` are two groups. Anything else answers:

```json
{"error": {"code": "invalid_cache_group", "message": "A cache group is 1 to 100 characters of letters, digits, '.', '_', '/' and '-'; send one X-Gateway-Cache-Group header or the body field cache.group"}}
```

The refusal comes before any cache lookup, and no provider is called.

### What a group isolates

| Request | Reads | Writes |
| --- | --- | --- |
| No group | The default space | The default space |
| Group `a` | Group `a` only | Group `a` only |
| Group `b` | Group `b` only | Group `b` only |

- **No fallback.** A miss in a group is a miss. The gateway never looks in the default space or in another group for it.
- **Inside the tenant.** The group is one more part of the cache key, after the organization, team and (for `scope: key`) key the key already begins with. It narrows that scope and never replaces it: two teams, or two organizations, that pick the same name have two unrelated groups.
- **Every match and shape.** Exact matches and matches by meaning stay in the group; JSON answers and replayed streams too; on PostgreSQL and on the Redis backend alike.
- **Everything else is unchanged.** The alias `ttl`, `Cache-Control` directives, `X-Gateway-Cache-TTL` and the cache's [limits](#limits) apply inside a group as outside it.

### The key group

| Parameter | Default | Values | Effect | Where to set it |
| --- | --- | --- | --- | --- |
| `keys[].cache_group` | empty (the request chooses) | A [group name](#group-names) | Every chat request of the key runs in this group | YAML for a declared key; for a console key, `PUT /api/v1/admin/keys/{id}/cache-group` or **Virtual keys → Manage → Cache group** |

```yaml
keys:
  - id: ci-replay
    principal: ci
    team: platform
    kind: service_account
    sha256_env: CI_REPLAY_KEY_SHA256
    allowed_models: [gpt]
    scopes: [route:chat]
    cache_only: true
    cache_group: checkout-suite
```

With a group on the key:

| Request sends | Result |
| --- | --- |
| No group | The key's group |
| The key's group | The key's group |
| Another group | `400 cache_group_mismatch`; nothing is looked up and no provider is called |

A key bound to one suite's recordings therefore cannot be pointed at another's. Together with [`cache_only`](#the-key-setting), a CI key replays its own suite's recordings and can never spend. The setting is read only while `cache_groups` is on; it can be stored with the flag off and starts to apply when the flag is turned on. A name outside the rule is refused when the YAML loads.

**A console key.** `GET /api/v1/admin/keys/{id}/cache-group` returns `cache_group`, its `version` and `enabled` (the flag is on). `PUT` takes `{"cache_group": "checkout-suite", "version": 0}` with the current version; `""` removes the group. A stale version answers `409 version_conflict`, a declared key `409 yaml_owned`, an invalid name `400 invalid_cache_group`. The change is audited (`key.cache_group`) and applies to the key's next request; other replicas follow within the managed-key cache's lifetime.

**Who may change it.** `keys:read` to read, `keys:manage` to write, as a global administrator or a team administrator of the key's team. Another team's key answers `404`.

### Record and replay a suite

1. Turn on `semantic_cache`, `exact_chat_cache`, `cache_only_requests` and `cache_groups`, and give the alias a policy with `scope: team` ([record once, replay in CI](#record-once-replay-in-ci)).
2. Record: run the suite with an ordinary key of the team and `X-Gateway-Cache-Group: checkout-suite`.
3. Replay: run it with a key of the same team that has `cache_only: true` and `cache_group: checkout-suite`. A recorded request answers `200`; anything else answers `504 cache_miss_only_if_cached`, with `X-Gateway-Cache-Group` naming the group that was searched.
4. Record again after a change: [purge the group](#purge-a-group) and repeat step 2.

### Purge a group

`DELETE /api/v1/admin/semantic-cache?team=<team id>&group=<name>` removes that team's entries of that group, on every alias.

```sh
curl -sS -X DELETE "http://localhost:8080/api/v1/admin/semantic-cache?team=platform&group=checkout-suite" \
  -H "Authorization: Bearer $GATEWAY_ADMIN_TOKEN"
```

| Parameter | Required | Values | Effect |
| --- | --- | --- | --- |
| `team` | yes | A team ID | The team whose group is purged |
| `group` | yes | A [group name](#group-names) | The group |
| `model` | no | Not accepted with `group` | A group purge covers every alias; `400 invalid_request` |

- **Scope.** Only entries the team's keys stored in that group are removed. The same name in another team or organization, other groups and the default space are untouched.
- **Keys without a team.** A group used by a key that has no team is not reached by `team`; purge the alias with `?model=` instead.
- **Permission.** `providers:manage`, as for every cache purge; only global roles hold it.
- **Answer.** The cache status with `purged`: the number of entries removed on PostgreSQL, `-1` on Redis, where the group gets a new generation and its old entries expire with their TTL. A repeated purge removes nothing more.
- **Both backends.** As for a purge by model, the backend the flag does not select is purged too, best effort (`inactive_purge: failed` when that fails).
- **Flag off.** `404 feature_disabled`, so a group purge is never read as a purge of everything.

### What is stored and shown

- **The name is not stored with the answers.** It is hashed into the cache key with a keyed digest; PostgreSQL also keeps a 32-byte digest of organization, team and name per grouped answer, which a purge deletes by. Neither can be turned back into the name.
- **Response.** `X-Gateway-Cache-Group` echoes the group on a hit, a miss and a cache-only `504`. The cache key itself is never shown.
- **Logs.** The group name is not logged, as the cache key is not. A purge logs `semantic_cache_group_purged` with the team and the count.
- **Metrics.** `gateway_semantic_cache_total` keeps its `model` and `result` labels. The group is not a label: names are chosen by clients, so a label would have no bound on its values.
- **Redis.** A group adds no key of its own until it is purged; each purged group then keeps one small generation key.

### Where groups do not apply

- Routes without the chat answer cache (Messages, Responses, generateContent, embeddings and the other native routes) do not read the header or the key's group.
- An alias without a `semantic_cache` policy has no cache, so a group changes nothing there; the name is still checked.
- With `chat_cache_cross_tenant` and `share`, a group stays per team: answers stored in a group are replayed only for requests of the same team in the same group.

## Savings of a hit

A hit calls no provider, so it has no cost of its own. With `cache_hit_savings`, the gateway also records what the hit saved: the cost, the tokens and the latency of the provider call that produced the stored answer.

The number is a measurement, not an estimate. The call's usage and cost are kept with its answer when the answer is stored. A hit copies them into its own usage event. Nothing is priced when the hit is served.

### `cache_hit_savings` flag

| Field | Value |
| --- | --- |
| What it does | Stores each chat answer with the tokens, the valued cost and the latency of the call that produced it, and records them on every hit as what the hit saved, apart from spend |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A stored answer carries up to 1 KiB more, sealed with it. A hit's usage event records the saved cost, tokens and latency; the usage query, the request journey, request events and three counters show them. A hit still spends nothing. No extra provider call |
| When off | Answers are stored without the record, hits record no saving, and the saving metrics of the usage query answer `400 feature_disabled`. Savings recorded earlier stay in the database |
| Requires | `semantic_cache`. A saved cost also needs [`usage_valuation`](/docs/features/usage-valuation/#usage_valuation-flag) and a price for the model when the answer is stored; without them the saved cost is unknown |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/cache_hit_savings` when `feature_management` is on |

```yaml
features:
  semantic_cache: true
  usage_valuation: true      # needed for a saved cost
  cache_hit_savings: true
```

The flag is an operator control and applies at run time. Turning it on needs no restart, and it applies on PostgreSQL and on the Redis backend alike.

### What is kept with an answer

When a provider answers and the answer is stored, the gateway stores this record with it:

| Kept | Taken from |
| --- | --- |
| Input and output tokens | The call's usage, as its usage event records it |
| Cached input and reasoning tokens | The same usage, when the provider reported them |
| Cost in USD | The request's [valuation](/docs/features/usage-valuation/) when the request ends, only when its state is `known`: the amount written to its usage event |
| Price source and time | The source of the rate that priced the call, and when it was valued |
| Latency | The call's time to complete, and its time to the first byte with `request_timing` |

With [`attempt_charge_lines`](/docs/features/usage-valuation/#charge-lines-per-provider-send), the cost of a retried or fallen-back request includes its earlier sends: that is what producing the answer cost.

The record also names the organization the call was made in. The record is sealed with the answer, with the same key. In PostgreSQL it is inside the encrypted `sealed` column of `gateway_semantic_cache`; in Redis it is inside the sealed entry. It holds no question, answer, key or team.

To store the record, the answer is written once the request's usage has been valued, a moment later than without the flag. The write still runs after the response, off the request path.

### What a hit records

A hit's usage event keeps the valuation it has today: no tokens, and a cost that is unknown with reason `cache_hit`, or a known zero with [`exact_chat_cache`](#a-hit-costs-nothing-and-is-visible). The saving is recorded beside it, in fields of its own:

| Field | Meaning |
| --- | --- |
| `avoided_input_tokens`, `avoided_output_tokens` | The stored call's input and output tokens |
| `cache_saving.cost_usd` | The stored call's cost, exactly as it was valued when it ran |
| `cache_saving.currency` | `USD`, set with the cost |
| `cache_saving.priced_at`, `cache_saving.price_source` | When the stored call was valued, and the source of its price |
| `cache_saving.cached_input_tokens`, `cache_saving.reasoning_tokens` | The stored call's provider prompt-cache reads and reasoning tokens, when reported |
| `cache_saving.latency_ms` | The stored call's time to complete minus the hit's own, never below zero |
| `cache_saving.ttfb_ms` | The same for the time to the first byte, when both were measured |

Every hit on the same answer records the same cost: each one avoided that call.

:::note[Savings are not spend]
A saving is never added to a cost, a budget, a quota, an allowance or a charge. Spend reports and `gateway_cost_usd_total` do not include it. It only says what the cache avoided.
:::

A hit by meaning still pays for the embedding of its question. That embedding is a request of its own, with its own usage event and cost. The saving is the stored call's whole cost; the embedding is not subtracted from it.

### When the saving is unknown

An unknown saving is recorded as empty, never as zero and never as an estimate.

| Case | Saved cost | Saved tokens | Saved latency |
| --- | --- | --- | --- |
| Answer stored before the flag was on, or by an earlier release | Unknown | From the stored answer's own usage block, when it has one | Unknown |
| The stored call was not valued: `usage_valuation` off, no price for its model, a request covered by a person's plan, or a retried request with an unanswered send | Unknown | Recorded | Recorded |
| A stream whose usage was not read (`stream_usage` off) | Unknown | From the stored answer's own usage block, when it has one | Recorded |
| An answer shared from another organization ([`chat_cache_cross_tenant`](#chat_cache_cross_tenant-flag) with `share: all`) | Unknown | From the stored answer's own usage block, when it has one | Unknown |

What a call cost one organization is not shown to another. A hit on an answer that another organization's call produced records no saving from that call.

A price that changes later does not change a saving. A hit on an answer stored at the old price records the old cost, because that is what the call cost. An answer stored after the change records the new cost.

### Read the savings

Savings are read with the [structured usage query](/docs/features/ask-ai/#the-structured-usage-query), `GET /api/v1/admin/analytics/query`, by any of its dimensions and time buckets. Group by `model` for the alias, by `team`, by `key_id` or by `organization`:

```bash
curl -s -b "$COOKIE_FILE" \
  "http://localhost:8080/api/v1/admin/analytics/query?group_by=model&bucket=day&metrics=cache_hits,saved_cost_usd,saved_cost_hits,saved_input_tokens,saved_output_tokens,saved_latency_ms"
```

| Metric | Meaning |
| --- | --- |
| `cache_hits` | Requests answered by a gateway cache |
| `saved_cost_usd` | Sum of the saved costs the hits recorded, as an exact decimal |
| `saved_cost_hits` | Hits behind that sum. `cache_hits` minus `saved_cost_hits` hits saved an unknown cost |
| `saved_input_tokens`, `saved_output_tokens` | Sums of the hits' avoided tokens |
| `saved_latency_ms` | Sum of the saved latency the hits recorded |
| `saved_latency_hits` | Hits behind that sum |

A sum is `null`, never `0`, when no hit of the group recorded that value.

The answer carries `currency: "USD"` and a `savings_note`. The query filters by the reader's teams and organization like every other usage query, so one organization never sees another's savings. Each metric needs the flag; without it the query answers `400 feature_disabled`.

`cache_hits` also counts hits of the [exact cache](/docs/features/exact-cache/) for embeddings and moderations. Those record no saved cost, so they count as hits with an unknown saving. Add `operation=chat` to read the chat answer cache alone, as the console does.

The other places a saving appears:

- **Console.** The **Usage** view has a **What did cache hits save?** table of chat requests, by alias, team or key, for the selected range and filters. A group whose hits recorded no saved cost reads **Unknown**.
- **Request journey.** The hit's record is the `cache_saving` object of its event.
- **Request events.** A hit's line has `cache.saved`, the same object. See [request events](/docs/features/request-events/).
- **Dashboards.** The saving metrics can be added to a [dashboard](/docs/features/dashboards/) widget.

### Counters

| Metric | Counts |
| --- | --- |
| `gateway_semantic_cache_saved_tokens_total{model,type}` | The stored calls' tokens, per hit; `type` is `input` or `output` |
| `gateway_semantic_cache_saved_cost_usd_total{model}` | The stored calls' cost, per hit with a known saved cost |
| `gateway_semantic_cache_saved_latency_seconds_total{model}` | The latency the hits saved |

The three families appear once a hit has recorded a saving. `model` is the alias, as on `gateway_semantic_cache_total`. Keys, teams and cache groups are never labels. A hit with an unknown saving adds nothing to the cost counter, so the counter is a lower bound when some hits are unknown.

### How this differs from the estimates

The [cost optimization panel](/docs/features/optimization-insights/#cost-optimization-panel) and [optimization insights](/docs/features/optimization-insights/) also show a figure for the gateway cache. They multiply the avoided tokens by a price: today's catalog price, or an approved rate. That answers "what would these tokens cost now". `cache_hit_savings` answers "what did the avoided calls cost", from the record of each call.

### Upgrade

The flag adds three nullable columns to the usage events table (`saved_cost_usd`, `saved_latency_ms`, `cache_saving`), in schema step 447. Existing rows are not rewritten and read as unknown. The chat answer cache table is unchanged: the record lives inside the sealed answer.

During a rolling upgrade on Redis, a replica of the earlier release does not read an answer stored with a record: it sees a miss and calls the provider. Answers stored without a record are written as before and are read by both releases. Turn the flag on after every replica runs the new release to avoid those misses.

## Shared across replicas on Redis

PostgreSQL already shares the cache between replicas that use the same database and `admin.session_key_env`.

When you run Redis for the [exact cache](/docs/operate/cache-backends/), you can keep the chat cache there instead, so the database carries no cache traffic and every replica on the same Redis namespace shares hits.

### `distributed_semantic_cache` flag

| Field | Value |
| --- | --- |
| What it does | Keeps the chat answer cache in the configured Redis cache backend instead of PostgreSQL |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Every replica on the same Redis namespace shares hits and PostgreSQL carries no chat cache reads or writes; the shared cache starts empty; a boot with the flag on checks the connection and refuses to start if it fails |
| When off | The chat cache uses PostgreSQL; Redis entries expire with their TTL |
| Requires | `semantic_cache` and a **Redis** `cache_backend`; memory and Memcached are refused at load and on every flag or backend change |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/distributed_semantic_cache` when `feature_management` is on. It is an operator control |

```yaml
features:
  semantic_cache: true
  distributed_semantic_cache: true
cache_backend:
  backend: redis
  namespace: gateway_production
  url_env: GATEWAY_CACHE_URL     # rediss://user:password@host:6380/0
  key_env: GATEWAY_CACHE_KEY     # base64 of 32 random bytes, the same on every replica
  timeout: 250ms
  tls: {enabled: true}
```

Nothing else changes: the alias policy (`semantic_cache` on the model, TTL, threshold, scope, `max_input_chars`), client controls, headers, valuation and guardrail rules are the same as with PostgreSQL.

The connection, TLS, ACL and console management are those of the [cache backend](/docs/operate/cache-backends/); a console change of backend moves the chat cache with it. `distributed_exact_cache` is independent: either can be on without the other.

### How it is stored on Redis

Redis has no similarity search without a module (the stock `redis:7` image answers `unknown command 'FT._LIST'`), so the gateway keeps its own small index per bucket:

| Key | Content | TTL |
|---|---|---|
| `<namespace>:sc:e:<hmac>` | one answer: AES-GCM sealed body (up to 256 KiB), provider, expiry, the question's float32 vector and, with `cache_hit_savings`, the [record of its call](#what-is-kept-with-an-answer) (up to 1 KiB) | the alias TTL |
| `<namespace>:sc:i:<hmac>` | per bucket and vector size, a list with one sealed record per question: hash, expiry and an int8 copy of the vector with its rounding-error norm | extended to the longest TTL in it |
| `<namespace>:sc:epoch`, `<namespace>:sc:alias:<hmac>` | random generations; a purge replaces one | none |

**Names and values are sealed.** Every name is an HMAC and every value is sealed with a key derived from `cache_backend.key_env` and the key's own name (associated data included). So Redis sees neither questions, answers, aliases nor teams, and a value copied under another name does not open.

Replicas with a different `key_env` compute different buckets and names: a miss, never an error.

**Expiry.** Expiry is checked against the sealed timestamp as well as the Redis TTL, so a server that ignores TTLs never serves an expired answer.

### A lookup on Redis

A lookup is at most four bounded round trips:

1. the two generations;
2. the exact answer;
3. after the embedding, the bucket list;
4. one pipelined read of up to 8 candidates.

The int8 copy only bounds each candidate's similarity from above. The candidates are re-scored against their float32 vectors and an answer is served only when that exact score reaches `threshold`, as in PostgreSQL.

The int8 copy is four times smaller than float32. Measured on local Redis 7.4, for a full bucket of 500 questions of 1,536 dimensions:

| Copy read | Size | Time |
| --- | --- | --- |
| int8 | 0.79 MB | 1.1 ms |
| float32 | 3.1 MB | 1.9 ms |

### A store on Redis

A store writes the answer and appends its record with one `RPUSH`/`LTRIM` script, so concurrent replicas writing to a busy bucket never conflict.

- The list keeps the newest 500 records, or fewer when their vectors would make one read exceed 1 MiB (about 325 for 3,072 dimensions, 124 for 8,192).
- An older question leaves the list but still matches exactly until its TTL.
- Vectors of another size (an embeddings alias that falls back to a provider with other dimensions) go to their own list, so each list keeps its own bound.

### When Redis fails

The request never fails because of the cache. The first operation of a lookup decides:

1. If Redis does not answer within `cache_backend.timeout`, the request goes on as a **miss** (`X-Gateway-Cache: miss`), spends no embedding and stores nothing.
2. The failure counts as `result="error"` and logs `semantic_cache_backend_unavailable` (error class only, never the endpoint) at most once per 30 seconds with the number suppressed.
3. For the next 2 seconds the process skips Redis altogether (counted as `skipped`).
4. Then one request probes it again, so a black-holed server costs at most one timeout per 2 seconds.

Only lookups open this breaker. These are counted and logged but leave the cache on for every other bucket:

- a failed background write;
- a cancelled client request;
- one key the gateway cannot read (a reply past the frame bounds, a key of another type).

**At boot.** A boot with the flag on checks the connection, read, write and list primitives on keys of its own and refuses to start if they fail, like `distributed_exact_cache`.

**At run time.** Turning the flag on at runtime does not run that check: failures show up as misses and `error` counts.

### Status and purge on Redis

`GET /api/v1/admin/semantic-cache` reports `backend: redis`, `entries_known: false` and `entries: -1` per alias: there is no reliable inventory without scanning the server.

A purge replaces the alias generation (or the global one with no `?model=`); a [purge by group](#purge-a-group) replaces that group's generation. Every replica stops reading the old answers on its next lookup and they expire with their TTL; the response says `purged: -1`.

- **The other backend.** A purge also reaches the backend the flag does not select, best effort, so switching the flag later does not bring back answers you purged. If that second purge fails the response says `inactive_purge: failed` (the answers there expire with their TTL).
- **Wildcard aliases.** On Redis the generation belongs to the declared models[] entry, so purging one concrete name of a wildcard alias also invalidates the other names that wildcard served (PostgreSQL removes only that name). Purging `openai/*` rotates that wildcard and every declared entry under the prefix, matching the PostgreSQL prefix delete.
- **Failure.** A Redis failure part way through answers 503; repeat the purge.

### Capacity is the server's

The gateway bounds each value (an answer of up to 256 KiB plus its vector, a bucket list of up to 1 MiB) and each read, but not the number of buckets. Every combination of scope, history and parameters is its own bucket and lives up to the alias TTL (24 hours at most).

Set `maxmemory` with `volatile-lru` (or `allkeys-lru`) on the Redis server: every cache key has a TTL except the generations, and an evicted generation only turns its answers into misses.

:::caution[`noeviction`]
With `noeviction`, a full server also stops the exact cache's writes.
:::

These keys are outside the exact cache's slot budget (`max_entries`, `max_bytes`), which still bounds only the exact cache.

### Trust

Values are authenticated, so a client of the same Redis without the key cannot plant or alter an answer; tampering only produces misses.

Redis remains trusted infrastructure, as for the exact cache: someone who can write to it can delete entries, fill it, or put back an old generation to make a purged answer reachable again until it expires.

Use TLS, a private network and an ACL limited to the namespace prefix, with these commands:

```text
GET GETRANGE SET RPUSH LTRIM LRANGE PTTL PEXPIRE EVAL/EVALSHA
```

### Differences from PostgreSQL, all on the safe side

- When more than 8 candidates bound above the best exact score, the best of the 8 read is served (still at or above `threshold`, maybe not the highest).
- Buckets of very large vectors compare fewer than 500 questions.
- Counts are unknown.
- The answer is served with the same headers; `X-Gateway-Cache-Similarity` is the exact float32 score.

### Turning the flag on and off

Turning the flag on starts with an empty shared cache; PostgreSQL entries are not copied and stay there until they expire. Turning it off goes back to PostgreSQL; Redis entries expire with their TTL.

## Threshold calibration

Absolute similarity depends on the embeddings model. Measured with nomic-embed-text v1.5 (llama.cpp):

| Pair | Similarity |
|---|---|
| "What is the capital of France?" ~ "what's the capital city of France?" | 0.973 |
| "How do I reverse a list in Python?" ~ "How can I reverse a Python list?" | 0.978 |
| "What is the capital of France?" ~ "Tell me the capital of France" | 0.956 |
| "Is it safe to take ibuprofen with alcohol?" ~ "... paracetamol ..." | 0.831 |
| "Convert 10 USD to EUR" ~ "Convert 100 USD to EUR" | 0.823 |
| "What is the weather in Paris today?" ~ "... London ..." | 0.798 |
| "What is the capital of France?" ~ "... Germany?" | 0.767 |
| "Qual é a capital da França?" ~ "What is the capital of France?" | 0.746 |

With this model, 0.9 separates paraphrases from pairs that change the meaning: a different medicine, a different amount, a different city.

:::caution[A high similarity does not prove the answer fits]
For questions whose meaning depends on a number or a name, use the exact cache (without `embedding_model`). When you change the embeddings model, measure again with the similarity header.
:::

## Limits

- On aliases with an output guardrail, only non-streaming responses populate the cache.
- Chat Completions only. Responses, Messages and native Gemini proceed without the cache.
- Each miss with `embedding_model` costs one extra embedding, which counts toward the key's RPM and quota.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `DELETE /api/v1/admin/semantic-cache` | Deletes every chat cache entry, one alias's with `?model=`, or one team's [cache group](#purge-a-group) with `?team=&group=` |
| `GET /api/v1/admin/keys/{id}/cache-only` | Reads a key's [cache-only setting](#the-key-setting) and its version |
| `PUT /api/v1/admin/keys/{id}/cache-only` | Sets a console key's cache-only setting with its current version |
| `GET /api/v1/admin/keys/{id}/cache-group` | Reads a key's [cache group](#the-key-group) and its version |
| `PUT /api/v1/admin/keys/{id}/cache-group` | Sets or removes a console key's cache group with its current version |

## See also

- [Exact cache](/docs/features/exact-cache/): embeddings and moderation.
- [Cache backends](/docs/operate/cache-backends/).
- [Valuation](/docs/features/usage-valuation/): how hits show up in cost.

## Conditional aliases

If the answer alias or embedding alias declares [target conditions](/docs/features/conditional-routing/), semantic answer caching is bypassed. This preserves the routing boundary instead of claiming unproved cross-condition hits.

Existing unconditional profiles remain unchanged; auto-router example-vector memoization has its own bounded private context namespace.
