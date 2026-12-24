---
title: "Playground"
description: "The Playground lets you try a model right in the console: chat, compare up to three models side by side with the same question, generate an image or audio, a..."
---

The Playground lets you try a model right in the console: chat, compare up to three models side by side with the same question, generate an image or audio, ask a decision model typed questions, and copy ready-made code to take to your app.

- The console session sends as you in the selected team. The gateway applies its configured models, policies and limits.
- [Evaluation tracing](/docs/features/evaluation-tracing/#the-session-playground) adds the Playground origin to these requests. To test a key's restrictions, choose **More → Test with a specific key**.
- Flag: `playground`. Optional types and controls have additional flags.

| Flag | What it adds |
| --- | --- |
| `playground` | Session inference in the Playground, including Chat and Compare |
| `playground_streaming` | The option to receive the response as a stream |
| `playground_images` | Attach one image (PNG, JPEG or WebP, up to 512 KiB) per session |
| `playground_media` | Images, Image edits, Speech, Transcription, Embeddings, Video, Rerank and Moderation in **Endpoint** |
| `guardrail_compliance` | The Compliance tab, to test [guardrails](/docs/features/guardrails/#compliance-testing) |
| `playground_decisions` | [Decisions](#decisions) types for aliases with a decision capability |
| `playground_parameters` | Top-p, stop sequences, seed, reasoning effort and response format in Chat and Compare ([request parameters](#request-parameters)) |
| `playground_message_cost` | The [cost of each answer](#cost-per-message), from the gateway's valuation |
| `playground_tools` | [Tools](#tools) in Chat: your own functions, MCP tools and code mode |
| `playground_dialects` | Chat in the [Responses and Messages](#responses-and-messages) dialects, next to Chat Completions |
| `playground_prompts` | Load a [registry prompt](#prompts) revision with its variables, and versioned Get code |
| `playground_prompt_variants` | [Prompt variants](#prompt-variants): revisions of one prompt side by side, an experiment from a variant, and a trace's request reopened with its variables (requires `playground_prompts`) |
| `playground_request_options` | [Request options](#request-options): add guardrails, usage tags and vector-store context to a request |
| `playground_compare_turns` | [Multi-turn Compare](#multi-turn-compare): follow-up questions to every model with its own history |
| `playground_agent_builder` | [Build, test and connect an agent](#agent-builder) |
| `playground_save_session` | [Save a session](#save-a-session) as a prompt revision or an eval case |
| `playground_realtime` | The [Realtime](#realtime-and-voice) workspace for text and voice over the realtime WebSocket |
| `playground_decision_media` | [Decisions media](#decisions-media-and-box-questions): images in OpenAI Decisions, Gemini audio, video and PDF, several files, System One box questions |
| `playground_cost_details` | Each provider send's [charge line](#cost-per-message) next to the cost |
| `playground_stream_content` | Tool calls and audio in the stream, [spoken answers and the structured-output view](#spoken-answers-and-structured-output) |

The Playground and all `playground_*` flags default to on in Community and Enterprise. In custom YAML, an omitted flag follows its required flags. For example, disabling `ui` suppresses omitted Playground flags, and disabling `chat_completions` suppresses omitted `playground_streaming`.

The menu requires `playground:use`. An endpoint appears when its route is enabled and the selected team has a callable alias, A2A agent or MCP server for it.

### Playground feature flags

Every flag below has a compiled default of `false` when the YAML omits it, and changes at run time: in YAML, from the console (**Settings & sources**) or with `PUT /api/v1/admin/features/<flag>` when `feature_management` is on. The gateway refuses to start with a flag on and a startup requirement off.

#### `playground` flag

| Field | Value |
| --- | --- |
| What it does | The **Playground** menu and console-session inference through the gateway's own routes. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each send is a real request of the key or team you send with: admitted, budgeted, billed and logged like any application request. |
| When off | No Playground menu, and none of the `playground_*` flags can be on. |
| Requires | `ui` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground` when `feature_management` is on |

```yaml
features:
  playground: true
```

#### `playground_streaming` flag

| Field | Value |
| --- | --- |
| What it does | The option to receive a Chat Completions text answer as a [stream](#stream). |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Stream text response** appears in Chat; the provider must accept `stream_options.include_usage`. |
| When off | Answers arrive whole. |
| Requires | `playground` and `chat_completions` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_streaming` when `feature_management` is on |

```yaml
features:
  playground_streaming: true
```

#### `playground_images` flag

| Field | Value |
| --- | --- |
| What it does | Attach one image (PNG, JPEG or WebP, up to 512 KiB) per session, sent as OpenAI image content. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The image goes with the request to the chosen alias; provider charges for image input apply. |
| When off | No image can be attached in Chat. |
| Requires | `playground` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_images` when `feature_management` is on |

```yaml
features:
  playground_images: true
```

#### `playground_media` flag

| Field | Value |
| --- | --- |
| What it does | The **Images**, **Image edits**, **Speech**, **Transcription**, **Embeddings**, **Video**, **Rerank** and **Moderation** endpoint options. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each media endpoint appears when its inference route is enabled and has a callable alias. |
| When off | The media, embedding, moderation and rerank types are hidden. |
| Requires | `playground`; each endpoint also needs its route flag |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_media` when `feature_management` is on |

```yaml
features:
  playground_media: true
```

### Playground option flags

Each of these flags adds the tab or control its section links to; with the flag off, that tab or control is not shown. These operator controls are enabled in the shipped configuration. The Compliance tab is enabled in the shipped configuration. In custom YAML, the omitted [`guardrail_compliance` flag](/docs/features/guardrails/#guardrail_compliance-flag) follows `guardrails` and `playground`.

"Requires" names the flags checked at startup first, then what the control also needs when you use it.

#### `playground_decisions` flag

| Field | Value |
| --- | --- |
| What it does | Adds the [Decisions](#decisions) tab: typed yes/no, choice and score questions to aliases with a decision capability (System One, Gemini Decisions, OpenAI Decisions), each through its own route |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The tab lists only enabled aliases with a decision capability whose route flag is on. Each answer shows the probabilities, confidence, request ID, browser time and cost; the gateway's decision validation, translation, budgets and valuation apply as for any client |
| When off | The Decisions tab is not shown, and `playground_decision_media` cannot be on |
| Requires | `playground` (otherwise `playground_decisions requires playground`); at use, an alias with a decision capability and its route flag (`openai_decisions`, `systemone_decisions` or `gemini_decisions`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_decisions` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_decisions: true
```

#### `playground_decision_media` flag

| Field | Value |
| --- | --- |
| What it does | Lets the Decisions tab send what the decision routes accept: images in OpenAI Decisions, audio, video and PDF in Gemini Decisions, several files, and System One box questions ([Decisions media](#decisions-media-and-box-questions)) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Up to 16 files per request, 4 MiB each and 5 MiB in all, kept only in the page's memory. Box questions are offered for System One aliases; only TypeSafe targets accept them, others refuse with `422` before any call |
| When off | The tab takes one image (up to 512 KiB) where its table allows it, OpenAI Decisions stays text only, and no box questions are offered |
| Requires | `playground` and `playground_decisions` (otherwise `playground_decision_media requires playground_decisions`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_decision_media` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_decisions: true
  playground_decision_media: true
```

#### `playground_parameters` flag

| Field | Value |
| --- | --- |
| What it does | Adds the [Request parameters](#request-parameters) group to Chat and Compare: top-p, stop sequences, seed, reasoning effort and response format (JSON object or JSON schema) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Only the fields you set go in the body and in Get code; an empty field leaves the provider's default. The alias's request parameter policy still applies: a target that cannot honor a parameter refuses the request (`422`) before any provider call, or drops it if the alias says so |
| When off | The group is not shown; **Maximum output tokens** and **Temperature** stay |
| Requires | `playground` (otherwise `playground_parameters requires playground`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_parameters` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_parameters: true
```

#### `playground_message_cost` flag

| Field | Value |
| --- | --- |
| What it does | Shows the [cost of each answer](#cost-per-message) in Chat, each Compare column and each Decisions call, from the gateway's own valuation |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The amount comes from the `X-Gateway-Cost-USD` header, a stream's `gateway_cost_usd` member, or the request's record for a role with `analytics:read`; otherwise the answer shows **unknown** with its reason. The console never estimates a cost |
| When off | No cost is shown next to the answers |
| Requires | `playground` (otherwise `playground_message_cost requires playground`); at use, the gateway's valuation: `server.response_headers.cost` or `server.response_headers.stream_cost`, or `usage_valuation` and `usage_analytics` for the request's record |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_message_cost` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_message_cost: true
```

#### `playground_cost_details` flag

| Field | Value |
| --- | --- |
| What it does | Lists the charge line of every provider send of a retried or fallen-back request next to its cost ([cost per message](#cost-per-message)) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | One line per send, read from the request's own record: the send number (the last marked final), provider and model, outcome and status, and its own amount or why it is unknown. Rates are never shown |
| When off | Only the request's cost is shown |
| Requires | `playground` (otherwise `playground_cost_details requires playground`); at use, `attempt_charge_lines` on the gateway |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_cost_details` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_cost_details: true
```

#### `playground_tools` flag

| Field | Value |
| --- | --- |
| What it does | Adds the [Tools](#tools) group to Chat and the [MCP tool call](#edit-images-message-agents-and-call-tools) endpoint |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The Playground never runs a tool by itself: each MCP or code-mode run is one explicit click through the gateway's MCP routes, sent once and never retried. Up to 8 function tools and 16 tools in all |
| When off | The Chat Tools group and MCP tool call endpoint are hidden |
| Requires | `playground` (otherwise `playground_tools requires playground`); at use, `mcp_registry` and `mcp_execution` for MCP tools and `mcp_code_mode` for code mode. Streaming with tools needs `playground_stream_content` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_tools` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_tools: true
```

#### `playground_stream_content` flag

| Field | Value |
| --- | --- |
| What it does | Shows tool calls and audio in Chat streams, [spoken answers and the structured-output view](#spoken-answers-and-structured-output) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Spoken answer** offers a voice: the request adds `modalities: ["text", "audio"]`, streamed as PCM16 or whole as WAV, and the audio stays in the page's memory. A JSON object or JSON schema answer shows as **Structured output** with a check made in the browser, a reading aid rather than a full JSON Schema validator |
| When off | Tools are not streamed (uncheck **Stream text response** to offer tools), and there are no spoken answers or structured-output view |
| Requires | `playground` (otherwise `playground_stream_content requires playground`); the structured-output view needs a response format from `playground_parameters`, and a spoken answer an alias that serves a model that speaks |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_stream_content` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_stream_content: true
```

#### `playground_dialects` flag

| Field | Value |
| --- | --- |
| What it does | Adds [Responses and Messages](#responses-and-messages) and [Gemini Interactions](#edit-images-message-agents-and-call-tools) to the Chat endpoint picker |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The picker offers each enabled route with an alias that declares its capability. Responses and Messages support streaming and tools where available. Gemini Interactions uses its own text composer and continuation controls |
| When off | Responses, Messages and Gemini Interactions are hidden in the endpoint picker |
| Requires | `playground` (otherwise `playground_dialects requires playground`); at use, [`openai_responses`](/docs/reference/inference-flags/#openai_responses-flag) for Responses, [`anthropic_messages`](/docs/reference/inference-flags/#anthropic_messages-flag) for Messages and `gemini_interactions` for Gemini Interactions |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_dialects` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_dialects: true
```

#### `playground_prompts` flag

| Field | Value |
| --- | --- |
| What it does | Adds the **Prompt** group to Chat: pick a [registry prompt](#prompts) and revision, fill its variables, render it into the Chat, and get versioned Get code |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Render and load** calls `POST /v1/prompts/{id}/render` with the inference key, which needs the `prompts:render` scope and the prompt's owning team; only the published revision renders. **Load prompts** lists the first 50 prompts the console role may read |
| When off | The group is not shown, and `playground_prompt_variants` cannot be on |
| Requires | `playground` (otherwise `playground_prompts requires playground`); at use, `prompt_registry`, `prompt_api_render` and a console role that reads prompts (`prompts:read`; outside global administrators, also `prompt_scoped_read`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_prompts` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_prompts: true
```

#### `playground_prompt_variants` flag

| Field | Value |
| --- | --- |
| What it does | Adds the [Prompt variants](#prompt-variants) tab: up to three revisions of one prompt side by side, each on its own model, an experiment from a variant, and a request span [reopened](#reopen-a-request) with its revision and variables |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each column renders through `POST /api/v1/admin/prompts/{id}/versions/{revision}/render` (no provider call, nothing stored) and is sent with the inference key, declaring `X-Gateway-Prompt-Id` and `X-Gateway-Prompt-Revision`. Reopening a request reads its captured content: it needs `content_sent:read` and is audited as `content_capture.read` |
| When off | The tab is not shown; `POST /api/v1/admin/prompts/{id}/versions/{revision}/render` and `GET /api/v1/admin/prompts/{id}/requests/{request_id}/variables` answer `404 feature_disabled` |
| Requires | `playground_prompts` (otherwise `playground_prompt_variants requires playground_prompts`), and so `playground`; at use, `prompt_registry`, `prompt_tracking` to reopen a request, and `evals` with `evals:manage` for **Run experiment** |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_prompt_variants` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_prompts: true
  playground_prompt_variants: true
```

#### `playground_request_options` flag

| Field | Value |
| --- | --- |
| What it does | Adds the [Request options](#request-options) group to Chat: guardrails your teams may add, usage tags from the allowed list, and context from a vector store the inference key may search |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each choice applies to the next sends in every API and appears in Get code. The gateway still checks the inference key: a guardrail its team may not add is refused with `403`, a tag outside the allowed list with `400`. A vector store search is a separate request with its own cost |
| When off | The group is not shown |
| Requires | `playground` (otherwise `playground_request_options requires playground`); at use, `request_guardrails`, `usage_tags` and `vector_stores`, one for each option |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_request_options` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_request_options: true
```

#### `playground_compare_turns` flag

| Field | Value |
| --- | --- |
| What it does | Makes Compare [multi-turn](#multi-turn-compare): each column keeps its own conversation, so a follow-up goes to every model with that model's own earlier answers |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A column whose request fails, stops early (`length`, `content_filter`) or asks for a tool keeps its earlier turns without this one. Up to 20 messages per column, then **New comparison** |
| When off | Each Compare sends one question with no history |
| Requires | `playground` (otherwise `playground_compare_turns requires playground`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_compare_turns` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_compare_turns: true
```

#### `playground_agent_builder` flag

| Field | Value |
| --- | --- |
| What it does | Offers the [Agent builder](#agent-builder) in Playground |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Authorized administrators can publish a static prompt, bind it to a Chat alias, test it, and issue a key scoped to the alias |
| When off | The Agent builder tab is hidden. Published aliases and keys continue to use their normal controls |
| Requires | `playground`. Saving uses `system_prompt`, `prompt_registry`, `prompt_management`, and `admin_model_editor`, with global model and prompt management permissions |
| Change it | YAML or at runtime in **Settings & sources** or with `PUT /api/v1/admin/features/playground_agent_builder` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_agent_builder: true
```

#### `playground_save_session` flag

| Field | Value |
| --- | --- |
| What it does | Adds **Save session** below a Chat conversation: save it as a new draft revision of a prompt, a new prompt, or an eval dataset item ([save a session](#save-a-session)) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The write uses the console session and CSRF token, never the inference key, and the gateway checks the rights again on every write. The system prompt and text turns are saved; tool calls, tool results, images and audio are left out |
| When off | No **Save session** is shown |
| Requires | `playground` (otherwise `playground_save_session requires playground`); at use, `prompt_registry` and `prompt_management` with a role that writes prompts, or `evals` with `evals:manage` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_save_session` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_save_session: true
```

#### `playground_realtime` flag

| Field | Value |
| --- | --- |
| What it does | Adds the [Realtime](#realtime-and-voice) tab: text or push-to-talk voice turns over the gateway's realtime WebSocket for one alias, with text or spoken answers and usage per response |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Connect** mints a token with the inference key that works only for that alias, for 10 minutes; the key never reaches the WebSocket. Up to 20 responses per session, each admitted, budgeted and recorded as a request (operation `realtime`); provider charges apply |
| When off | The tab is not shown |
| Requires | `playground` (otherwise `playground_realtime requires playground`); at use, `realtime`, `realtime_client_secrets` and an enabled alias with the `realtime` capability |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/playground_realtime` when `feature_management` is on |

```yaml
features:
  playground: true
  playground_realtime: true
```

## How to use it

1. Open **Playground**. If you can send as several teams, choose **Team**. A single team is selected automatically.
2. Choose an **Endpoint** and its **Model**, **Agent** or **MCP server**. The endpoint list reflects active routes and the selected team’s available targets. Each model option shows its upstream name and gives the gateway alias in its tooltip. A wildcard alias lists its discovered models when connection discovery is available. The gateway runs the selected alias's routing policy, including its configured fallbacks.
3. Enter the input and send. For extra parameters or to test a key's restrictions, open **More**. **Test with a specific key** uses a gateway key you supply for that test.

| Type or workspace | Controls |
| --- | --- |
| **Chat**, **Responses**, **Messages** | System prompt, temperature and maximum output tokens. Streaming, sampling and structured responses follow the selected model, route, and Playground flags. Chat tools are available when supported. |
| **Embeddings** | Input lines, output dimensions and encoding format where supported. |
| **Images** | Prompt, size, quality and image count where supported. |
| **Image edits** | One to sixteen PNG, JPEG or WebP files, edit instructions and an optional PNG mask on supported aliases. |
| **A2A** | Pick an agent, load its card, then send a message. The response shows tasks, messages and artifacts. |
| **MCP tool call** | Pick a server, list its tools and call a tool using its input schema. |
| **Gemini Interactions** | Send text, continue a stored interaction or check and cancel a background interaction. |
| **Speech** | Text, voice, audio format and speed where supported. |
| **Transcription** | Audio file, language and transcript format where supported. |
| **Video** | Prompt, duration and size. For a Runway job, use **Check status** to observe the existing generation. |
| **Rerank**, **Moderation**, **Decisions** | Query and documents for rerank, text for moderation, and typed questions for Decisions. |
| **More → Workspace** | Compare, Prompt variants, Realtime and Compliance when their feature and access requirements are met. |

**Code** shows a bearer-key example for the selected endpoint. Image edits, A2A, MCP tool calls and Gemini Interactions show curl. The message dialects also offer Python and JavaScript. The key you typed never goes into the code: the example reads `GATEWAY_KEY` from the environment.

Each response shows the request ID, trace ID, reported model, browser time and tokens. Use the request ID in **Request logs** to investigate.

### Send with your console session

Open **Playground**, select the team that should own the request, then choose an endpoint and target. The default request uses your signed-in session in Community and Enterprise. The selected endpoint determines which parameters are available. To run the same request under a particular virtual key's policy, choose **More → Test with a specific key**.

The Community `playground` flag and the `playground:use` permission allow session inference. The console sends the session cookie, CSRF token and the selected team to the public route under `/api/v1/admin/playground`. `GET /api/v1/admin/playground/catalog` lists the authorized teams, callable aliases, A2A agents and MCP servers. `GET` and `POST /api/v1/admin/playground/{version}/{route}` forward the selected endpoint's request, such as `v1/chat/completions`, as the chosen team. Agent-card, tool-list and interaction reads also send CSRF because they can reach an upstream.

The chosen team's model policy, limits and budgets apply. The gateway records the call and bills it to the team and its organization. With Enterprise [evaluation tracing](/docs/features/evaluation-tracing/#the-session-playground), the call gets origin `playground`. With the flag off, it is recorded as ordinary team traffic.

With team policy enforcement on, an active team needs a policy that grants at least one scope. The catalog and session inference return `403 team_policy_required` for a missing policy or one with no scopes. The catalog includes the selected `team` and the authorized `teams` in that response so you can switch teams.

In Playground and Home's **Test request**, select **Create team** if you have no active team and can manage teams. If your selected team has no access policy, **Edit access policy** opens its editor when your session can manage team policies. To list models and send Chat requests, allow an active alias and grant `route:models` and `route:chat`. See [Teams and team policy](/docs/features/access-control/#teams-and-team-policy).

| Session role | Teams it can send as |
| --- | --- |
| Member or operator | Its own active teams |
| Organization administrator | Active teams in its organization |
| Global administrator without a custom role | Any active team |
| Viewer or team viewer | Uses the advanced test with a specific key |

Session calls cover chat, comparison, media, Decisions, A2A, MCP direct calls and Gemini Interactions. Realtime, key-bound prompts and vector-store context use the advanced specific-key test. Requests sent with a specific key keep origin `app`.

A traffic capture or an item under review in [evals](/docs/features/evals/) opens in the Playground with the system prompt, the history and the last question, ready to resend.

## Edit images, message agents and call tools

- **Image edits** sends multipart files to `/v1/images/edits`. The displayed limit applies to the whole request, including form fields and the mask. The default is 8 MiB and an alias can override it. Download inline images from the result or open provider-hosted images to save them. Edits use the alias's gateway image valuation, including its estimate basis when applicable. [Image generation and editing](/docs/features/image-generation/)
- **A2A** sends JSON-RPC to `/a2a/{agent_id}`. The card determines the protocol version and whether to use streaming. The team needs `agents:invoke` and the agent must allow that team. [A2A agents](/docs/features/a2a-agents/)
- **MCP tool call** uses the gateway's MCP execution endpoints for upstream `tools/list` and `tools/call`. Fill required fields and enter JSON for nested input. For a personal credential, open **MCP connections**, connect or store your credential for that server, then return and list tools again. Each explicit call runs once. The MCP execution trail records it when `mcp_execution_audit` is enabled. [MCP execution](/docs/features/mcp-execution/)
- **Gemini Interactions** sends text to `/v1beta/interactions`. Use a returned interaction ID to continue with the same team and caller. On a single-target alias that can store interactions, select **Run in background** and use **Get interaction** or **Cancel interaction**. Guardrails and quotas can restrict background execution and continuation. [Gemini Interactions](/docs/features/file-inputs/)

## Agent builder

1. Select an active team in **Playground → Agent builder**. If prompted, enable the existing System prompt, Prompt registry, Prompt management and Model editor flags in **Settings & sources**.
2. Enter a name, a static system prompt and a callable Chat base alias with concrete targets. Under **MCP tools**, choose up to eight authorized servers to offer tools from in Chat tests. **Save agent** creates a prompt revision, publishes it and creates a new Chat alias bound to that team's revision. If a step fails, **Resume save** continues the draft. Find saved objects in **Prompts** and **Model catalog**.
3. **Test in Chat** opens the saved alias. The alias keeps the server selection in `models[].system_prompt.playground_mcp_servers`. The list defaults to empty, can be staged in YAML or saved at runtime with the model API, and grants no access. The session can explicitly run tool calls only on servers it can still use. **Batch test in Compliance** sends selected dataset prompts to the alias with its configured guardrails, at normal inference cost.
4. **Connect · Create key** requires managed-key permission. Copy the newly issued key once, set it as `GATEWAY_KEY`, and use the curl example. The key is scoped to Chat and the new alias. The selected team's policy and budget still apply.

## Stream

With `playground_streaming`, check **Stream text response** before sending. The text shows as **Receiving, not yet saved** while it arrives and only enters the history when the stream ends with `finish_reason: stop` and `[DONE]`. A response cut off by `length` or `content_filter` shows as **Incomplete, not saved**. A failure does not fall back to non-stream mode.

The provider must accept `stream_options.include_usage`. Without `playground_stream_content`, the stream carries text only: a tool call or audio in it ends the turn as unsupported, and tools cannot be offered while streaming. With it, the stream may also carry:

- **Tool calls**: `delta.tool_calls` fragments are joined by `index` (the first fragment of each call names its `id` and function; at most 8 calls) and the turn ends with `finish_reason: tool_calls`; the calls then wait for their results as in [Tools](#tools).
- **Audio**: `delta.audio` chunks (base64 PCM16 at 24 kHz, up to 8 MiB) and their `transcript`, when a spoken answer was asked for.

Every stream also reads the gateway's in-band cost (`gateway_cost_usd`) when the gateway writes it ([cost per message](#cost-per-message)).

## Realtime and voice

With `playground_realtime`, **Realtime** appears under **More → Workspace** when `realtime` and `realtime_client_secrets` are on and an enabled alias declares the `realtime` capability; only those aliases are listed.

1. Choose the **Realtime alias**, optional **Instructions**, and the **Answer**: text, or spoken with a voice.
2. **Connect** mints a token with your key, `POST /v1/realtime/client_secrets` with `{"expires_after": {"anchor": "created_at", "seconds": 600}, "session": {"type": "realtime", "model": "<alias>"}}`, and opens `wss://<gateway>/v1/realtime?model=<alias>` with the subprotocols `realtime` and `openai-insecure-api-key.<token>`. The key itself never reaches the WebSocket; the token works only for that alias, for 10 minutes, and the tab closes the session when it expires. See [realtime](/docs/features/realtime/#browser-ephemeral-gateway-tokens).
3. The first event is a `session.update`: text (`output_modalities: ["text"]`) or audio (`["audio"]`, with the voice), PCM16 at 24 kHz both ways, no server turn detection, and `max_output_tokens: 256` per response.
4. Talk:
   - **Send** a text turn: `conversation.item.create` with an `input_text` part, then `response.create`.
   - **Record** asks for the microphone, sends its audio as `input_audio_buffer.append` (PCM16 at 24 kHz, in the page) and **Stop and send** commits it with `input_audio_buffer.commit` and `response.create`. A recording stops by itself after 30 seconds.
5. The answer's text, or its transcript with an audio player, appears as it arrives; `response.done` adds its status and reported input and output tokens.

- Each `response.create` carries an `event_id`, so a response the gateway refuses (budget, TPM, rate limit) releases its reservation; the refusal shows its code (for example `budget_exceeded`) and the session goes on.
- One response at a time, up to 20 per session, text and voice turns alike. An `error` event ends the waiting answer only when it names that answer's `response.create`. **Disconnect**, **Clear session**, another key or leaving the tab close the socket and drop the audio.
- Each response is admitted, budgeted and recorded by the gateway as a request (operation `realtime`). Provider charges apply.
- Get code shows the token mint (curl), a Python client (`websockets`) and a TypeScript pair: the backend mints the token with the key; the browser opens the socket with the token.

## Request parameters

With `playground_parameters`, the Chat controls gain a **Request parameters** group, shared with Compare. An empty field is not sent, so the provider's default applies; only the fields you set go in the body and in Get code.

| Field | Sent as | Accepted |
| --- | --- | --- |
| Top-p | `top_p` | 0 to 1 |
| Stop sequences | `stop` | Up to 4, one per line, up to 64 characters each |
| Seed | `seed` | A whole number |
| Reasoning effort | `reasoning_effort` | `none`, `minimal`, `low`, `medium`, `high` |
| Response format | `response_format` | `{"type": "json_object"}`, or `{"type": "json_schema", "json_schema": {"name", "schema", "strict": true}}` with a name of 1-64 letters, digits, `_` or `-` and a schema that is a JSON object of up to 16 KiB |

**Maximum output tokens** (`max_completion_tokens`) and **Temperature** stay where they were. An invalid value blocks the send with its reason; nothing is coerced. The gateway applies the alias's [request parameter policy](/docs/features/request-parameter-policy/) and translation rules as for any client: a target that cannot honor a parameter refuses the request (`422`) before any provider call, or drops it if the alias says so.

## Tools

With `playground_tools`, the Chat controls gain a **Tools** group. The model sees the tools you offer as Chat Completions function tools (`tools`, with `tool_choice` `auto`, `required` or `none`). The Playground never runs a tool by itself: when the model calls one, the call and its arguments appear under **The model called a tool**, and you give one result per call, then click **Send tool results**. The results go back as `tool` messages after the assistant turn that holds the `tool_calls`, and the model answers.

| Tool kind | How you add it | How its result is made |
| --- | --- | --- |
| Function | **Add function tool**: a name (1-64 letters, digits, `_` or `-`), an optional description (up to 1,024 characters) and the parameters as a JSON schema object (up to 16 KiB) | You type it |
| MCP | **Load MCP servers**, pick a server, **Load tools** and check the tools to offer. Needs `mcp_registry` and `mcp_execution` | Typed, or **Run call N with MCP**, which calls `POST /v1/mcp/servers/{id}/tools/call` with the model's arguments |
| Code mode | Check **Code mode**. Needs `mcp_code_mode` and its [requirements](/docs/features/mcp-code-mode/) | Typed, or **Run call N in code mode**, which sends the model's `program` to `POST /v1/mcp/code/execute` |

- Up to 8 function tools and 16 tools in all, with unique names. An MCP tool is offered as `mcp_<server>_<tool>` (other characters become `_`, cut to 64 characters, with a suffix if two collide). The code-mode tool is named `code_mode` and takes one `program` string.
- MCP servers and tools are listed with the inference key, from `GET /v1/mcp/servers` and `GET /v1/mcp/servers/{id}/tools`, so only what that key may use appears: the key needs `mcp:read` and `mcp:execute`, the server's scopes and a tool grant ([MCP execution](/docs/features/mcp-execution/)). A key without them lists nothing, and a run it is not allowed is refused by the gateway. Nothing is listed until you click **Load MCP servers**.
- A run sends exactly one call and is never retried. Its result (up to 32 KiB) fills the result field, where you can read or edit it before sending; a code-mode result is the run's `status` with its `result` or `error`.
- While a call waits for its result, the message box is closed: a conversation cannot continue past an unanswered call.
- Tools are streamed only with `playground_stream_content`; without it, uncheck **Stream text response** to offer tools.
- Get code shows the tools, the tool choice and the whole conversation so far, including the tool turns.

## Save a session

With `playground_save_session`, a Chat conversation (or a system prompt alone) shows **Save session** below it. It writes with the console session and CSRF token, never with the inference key, and the gateway checks the same rights again on every write.

| Save as | Shown when | Request |
| --- | --- | --- |
| **New revision of a prompt** | `prompt_registry` and `prompt_management` are on and your role writes prompts (a global administrator with `prompts:manage`, or a team author with `prompt_scoped_write`) | `GET /api/v1/admin/prompts/{id}`, then `PUT /api/v1/admin/prompts/{id}` with its `version` and `expected_base_fingerprint` and its definition with the session's messages |
| **New prompt** | Same | `PUT /api/v1/admin/prompts/{id}` with `version: 0`, an ID, a name and an owner team (a global administrator types it; a team author picks one of their author teams); `schema_profile: flat_strings_v1`, no variables |
| **Eval dataset item** | `evals` is on and your role has `evals:manage` | `PUT /api/v1/admin/evals/datasets/{id}/items/{item}` |

- The saved messages are the system prompt, the text turns and the message still in the box. Tool calls, tool results, images and audio are left out (the panel says how many); a prompt keeps text only.
- A prompt revision is saved as a **draft**: publish it from **Prompts**. **Load prompts** lists the prompts you may write (for a team author, those whose actions allow writing). Text that looks like a variable (`{{name}}`) is refused before saving, because the registry would read it as one. A prompt that changed meanwhile answers `409`.
- An eval item takes the conversation up to the last user message as its `input` (`{"messages": [...]}`) and the answer after it, if any, as `expected_output` (`{"content": "..."}`), with `metadata` `{"source": "playground", "model": "<alias>"}`. The item ID defaults to `playground-<UTC timestamp>-<8 random hex>` (1-64 letters, digits, `_`, `.` or `-`), so two saves never collide; a typed ID that already exists is replaced as a new version of that item. The dataset's schemas validate the item.
- A role without these rights sees no **Save session**; a refused write shows why and saves nothing.

## Multi-turn Compare

Without `playground_compare_turns`, each Compare sends one question with no history. With it, each column keeps its own conversation: a completed answer becomes that column's history, the message box empties, and the next message goes to every model with that model's own earlier turns, so each one answers from what it said before.

- Each column shows its conversation, with the cost of each answer when `playground_message_cost` is on; the count of turns per model is shown next to **New comparison**, which empties every column.
- A column whose request fails, or whose answer stops early (`length`, `content_filter`) or asks for a tool, keeps its earlier turns and does not take this one; the error shows in that column and the other columns go on.
- Changing a column's alias starts that column's conversation over. **Clear session** empties all of them.
- The [limits](#limits) of a session apply per column: up to 20 messages, then **New comparison**.

## Request options

With `playground_request_options`, the Chat controls gain a **Request options** group. Each choice applies to the next sends, in every API, and Get code shows it.

| Option | Shown when | Sent as |
| --- | --- | --- |
| **Add guardrails** | `request_guardrails` is on and a guardrail lists one of your console teams (any, for a global administrator) in `selectable_teams`; only those that apply to the chosen alias | `X-Gateway-Add-Guardrails: id1,id2` (up to 8) |
| **Tag** *name* | `usage_tags` is on: one select per allowed tag name (up to 8), with its allowed values | `X-Gateway-Tags: {"name": "value"}` |
| **Vector store context** | `vector_stores` is on: **Load vector stores** lists the stores the inference key may search | A search before the message (below) |

- The console lists what your role and teams may choose, from `playground_request_options` in `GET /api/v1/admin/config`; the gateway still checks the inference key on every request. A guardrail the key's team may not add is refused with `403` before any provider call ([guardrails a request adds](/docs/features/guardrails/#guardrails-a-request-adds)), and a tag outside the allowed list with `400`.
- An added guardrail runs on top of those that already apply; nothing can be removed per request.
- Get code adds the headers (`-H` in curl; `default_headers` in Python, `defaultHeaders` in TypeScript) and, with a vector store, the search call before the request.

### Vector store context

Before each message is sent, the Playground searches the chosen store with that message, with the inference key, and adds the passages found to the system prompt of that request.

| Setting | Value |
| --- | --- |
| Search call | `POST /v1/vector_stores/{id}/search` |
| `query` | the message, up to 2,000 characters |
| **Passages** | 1 to 20, default 3 |
| Where the passages go | the request's system prompt, under `Context retrieved from vector store <name>:` |
| Context size | up to 6,000 characters, within the 8,000-character system prompt |

- A tool-result turn reuses the context of the message it follows.
- The passages used appear under **Context** in the request metadata.
- A key that may not search a store lists none.
- The search and its embedding are a separate request with its own cost.

## Prompts

With `playground_prompts`, the Chat controls gain a **Prompt** group to start a conversation from the [prompt registry](/docs/features/prompt-registry/). It appears only when `prompt_registry` and `prompt_api_render` are on and your console role reads prompts (`prompts:read`; outside global administrators, also `prompt_scoped_read`).

1. **Load prompts** lists the first 50 prompts your role may read (disabled and deleted ones are left out), from `GET /api/v1/admin/prompts`.
2. Pick a **Prompt** and a **Revision**. Every revision of its history is listed, newest first, with the published one marked; the published one is chosen by default. **Revision N messages** shows its template.
3. Fill its variables: a text field per declared variable (a select for one with allowed values; required ones are marked), or a JSON object for a typed prompt.
4. **Render and load** renders the revision with the inference key through `POST /v1/prompts/{id}/render` with `{"revision": N, "variables": {...}}`, the same call an application makes. The rendered system messages become the **System prompt**, earlier turns the history and the last user message the **Message**, ready to send.

- Only the published revision renders through the API: the others are shown for reading, with a note. If another revision is published meanwhile, the render answers `409` and nothing is loaded.
- The key decides what renders: it needs the `prompts:render` scope and must belong to the team that owns the prompt. A refused key loads nothing.
- Get code then shows the versioned call: render revision N with those variables, then send its messages in the chosen API (curl with `jq`, Python, TypeScript). Pinning the revision makes a newer publication fail loudly instead of changing the prompt under the application.
- **Clear session** forgets the loaded prompt.

## Prompt variants

With `playground_prompt_variants` (and `playground_prompts`, `prompt_registry` and a console role that reads prompts), the Playground gains a **Prompt variants** tab: one prompt, the same variables, and up to three of its revisions side by side, each on its own model.

1. **Load prompts** lists the prompts your role may read. Pick one: the first column takes the published revision, the second the newest other one.
2. Fill the variables every chosen revision declares (a JSON object for a typed prompt).
3. In each column pick a **Revision** (published or not: drafts render too) and a **Model alias**. **Add variant** adds a third column. **Revision N template** shows the column's template.
4. **Run variants** renders each column's revision with your console session through `POST /api/v1/admin/prompts/{id}/versions/{revision}/render` (no provider call, nothing stored), then sends it with the inference key, declaring `X-Gateway-Prompt-Id` and `X-Gateway-Prompt-Revision`. With [prompt tracking](/docs/features/prompt-registry/#prompt-revision-on-traffic) on, each answer counts on its own revision's traffic, as a declared request.
5. Under an answer, **Run experiment** (with `evals` and `evals:manage`) opens **Evaluations → Experiments** with a new experiment of that prompt, revision, team and model, ready to pick a dataset.

### Reopen a request

On a request span that recorded a prompt revision, the trace's prompt chip offers **Open in Playground** (with `prompt_tracking` and `playground:use`). It opens the Prompt variants tab at that revision with the variables the request sent, read back from its captured content against the revision's template through `GET /api/v1/admin/prompts/{id}/requests/{request_id}/variables`.

- Reading the variables is a read of the request's content: it needs the sent view of the request's team (`content_sent:read`, so a team administrator of that team or a global administrator), and it is written to the audit log (`content_capture.read`) before anything is decrypted.
- When the content was not captured, was truncated or no longer follows the template (the client changed the text), the tab still opens at the revision and says why the variables are empty.
- Only a request of your teams (or of your organization, for an organization administrator) that recorded this prompt reopens; anything else answers that no request of your teams recorded it.

## Responses and Messages

With `playground_dialects`, the Chat controls gain an **API** choice: **Chat Completions** (`/v1/chat/completions`), **Responses** (`/v1/responses`, needs `openai_responses`) and **Messages** (`/v1/messages`, needs `anthropic_messages`). Only the APIs whose route flag is on are offered. The model list then shows the aliases that declare that API's capability (`responses` or `messages`); the gateway's [translation](/docs/features/protocol-translation/) serves any provider behind them. Changing the API starts a new conversation.

The conversation, tools, images, streaming and cost work the same in every API; only the request and answer shapes change:

| | Responses | Messages |
| --- | --- | --- |
| System prompt | `instructions` | `system` |
| Conversation | `input` items: user `input_text` and `input_image`, assistant `output_text`, `function_call` and `function_call_output` | `messages`: user `text` and base64 `image`, assistant `text` and `tool_use`; the results of one turn's calls go back together as `tool_result` blocks in one user turn |
| Output limit | `max_output_tokens` | `max_tokens` |
| Parameters | `temperature`, `top_p`, `reasoning.effort`, `text.format` (JSON object or JSON schema) | `temperature`, `top_p`, `stop_sequences` |
| Tools | `tools` of type `function`, `tool_choice` | `tools` with `input_schema`; `tool_choice` `auto`, `any` (for required) or `none` |
| Stream | Text from `response.output_text.delta`; the answer, calls and usage from `response.completed` or `response.incomplete` | Text and tool input from `content_block_delta`; usage from `message_start` and `message_delta`; ends at `message_stop` |
| Also sent | `store: false` | `anthropic-version: 2023-06-01` |

- A parameter the chosen API does not have (seed or stop sequences in Responses; seed, reasoning effort or response format in Messages) blocks the send with its name; it is never dropped silently. Spoken answers are Chat Completions only.
- A stream that ends with an error event, `response.failed` or no terminal event saves no turn.
- With Responses and tools, the `reasoning` items a reasoning model returns with its calls are kept (up to 16, 256 KiB) and sent back before the calls with the results, since `store: false` leaves the provider no copy. Set **Reasoning effort** for a reasoning model: the request then adds `include: ["reasoning.encrypted_content"]`, which those items need.
- Get code shows the request for the chosen API in curl, Python and TypeScript: the OpenAI SDK (`client.responses.create`) for Responses and the Anthropic SDK (`client.messages.create`, with the gateway as `base_url` and the key as the auth token) for Messages.

## Spoken answers and structured output

With `playground_stream_content`:

- **Spoken answer** chooses a voice (`alloy`, `ash`, `ballad`, `coral`, `echo`, `sage`, `shimmer`, `verse`) or **Text only** (the default). With a voice, the request adds `modalities: ["text", "audio"]` and `audio: {"voice": "<voice>", "format": "pcm16"}` when streamed, or `"format": "wav"` when not. The answer shows its transcript and an audio player; the audio stays in the page's memory (a `blob:` URL) and is dropped with the conversation, and later turns send the transcript as text. The alias must serve a model that speaks; otherwise the provider or the gateway refuses the request.
- A **Response format** of JSON object or JSON schema (with `playground_parameters`) shows the answer as **Structured output**: indented, escaped JSON with a check made in the browser. A JSON object must be an object; a JSON schema answer is checked for its `type`, `required`, `properties`, `items` and `enum`, up to 8 levels deep. The check is a reading aid that names the first difference (for example `ok is string, not boolean`); it is not a full JSON Schema validator, and the provider's `strict` mode is what enforces the schema.

## Decisions

With `playground_decisions`, **Type** offers the decision capabilities of the chosen provider whose routes are enabled:

| Capability | Route called | Image input in this tab |
| --- | --- | --- |
| `systemone` (System One) | `POST /v1/systemone` | PNG or JPEG, sent as an `{img1}` asset with `TypeSafe-Danger-Zone-Images: true`; only TypeSafe targets accept it, others refuse it with `422` before any call |
| `gemini_decisions` (Gemini Decisions) | `POST /v1beta/decisions` | PNG, JPEG or WebP, sent as an `image` content block |
| `decisions` (OpenAI Decisions) | `POST /v1/decisions` | Text only (images with `playground_decision_media`) |

1. Choose the decision **Type** and **Model** and write the **Shared input** (up to 8,000 characters). Attach one image (up to 512 KiB) where the table allows it.
2. Add up to 16 questions. Each has a **Name** (1-64 letters, digits, `_` or `-`, unique), a **Type** and **Instructions** (up to 2,000 characters):
   - **Yes / no**: `noul` (System One, Gemini) or `predicate` (OpenAI).
   - **Choice**: 2 to 32 options, one per line, up to 128 characters each.
   - **Score**: 2 to 10 levels from lowest to highest, one per line.
3. Click **Decide**.

The request is built in the alias's native format and goes to its own route with your session or specific key. The tab does not translate between formats, and the gateway's [decision](/docs/features/decisions/) validation, translation, budgets and valuation apply as usual.

Each answer shows, as the provider reported them:

- the chosen value: yes or no from the probability of yes, the option chosen, or the score and its nearest level;
- the probability of every option;
- the confidence.

A value the provider did not report shows as **not reported**, never as zero. The request ID, trace ID, reported tokens, browser time and cost of the call appear below the answers.

### Decisions media and box questions

With `playground_decision_media` (requires `playground_decisions`), the tab accepts what the decision routes accept instead of one image:

| Format | Attachments | Sent as |
| --- | --- | --- |
| System One | PNG or JPEG images | `{img1}` to `{imgN}` assets, each placeholder added to the `state` on its own line, with `TypeSafe-Danger-Zone-Images: true` |
| Gemini Decisions | PNG, JPEG or WebP images; audio (WAV, MP3, OGG, FLAC, AAC, WebM); video (MP4, WebM, QuickTime); PDF | Content blocks after the text: `image`, `audio`, `video` or `document` (PDF), each with `mime_type` and base64 `data` |
| OpenAI Decisions | PNG, JPEG, WebP or GIF images | `input` as one user message: an `input_text` part and an `input_image` part per image (`image_url` as a data URL) |

- Up to 16 files per request, 4 MiB each and 5 MiB in all (the gateway's default request body limit is 8 MiB, and base64 adds a third). Files stay in the page's memory and are dropped with the session or when the alias changes.
- **Box** questions are offered for System One aliases: `{"type": "box", "instructions": "..."}`, sent with `TypeSafe-Danger-Zone-Images: true`. Only TypeSafe targets accept them; others refuse with `422` before any call. The answer shows the returned edges (`top`, `bottom`, `left`, `right`, as fractions of the image) and, when the first attachment is an image, a frame drawn on it; a box the provider did not report, or one with inverted edges, shows as **not reported**.
- An OpenAI Decisions alias that the gateway translates to System One takes text only and refuses images with `422 decision_translation_unsupported`; Gemini media under a budget is refused with `media_input_not_bounded` ([decisions](/docs/features/decisions/)).
- Get code shows each file as a `<base64 file>` placeholder, never its bytes.
- TypeSafe refuses small images with `400` ("Invalid image dimensions"): a 256×256 PNG is refused, a 1024×1024 one is accepted.

## Cost per message

With `playground_message_cost`, each Chat answer, each Compare column and each Decisions call shows its cost. The amount is always the gateway's own [valuation](/docs/features/usage-valuation/) of that request:

1. The `X-Gateway-Cost-USD` header of the answer, which the gateway sends only when the cost is known and [`server.response_headers.cost`](/docs/features/response-headers/) is on.
2. For a stream, the `gateway_cost_usd` member of its final usage event, which the gateway writes with [`server.response_headers.stream_cost`](/docs/features/response-headers/#in-band-cost-on-streams) (a stream's trailer is invisible to the browser). It is read only when the answer carries `X-Gateway-Stream-Cost: gateway_cost_usd`; a provider's own member of that name is never trusted.
3. Otherwise, for a console role with `analytics:read` and `logs:read`, with `usage_valuation` and `usage_analytics` on, the request's own record: `GET /api/v1/admin/requests/{request_id}` with the console session, whose `valuation` member gives the state, reason and amount (tried for a few seconds, because the record is written after the answer). A role with `analytics:read` but no `logs:read` falls back to the valuation listing (`GET /api/v1/admin/valuation`, filtered by operation, alias and a window around the call). These reads never authorize inference.
4. Otherwise **unknown**, with the reason: valuation off, no header and no right to read the record, the state and reason code the gateway recorded (for example `unknown (price_unavailable)`), or no visible record yet.

The console never estimates a cost.

With `playground_cost_details` (and `attempt_charge_lines` on the gateway), a request that took more than one provider send also lists one line per send under its cost, read from the same record: the send number (the last marked final), provider and model, outcome and status, and its own amount or why it is unknown. A known amount from the header or the stream stays as it is; the record only adds the lines. Rates are never shown.

## Your key and your data

- The key stays only in the page's memory, in a password field. It does not go to localStorage, the URL, logs or the body sent to the model.
- The calls do not use the console cookie: the administrative session never authorizes inference.
- **Clear session**, leaving the page or switching users erases the key, history and responses, and cancels the call in progress.
- The Playground sends `store: false`. Retention on the provider side depends on the connection's contract.
- Responses appear as escaped text: no HTML, executable Markdown or remote images. Errors show a generic message and the request ID.
- Decision answers, probabilities and costs stay in the page's memory and are erased with the session.

## Open a captured conversation

Evals captures and annotation reviews can open their authorized conversation in the Playground. This is a one-shot, memory-only transfer within the current tab, session and observed access generation. The system prompt, history and last question are prefilled; no inference is sent automatically. You still supply an authorized inference key.

Reloading, signing out, leaving the source while its capture is loading, or an observed identity/team/permission/feature change cancels the pending transfer. A new login or restored access cannot revive an old response. Legacy unbound browser-storage entries are removed without loading their content. Captured text is never written to browser storage, URLs or telemetry by this handoff.

Signing out immediately clears local handoff authority and hides the conversation while the server request finishes. If that request fails, the login page warns that this tab was cleared but the server session may remain active; a local reset is not proof of remote revocation. Backend authorization remains authoritative on every API request.

## Limits

| Limit | Value |
| --- | --- |
| Messages per session | 20 |
| Characters per message | 8,000 |
| `max_completion_tokens` | 16 to 512 (default 128) |
| Response size | 1 MiB |
| Maximum time | 120 s, with a cancel button |

- Canceling does not guarantee that the provider did not process the request, nor does it undo a charge.
- No automatic retry, no tool run without your click, and no sharing of conversations; saving is only the explicit [Save session](#save-a-session).
- The time shown is the browser's and includes network and rendering.

## Validation evidence

The Playground was validated on 2026-11-16 against a gateway binary, with PostgreSQL 16 in a local container and the console driven in Chrome (Playwright, 1440 px), using the gateway's real providers. The keys were loaded into the gateway process only; the Playground used a synthetic gateway key.

| Step | Route and model | Result |
| --- | --- | --- |
| Function tool, then the typed result | `/v1/chat/completions`, `gpt-4o-mini` | The model called `get_weather` with `{"city": "Lisbon"}` (47 in, 15 out); the follow-up with the tool result answered from it (82 in, 14 out); costs US$ 0.00001605 and US$ 0.0000207 from the direct record lookup |
| Streamed JSON schema | `/v1/chat/completions`, `gpt-4o-mini` | **Structured output · valid JSON** `{"ok": true}` (40 in, 5 out); **Cost US$ 0.000009** read from the stream's `gateway_cost_usd` (in band), equal to the recorded valuation |
| Responses, streamed | `/v1/responses`, `gpt-4o-mini` | First run: valued unknown (`non_text_or_stateful_profile`) because the answer now echoes an image setting, `"image": {"context_compression": "disabled"}`, which the valuation read as an image. Fixed; re-run: 13 in, 7 out, US$ 0.00000615, known |
| Messages, streamed | `/v1/messages`, `claude-haiku-4-5` | Answer streamed (13 in, 8 out); US$ 0.000053 |
| Realtime | `/v1/realtime/client_secrets`, then the WebSocket, `gpt-realtime-mini` | Connected with the minted token only; one text turn answered, `completed`, 14 in, 10 out |
| Gemini Decisions with a PDF | `/v1beta/decisions`, `gemini-decision-1` | `paid`: yes, 93.6%, from a PDF `document` block (676 input tokens); US$ 0.0000676 |
| System One box with an image | `/v1/systemone`, `jev-latest` (TypeSafe) | A 256×256 PNG was refused (400, image dimensions); with 1024×1024 the box came back (top 0.33, bottom 0.67, left 0.34, right 0.66, confidence 94%) and was drawn on the image |

- OpenAI Decisions with an image was not run: no OpenAI model on the account serves `/v1/decisions`. It is covered by mocks.
- MCP tools, code mode, prompts, request options, multi-turn Compare, save session and voice input are covered by mocked browser tests at 1440 and 390 px.
- Real calls: 14 provider sends (one to a retired model, refused with 404; two image refusals with 400; one direct capture of a Responses stream and its re-run through the gateway after the fix), plus two free model listings. Total under US$ 0.001.

## See also

- [Evals](/docs/features/evals/).
- [Capabilities and routes](/docs/features/capabilities/).
- [Keys, teams and roles](/docs/features/access-control/).
