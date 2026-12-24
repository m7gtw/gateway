# Routing and resilience

Providers go down, slow down and change their prices. With more than one target per alias, the gateway chooses where to send each request and tries another one when the first fails, without the app noticing.

## What's available

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **Fallback** | Transport error, 429 or 5xx before the first byte, or a target that cannot express the request: tries the next target. Stateless Responses included | (always) | [Below](#fallback-across-translation-refusals) and [Routing and admission](routing-and-admission.md) |
| **Semantic fallback** | Alternative targets for context overflow or a content policy refusal | [`semantic_fallbacks`](routing-strategies.md#semantic_fallbacks-flag) | [Strategies](routing-strategies.md) |
| **Context window check** | Skips a target whose declared `max_input_tokens` the request clearly exceeds, before any provider call, then the next target or the context fallback | [`context_window_check`](context-window-check.md#context_window_check-flag) | [Context window check](context-window-check.md) |
| **Weight** | Splits traffic between targets by weight | [`weighted_routing`](routing-and-admission.md#weighted_routing-flag) | [Routing and admission](routing-and-admission.md) |
| **Latency** | Prefers the target that responded fastest, with periodic probing of the others | [`latency_routing`](latency-routing.md#latency_routing-flag) | [Latency](latency-routing.md) |
| **Cost and load** | Prefers the cheapest or the least busy target | [`routing_strategies`](routing-strategies.md#routing_strategies-flag) | [Strategies](routing-strategies.md) |
| **Conditional targets** | Restricts eligible targets by authenticated key/team IDs and admitted tags | [`conditional_routing`](conditional-routing.md#conditional_routing-flag) | [Conditional routing](conditional-routing.md) |
| **Request attributes on targets** | Restricts eligible targets by what the request carries: tools, images, streaming and its output limit, as typed choices with no expression | [`request_attribute_routing`](conditional-routing.md#request_attribute_routing-flag) | [Conditional routing, request attributes](conditional-routing.md#request-attributes) |
| **Tags** | The client asks for a target by tag, such as region or quality | [`tag_routing`](routing-strategies.md#tag_routing-flag) | [Strategies](routing-strategies.md) |
| **Automatic routing** | Chooses the model by the meaning or the difficulty of the question (locally or with a classifier model), on Chat Completions, Messages and Responses, and shows the savings per key | [`auto_routing`](auto-routing.md#auto_routing-flag) | [Automatic routing](auto-routing.md) |
| **Session hold on auto routes** | Keeps a conversation on the tier or route that served it, so a short follow-up does not drop it to a cheaper model and throw the provider's prompt cache away | [`auto_route_session_hold`](auto-routing.md#auto_route_session_hold-flag) | [Automatic routing, session hold](auto-routing.md#session-hold) |
| **Auto-route tuning from logged prompts** | Proposes route examples and keyword rules from the requests a router already served, and replays a draft on them to show which requests move and what that costs, with no provider call | [`auto_route_tuning`](auto-routing.md#auto_route_tuning-flag) | [Automatic routing, tune from logged prompts](auto-routing.md#tune-from-logged-prompts) |
| **Tool-aware routing** | For coding agents and other tool loops: reads what the tools returned and moves the session to a stronger model after repeated failures and back after the work passes, with holds so the provider's prompt cache is not thrown away on every turn | [`tool_aware_routing`](auto-routing.md#tool_aware_routing-flag) | [Automatic routing, trajectory strategy](auto-routing.md#trajectory-strategy) |
| **Circuit breaker** | Stops sending traffic to a failing target for a while | [`circuit_breaker`](resilience.md#circuit_breaker-flag), [`resilience_management`](resilience-management.md#resilience_management-flag) | [Resilience](resilience.md) |
| **Concurrency cap** | A bounded queue and a cap on concurrent requests per target | [`destination_limits`](routing-and-admission.md#destination_limits-flag) | [Routing and admission](routing-and-admission.md) |
| **Retries** | Bounded retries on the same target, with jitter, before falling back; chat, Messages, Responses, embeddings, moderations, rerank | [`inference_retries`](inference-retries.md#inference_retries-flag) | [Retries](inference-retries.md) |
| **Request parameters** | Per-target defaults, overrides, an output-token ceiling and removed parameters (by name or by path), applied to each attempt; asks for a reasoning summary; refuse or drop what a translated target does not support | [`request_parameter_policy`](request-parameter-policy.md#request_parameter_policy-flag) | [Request parameter policy](request-parameter-policy.md) |
| **Attempt timeout** | Bounds how long each provider attempt may take to start answering, so a hung target hands over to the next one inside the total deadline | [`attempt_timeouts`](network-configuration.md#attempt_timeouts-flag) | [Network and timeouts](network-configuration.md#attempt-timeout) |
| **Emergency stop** | Cuts off all inference, on every replica, with one command | (always) | [Incident response](incident-response.md) |

## Set up and test a route

1. Open **Model catalog → Edit routing**, choose a **Routing** preset and review its settings. Select **Apply preset**, then fill in any new targets using their provider's upstream model names.
2. Set the order in **Fallback targets**, adjust weights and strategy in **Routing and health**, or edit the clocks and retry policy in **Timeouts and retries**. Use **Preview** to check the API body and YAML before saving.
3. Run **Test it** on the saved alias. The routing path shows the destination and outcome of each observed attempt. **Test targets** probes each target independently and shows those results beside the destinations in the editor. Either test can use provider credit. Reload the catalog and retest after routing changes made elsewhere.

| Preset | Targets and strategy | Retry and timeout settings |
|---|---|---|
| Single target | Keeps the first target, clears weights and semantic fallbacks, uses the default strategy | Clears retries and attempt timeout, inherits the request timeout |
| Fallback | Uses the declared target order and clears weights | One attempt per target, `request_timeout: 120s`, `attempt_timeout: 20s` |
| Load balance | Sets every `targets[].weight` to `1`. After the weighted first choice, the remaining targets keep their declared order | Same as Fallback |
| Fallback + retries | Uses the declared target order and clears weights | Same clocks as Fallback, with `retry.max_attempts: 2` per target, `initial_backoff: 100ms` and `max_backoff: 2s` |

Load balance requires [weighted routing](routing-and-admission.md#weighted_routing-flag), and Fallback + retries requires [inference retries](inference-retries.md#inference_retries-flag) and an eligible capability. The per-attempt timeout takes effect when [attempt timeouts](network-configuration.md#attempt-timeout) are enabled. Latency, adaptive, affinity and canary routing use their own controls.

Presets fill existing settings in the editor. They take effect when you save. Health and circuit labels reflect the available destination observations for the saved configuration. Alias tests report provider attempts in execution order, including retries. When there are more than 64 attempts, the report keeps the first 63 and the final attempt. A target skipped before dispatch has no attempt entry.

## Fallback across translation refusals

An alias can mix protocols: an OpenAI target and a Gemini target, for example. Each target's encoder accepts only what its API can express; Gemini has no `logprobs`, Anthropic has no `seed`. When the target in turn cannot express the request, the gateway **skips it without calling the provider** and tries the next target. Nothing is sent, no slot or circuit-breaker probe is taken, and the skipped target counts as no attempt for valuation.

```yaml
models:
  - id: assistant
    targets:
      - {provider: gemini, model: gemini-2.5-flash}   # refuses logprobs
      - {provider: openai, model: gpt-4.1-mini}       # serves it
```

A chat request with `"logprobs": true` goes to the OpenAI target; the answer carries `X-Gateway-Provider: openai`. The log has one `upstream_attempt_skipped` record for the Gemini target, with `reason: translation_refused` and, when the refusal names a known request member, that name in `field` (never client text), and a `provider.chat.skipped` span; the OpenAI send has its usual `upstream_attempt`.

When **no** target accepts the request, the client gets `422 unsupported_on_provider`. With one target the message is that target's own refusal, as before. With several, it names the first and the last:

```json
{"error": {"code": "unsupported_on_provider",
  "message": "No target of this model accepted the request. First refusal (gemini): logprobs is not supported by the Gemini API; last refusal (anthropic): logprobs is not supported by the Anthropic Messages API"}}
```

- This applies to every route that goes through the canonical chat format: chat, and Messages, Responses and Gemini requests translated for a target of another protocol.
- [`unsupported_parameters: drop`](request-parameter-policy.md#unsupported-parameters-refuse-or-drop) still removes such fields instead of skipping the target; the skip happens only when the target would refuse.
- An ingress refusal (`422 unsupported_translation`, such as `previous_response_id` on a translated Responses request) is about the client's dialect, not a target, and is not skipped.
- The native adapters of other operations (embeddings, images, audio) still answer 422 from the target that refuses.

## Responses fallback

`/v1/responses` falls back like chat when the request is **stateless**: transport error, 429 or 5xx before the first byte moves it to the next target, and [weights and strategies](routing-and-admission.md#how-weights-work) choose the first target. A request that continues or creates provider state keeps the declared order and a single send, at the provider that holds the state:

- `previous_response_id` or `conversation` (with [`responses_lifecycle`](capabilities.md#responses_lifecycle-flag) or [`conversations`](capabilities.md#conversations-flag), the signed ID names the provider, and the request goes only there);
- `background` mode, a stored `prompt`, an `item_reference` input, a reasoning item without `encrypted_content`, a content part with `file_id`;
- containers and hosted tools (code interpreter, file or web search, MCP, image generation, computer use); only `function` and `custom` tools run at the client.

`store: true` does not pin the request: the client only receives the ID of the send that succeeded, and its signed ID names the provider that served it. A failed send may still leave a stored response at its provider, which nothing references.

Responses translated for a non-OpenAI target were already stateless (their decoder refuses stored state with 422), so they now fall back too. The same rule decides whether a Responses request may be [retried](inference-retries.md#what-is-never-retried).

## What doesn't happen

- Once the response has started arriving, there is no retry or fallback: a stream is never repeated.
- Stateful Responses (`previous_response_id`, `conversation`, background, containers, hosted tools) stay on the provider that holds the state.
- A fallback or retry after the provider has received the request can be billed twice; this shows up in usage as attempts.
