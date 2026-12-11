---
title: "Other APIs"
description: "Besides chat, the gateway serves the other API families that SDKs expect, with the same controls: key, team, quotas, logs and trace."
---

Besides chat, the gateway serves the other API families that SDKs expect, with the same controls: key, team, quotas, logs and trace.

| API | What it does | Flag | Learn more |
|---|---|---|---|
| **Responses** | The OpenAI Responses API with state, retrieval, cancellation and background mode | `openai_responses`, `responses_lifecycle` | [Capabilities](/docs/features/capabilities/) |
| **Compaction** | `/v1/responses/compact`: a long Responses context window made shorter, metered like any model call | `openai_responses` | [Compaction](/docs/features/capabilities/#compaction) |
| **Conversations** | Conversations with signed IDs, owned by a team | `conversations` | [Capabilities](/docs/features/capabilities/) |
| **Realtime** | Real-time voice and text over WebSocket, with ephemeral tokens for the browser | `realtime`, `realtime_client_secrets` | [Realtime](/docs/features/realtime/) |
| **Files and Batches** | Files and batches in the OpenAI format, run by the gateway itself against any provider | `batches` | [Batches](/docs/features/batches/) |
| **Fine-tuning** | Fine-tuning jobs owned by a team | `fine_tuning` | [Fine-tuning](/docs/features/fine-tuning/) |
| **Containers** | OpenAI code execution containers, isolated per team | `containers` | [Containers](/docs/features/containers/) |
| **Vector stores** | Text and file ingestion and similarity search, per team | `vector_stores` | [Vector stores](/docs/features/vector-stores/) |
| **OCR** | Text extraction from documents in the Mistral OCR format | `ocr` | [OCR](/docs/features/ocr/) |
| **Moderation** | The OpenAI Moderation API: text, lists of texts and images, scored per harm category | `moderations` | [Moderation](/docs/features/moderations/) |
| **Embeddings, rerank** | The standard routes, with the capability declared per alias | `embeddings`, `rerank` | [Capabilities](/docs/features/capabilities/) |
| **Token counting** | `/v1/messages/count_tokens` and `/v1/responses/input_tokens` | (with the native API) | [Capabilities](/docs/features/capabilities/) |
