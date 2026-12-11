---
title: "Capabilities and routes"
description: "A capability is something a model (alias) can do: chat, generate an image, transcribe audio. You declare the capabilities of each alias, and the gateway acce..."
---

A **capability** is something a model (alias) can do: chat, generate an image, transcribe audio. You declare the capabilities of each alias, and the gateway accepts a request only if the alias declares that route's capability.

That way, nobody calls `/v1/images/generations` on a text model by mistake and gets an obscure error from the provider: the gateway responds `422 capability_unsupported` before any call.

## Routes and capabilities

| Capability | Route | Format | Body limit | Flag |
|---|---|---|---|---|
| `chat` | `/v1/chat/completions` | Chat Completions, with streaming | 1 MiB | [`chat_completions`](/docs/reference/inference-flags/#every-route-flag-in-the-table) |
| `responses` | `/v1/responses`; `/v1/responses/compact` compacts a context window ([compaction](#compaction)) | OpenAI Responses, with streaming | 8 MiB | [`openai_responses`](/docs/reference/inference-flags/#every-route-flag-in-the-table) |
| `messages` | `/v1/messages` | Anthropic Messages, with streaming | 8 MiB | [`anthropic_messages`](/docs/reference/inference-flags/#every-route-flag-in-the-table) |
| `generate_content` | `/v1beta/models/{alias}:generateContent` and `:streamGenerateContent` | Native Gemini | 8 MiB | [`gemini_generate_content`](/docs/reference/inference-flags/#every-route-flag-in-the-table) |
| `embeddings` | `/v1/embeddings` | JSON | 8 MiB | [`embeddings`](/docs/reference/inference-flags/#every-route-flag-in-the-table) |
| `images` | `/v1/images/generations` | JSON | 8 MiB | [`image_generation`](/docs/features/image-generation/#image_generation-flag) |
| `image_edits` | `/v1/images/edits` | JSON or multipart with `image`/`image[]` files; see [image generation and edits](/docs/features/image-generation/) | 8 MiB | [`image_generation`](/docs/features/image-generation/#image_generation-flag) |
| `audio_speech` | `/v1/audio/speech`; `GET /v1/audio/voices` lists voices ([`speech_voices`](/docs/features/speech/#speech_voices-flag)) | JSON; audio response, streamed as it arrives ([speech](/docs/features/speech/)) | 8 MiB | [`audio_speech`](/docs/features/speech/#audio_speech-flag) |
| `audio_transcriptions` | `/v1/audio/transcriptions` | multipart with `file` | 8 MiB | [`audio_transcriptions`](/docs/reference/inference-flags/#every-route-flag-in-the-table) |
| `moderations` | `/v1/moderations` | JSON | 8 MiB | [`moderations`](/docs/features/moderations/#moderations-flag) |
| `rerank` | `/v1/rerank` | JSON | 8 MiB | [`rerank`](/docs/reference/inference-flags/#every-route-flag-in-the-table) |
| `video` | `/v1/videos/generations` | JSON | 8 MiB | [`video_generation`](/docs/reference/inference-flags/#every-route-flag-in-the-table) |
| `decisions` | `/v1/decisions` | OpenAI Decisions | 8 MiB | [`openai_decisions`](/docs/features/decisions/#openai_decisions-flag) |
| `systemone` | `/v1/systemone` | System One (TypeSafe, Cloudflare, vLLM Semantic Router) | 8 MiB | [`systemone_decisions`](/docs/features/decisions/#systemone_decisions-flag) |
| `gemini_decisions` | `/v1beta/decisions` | Gemini Decisions (`gemini-decision-1`); see [decisions](/docs/features/decisions/#gemini-decisions) | 8 MiB | [`gemini_decisions`](/docs/features/decisions/#gemini_decisions-flag) |
| `interactions` | `/v1beta/interactions` and `/v1/interactions` | Gemini Interactions, native on the Gemini API only, alone on the alias; see [file inputs](/docs/features/file-inputs/#the-interactions-api) | 8 MiB | [`gemini_interactions`](/docs/features/file-inputs/#gemini_interactions-flag) |

Every route flag is off when omitted from the YAML and changes at run time. A route whose flag is off answers `404 feature_disabled` before reading the body, counting RPM or calling the provider; the full contract, and the value each flag has in the shipped `config/gateway.yaml`, is in [Inference flags](/docs/reference/inference-flags/#every-route-flag-in-the-table).

The body limits are the built-in defaults; `network.max_request_body_mib` changes them for every route and `models[].max_request_body_mib` for one alias (1 to 64 MiB). See [request body limits](/docs/operate/http-input-limits/#request-body-limits).

Every route requires a key with the route's scope (`route:chat`, `route:embeddings`...) and the alias on the key's allowlist. An alias without `capabilities` serves only `chat`.

## Declaring capabilities on an alias

```yaml
models:
  - id: assistant
    capabilities: [chat, responses]
    targets: [{provider: openai, model: gpt-4.1-mini}]
  - id: rerank-default
    capabilities: [rerank]
    targets:
      - provider: my-reranker
        model: bge-reranker
        paths: {rerank: /rerank}     # routes without an OpenAI convention need the path
```

For `video` and `rerank`, which have no standard path in the OpenAI format, the target declares the provider's path in `paths`.

Moderation has its own page with requests, the response fields and the errors: [Moderation](/docs/features/moderations/).

## What is translated

The gateway swaps the `model` for the provider's name and passes the rest through. When the provider does not speak the route's format, the **protocol adapter** translates the request and the response. Anything without an equivalent is refused with 422 before the call, never silently ignored.

The four text routes (Chat Completions, Responses, Messages and GenerateContent) reach every text provider through one canonical format: see [protocol translation](/docs/features/protocol-translation/).

| Protocol | Translated capabilities |
|---|---|
| `openai` | native `chat` and `responses`; `chat` on the Responses API and `responses` on Chat Completions with the target's `api` (`auto` picks per request); `messages` and `generate_content` |
| `anthropic` | `chat`, `responses` and `generate_content`, and native `messages` |
| `gemini` | `chat`, `messages`, `responses`, native `generate_content`, embeddings (Vertex AI), `audio_speech` on the Gemini API (`speech_gemini`), and native `interactions` on the Gemini API (`gemini_interactions`). File parts and their slices reach it on every one of these routes ([file inputs](/docs/features/file-inputs/)) |
| `bedrock` | `chat`, `messages`, `responses` and `generate_content` (Converse), and embeddings |
| `cohere` | `chat`, `messages`, `responses` and `generate_content`, `embeddings`, and `rerank` (Cohere v2) |
| `sagemaker` | `chat` |
| `oci` | `chat` |
| `elevenlabs` | `audio_speech` |
| `polly` | `audio_speech` (`speech_polly`) |
| `azure_speech` | `audio_speech` (`speech_azure`) |
| `deepgram` | `audio_transcriptions` |
| `stability`, `replicate`, `fal`, `bfl` | `images` |
| `runway` | `video`, as an asynchronous job |

What each translation covers and refuses is in [providers](/docs/features/providers/).

## Native APIs

For SDKs that expect a provider's original format, the gateway serves the native routes without translating when every target of the alias speaks that format: it swaps only the `model` and the credential. An alias with another provider among its targets is translated instead ([protocol translation](/docs/features/protocol-translation/)).

### OpenAI Responses

```yaml
features: {openai_responses: true}
models:
  - id: assistant
    capabilities: [responses]
    targets: [{provider: openai, model: gpt-4.1-mini}]
```

Tools, stream events, and usage pass through as received. Without the [`responses_lifecycle` flag](#responses_lifecycle-flag), `previous_response_id` and `conversation` require a single-target alias, and `background: true` is refused. With it, response IDs are signed by the gateway and unlock:
- retrieval and cancellation;
- background mode;
- continuation on aliases with several targets.

With `responses_lifecycle` on, a raw provider ID in `previous_response_id` still passes to the provider in single-tenant mode.

With [organization admins](/docs/features/organization-admins/) on as well, it answers `404 response_not_found` before the provider, on `/v1/responses` and `/v1/responses/input_tokens`: every organization's responses live in the same provider account, so only the key's own signed IDs continue a response. A provider whose answers lack `"object": "response"` gets no signed IDs, so its responses cannot be continued in that mode.

In multi-tenant mode, a request naming stored state the gateway cannot attribute answers `422 provider_state_not_isolated` with the setting that fixes it:

- a raw `previous_response_id` without `responses_lifecycle`;
- a raw `conversation` without [`conversations`](#conversations-flag);
- a container ID without [`containers`](/docs/features/containers/#containers-flag);
- an item reference input or a reasoning item by ID without `encrypted_content`;
- a provider file the request reads (`input_file`/`input_image` `file_id`; a Chat Completions `file` part's `file_id`);
- on `/v1/messages`, a `container` ID (omit it and the provider creates a new container), a `file` source or a `container_upload`;
- on Gemini GenerateContent, a `cachedContent` or a `fileData.fileUri` (contents, system instruction or function response parts).

File IDs in replayed output (citations, annotations, code-execution results) are not refused.

A Responses request is retried and falls back to the next target only when it is stateless: no `previous_response_id`, `conversation`, `prompt` or `background`, only client-side tools, and no input item that lives at one provider (an `item_reference`, a reasoning item without `encrypted_content`, a `file_id`). Anything else is sent once, to one target, because it may run tools or read state at that provider.

#### `responses_lifecycle` flag

| Field | Value |
| --- | --- |
| What it does | Retrieves, deletes and cancels stored Responses and continues them on multi-target aliases through signed, key-bound response IDs; enables background mode |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Response IDs come back signed by the gateway and bound to the calling key; another key's ID is reported as missing. The signature uses the session key (`admin.session_key_env`) |
| When off | The stored-response routes (`/v1/responses/{id}` and its operations) answer `404 feature_disabled`; `previous_response_id` and `conversation` require a single-target alias, and `background: true` is refused. In multi-tenant mode a raw `previous_response_id` answers `422 provider_state_not_isolated` |
| Requires | `openai_responses`; the configuration is refused with `responses_lifecycle requires openai_responses` otherwise. A caller needs `route:responses`; with [plan entitlements](/docs/features/entitlements/) on, the team's plan must include it |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/responses_lifecycle` when `feature_management` is on |

```yaml
features:
  openai_responses: true
  responses_lifecycle: true
```

### Compaction

`POST /v1/responses/compact` is the provider's Responses compaction: send a long context window and get back a shorter one to continue from. The answer is a `response.compaction` object whose `output` is the compacted window: an encrypted `compaction` item that carries the earlier state, plus the items the provider kept. Send that `output` as-is, followed by the next user message, as the `input` of your next `/v1/responses` call.

It is a model call like any other, so everything that applies to `/v1/responses` applies to it:

- the `openai_responses` flag, a key with `route:responses` and an alias that declares `responses`;
- the key's RPM and concurrency, model rate limits, budgets and TPM, settled at the answer's `usage`;
- input and output guardrails, request ceilings, usage and cost recording, the request log and traces.

There is no setting of its own. Turn on Responses and the route answers:

```yaml
features: {openai_responses: true}
models:
  - id: assistant
    capabilities: [responses]
    targets: [{provider: openai, model: gpt-5.1}]
```

```bash
curl -sS "$GATEWAY_URL/v1/responses/compact" \
  -H "Authorization: Bearer $GATEWAY_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"assistant","input":[{"role":"user","content":"Plan a trip to Lisbon."},{"role":"assistant","content":"Day 1: Alfama. Day 2: Belém."}]}'
```

| Field | What it does |
| --- | --- |
| `model` | Required. The alias, as on `/v1/responses` |
| `input` | The window to compact: a string or an array of Responses input items. It must fit the model's context window |
| `instructions` | Optional system instructions, passed to the provider |
| `previous_response_id` | Optional. With `responses_lifecycle`, a gateway response ID is sent to the provider that holds it, even on an alias with several targets |

What the gateway refuses before any provider call:

- `stream: true` or `background: true`: `422 unsupported_response_mode`, since the provider answers a compaction as one JSON object;
- an alias whose target would be translated through Chat Completions: `422 capability_unsupported`, since the chat format has no compaction. Use a target that speaks the Responses API natively;
- a target whose own Responses path (`targets[].paths.responses`) does not end in `/responses`: `422 capability_unsupported`. A path that does gets `/compact` appended, before any query string.

A compaction stores nothing at the provider, so without `previous_response_id` it falls back to the next target and retries like a stateless `/v1/responses` request. When an output guardrail blocks the answer, the client gets a `response.compaction` whose window is the refusal message alone, with the provider's usage.

### Anthropic Messages

An alias with `capabilities: [messages]` on an `anthropic` provider serves `/v1/messages` in the native format, with the connection's `anthropic-version` and the gateway's credential. This is the path for Claude Code ([providers](/docs/features/providers/#claude-code)). An Anthropic alias serves one capability: `messages` (native), or `chat`, `responses` or `generate_content` (translated).

### Tools that name a model

A provider tool can make the provider call a second model inside the same request: the Anthropic advisor tool (`advisor_20260301`) names its advisor in `model`, and the Responses `image_generation` tool names its image model. That model is checked like the top-level `model`, before the model rate counter, guardrails, the budget reservation and any provider call:

- The name is a gateway model name, not a provider ID. The key's allowed models (which carry the team policy and the organization ceiling) and the model aliases apply exactly as for the top-level model. A name outside them answers `403 model_forbidden`, an unknown one `404 model_not_found`; both name the tool, for example `tool advisor_20260301 (tools[1].model)`.
- The named model must serve the tool's capability (`messages` for the advisor, `images` for `image_generation`; otherwise `422 capability_unsupported`), must not be auto-routed, and must have a target at the provider of every target of the request (`422 tool_model_unavailable`), because the provider runs it in the same account. Each attempt sends the tool with that target's provider model name, re-encoded by the gateway, so a repeated `model` member cannot carry a second name past the check.
- [Request ceilings](/docs/features/request-ceilings/) bound the advisor's own `max_tokens`: it is set, or lowered, to the output ceiling. An output ceiling below 1,024 tokens (the advisor's minimum), an effort ceiling, or any ceiling with `image_generation` answers `422 request_ceiling_unsupported`.
- Under [budgets or TPM limits](/docs/features/budgets-and-tpm/#tools-that-name-a-model) the request is reserved for every model it reaches, each at its own approved rate, and settled with each part the answer reports: the advisor's `usage.iterations`, the image tool's `tool_usage.image_gen`. It must bound the tool's calls (`max_uses`, `max_tool_calls`), and a tool model without an approved rate is refused before any call.
- The [cost](/docs/features/usage-valuation/#tools-that-name-a-model) is the sum of the parts, each at its model's published rate; the request log lists each part, and a part without a price leaves the cost unknown, never zero.
- Any other tool that names a model answers `422 tool_model_unsupported`, on these routes and on Chat Completions, Gemini GenerateContent and Interactions, which have no such tool. A translated alias refuses provider tools outright.

There is no flag to turn this off: it is an authorization check. A client that put a provider model ID in the tool now names a gateway model (often the same string). Batch lines (`/v1/batches`, `/v1/messages/batches`, provider batches) are checked when the file is created and again when each line runs; [native passthrough](/docs/features/passthrough/) refuses these tools.

### Gemini GenerateContent

An alias with `capabilities: [generate_content]` on a `gemini` provider serves `/v1beta/models/{alias}:generateContent` and `:streamGenerateContent?alt=sse` in the native format. The provider key goes only in the `x-goog-api-key` header. The alias is part of the path, so it uses only letters, digits, dots, dashes and underscores, on any provider.

## Conversations

With the `conversations` flag, the gateway serves OpenAI's Conversations API and the Responses `conversation` parameter, even on aliases with several targets.

- **Gateway IDs:** every conversation comes back as `conv_gw1.…`, a signed ID that carries the provider and the owner, which is the key's team. An ID from another team, tampered with, or raw returns 404 without calling the provider. The signature uses the session key (`admin.session_key_env`); changing that key makes old conversations unreachable.
- **Creation:** `POST /v1/conversations` accepts `model` to choose the provider when the key reaches more than one.
- **Items:** new items go through the input guardrails.

```python
conv = client.conversations.create(items=[{"role": "user", "content": "My name is Ana."}],
                                   extra_body={"model": "assistant"})
client.responses.create(model="assistant", conversation=conv.id, input="What is my name?")
```

### `conversations` flag

| Field | Value |
| --- | --- |
| What it does | Serves the OpenAI Conversations API (`/v1/conversations` and its items) and the `conversation` parameter of Responses on multi-target aliases, through signed conversation IDs owned by the key's team |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Conversations come back as signed `conv_gw1.…` IDs; an ID from another team, tampered with, or raw returns 404 without calling the provider. New items go through the input guardrails |
| When off | Every `/v1/conversations` route answers `404 feature_disabled`. In multi-tenant mode a raw `conversation` on Responses answers `422 provider_state_not_isolated` |
| Requires | `openai_responses`; the configuration is refused with `conversations requires openai_responses` otherwise. A caller needs `route:responses`; with [plan entitlements](/docs/features/entitlements/) on, the team's plan must include it |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/conversations` when `feature_management` is on |

```yaml
features:
  openai_responses: true
  conversations: true
```

## Multimodal and limits

- **Chat with image or audio:** the JSON parts pass through as received. The gateway does not fetch URLs or convert media, and the chat body limit (1 MiB unless [configured](/docs/operate/http-input-limits/#request-body-limits)) restricts embedded media.
- **Concurrency:** inference shares the configured per-instance generation/body admission limits (`network.max_inflight_requests`, `max_buffered_request_mib`), with a default 512 generation slots. Multipart uploads are read into memory. The optional boot flag `stream_admission` allows separately bounded detached relays; full relay room keeps the generation slot, so the relay cap is not the total open-stream cap. See [network controls](/docs/operate/network-configuration/#stream-relay-admission).
- **Fallback:** happens on a transport error, 429, or 5xx before the first byte of the response, and when a target cannot express the request in its protocol (skipped without a call). Stateful `responses` requests are the exception ([Responses fallback](/docs/features/feature-routing/#responses-fallback)).

## Other API families

Beyond per-alias capabilities, the gateway also serves:
- [Realtime](/docs/features/realtime/), [Files and Batches](/docs/features/batches/), and [fine-tuning](/docs/features/fine-tuning/);
- [Containers](/docs/features/containers/) and [vector stores](/docs/features/vector-stores/);
- [OCR](/docs/features/ocr/);
- [A2A agents](/docs/features/a2a-agents/), [AG-UI agents](/docs/features/ag-ui-agents/) and [MCP tools](/docs/features/mcp-execution/);
- the public [evals](/docs/features/evals/) API.

## See also

- [Providers](/docs/features/providers/): what each adapter covers.
- [Protocol translation](/docs/features/protocol-translation/): any client route to any text provider.
- [Decisions](/docs/features/decisions/): the bridge between OpenAI Decisions and System One.
- [Inference flags](/docs/reference/inference-flags/): the flag for each capability.
