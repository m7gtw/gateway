---
title: "Providers and models"
description: "Switching providers, or using several at once, shouldn't require changing your apps' code. In m7gtw, apps call an alias (chat-default, summary, embeddings),..."
---

Switching providers, or using several at once, shouldn't require changing your apps' code. In m7gtw, apps call an **alias** (`chat-default`, `summary`, `embeddings`), and the operator decides which provider and model serve it behind the scenes.

- For the OpenAI format, the response comes out the same no matter where it came from.
- The table below lists each feature of this area, its flag and the page that covers it.

## What's available

| Feature | What it does | Flag | Learn more |
|---|---|---|---|
| **Provider presets** | Ready-made connections for OpenAI, Anthropic, Gemini, Vertex AI, Bedrock, Azure, Mistral, Groq, Cohere, DeepSeek, xAI, OpenRouter, Together, Fireworks and others, 134 presets in all, created in **Providers → Add provider** | [`provider_management`](/docs/features/providers/#provider_management-flag) | [Providers](/docs/features/providers/) |
| **Chat Completions translation** | A chat alias can point to Anthropic, Gemini or Vertex, Bedrock, Cohere, SageMaker or OCI, or to the OpenAI Responses API; the adapter translates the request and the response | (per protocol) | [Capabilities](/docs/features/capabilities/) |
| **Any route to any provider** | Messages, Responses and GenerateContent clients reach OpenAI, Anthropic, Gemini, Cohere and Bedrock models through one canonical format, with what cannot cross refused or announced | `anthropic_messages`, `openai_responses`, `gemini_generate_content` ([route flags](/docs/reference/inference-flags/#every-route-flag-in-the-table)) | [Protocol translation](/docs/features/protocol-translation/) |
| **Native APIs** | Anthropic Messages (`/v1/messages`), Gemini GenerateContent and OpenAI Responses in their original format, for SDKs that expect it, such as Claude Code | `anthropic_messages`, `gemini_generate_content`, `openai_responses` ([route flags](/docs/reference/inference-flags/#every-route-flag-in-the-table)) | [Capabilities](/docs/features/capabilities/) |
| **Media** | Image, speech, transcription and video, with adapters for ElevenLabs, Deepgram, Stability, Replicate, Fal, Black Forest Labs and Runway | [`image_generation`](/docs/features/image-generation/#image_generation-flag), [`audio_speech`](/docs/features/speech/#audio_speech-flag), `audio_transcriptions` and `video_generation` ([route flags](/docs/reference/inference-flags/#every-route-flag-in-the-table)) | [Capabilities](/docs/features/capabilities/) |
| **Speech** | Clips streamed as they arrive, a cut clip told to the client and recorded as a failure, whole clips only per alias, voice discovery, and Amazon Polly, Azure AI Speech and Gemini text to speech | [`audio_speech`](/docs/features/speech/#audio_speech-flag); [`speech_buffer`](/docs/features/speech/#speech_buffer-flag), [`speech_voices`](/docs/features/speech/#speech_voices-flag), [`speech_polly`](/docs/features/speech/#speech_polly-flag), [`speech_azure`](/docs/features/speech/#speech_azure-flag), [`speech_gemini`](/docs/features/speech/#speech_gemini-flag) (off by default) | [Speech](/docs/features/speech/) |
| **Cloud identity** | Bedrock and SageMaker with an AWS profile, Vertex with Google ADC, OCI with an API key; the credential stays where it is. Bedrock can use a VPC endpoint or proxy declared in the YAML | (per provider) | [Providers](/docs/features/providers/#custom-endpoint) |
| **Maritaca AI** | Sabiá models on Chat Completions, the Responses API and the Batch API; each call priced from Maritaca AI's BRL price list (cached input, night hours, Flex and Batch) and recorded in USD and BRL | [`price_source_maritaca`](/docs/features/maritaca/#price_source_maritaca-flag) |
| **Vertex AI Priority PayGo** | A Gemini on Vertex AI connection at `global`, `us` or `eu` asks Google for the priority tier on every generation call; each answer is valued at the tier Google reports | [`vertex_priority_paygo`](/docs/features/providers/#vertex_priority_paygo-flag) | [Providers](/docs/features/providers/#vertex-ai-priority-paygo) |
| **Local inference** | Model servers you host as pools of replicas: llama.cpp with Metal, MLX and Ollama on a Mac, vLLM on NVIDIA through Docker or Kubernetes, or any of them on the CPU. The gateway health-checks each replica, routes by replica load, and can start, stop and restart them; each GPU capability has its own flag | [`local_inference`](/docs/features/local-inference/#local_inference-flag), [`local_inference_gpu`](/docs/features/local-inference/#local_inference_gpu-flag), [`local_inference_metal`](/docs/features/local-inference/#local_inference_metal-flag), [`local_inference_nvidia`](/docs/features/local-inference/#local_inference_nvidia-flag), [`local_inference_mig`](/docs/features/local-inference/#local_inference_mig-flag) | [Local inference](/docs/features/local-inference/) |
| **Model discovery** | Lists a connection's models and prepares disabled aliases for review; wildcard aliases | [`provider_model_discovery`](/docs/features/providers/#provider_model_discovery-flag), [`catalog_onboarding`](/docs/features/automatic-pricing/#catalog_onboarding-flag) | [Providers](/docs/features/providers/) |
| **Model aliases** | Another client name for a canonical model (`alias_of`), with its targets, policies and access; granting the canonical model grants the alias, not the reverse | [`model_aliases`](/docs/features/model-aliases/#model_aliases-flag) | [Model aliases](/docs/features/model-aliases/) |
| **Moving aliases** | A name such as `claude-sonnet-latest` that serves the newest declared version of a model family on one provider (`follows`), recording the resolved model on usage and reporting every change | [`model_follows`](/docs/features/model-aliases/#model_follows-flag) | [Moving aliases](/docs/features/model-aliases/#moving-aliases-follows) |
| **Codex model picker** | The Codex CLI's `/model` picker lists the Responses aliases the key may call, in the CLI's own catalog shape | [`codex_model_catalog`](/docs/features/providers/#codex_model_catalog-flag) | [Providers](/docs/features/providers/#codex-model-picker) |
| **Model catalog** | Public metadata (context, parameters, price) from OpenRouter, DeepInfra, the community cost map and models.dev | [`external_model_catalog`](/docs/features/automatic-pricing/#external_model_catalog-flag) | [Automatic pricing](/docs/features/automatic-pricing/) |
| **Account model discovery** | Lists the models your OpenAI, Anthropic, Gemini, Groq and xAI accounts can use, with the configured provider credentials; requires `external_model_catalog` | [`authenticated_provider_catalog`](/docs/features/automatic-pricing/#authenticated_provider_catalog-flag) | [Automatic pricing](/docs/features/automatic-pricing/) |
| **Public model research** | Original licensed offers, same-offer filters, provider/selected/workload comparison, attributed coding/value and source lifecycle/history/RSS; no inference grant | [`model_registry`](/docs/features/public-model-research/#model_registry-flag) and independently cataloged research flags ([research surfaces and controls](/docs/features/model-registry/#research-surfaces-and-controls)) | [Research registry](/docs/features/public-model-research/) |
| **Public model Hub** | Explicit safe alias publication, anonymous metadata only and separate audited unpublish action; no inference authorization | [`public_model_hub`](/docs/features/model-registry/#public_model_hub-flag) | [Model registry](/docs/features/model-registry/) |
| **Public hub listings** | Opt-in listing of published MCP servers, A2A agents and skills (published registry revision only) next to models; allowlisted fields, no URLs, credentials or grants | [`public_hub_mcp_servers`](/docs/features/public-hub/#public_hub_mcp_servers-flag), [`public_hub_agents`](/docs/features/public-hub/#public_hub_agents-flag), [`public_hub_skills`](/docs/features/public-hub/#public_hub_skills-flag) | [Public hub](/docs/features/public-hub/) |
| **Connection test** | A real call to a model from the console, before releasing the alias | (console, admin) | [Console](/docs/features/console/) |
| **Decisions** | OpenAI Decisions and System One (TypeSafe, Cloudflare, vLLM Semantic Router) with explicit translation | [`openai_decisions`](/docs/features/decisions/#openai_decisions-flag), [`systemone_decisions`](/docs/features/decisions/#systemone_decisions-flag) | [Decisions](/docs/features/decisions/) |

## One alias with two providers

```yaml
providers:
  - {id: openai, protocol: openai, base_url: https://api.openai.com/v1, api_key_env: OPENAI_API_KEY}
  - {id: anthropic, protocol: anthropic, base_url: https://api.anthropic.com/v1, api_version: "2023-06-01", api_key_env: ANTHROPIC_API_KEY}
models:
  - id: chat-default
    targets:
      - {provider: openai, model: gpt-4o-mini}
      - {provider: anthropic, model: claude-haiku-4-5}
```

The app calls `chat-default`. If OpenAI fails before responding, the gateway tries Anthropic, and the app receives the response in the same format. Details in [routing and resilience](/docs/features/feature-routing/).
