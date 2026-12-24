---
title: "Inference flags"
description: "Each family of inference routes has its own flag. A route whose flag is off does not exist for anyone: it responds 404 feature_disabled before reading the bo..."
---

Each family of inference routes has its own flag. A route whose flag is off does not exist for anyone: it responds `404 feature_disabled` before reading the body, counting RPM or calling the provider. That way you expose only what you want to offer.

| Capability | Flag | Route | Shipped `config/gateway.yaml` |
| --- | --- | --- | --- |
| `chat` | `chat_completions` | `/v1/chat/completions` | `true` |
| `responses` | `openai_responses` | `/v1/responses` | `true` |
| `messages` | `anthropic_messages` | `/v1/messages` | `true` |
| `generate_content` | `gemini_generate_content` | `/v1beta/models/{alias}:generateContent` and `:streamGenerateContent` | `true` |
| `embeddings` | `embeddings` | `/v1/embeddings` | `true` |
| `images` | `image_generation` | `/v1/images/generations` | `true` |
| `image_edits` | `image_generation` | `/v1/images/edits` | `true` |
| `audio_speech` | `audio_speech` | `/v1/audio/speech`; with `speech_voices`, `GET /v1/audio/voices` | `true`; `speech_voices: false` |
| `audio_transcriptions` | `audio_transcriptions` | `/v1/audio/transcriptions` | `true` |
| `video` | `video_generation` | `/v1/videos/generations` | `true` |
| `rerank` | `rerank` | `/v1/rerank` | `true` |
| `moderations` | `moderations` | `/v1/moderations` | `true` |
| `decisions` | `openai_decisions` | `/v1/decisions` | `true` |
| `systemone` | `systemone_decisions` | `/v1/systemone` | `true` |
| `gemini_decisions` | `gemini_decisions` | `/v1beta/decisions` | `true` |
| `interactions` | `gemini_interactions` | `/v1beta/interactions`, `/v1/interactions` and the stored interaction's read, cancel and delete | `false` |
| `fine_tuning` | `fine_tuning` | `/v1/fine_tuning/jobs` and the job's operations | `false` |

The console uses the same table to show which endpoints are available and which scopes to offer when you create a key.

## How it works

- The Community route flags for Playground inference default to on. Set a route flag to `false` to disable it, or check its compiled default in the [flag reference](/docs/reference/variables/).
- **A flag is not a permission.** Turning on a route authorizes no one: the key still needs the route's scope, the alias in its list and the team policy.
- **`GET /v1/models`** lists only active, authorized aliases with at least one capability turned on. An alias without `capabilities` serves only `chat`.
- **Aliases with several capabilities:** turning one off does not turn off the others.
- **Latent configuration:** with the flag off, the configuration is still validated (credential, protocol, target and path).
- **No restart:** with [`feature_management`](/docs/features/console/#feature_management-flag), flags change from the console (**Settings & sources**) or the API, with versioning, auditing and propagation to the replicas.
- Turning a route off does not interrupt streams that have already started.

Options within a family, such as an image in a chat's content, do not have their own flag. To restrict them per team, use [plans](/docs/features/entitlements/) and [team policies](/docs/features/access-control/#teams-and-team-policy).

### Every route flag in the table

Each flag in the table follows the same contract. The compiled and shipped defaults are listed in the [flag reference](/docs/reference/variables/).

| Field | Value |
| --- | --- |
| What it does | Exposes the route family named in its row |
| Default | The table lists the shipped value. See the [flag reference](/docs/reference/variables/) for each compiled default. |
| When on | The route exists; a call still needs the route's scope, the alias in the key's list and the team policy |
| When off | The route responds `404 feature_disabled` before reading the body, counting RPM or calling the provider; the configuration is still validated, and streams already started are not interrupted |
| Requires | An alias with the matching capability. `fine_tuning` also requires `batches` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/{id}` (the flag name as `id`) when `feature_management` is on |

```yaml
features:
  chat_completions: true
```

The eight flags below also have a block of their own. All eight are on in the shipped `config/gateway.yaml` and change at run time.

#### `chat_completions` flag

| Field | Value |
| --- | --- |
| What it does | Exposes the Chat Completions passthrough, `/v1/chat/completions` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The route serves aliases with the `chat` capability (an alias without `capabilities` serves only `chat`); a call still needs the `route:chat` scope, the alias in the key's list and the team policy |
| When off | `/v1/chat/completions` responds `404 feature_disabled` before reading the body, counting RPM or calling the provider; streams already started are not interrupted |
| Requires | Nothing else. `evals`, [`preserve_chat_body`](#preserve_chat_body-flag) and [`playground_streaming`](/docs/features/playground/#playground_streaming-flag) require this flag, so the configuration is refused while one of them is on and this one is off |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/chat_completions` when `feature_management` is on |

```yaml
features:
  chat_completions: true
```

#### `openai_responses` flag

| Field | Value |
| --- | --- |
| What it does | Exposes the native OpenAI Responses passthrough, JSON and SSE, at `/v1/responses` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The route serves aliases with the `responses` capability; a call still needs the route's scope, the alias in the key's list and the team policy |
| When off | `/v1/responses` responds `404 feature_disabled` before reading the body, counting RPM or calling the provider; streams already started are not interrupted |
| Requires | Nothing else. `responses_lifecycle`, `conversations` and `containers` require this flag (for example `containers requires openai_responses`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/openai_responses` when `feature_management` is on |

```yaml
features:
  openai_responses: true
```

#### `anthropic_messages` flag

| Field | Value |
| --- | --- |
| What it does | Exposes the native Anthropic Messages passthrough at `/v1/messages` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The route serves aliases with the `messages` capability; a call still needs the route's scope, the alias in the key's list and the team policy |
| When off | `/v1/messages` responds `404 feature_disabled` before reading the body, counting RPM or calling the provider; streams already started are not interrupted |
| Requires | Nothing else. `native_skills` and `message_batches` require this flag (`native_skills requires anthropic_messages`, `message_batches requires batches and anthropic_messages`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/anthropic_messages` when `feature_management` is on |

```yaml
features:
  anthropic_messages: true
```

#### `gemini_generate_content` flag

| Field | Value |
| --- | --- |
| What it does | Exposes the native Gemini GenerateContent passthrough and its SSE stream: `/v1beta/models/{alias}:generateContent` and `:streamGenerateContent` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The routes serve aliases with the `generate_content` capability; a call still needs the route's scope, the alias in the key's list and the team policy |
| When off | Both routes respond `404 feature_disabled` before reading the body, counting RPM or calling the provider; streams already started are not interrupted |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/gemini_generate_content` when `feature_management` is on |

```yaml
features:
  gemini_generate_content: true
```

#### `embeddings` flag

| Field | Value |
| --- | --- |
| What it does | Exposes the embedding inference passthrough at `/v1/embeddings` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The route serves aliases with the `embeddings` capability; a call still needs the route's scope, the alias in the key's list and the team policy |
| When off | `/v1/embeddings` responds `404 feature_disabled` before reading the body, counting RPM or calling the provider |
| Requires | Nothing else. `vector_stores` requires this flag (`vector_stores requires embeddings`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/embeddings` when `feature_management` is on |

```yaml
features:
  embeddings: true
```

#### `audio_transcriptions` flag

| Field | Value |
| --- | --- |
| What it does | Exposes the audio transcription passthrough at `/v1/audio/transcriptions` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The route serves aliases with the `audio_transcriptions` capability; a call still needs the route's scope, the alias in the key's list and the team policy |
| When off | `/v1/audio/transcriptions` responds `404 feature_disabled` before reading the body, counting RPM or calling the provider |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/audio_transcriptions` when `feature_management` is on |

```yaml
features:
  audio_transcriptions: true
```

#### `video_generation` flag

| Field | Value |
| --- | --- |
| What it does | Exposes the video generation passthrough at `/v1/videos/generations` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The route serves aliases with the `video` capability; a call still needs the route's scope, the alias in the key's list and the team policy |
| When off | `/v1/videos/generations` responds `404 feature_disabled` before reading the body, counting RPM or calling the provider |
| Requires | Nothing else. `quota_video` requires this flag, with `quota_media` and `durable_usage` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/video_generation` when `feature_management` is on |

```yaml
features:
  video_generation: true
```

#### `rerank` flag

| Field | Value |
| --- | --- |
| What it does | Exposes the document reranking passthrough at `/v1/rerank` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The route serves aliases with the `rerank` capability; a call still needs the route's scope, the alias in the key's list and the team policy |
| When off | `/v1/rerank` responds `404 feature_disabled` before reading the body, counting RPM or calling the provider |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/rerank` when `feature_management` is on |

```yaml
features:
  rerank: true
```

## Optional Chat body preservation

`preserve_chat_body` is an opt-in formatting option, disabled by default, under `chat_completions`. Its YAML/API/console control uses the existing operational flag manager. It preserves eligible original Chat JSON after authorization and unchanged-body checks; other calls retain existing encoding. Disabling this option does not disable Chat. Review the [eligibility and CPU/allocation tradeoff](/docs/operate/http-input-limits/#chat-json-and-optional-byte-preservation) before enabling it.

### `preserve_chat_body` flag

| Field | Value |
| --- | --- |
| What it does | Sends the original Chat Completions request bytes when the model and body are unchanged |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Eligible original Chat JSON is preserved after authorization and unchanged-body checks; the extra validation costs CPU and can reduce encoding allocations |
| When off | Every Chat call keeps the existing encoding; Chat itself stays on |
| Requires | `chat_completions`, else configuration validation fails with `preserve_chat_body requires chat_completions` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/preserve_chat_body` when `feature_management` is on |

```yaml
features:
  chat_completions: true
  preserve_chat_body: true
```

## Turning off and reverting

- To turn a route off, save `false` in the console or change the YAML and roll out.
- Reverting the override returns to the YAML value (which is `false` if the flag is omitted).
- Before going back to an older gateway version, remove from the YAML the flags it does not know.

## See also

- [Capabilities and routes](/docs/features/capabilities/).
- [Keys, teams and roles](/docs/features/access-control/).
- [Configuration parity](/docs/reference/configuration-parity/).
