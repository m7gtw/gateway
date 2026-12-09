---
title: "Speech: whole clips, voice discovery and three more providers"
description: "The speech route can hold a clip until it is complete, list the voices a key may use, and reach Amazon Polly, Azure AI Speech and Gemini text to speech."
date: 2026-12-04
author: team
category: article
tags: [providers, configuration, feature-flags]
docs:
  - title: Speech
    href: /docs/features/speech/
  - title: Whole clips only
    href: /docs/features/speech/#whole-clips-only
  - title: Voice discovery
    href: /docs/features/speech/#voice-discovery
  - title: Speech providers
    href: /docs/features/speech/#providers
draft: false
---

The speech route, `/v1/audio/speech`, gains five things, each behind its own flag: delivery of whole clips only, a route that lists voices, and three more providers. The request stays the OpenAI one on every provider.

## Whole clips only

Some clients cannot use part of a clip: they store the file, or play it only when complete. With `speech_buffer` on, an alias can hold the answer until the provider finished the clip.

```yaml
features:
  speech_buffer: true
models:
  - id: tts-whole
    capabilities: [audio_speech]
    speech:
      delivery: buffer
      buffer_max_mib: 32
    targets: [{provider: openai, model: tts-1}]
```

A whole clip is answered with its `Content-Length`. A clip the provider cut answers `502 stream_interrupted` with no audio byte, and its cost is recorded as unknown. A clip longer than `buffer_max_mib` (default 32, 1 to 256) answers `502 speech_buffer_exceeded`. The setting is per alias, so one deployment can stream on one alias and buffer on another.

## Voice discovery

With `speech_voices` on, `GET /v1/audio/voices` lists the voices of the speech aliases a key may use, per provider.

```sh
curl -sS "https://gateway.example.com/v1/audio/voices?model=tts" -H "Authorization: Bearer $GATEWAY_KEY"
```

Each list comes from the first of three places: the alias's own `speech.voices`; the provider's voice list (ElevenLabs, Amazon Polly, Azure AI Speech), kept five minutes per replica; or the voices the provider documents for the model (OpenAI, Gemini). A target that cannot be listed is named in `unavailable` with its reason. The listing is not an inference request: nothing is charged.

## Three more providers

| Provider | Flag | Protocol | Notes |
| --- | --- | --- | --- |
| Amazon Polly | `speech_polly` | `polly` | Signed with SigV4; the target's model is the engine; `mp3` or `opus` |
| Azure AI Speech | `speech_azure` | `azure_speech` | SSML built from the request; `speed` becomes the prosody rate |
| Gemini text to speech | `speech_gemini` | `gemini` | Streamed; `pcm` or `wav` only; charged by the tokens the clip reports |

```yaml
features:
  speech_polly: true
providers:
  - id: polly
    protocol: polly
    base_url: https://polly.us-east-1.amazonaws.com
    auth: {type: aws_sigv4, region: us-east-1}
models:
  - id: tts-polly
    capabilities: [audio_speech]
    targets: [{provider: polly, model: neural}]
```

A member of the request the provider has no equivalent for is refused with `422 unsupported_on_provider` before anything is sent, never dropped or approximated. A text Gemini refuses to speak answers `422 speech_refused` without counting a provider failure.

The five flags are off by default, are Community flags, require `audio_speech` and apply without a restart. [Speech](https://m7gtw.com/docs/features/speech/) has each provider's settings and limits.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
