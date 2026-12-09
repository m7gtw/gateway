---
title: "IBM watsonx.ai, SAP Generative AI Hub and NVIDIA Triton as providers"
description: "Three new provider presets: watsonx.ai with an IBM Cloud API key, an SAP AI Core orchestration deployment, and a Triton server you run."
date: 2026-12-04
author: team
category: article
tags: [providers, configuration]
docs:
  - title: IBM watsonx.ai
    href: /docs/features/providers/#ibm-watsonxai
  - title: SAP Generative AI Hub (SAP AI Core)
    href: /docs/features/providers/#sap-generative-ai-hub-sap-ai-core
  - title: NVIDIA Triton Inference Server
    href: /docs/features/providers/#nvidia-triton-inference-server
  - title: Automatic pricing and the manual price book
    href: /docs/features/automatic-pricing/
draft: false
---

m7gtw gains three provider presets: `watsonx`, `sap_ai_core` and `triton`. Each is a connection in the `providers:` list, and a model alias points at it like at any other provider. Clients keep calling Chat Completions.

## IBM watsonx.ai

The `watsonx` preset calls watsonx.ai's text chat and text embeddings APIs. Chat streams, takes tools and `response_format`, and reports usage. Embeddings take a string or a list of up to 1,000 strings.

The connection uses the new auth type `ibm_iam`: the gateway exchanges your IBM Cloud API key for an IAM token and caches it. `auth.project` is required.

```yaml
providers:
  - id: watsonx
    preset: watsonx
    base_url: https://us-south.ml.cloud.ibm.com
    auth: {type: ibm_iam, project: 00000000-0000-0000-0000-000000000000}
models:
  - id: granite
    targets: [{provider: watsonx, model: ibm/granite-3-8b-instruct}]
```

The API key goes in `WATSONX_API_KEY` by default. Prices come from the community cost map's watsonx rates; a model it does not list needs a manual price book entry.

## SAP Generative AI Hub

The `sap_ai_core` preset calls an orchestration deployment of SAP AI Core. One deployment serves every model of the hub with one schema, so one connection reaches all of them and the target model is the hub's model name. Chat streams, takes tools and `response_format`, and reports usage.

It uses the new auth type `oauth_client_credentials`, with the service key's `clientid` and token URL. The `clientsecret` goes in `AICORE_CLIENT_SECRET` by default. Every call carries the `AI-Resource-Group` header: `default` unless `headers` sets another group.

```yaml
providers:
  - id: sap
    preset: sap_ai_core
    base_url: https://api.ai.prod.eu-central-1.aws.ml.hana.ondemand.com/v2/inference/deployments/d1234567890abcde
    auth:
      type: oauth_client_credentials
      client_id: "sb-00000000-0000-0000-0000-000000000000!b12345|aicore!b540"
      token_url: https://my-subaccount.authentication.eu10.hana.ondemand.com/oauth/token
    headers: {AI-Resource-Group: default}
```

SAP prices the hub in capacity units under your contract, so an alias on this connection needs a [manual price book](https://m7gtw.com/docs/features/automatic-pricing/) entry to be valued. Without one, its cost stays unknown. A `tool_choice` other than `auto` is refused, since the orchestration service lets the model choose.

## NVIDIA Triton Inference Server

The `triton` preset calls a Triton server you run, through its generate extension: `POST /v2/models/<model>/generate`, and `generate_stream` for streaming. It works with any model that takes `text_input` and returns `text_output`. Chat only.

```yaml
providers:
  - id: triton
    preset: triton
    base_url: http://triton.internal:8000
models:
  - id: llama-triton
    targets: [{provider: triton, model: vllm_model}]
```

The gateway reads the model's metadata, cached for 5 minutes, and sends `max_tokens`, `temperature`, `top_p`, `seed`, `stop` and the penalties as the inputs the model declares, or as request parameters otherwise. A model that declares its token-count outputs reports usage; other models report none, and the usage stays unknown rather than zero. A server you run has no published price, so a manual price book entry values its calls.

The model's chat template is not applied, and tools, images and `tool` messages are refused with `422`. If your Triton runs its OpenAI-compatible frontend, use a plain `openai` connection to it instead.

The three presets have no feature flag and are in the Community edition.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
