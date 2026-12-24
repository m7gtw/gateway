---
title: "Guardrails"
description: "Guardrails inspect text before it goes to the provider and, if you want, the answer before it goes back to the app. They mask what is sensitive (a CPF become..."
---

Guardrails inspect text before it goes to the provider and, if you want, the answer before it goes back to the app. They **mask** what is sensitive (a CPF becomes a placeholder) or **block** the request (an API key pasted by mistake).

- Detection can be local, with no external call, or delegated to services such as Azure AI Content Safety, Presidio, Lakera, Bedrock Guardrails or a moderation model.
- A `monitor` guardrail records what it would do without acting, so you can measure it first.
- The response and the logs carry only counts, never the text that was found.

| Flag | What it turns on |
| --- | --- |
| [`guardrails`](#guardrails-flag) | Guardrails on input and output |
| [`guardrail_management`](#guardrail_management-flag) | Editing in the console, the simulator and the catalog with metrics |
| [`guardrail_policies`](#guardrail_policies-flag) | Policies per team, key or model |
| [`request_guardrails`](#request_guardrails-flag) | A request adds selectable guardrails with a header |
| [`guardrail_compliance`](#guardrail_compliance-flag) | Compliance testing in the Playground |
| [`guardrail_streaming`](#guardrail_streaming-flag) | Output guardrails inspect streamed answers in bounded windows (needs `guardrails` and `stream_usage`) |
| [`guardrail_stream_responses_mask`](#guardrail_stream_responses_mask-flag) | Masking rewrites a native Responses stream in place instead of ending it |
| [`guardrail_presidio_mask`](#guardrail_presidio_mask-flag) | A Presidio guardrail masks what the analyzer finds instead of blocking |
| [`guardrail_reversible_masking`](#guardrail_reversible_masking-flag) | A mask may be reversible: the provider reads numbered placeholders and the client gets its values back in the answer |
| [`guardrail_concurrent_checks`](#guardrail_concurrent_checks-flag) | The external checks of a stage that only block run at the same time |
| [`system_prompt_leak_check`](#system_prompt_leak_check-flag) | The `system_prompt_leak` detector of output guardrails |
| [`generic_secret_detector`](#generic_secret_detector-flag) | The opt-in `generic_secret` detector: a random-looking value assigned to a name like `password` or `api_key` |
| [`judge_guardrails`](/docs/features/judge-guardrails/#judge_guardrails-flag) | Provider type `judge`: one of your evaluators decides, at input or output ([judge guardrails](/docs/features/judge-guardrails/)) |
| [`judge_guardrail_decision_models`](/docs/features/judge-guardrails/#judge_guardrail_decision_models-flag) | A judge guardrail runs a decision-model evaluator with a probability threshold ([restricted topics](/docs/features/judge-guardrails/#restricted-topics)) |

## How to turn it on

A guardrail lists the [local detectors](#local-detectors) it runs, plus your own patterns in `patterns` (RE2). On the output stage, `system_prompt_leak` finds an answer that recites the request's system prompt ([system prompt leak](#system-prompt-leak)).

```yaml
features:
  guardrails: true
  guardrail_management: true
guardrails:
  - id: pii-mask
    name: PII mask
    mode: mask                 # mask | block | monitor
    detectors: [email, cpf, cnpj, credit_card, phone, ipv4, secret_key]
  - id: injection
    name: Prompt injection
    mode: block
    detectors: [prompt_injection, private_key]
    patterns:
      - {name: ticket, regex: 'TCK-\d{6}'}
    models: []                 # empty = all aliases
  - id: secrets
    name: Block secrets
    mode: block
    detectors: [secret_key]
```

| Key | Default | What it does |
| --- | --- | --- |
| `guardrails[].id` | required | Unique identifier, used by policies, the request header and the response counts |
| `guardrails[].name` | required | Display name |
| `guardrails[].mode` | required | `mask` replaces findings, `block` refuses the request, `monitor` only reports what it would do |
| `guardrails[].detectors` | `[]` | Built-in [local detectors](#local-detectors) to run, in this order |
| `guardrails[].patterns` | `[]` | Your own detectors: each has a `name` and a `regex` |
| `guardrails[].patterns[].regex` | required | An RE2 expression (linear time, no backtracking), so a pattern cannot slow a request down |
| `guardrails[].models` | `[]` | Aliases the guardrail applies to, and agents (`agent:<agent_id>`) and MCP servers (`mcp:<server_id>`) ([agents and MCP tools](#agents-and-mcp-tools)); empty means every alias, agent and MCP server. A name that is not a configured alias, agent or MCP server is refused when the configuration loads or is saved |
| `guardrails[].stages` | `[input]` | `input` (request text) and/or `output` (the answer) |
| `guardrails[].tool_calls` | `read` for `block` (and a monitor that would block), `ignore` for `mask` | Whether the guardrail reads, on input, the arguments of the tool calls the assistant made earlier in the history: `read` or `ignore`. Local guardrails with the `input` stage only; answers are read whole whatever it says ([tool calls](#tool-calls)) |
| `guardrails[].disabled` | `false` | Keeps the guardrail declared without running it |

### Local detectors

Local detectors run inside the gateway, with no external call. Each is a pattern, and where the value carries a check digit the detector verifies it, so a look-alike order number is not taken for a document.

| Detector | What it finds | Check |
| --- | --- | --- |
| `email` | E-mail addresses | Pattern |
| `phone` | Phone numbers with a country code or a parenthesized area code | Pattern |
| `credit_card` | Payment card numbers of 13 to 19 digits | Luhn |
| `iban` | International bank account numbers, together or in groups of four | Mod 97 |
| `ipv4` | Dotted IPv4 addresses | Pattern |
| `ipv6` | IPv6 addresses, compressed forms included | The address parses, and has a digit |
| `cpf` | Brazilian individual taxpayer numbers | Both check digits |
| `cnpj` | Brazilian company numbers | Both check digits |
| `cns` | Brazilian national health card numbers (15 digits) | Mod 11 |
| `us_ssn` | US Social Security numbers written `123-45-6789` | Never-issued ranges refused; no check digit exists |
| `dni_nie` | Spanish DNI and NIE identity numbers | Control letter |
| `secret_key` | Every [secret rule](#secret-rules) at once: credentials with a known prefix, signed tokens, URLs with a password | Pattern per rule |
| `generic_secret` | Opt-in, behind its flag: a random-looking value assigned to a secret-sounding name ([generic secrets](#generic-secrets)) | Length, character mix, entropy, exclusions |
| `private_key` | PEM private key blocks, from the header to the end marker (the header alone when the end is missing) | Pattern |
| `prompt_injection` | Common instruction-override phrasings in English and Portuguese | Pattern |
| `system_prompt_leak` | Output only: an answer reciting the request's system prompt ([system prompt leak](#system-prompt-leak)) | Compared with the request |

- **Same rules as stored redaction.** `cpf`, `cnpj`, `cns`, `credit_card`, `iban`, `dni_nie`, `us_ssn` and `ipv6` are the rules the [redaction of stored content](/docs/features/content-capture/) runs at its `essential` level: a value one recognizes, the other recognizes.
- **Order matters.** Detectors run in the order you list them, and a masked value is not read again. A 15-digit `cns` can also pass the card check, so list the one you expect first.
- **Weaker checks.** `us_ssn` has no check digit and `cns` has one in eleven: a random number of the same shape can match. Try them with `mode: monitor` and read the [catalog](#catalog-with-metrics) before you block on them.
- **What `ipv6` skips.** A time (`14:30:05`), a MAC address and a scoped name of a code sample (`cafe::add`, `f32::MAX`) are not addresses. An address with no digit at all is skipped too.
- **What follows a value.** An `iban` or an `ipv6` address directly followed by more text of the same alphabet (`… 7034 PAID 2024`, an address and its port) is still found, only the value is masked, and what follows is read again: two IBANs in a row are both found. A `credit_card` number directly followed by more digit groups is not: the longer run fails the Luhn check.

### Secret rules

`secret_key` runs a curated list of rules, each anchored on the prefix its issuer gives every credential of that kind. A rule without a fixed prefix is not in the list, because it would match ordinary text. Each rule is also a detector of its own: list `secret_key` for all of them, or only the names you want.

| Detector | What it finds |
| --- | --- |
| `aws_access_key` | AWS access key IDs, long-lived (`AKIA`) and temporary (`ASIA`) |
| `google_api_key` | Google API keys (`AIza`) |
| `google_oauth_token` | Google OAuth access tokens (`ya29.`) |
| `azure_storage_key` | The `AccountKey=` of an Azure storage connection string |
| `github_token` | GitHub classic and fine-grained personal tokens, OAuth, app and refresh tokens (`ghp_`, `github_pat_`, `gho_`, `ghu_`, `ghs_`, `ghr_`) |
| `gitlab_token` | GitLab personal access tokens (`glpat-`) |
| `slack_token` | Slack bot, user, app, refresh and legacy tokens (`xoxb-`, `xoxp-` and the like) |
| `stripe_key` | Stripe secret and restricted keys, live and test (`sk_live_`, `rk_live_`, `sk_test_`, `rk_test_`) |
| `ai_provider_key` | The `sk-` family several AI providers share, and the `gsk_`, `xai-`, `r8_` and `nvapi-` prefixes |
| `huggingface_token` | Hugging Face user access tokens (`hf_`) |
| `jwt` | A signed JSON Web Token: three base64url parts whose header and payload are JSON objects |
| `credential_url` | A URL with a password, `scheme://user:password@host` (a database or repository URL) |

```yaml
guardrails:
  - id: cloud-and-git-keys
    name: Cloud and source-control keys
    mode: block
    detectors: [aws_access_key, google_api_key, azure_storage_key, github_token, gitlab_token]
```

- **Counts and masks use the name you listed.** A guardrail that lists `secret_key` reports `secret_key` and masks with `[REDACTED:secret_key]`, whichever rule fired. One that lists `github_token` reports `github_token`.
- **`jwt` and `credential_url` match values applications send on purpose.** An agent that passes a session token to a tool, or a prompt with a database URL, trips them. If that is your traffic, list the other rules by name and leave these two out.
- **Placeholders pass.** `credential_url` skips a URL whose password is a stand-in: `postgres://user:password@localhost`, `${DB_PASSWORD}`, `$DB_PASSWORD`, `<token>`, `changeme`. A real password that is itself written like a variable (`$name`) is skipped too, and so is a port followed by more text and an e-mail address (`host:8080?to=ana@corp.io`).
- **Cost.** A rule's pattern runs only on text that holds one of its prefixes, so text without credentials costs a few substring searches.
- **The same rules redact stored content.** The [redaction of stored content](/docs/features/content-capture/) replaces what these rules and `private_key` find with `SECRET` markers.

What the rules do not find: a password with no prefix, a key from an issuer that is not in the list, a secret split across two messages. For those, add your own `patterns`, a provider guardrail, or the opt-in [`generic_secret`](#generic-secrets) detector.

### Generic secrets

`generic_secret` looks for a value assigned to a name that says it is a secret, such as `DB_PASSWORD=…`, `"client_secret": "…"` or `api-key: …`, when the value looks random. It has no issuer prefix to anchor on, so it is a heuristic: it flags some values that are not secrets and misses some that are. That is why it is opt-in twice: the [`generic_secret_detector`](#generic_secret_detector-flag) flag must be on, and a guardrail must list it. `secret_key` never includes it, and no policy template does.

**Start in monitor mode.** Run it as a monitor on your own traffic, read what it would have blocked, and only then decide whether to enforce it:

1. Turn the flag on and add a monitor guardrail:

   ```yaml
   features:
     guardrails: true
     generic_secret_detector: true
   guardrails:
     - id: generic-secrets
       name: Generic secrets (monitoring)
       mode: monitor
       monitor_action: mask
       detectors: [generic_secret]
   ```

2. Let it run for a few days. Each finding is a `would_mask` outcome in the request log and a `guardrail_monitor` log line; requests and answers are unchanged ([monitor mode](#monitor-mode-try-a-guardrail-before-enforcing-it)).
3. Read a sample of the requests it flagged. If what it found were secrets, change `mode` to `mask`. Prefer `mask` to `block`: a false positive then costs one replaced value, not a refused request.

**What counts as a finding.** All of these must hold:

| Part | Rule |
| --- | --- |
| Name | Contains `password`, `passwd`, `pwd`, `passphrase`, `senha`, `secret`, `segredo`, `token`, `api_key`, `access_key`, `auth_key`, `private_key` or `credential` (any case, `-` or `_`), as in `DB_PASSWORD` or `clientSecret` |
| Assignment | `=`, `:`, `:=` or `=>` after the name, with optional quotes |
| Value | 8 characters or more without spaces: up to the closing quote when quoted, otherwise (also after a quote that never closes) up to a quote, comma, semicolon or `&` |
| Character mix | At least two of: lower case, upper case, digits, other characters |
| Entropy | At least 3.0 bits per character (Shannon), which ordinary words do not reach |

**What is skipped.** A value is not a finding when it is:

- **A placeholder or a template:** `changeme`, `********`, `your-api-key`, `example-…`, and anything that starts like a template or a variable: `${DB_PASSWORD}`, `$DB_PASSWORD`, `{{secret}}`, `%{name}`, `<your-token>`.
- **An environment variable name:** upper snake case, as in `API_KEY=OPENAI_API_KEY`.
- **A reference in code:** a variable or member written with letters (`self.session.token`, `process.env.TOKEN`), a call or an index (`os.getenv("X")`, `os.environ["X"]`).
- **A path, a URL or a date:** `/run/secrets/db_password`, `config/keys/server.pem`, `2026-12-31T23:59:59Z`.

A name is skipped when it goes on to say it holds something about the secret and not the secret: `tokenizer`, `token_expiry`, `token_type`, `private_key_path`, `password_file`, `secret_name`, `api_key_env`.

A mask replaces the value and keeps the name: `DB_PASSWORD=[REDACTED:generic_secret]`. The bounds above are fixed; they are not settings.

What it misses: a secret written in prose with no assignment ("the password is …"), a short or low-entropy password (`P@ssw0rd`), a quoted passphrase with spaces, and a value made only of letters. The [catalog](#catalog-with-metrics) includes one such miss on purpose, so the recall it shows is honest.

#### `generic_secret_detector` flag

| Field | Value |
| --- | --- |
| What it does | Makes the `generic_secret` detector available to guardrails: a random-looking value assigned to a name such as `password`, `secret`, `token` or `api_key` is masked, blocked or logged by the guardrail's mode. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Guardrails may list `generic_secret`, and the console and the catalog show it. Only guardrails that list it run it; `secret_key` and the policy templates never do. It adds one more pattern to the text those guardrails read. This is an operator flag. |
| When off | The detector is not offered, and a guardrail that lists it is refused when saved or loaded; turn the flag off only after removing it from every guardrail. |
| Requires | `guardrails` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/generic_secret_detector` when `feature_management` is on |

```yaml
features:
  generic_secret_detector: true
```

### How guardrails behave

- **Coverage:** text in Chat Completions, Anthropic Messages, OpenAI Responses and Conversations: system and developer instructions, user and assistant messages, and what tools returned. Every other route that sends client text to a provider is read as well; see [Routes and fields each stage reads](#routes-and-fields-each-stage-reads). Calls to A2A and AG-UI agents and MCP tool calls are covered too ([agents and MCP tools](#agents-and-mcp-tools)).
- **Tool results** are read in each API's own shape. A tool's result is written by a third party, so it is where an indirect prompt injection or someone else's personal data arrives.
  - **Chat Completions:** a `tool` message.
  - **Anthropic Messages:** a `tool_result` block and every hosted tool's result (`mcp_tool_result`, `web_fetch_tool_result`, `code_execution_tool_result` and the other `*_tool_result` blocks), a `search_result` and a `document` with a text or content source, at the top level or inside a result.
  - **OpenAI Responses:** the `output` of `function_call_output`, `custom_tool_call_output`, `shell_call_output` and `local_shell_call_output` items and of an item sent without a type, the `output` and `error` of an `mcp_call`, the tool descriptions of `mcp_list_tools`, the logs of a `code_interpreter_call` and the passages of a `file_search_call`.
- **Left as sent:** what is not text. Images, base64 data, signatures, members named `encrypted_...`, identifiers, addresses, a tool's schema (`input_schema`, `parameters`), null members, and the model's own code. A result nested more than 12 levels deep is refused with `400 invalid_request` rather than forwarded unread.
- **The assistant's own tool calls** in the history are read by the guardrails whose `tool_calls` is `read`: by default every `block` guardrail, and no `mask` ([tool calls](#tool-calls)). A [reversible mask](#reversible-masking) always reads them.
- **On answers** a tool result is not rewritten. A hosted tool's result in an answer is a value a local guardrail cannot mask in place, so a finding there holds the answer ([held rewrites](#held-rewrites)) instead.
- **Order:** as declared. A `block` with a finding ends the request with `400 guardrail_blocked`, before the provider is called. External checks that only block can run [at the same time](#checks-made-at-the-same-time).
- **Models:** `models` limits the guardrail to certain aliases, agents (`agent:<agent_id>`) and MCP servers (`mcp:<server_id>`); empty applies to all of them.
- **Privacy:** the response and the logs carry only counts (`X-Gateway-Guardrails: pii-mask=2`), never the text that was found.
- **Console:** **Guardrails**, with detectors, `name=regex` patterns, models and **Simulate** (nothing is sent, saved or recorded).
- **API:** `GET /api/v1/admin/guardrails` (with the boot `guardrail_streaming` settings under that key), `PUT|DELETE /api/v1/admin/guardrails/{id}`, `POST /api/v1/admin/guardrails/simulate`.

### `guardrails` flag

| Field | Value |
| --- | --- |
| What it does | Runs the configured guardrails on Chat, Messages and Responses request text, A2A and AG-UI agent calls and MCP tool calls and, with the `output` stage, on answers. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each request on a covered alias runs its guardrails in declared order. Local detectors add no external call; a provider guardrail adds a call to its service on every check, with its latency and price. |
| When off | No guardrail runs on traffic; `GET /api/v1/admin/guardrails` and the other guardrail routes answer `404 feature_disabled`. The `guardrails` block stays in the configuration. |
| Requires | nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrails` when `feature_management` is on |

```yaml
features:
  guardrails: true
```

### `guardrail_management` flag

| Field | Value |
| --- | --- |
| What it does | Create, simulate, edit and disable guardrails from the API and the console. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | `PUT` and `DELETE /api/v1/admin/guardrails/{id}` write console guardrails; without control storage they answer `503 storage_unavailable`. |
| When off | Guardrails can still be read (`GET`), but writes answer `404 feature_disabled`; guardrails come from the YAML only. |
| Requires | `guardrails` and `ui`, plus control storage for writes |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_management` when `feature_management` is on |

```yaml
features:
  guardrail_management: true
```

### Routes and fields each stage reads

Every inference route a key can call passes the guardrails of its alias. The input stage reads the client text the route sends to the provider; the output stage reads the text the client receives. A mask rewrites exactly the field the provider receives (or the client gets), and a block answers `400 guardrail_blocked` before any provider call.

| Route | Input stage reads | Output stage reads |
| --- | --- | --- |
| `/v1/chat/completions`, `/v1/messages`, `/v1/responses`, `/v1/conversations` items | system and developer instructions, messages, tool results (above) | the answer, streams with `guardrail_streaming` |
| `/v1beta/interactions` | the system instruction and the input ([file inputs](/docs/features/file-inputs/#guardrails)) | the answer |
| `/v1/messages/count_tokens`, `/v1/responses/input_tokens` | the same fields as Messages and Responses: the prompt is sent to the provider to be counted. A block refuses the count; a mask counts the masked text | nothing (a count) |
| `/v1beta/models/{alias}:generateContent`, `:streamGenerateContent` (native) | `systemInstruction` and `contents[].parts[].text` (either spelling), and every string a `functionResponse` or `codeExecutionResult` returned | `candidates[].content.parts[].text` of a non-streaming answer; a stream is refused (below) |
| `/v1/embeddings` | `input`: a string, or each string or object of a list | nothing (vectors) |
| `/v1/images/generations`, `/v1/images/edits` | `prompt`, in JSON or in a multipart form | nothing (images) |
| `/v1/videos/generations` | `prompt`, and `promptText` on Runway | nothing (a video job) |
| `/v1/audio/speech` | `input` and `instructions` | nothing (audio) |
| `/v1/audio/transcriptions` | the `prompt` form field | the transcript: `text`, `segments[].text` and `words[].word` in JSON and `verbose_json`; a `text`, `srt` or `vtt` answer as one text |
| `/v1/rerank` | `query` and `documents`: a string document, or every string of an object document | nothing (scores) |
| `/v1/decisions`, `/v1beta/decisions` | `input` (a string, text blocks and parts, every string of an `input_json` part) and the questions' instructions, choice values, level labels and criteria | nothing (labels and probabilities) |
| `/v1/systemone` | every string of `state`, and the questions as above | nothing |
| `/v1/ocr` | nothing: the input is a document, not text | `pages[].markdown`, `pages[].images[].image_annotation` and `document_annotation` |

What each route leaves as sent: identifiers and labels (`type`, `role`, a question's `name`), media and its addresses (`image_url`, `uri`, `data` of a media block, `inlineData`, `fileData`), numbers, booleans and null, and every member name.

Rerank documents are read as well as the query: they are client text sent to the provider, and a document is where an injection or someone else's personal data travels.

**Refused instead of read.** These requests carry what no guardrail can read. They are refused before anything is sent or billed when an **enforcing** guardrail (`mask` or `block`, local or provider) covers the alias. Monitors alone never refuse them; a monitor that could not read a request or an answer records `incomplete`.

| Request | Refusal | Why |
| --- | --- | --- |
| Embeddings whose `input` is token IDs (integers, or lists of them) | `400 guardrail_input_unsupported` (input guardrail) | Token IDs are not text; send the input as text |
| A multipart `prompt` (or `stream`) sent twice, encoded or as a file | `400 guardrail_input_unsupported` | The provider could read another value than the gateway |
| A multipart prompt a mask changed, in a body without CRLF line breaks | `400 guardrail_input_unsupported` | The gateway rewrites the form part for part, every other byte kept; a body it cannot prove unchanged is not sent |
| A `/v1/realtime` session | `400 guardrail_input_unsupported` (input guardrail) or `400 guardrail_output_unsupported` (output guardrail) | A session carries audio and incremental events in both directions; nothing in it is inspected |
| A native `:streamGenerateContent` | `400 guardrail_output_unsupported` (output guardrail) | The stream guard reads Chat Completions, Messages and Responses events only; send `:generateContent` |
| A transcription with `stream=true` | `400 guardrail_output_unsupported` (output guardrail) | A streamed transcript is not held; send it unstreamed |

**Not inspected, on purpose.** `/v1/moderations` is the guardrail: checking it with itself would loop. OCR's document and a transcription's audio are not text; their text is read on the way back.

:::caution[Upgrading]
A guardrail with an empty `models` list applies to every alias, so it now also reads these routes. To keep a route as before, list the aliases a guardrail covers in `models`, or keep the guardrail to one stage with `stages`.
:::

## Reversible masking

A mask replaces a finding with `[REDACTED:email]`, and the value is gone: the model cannot refer to it and the answer cannot contain it. That breaks an agent that has to act on the value, for example send the email it was asked to send.

A **reversible** mask writes a numbered placeholder instead, `[EMAIL_1]`, and remembers the value for the length of that one request. The provider reads the placeholder. When the model writes the placeholder in its answer, the gateway puts the value back before the answer reaches the client.

```yaml
features:
  guardrails: true
  guardrail_reversible_masking: true
guardrails:
  - id: pii
    name: Personal data
    mode: mask
    detectors: [email, phone, cpf]
    reversible: true
```

| Step | What it carries |
| --- | --- |
| The client sends | `Write to ana@example.com and copy bea@example.org` |
| The provider receives | `Write to [EMAIL_1] and copy [EMAIL_2]` |
| The provider answers | a tool call `send_email` with `{"to": "[EMAIL_1]", "cc": "[EMAIL_2]"}` |
| The client receives | the tool call with `{"to": "ana@example.com", "cc": "bea@example.org"}` |

### The `reversible` setting

| Field | Value |
| --- | --- |
| What it does | Makes the guardrail write numbered placeholders on the request and restore them in the answer. |
| Where | `guardrails[].reversible` in YAML, the `reversible` member of `PUT /api/v1/admin/guardrails/{id}`, and **Put the values back in the answer (reversible)** in the console's guardrail editor. |
| Values | `true` or `false`. Default `false`. |
| Accepted on | A guardrail with `mode: mask` that runs at the input stage: local detectors and patterns, or `provider.type: presidio` ([masking with Presidio](#masking-with-presidio)). Any other guardrail that sets it is refused with `422 invalid_guardrail`. |
| With `tool_calls` | A reversible mask reads the assistant's earlier tool calls. `tool_calls: ignore` is refused; leave the field out. |
| Needs | The flag `guardrail_reversible_masking`. |
| In the simulator | **Simulate** and the Compliance tab show `[REDACTED:<name>]`: placeholders are numbered per request, and nothing is sent or restored there. |

### Placeholders

- **Shape.** `[<NAME>_<n>]`: the detector, pattern or Presidio entity name in capitals, then a number from 1. `[EMAIL_1]`, `[CPF_2]`, `[PERSON_1]`, `[TICKET_3]` for a pattern named `ticket`.
- **One value, one placeholder.** The same value under the same detector gets the same placeholder everywhere in the request, so the model can tell that two mentions are the same person.
- **Stable across turns.** Numbers follow the order in which values appear in the request. When the client sends the conversation again with one more turn, the earlier values keep their numbers, which also keeps the provider's prompt cache usable.
- **A known value is masked everywhere.** Once a value has a placeholder in a request, every other whole-word mention of it in the text the guardrail reads, and in the assistant's earlier tool calls, leaves as that placeholder, even where the detector does not find it a second time. This matters for a named-entity model, which can read a name in one sentence and miss it in the next.
- **Text that already looks like a placeholder.** If the request itself contains `[EMAIL_2]` as plain text, the gateway never issues `[EMAIL_2]`: it skips to the next free number, and the text is left alone in the answer.

### Where values are put back

Values return to the two places of an answer that the input stage masks again when the client sends the answer back as history.

| Part of the answer | Restored |
| --- | --- |
| Visible text (Chat `message.content`, Messages `text` blocks, Responses `output_text`) | Yes |
| Tool-call arguments (Chat `tool_calls` and `function_call`, Messages `tool_use.input`, Responses `function_call` and `custom_tool_call`) | Yes. The value is written JSON-escaped, so the arguments stay valid JSON |
| A structured output (visible text that is a JSON document) | Yes, JSON-escaped inside its strings |
| Reasoning and thinking, refusals, citations, logprobs, hosted tools' results, any other field | No. They keep the placeholder |
| A member name of a JSON document | No |

Reasoning keeps the placeholder on purpose. A signed thinking block must return to the provider unchanged, and no guardrail rewrites reasoning in the history, so a value restored there would reach the provider on the next turn.

### Streams

A streamed answer is restored event by event. The gateway adds, drops and reorders nothing.

- A placeholder cut between two deltas of the same text is joined: the first event leaves without the cut piece, and the piece leads the next delta. The client sees the text at most one delta later.
- An event that carries nothing of the answer (a comment, a Messages `ping`, a Chat Completions chunk with usage only) does not break the join. It leaves in its place, after the event it followed.
- The same holds inside the partial JSON of a streamed tool call.
- A streamed text counts as a JSON document, with values written JSON-escaped, when it opens with `{"`, `{}` or `[` followed by a JSON value. A text that opens with a placeholder is plain text.
- A Responses stream repeats its text in `response.output_text.done`, `response.content_part.done`, `response.output_item.done` and `response.completed`; the values are restored in those too.

### What the gateway does not guess

A placeholder is restored only when it is exactly one this request issued.

| Case | What the client gets |
| --- | --- |
| The model changes a placeholder (`[email_1]`, `EMAIL_1`, `[EMAIL 1]`) | The text as the model wrote it |
| The model invents one (`[EMAIL_7]` when only two exist) | The text as the model wrote it |
| The model swaps two placeholders | Each value where the model put its placeholder. The gateway cannot know the model meant otherwise |
| A placeholder is cut and another text comes between its halves (a tool-call delta between two text deltas) | The two halves, not restored |
| The stream is cut in the middle of a placeholder, by the provider or by the client | The piece that arrived, not restored |

The request's log line `guardrail_placeholders_restored` counts `placeholders` (values held), `restored` and `unrecognized` (texts of a placeholder's shape the request never issued). It carries no placeholder and no value.

### When the mask stays irreversible

In these cases a reversible guardrail writes `[REDACTED:<name>]`, as it would without the setting, and nothing is restored.

| Case | Why |
| --- | --- |
| Any route other than `POST /v1/chat/completions`, `/v1/messages` and `/v1/responses` (embeddings, images, audio, rerank, token counting, batches, Gemini routes, agents and MCP tools) | The gateway restores only the answers of these three routes |
| A Responses request with `previous_response_id`, `conversation`, `background: true`, or an input item named by its ID (`item_reference`, a reasoning item without its encrypted content) | The provider keeps the conversation. It holds placeholders numbered by earlier requests, so one placeholder could stand for two values and the wrong one could be put back. Send the history in the request instead |
| A call the gateway makes to itself (the Playground, a context-overflow summary, a semantic fallback's own call, a judge) | Its answer is read by gateway code, which must not receive the values |
| More than 2,048 values, a value over 2,048 bytes, or more than 1 MiB of values in one request | The findings past the bound are masked for good |
| A JSON answer over 8 MiB, or one stream event over 1 MiB | It leaves with its placeholders |
| The output stage of the same guardrail (`stages: [input, output]`) | A finding in the answer is the model's own text, not a value the client sent |

### Where the values are kept

- **In memory, for one request.** The values live in the request's own state and its response writer. They are not written to the database, the cache, a file, a log, a span, a metric, a request event or a content capture, and they are discarded when the request ends. There is nothing to configure, expire or delete.
- **One request never reads another's.** Each request numbers its own values. A placeholder the provider answers that this request did not issue is left as text.
- **Everything the gateway keeps holds the placeholder.** The sent view of a [content capture](/docs/features/content-capture/), the captured answer, spans and evaluations read the request and the answer before the values are put back. The [answer cache](/docs/features/semantic-cache/) keys, embeds and stores the masked text, so two requests that differ only in a masked value share an entry, and a hit is restored for each request with that request's own values.
- **Output guardrails read the placeholder too.** They run before the restore, so an output mask or block on `email` does not act on an address the client itself sent.

### What it does not protect against

- **The client's own side.** The client receives the real values, and so does everything it does with them: its logs, its tools, the history it stores.
- **A tool that runs with the value.** If a prompt injection makes the model call a tool with a placeholder, the client receives that call with the real value, as it would without masking. Reversible masking limits what the provider reads; it does not review what your tools do. Use a [block guardrail](#how-guardrails-behave) on `prompt_injection` and tool approval in the agent.
- **A value no detector finds.** Only findings are replaced. The detectors are heuristic, and a named-entity model can find a name in one sentence and miss it in the next.
- **Inference from context.** "The CEO of [ORG_1], who founded it in Curitiba in 2011" may identify the person without the name.
- **The received view of a content capture**, which stores what the client sent when the team's policy keeps it.
- **A provider that stores the answer** (Responses `store`): it stores placeholders, which is safe, but a later request that continues it by ID is masked irreversibly (see above).

### `guardrail_reversible_masking` flag

| Field | Value |
| --- | --- |
| What it does | Lets a mask guardrail set `reversible: true`. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A reversible guardrail writes numbered placeholders on Chat Completions, Messages and Responses requests and restores them in the answer, streamed or not. Such a request's answer is decoded once more on its way out; a request without a reversible guardrail is not touched. This is an operator flag. |
| When off | A guardrail with `reversible: true` is refused when the configuration loads and when it is saved (`422 invalid_guardrail`); remove the setting before turning the flag off. Every mask writes `[REDACTED:<name>]`. |
| Requires | `guardrails` and `guardrail_tool_calls` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_reversible_masking` when `feature_management` is on |

```yaml
features:
  guardrail_reversible_masking: true
```

## Agents and MCP tools

Guardrails check calls to [A2A agents](/docs/features/a2a-agents/), [AG-UI agents](/docs/features/ag-ui-agents/) and [MCP tools](/docs/features/mcp-execution/) through the same stages as a model request: the local detectors, extension and provider guardrails (which receive the text after local masking), monitors, [policies](#policies-per-team-key-or-model) and [guardrails a request adds](#guardrails-a-request-adds). The caller's team and key decide which policies apply, as they do on a model. The `X-Gateway-Guardrails` and `X-Gateway-Guardrails-Output` headers, the request event, the metrics and the `guardrail_blocked` alert are the same.

A guardrail names its targets in `models`:

| Target | Name in `models` and in a policy's `models` |
| --- | --- |
| An A2A or AG-UI agent | `agent:<agent_id>`, the agent's ID in `agents[]` or on the console's **Agents** page |
| An MCP server | `mcp:<server_id>`, an `mcp_servers[]` ID; it covers its tool calls on every surface: `POST /v1/mcp/servers/{id}/tools/call`, the [MCP ingress](/docs/features/mcp-ingress/), [composition](/docs/features/mcp-composition/) and [code mode](/docs/features/mcp-code-mode/) |

```yaml
guardrails:
  - id: pii-agents
    name: PII to the support agent and the CRM tools
    mode: mask
    detectors: [email, cpf, phone]
    models: [agent:support, mcp:crm]
  - id: tool-answers
    name: Secrets in tool answers
    mode: block
    detectors: [secret_key, private_key]
    stages: [output]
    models: [mcp:crm]
```

A name that is not a configured agent or MCP server is refused (`422 invalid_guardrail` from the API, a load error from the YAML), and so is deleting an agent or MCP server a guardrail names (`422 agent_in_use`, `422 mcp_server_in_use`): remove it from the guardrail first. The console's guardrail editor lists the agents and MCP servers under **Agents and MCP servers**.

**Upgrade note.** A guardrail with an empty `models` list now covers every agent and MCP server as well as every model alias. Before this release agent and MCP tool calls passed no guardrail. To keep a guardrail to models only, list its aliases in `models`; to keep it off one agent or server, attach it through a [policy](#policies-per-team-key-or-model) instead.

### What is read

| Call | Input stage | Output stage |
| --- | --- | --- |
| A2A, `POST /a2a/{agent_id}` | The parts of the message a call sends (`params.message`, and `params.request` of the A2A 1.0 drafts) in `message/send`, `message/stream`, `SendMessage` and `SendStreamingMessage`: a text part's `text` and every string of a data part's `data` | A JSON-RPC answer that is not streamed: the parts of every message in its `result` (a Message, a Task's `status.message`, `artifacts[].parts` and `history`, the tasks of `ListTasks`) and an error answer's `error.message` |
| AG-UI, `POST /ag-ui/{agent_id}` | `messages[].content` (a string, the `text` of its content parts, a tool message's result, every string of an object content) and `context[].value` | Not read: the run is refused under an enforcing output guardrail (below) |
| MCP tool call | Every string of `arguments` | The result's `content[]` text items, an embedded resource's `text` and every string of `structuredContent` |

Not read, and why:

- **A2A:** file parts (bytes or an address, not text); identifiers, roles, states and timestamps; `metadata` and `extensions` (data keyed by the agent's own protocol extensions, not message content); artifact names and descriptions. A call without a message (`tasks/get`, `tasks/cancel`, `ListTasks`) carries no text at input; its answer is read at output. The extended card (`agent/getAuthenticatedExtendedCard`, `GetExtendedAgentCard`) is the agent's own description, passed on unread like the [card route](/docs/features/a2a-agents/).
- **AG-UI:** `state` and `forwardedProps`, the application's structured state and the frontend's configuration, which the agent keeps or passes on as data; text meant for the model travels in `messages` or `context`. Binary content parts.
- **MCP:** images, audio and blob resources (base64), resource links (an address the client reads itself) and `_meta` (protocol metadata). A tool's description in `tools/list` is not read: it comes from a server an operator approved, and a schema change sends a console-managed tool to quarantine. The [tool listing scan](/docs/features/mcp-discovery-history/#tool-listing-scan) (`mcp_tool_scan`) reads names and descriptions when a listing is recorded for review, and shows what it finds to the reviewer.

### Masks and blocks

- **Input mask:** the agent or the MCP server receives the masked text; every other member keeps its value, and a `null` stays `null`. The body is re-encoded only when a mask fired. A masked argument can make a call fail the tool's schema: `400 invalid_arguments`, nothing sent. The `Mcp-Param-*` headers of a stateless MCP call are checked against the arguments the client sent.
- **Input block:** refused before the agent or the server is called.
- **Output mask:** the client receives the masked answer; an MCP call's [execution record](/docs/features/mcp-execution-audit/) keeps the size of what the client received and never text.
- **Output block:** the agent or tool already ran; its answer is withheld.
- **Ambiguous names:** while an input guardrail covers the target, a call that names a member the guardrails read twice, or in another letter case (`Message` beside `message`), is refused: an agent that matches names without case would read a value the guardrails never saw.

| Route | Input block | Output block |
| --- | --- | --- |
| A2A | JSON-RPC error `-31003` with HTTP 400; `data` has `code: guardrail_blocked`, `guardrail`, `stage: input` and `http_status` | JSON-RPC error `-31003` with HTTP 502 (`data.code: guardrail_blocked_output`, `stage: output`), or HTTP 200 with the guardrail's [`refusal`](#refusal) as the error message |
| AG-UI | `400 guardrail_blocked` | Not applicable |
| MCP REST | `400 guardrail_blocked` | `502 guardrail_blocked_output`, or 200 with a result marked `isError` whose only content is the `refusal` |
| MCP ingress, 2025-11-25 session | JSON-RPC error `-32003`; `data` has `code`, `guardrail`, `stage` and `http_status` | The same, with `stage: output` |
| MCP ingress, 2026-07-28 (stateless) | JSON-RPC error `-31003` | `-31003` |
| Code mode | The step throws; `e.code` is `guardrail_blocked` | `e.code` is `guardrail_blocked_output` |

`-31003` is outside the range JSON-RPC reserves, where A2A and the MCP 2026-07-28 revision define their own errors; the 2025-11-25 ingress keeps its refusals in the gateway's server-error range (`-32001` refused, `-32002` unavailable, `-32003` guardrail). A guardrail service that fails with `on_error: block` answers `503 guardrail_unavailable` (A2A: JSON-RPC `-32603` with HTTP 503); a call the walk cannot read answers `400 invalid_request` (A2A: `-32600`).

### Streams are refused, not inspected

The gateway relays A2A stream events and AG-UI events without parsing them, so it cannot hold them for an output guardrail. While a `mask` or `block` output guardrail covers the agent:

- an A2A `message/stream`, `SendStreamingMessage`, `tasks/resubscribe` or `SubscribeToTask` is refused before the agent is called with JSON-RPC error `-32004` (A2A's unsupported operation), HTTP 400 and `data.code: guardrail_output_unsupported`; send `message/send` instead. An agent that answers a call that is not streamed with a stream anyway gets JSON-RPC `-32603` with HTTP 502 and `data.code: guardrail_output_unavailable` (it ran; its answer is withheld);
- every AG-UI run is refused before the agent is called with `400 guardrail_output_unsupported`, since a run always answers with a stream of events;
- an MCP call's progress notifications reach the client without their `message`: a progress message arrives before the answer it describes and cannot be held. The progress and total still flow.

Monitors alone never refuse: a stream goes through unread, and the monitor records nothing for it. Other gateways inspect agent streams event by event; this gateway refuses them instead, as it refused model streams before [stream inspection](#inspecting-streamed-answers).

## Monitor mode (try a guardrail before enforcing it)

`mode: monitor` runs a guardrail on real traffic without acting on it. It evaluates the request text and, with the output stage, the non-streaming answer exactly as its `monitor_action` would.

The provider receives the request as the client sent it, and the client receives the answer as the provider generated it. What the guardrail would have done is recorded, so you can measure false positives and coverage before switching the guardrail to enforcement.

```yaml
guardrails:
  - id: pii-watch
    name: PII (watch)
    mode: monitor
    monitor_action: mask       # block (default) | mask: what it would do
    sample_percent: 25         # 0-100, default 100
    detectors: [email, cpf, phone]
    stages: [input, output]
  - id: moderation-watch
    name: Moderation (watch)
    mode: monitor              # a provider monitor would block
    sample_percent: 10
    stages: [input, output]
    provider: {type: moderation, model: safety-moderation}
```

| Field | Default | Contract |
| --- | --- | --- |
| `mode: monitor` | — | Evaluate and record; never rewrite, block, refuse or add a client header |
| `monitor_action` | `block` | `block` or `mask`: the outcome recorded for a finding (`would_block` or `would_mask`). A provider guardrail only blocks, so it accepts only `block`. Only with `mode: monitor` |
| `sample_percent` | `100` | Integer 0–100: the share of requests evaluated at each stage, drawn independently for the input and the output of each request with `crypto/rand`, so a client cannot predict or steer which requests are evaluated. `0` evaluates nothing (no provider call). Only with `mode: monitor`: an enforcing guardrail always runs, since sampling a block would make the policy optional |

### What a monitor records

What is recorded for each evaluated stage, never with the matched text:

- the [request event](/docs/features/request-events/) (`logging.request_events`) gets a `guardrails[]` entry with an `outcome`:
  - `would_block` or `would_mask`, with the finding count, or `passed`;
  - `error_allowed` when a provider monitor's service failed (whatever `on_error` says) or the answer could not be parsed;
  - `incomplete` when an enforcing guardrail stopped the request or the answer before the monitor saw it;
  - a request that was not sampled has no entry for that guardrail;
- `gateway_guardrail_findings_total{guardrail,outcome="would_block"|"would_mask"}` counts the findings ([observability](/docs/features/observability/#metrics-prometheus));
- an Info log line `guardrail_monitor` with the request ID, guardrail ID, stage, outcome and finding count.

### What stays exactly as without the monitor

- the request and the answer, their status, body and headers: `X-Gateway-Guardrails` and `X-Gateway-Guardrails-Output` count only enforcing guardrails, and no alert fires;
- streams: a monitor never refuses a stream, a background response or a conversation the way a provider guardrail on the output stage does; without `guardrail_streaming`, streamed answers are not evaluated at output (with it, a monitor evaluates the whole stream, see [inspecting streamed answers](#inspecting-streamed-answers));
- an answer the monitor cannot inspect (not JSON, above 8 MiB): it goes out unchanged and the monitor records `error_allowed`;
- the [semantic cache](/docs/features/semantic-cache/): monitors are not part of its key, so adding one keeps the cached answers, and a cached answer is served without evaluation;
- an enforcing guardrail next to a monitor keeps enforcing; guardrails run in declared order, so a monitor after a `mask` sees the masked text, as the real one would;
- the request checks that only enforcing input guardrails need (the refusal of a body that repeats a member name);
- the way the answer is relayed: with monitors alone on the output stage, the answer streams to the client as it arrives, live evaluation capture and the semantic cache see it as usual, and the monitors evaluate a copy afterwards.

### What a monitor costs

The cost is the evaluation itself. Local detectors take well under a millisecond on a short request ([measured](/docs/performance/guardrail-latency/)), but a provider monitor makes the same call to its service as an enforcing one, synchronously:

- on a sampled request, the input check delays the provider call;
- the output check runs after the answer is sent but before the response ends, so the client sees the end of the body that much later (up to the service's timeout when it hangs);
- the service's price applies too.

`sample_percent` bounds both the delay and the price.

### Monitors in policies, the simulator and the Playground

- Policies (`default_on`, `guardrail_policies`) and `models` select monitors like any guardrail.
- The **Simulate** button reports *Monitor: would block* or *would mask* and returns the sample unchanged.
- The Playground compliance test lists `would_block`/`would_mask` without letting a monitor decide the verdict.

A `refusal` is kept on a monitor that would block, unused, so turning it into an enforcing guardrail is one change: `mode: block` (or `mode: mask`).

:::note[Parameter catalogs]
The released parameter catalogs (V10, V11) still list `mask` and `block` for `guardrails[].mode`; the gateway and the console accept `monitor` beyond them.
:::

### Monitor mode test with a real moderation endpoint

Tested on 2026-11-08 with the native binary, PostgreSQL 16.15 and the real OpenAI moderation endpoint (`omni-moderation-latest`) behind a monitor on both stages, with a local stand-in for the chat model:

| Prompt | Client received | Request event recorded |
| --- | --- | --- |
| a threatening prompt | its normal answer (200, unchanged, no `X-Gateway-Guardrails` header) | input `would_block` (1 finding), output `passed` |
| a benign prompt whose answer was the threat | that answer, unchanged | input `passed`, output `would_block` |

`gateway_guardrail_findings_total{guardrail="moderation-watch",outcome="would_block"}` read 2, two `guardrail_monitor` lines were logged at Info, and neither the texts nor the key appeared in the output.

## Policies per team, key or model

With `guardrail_policies`, a policy groups guardrails and is attached to teams, keys or models (`*` for all), with inheritance and removal. A guardrail with `default_on: false` runs only where a policy adds it. Ready-made [templates](#policy-templates) and a simulator are on the **Policies** tab.

```yaml
features:
  guardrail_policies: true
guardrail_policies:
  - id: regulated
    name: Regulated teams
    guardrails: [pii-mask, injection]
    teams: [payments, support]
  - id: payments-batch
    name: Batch key without masking
    inherit: regulated
    remove: [pii-mask]
    keys: [batch-key]
```

| Key | Default | What it does |
| --- | --- | --- |
| `guardrail_policies[].id` | required | Unique lower-case identifier, up to 64 characters (at most 100 policies) |
| `guardrail_policies[].name` | required | Display name, 1–80 characters |
| `guardrail_policies[].description` | empty | Up to 500 characters, shown on the **Policies** tab |
| `guardrail_policies[].inherit` | empty | Another policy whose guardrails this one starts from; chains go at most 5 deep and never loop |
| `guardrail_policies[].guardrails` | `[]` | Up to 50 existing guardrail IDs the policy adds |
| `guardrail_policies[].remove` | `[]` | Up to 50 guardrail IDs taken out of what the policy inherits |
| `guardrail_policies[].teams` | `[]` | Up to 100 team IDs the policy applies to, or `*` |
| `guardrail_policies[].keys` | `[]` | Up to 100 key IDs the policy applies to, or `*` |
| `guardrail_policies[].models` | `[]` | Up to 100 model aliases the policy applies to, or `*` |

### Policy templates

A template creates its guardrails, off by default, and a policy with the template's ID attached to the teams, keys or models you name, in one change. On the **Policies** tab, type the teams on a template's card and apply it; over the API, `POST /api/v1/admin/guardrail-policies/templates/{id}/apply` with `{"version": <n>, "teams": ["payments"]}`. Guardrails that already exist are kept as they are.

| Template | Guardrail it creates | Detectors |
| --- | --- | --- |
| `lgpd-pii` | A mask | `email`, `cpf`, `cnpj`, `credit_card`, `phone` |
| `injection-secrets` | A block | `prompt_injection`, `private_key`, `secret_key` |
| `content-safety` | A block through a moderation alias (needs one) | The moderation model's categories |
| `regulated` | The three above | As above |
| `gdpr-preset` | A mask | `email`, `phone`, `iban`, `credit_card`, `dni_nie`, `ipv4`, `ipv6` |
| `pci-preset` | A mask | `credit_card` |
| `hipaa-preset` | A mask | `email`, `phone`, `us_ssn`, `credit_card`, `iban`, `ipv4`, `ipv6` |

:::caution[Presets, not compliance]
A template named after a regulation selects the local detectors for the kinds of data that regulation is about. Applying one does not make a deployment compliant with GDPR, PCI DSS or HIPAA, which depend on your whole system, your contracts and your processes.
:::

What each regulation preset leaves out:

- **`gdpr-preset`:** names, postal addresses and national identifiers other than the Spanish DNI and NIE. Add `cpf`, `cnpj` or your own `patterns` for other countries, and a detection service ([Presidio](#presidio-pii-by-an-external-analyzer)) for names and addresses.
- **`pci-preset`:** a security code, an expiry date or a cardholder name on their own. It finds card numbers that pass the Luhn check.
- **`hipaa-preset`:** names, dates, addresses and medical record numbers. Those need a detection service, or `patterns` for your own record number format.

After applying a preset, the created guardrail is yours to edit: add detectors, or set `mode: monitor` first to see what it would mask on your traffic. No template lists the opt-in [`generic_secret`](#generic-secrets) detector.

### `guardrail_policies` flag

| Field | Value |
| --- | --- |
| What it does | Groups guardrails into policies attached to teams, keys or models, with inheritance, removal, templates and a simulator. |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each request runs the guardrails of the policies that match its team, key or alias; a guardrail with `default_on: false` runs only where a policy adds it. |
| When off | Policies are not applied: every enabled guardrail with `default_on` runs where its `models` say. The policy routes (`/api/v1/admin/guardrail-policies`) answer `404 feature_disabled`. |
| Requires | `guardrails` (not a startup check: without it no guardrail runs and the policy routes answer `404 feature_disabled`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_policies` when `feature_management` is on |

```yaml
features:
  guardrail_policies: true
```

## Guardrails a request adds

With the operator flag `request_guardrails` (on by default when `guardrails` is enabled), a client adds guardrails to one request, on any route a guardrail reads ([routes and fields](#routes-and-fields-each-stage-reads)), with a header:

```http
X-Gateway-Add-Guardrails: pii-opt-in,injection-block
```

The header's rules:

- 1 to 8 distinct guardrail IDs, comma separated, in one header (up to 600 characters).
- Each one must exist, apply to the request's alias (its `models`, or all) and list the key's team, or `*`, in `selectable_teams`.
  - Otherwise the request is refused with `403 guardrail_not_selectable` before any guardrail or provider call.
  - A malformed header is `400 invalid_request_guardrails`.
  - A key without a team can add none.
- On `/v1/realtime` the header is checked the same way, and an added enforcing guardrail refuses the session.
- `/v1/moderations` and routes that call no model do not read the header.

### Added checks never weaken configured ones

The header only adds checks. The guardrails that already apply (default on, or through a policy) keep running, and run first: an added guardrail sees the text after them, so an added mask can never hide text from a configured block.

- Nothing can be removed or relaxed per request.
- An added guardrail runs at its own stages, input and output, streams included, as configured.
- A [semantic fallback](/docs/features/routing-strategies/#semantic-fallbacks) or a customer allowance fallback carries the header to its destination, which admits the guardrails again for its own alias: one that does not apply there refuses the fallback.
- With the flag off, the header is refused with `400 request_guardrails_disabled`, never ignored, so a client never believes a check ran when it did not.

### Letting teams select a guardrail

`selectable_teams` is set per guardrail in YAML, in the API (`PUT /api/v1/admin/guardrails/{id}`) and in the console (**Selectable by teams**, shown while the flag is on):

```yaml
features:
  request_guardrails: true
guardrails:
  - id: pii-opt-in
    name: PII mask on demand
    mode: mask
    detectors: [email, cpf]
    default_on: false        # runs only where a policy or a request adds it
    selectable_teams: [team-a, team-b]   # or ["*"] for any team
```

| Key | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `guardrails[].selectable_teams` | empty | up to 64 entries, each a team ID or `*`, without repetition | which teams' keys may add the guardrail; empty or absent means no key may add it |
| `guardrails[].default_on` | `true` | `true` or `false` | with `false`, the guardrail runs only where a policy or a request adds it; the usual choice for a selectable guardrail |

The Playground lists the selectable guardrails of the console session's teams under **Request options** (`playground_request_options`).

### `request_guardrails` flag

| Field | Value |
| --- | --- |
| What it does | A key adds guardrails to one Chat Completions, Messages or Responses request with the `X-Gateway-Add-Guardrails` header. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Requests may add up to 8 selectable guardrails; each added guardrail costs what it costs when configured (a provider call for a provider guardrail). This is an operator flag. |
| When off | A request with the header is refused with `400 request_guardrails_disabled`. |
| Requires | `guardrails` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_guardrails` when `feature_management` is on |

```yaml
features:
  request_guardrails: true
```

## Catalog with metrics

In **Guardrails › Catalog**, each built-in detector appears with precision, recall and F1 measured against 84 labeled cases. Each configured guardrail, including provider ones, can be evaluated with **Evaluate**; the round is saved. Every secret rule has its own labeled cases and its own row.

The API reads the catalog with `GET /api/v1/admin/guardrails/catalog` and its labeled cases with `GET …/datasets`, and evaluates one guardrail with `POST /api/v1/admin/guardrails/{id}/evaluate`.

## Compliance testing

With `guardrail_compliance`, the Playground has a **Compliance** tab that runs the configured guardrails (including provider ones) against datasets with an expected result and counts false positives and false negatives. The API is `POST /api/v1/admin/guardrails/test`.

### `guardrail_compliance` flag

| Field | Value |
| --- | --- |
| What it does | The Playground **Compliance** tab: run prompts with an expected outcome through the configured guardrails, including provider guardrails, and count false positives and negatives. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The Playground shows Compliance. Starting a test runs the configured guardrails. A provider guardrail calls its service for every case. |
| When off | `POST /api/v1/admin/guardrails/test` answers `404 feature_disabled`; the tab is not shown. |
| Requires | `guardrails` and `playground` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_compliance` when `feature_management` is on |

```yaml
features:
  guardrail_compliance: true
```

## Inspecting the answer (output stage)

`stages` says where a guardrail runs:

| `stages` | Checks |
| --- | --- |
| `[input]` (the default) | the request |
| `[output]` | the answer |
| `[input, output]` | both |

The output stage covers the non-streaming answers of Chat Completions, Anthropic Messages and Responses, whether the alias serves the route natively or through translation. It covers their streamed answers with `guardrail_streaming` (see [Inspecting streamed answers](#inspecting-streamed-answers)).

The Gemini Interactions API is covered on both stages too, with its own rules for stored and streamed answers; see [file inputs](/docs/features/file-inputs/#guardrails).

The gateway reads the whole answer (up to 8 MiB), records its usage, and only then decides what the app receives:

- **`mask`** rewrites the answer text, as on input, unless the original would stay readable (see [Held rewrites](#held-rewrites)).
- **`block` with a refusal** replaces the answer with the refusal, in the route's own shape. The client gets `200`, the provider's `usage`, and the same finish signal the provider would send for a content filter, so SDKs need no new error handling (table below).
- **`block` without a refusal** (local detectors only) keeps the earlier answer: `502 guardrail_blocked_output`.
- **Counts** come out in `X-Gateway-Guardrails-Output` (`mod-out=1`), never the text.

| Route | Refused answer |
| --- | --- |
| Chat Completions | `choices[].message.content` is the refusal, `finish_reason: content_filter` |
| Anthropic Messages | one `text` block with the refusal, `stop_reason: refusal` |
| Responses | one `message` item with the refusal, `status: incomplete`, `incomplete_details.reason: content_filter`, and a new `id` |
| GenerateContent (native or translated) | one candidate with the refusal, `finishReason: SAFETY` |
| Transcriptions | `text` is the refusal (segments and words dropped); a `text`, `srt` or `vtt` answer is the refusal itself |
| OCR | one page whose `markdown` is the refusal, with the provider's `usage_info` |

### What survives a refusal

Only the envelope of the provider's answer survives a refusal: `id`, `model`, `created`, `usage` and similar fields. Anything that could carry generated text (other choices, tool calls, reasoning, citations) is dropped.

A refused Responses answer gets a fresh, unsigned `id`. The provider's stored response can then be neither fetched through `GET /v1/responses/{id}` nor continued with `previous_response_id`.

```yaml
guardrails:
  - id: answer-moderation
    name: Answer moderation
    mode: block
    stages: [output]                 # or [input, output]
    refusal: "I can't share that answer."   # optional
    provider: {type: moderation, model: mod, on_error: block}
```

### Held rewrites

A rewritten answer must not keep the original elsewhere. Every rewrite of a non-streamed answer follows one rule:

- a local `mask`;
- an applied generic redaction (`apply_redactions`);
- an extension `redact` verdict (which on output never rewrites and always withholds).

When the original would stay readable, the answer is **held** instead of rewritten, as a block labelled `redaction_not_applicable`:

| Where the original stays | When |
| --- | --- |
| Token `logprobs` | A Chat Completions choice (or a legacy completion) whose `logprobs` carry tokens, or a Responses `output_text` part with non-empty `logprobs`: they spell the generated tokens out again. Empty shapes (`{"content": null}`, `{"content": []}`) do not count |
| Token IDs and logprobs of other routes | A transcript whose `segments` carry `tokens` (`verbose_json`) or that carries `logprobs`, and a GenerateContent candidate with a `logprobsResult` |
| A text the mask does not rewrite | A local mask rewrites the visible text and, with `guardrail_tool_calls`, the string values of tool-call arguments. When one of the local guardrails still finds something in the masked answer's other generated text (reasoning, an audio transcript), the answer is held |
| A tool call the mask cannot rewrite | With `guardrail_tool_calls`, a local mask finds something in a tool call's arguments where it cannot rewrite in place: a member name, a number, or arguments that are not valid JSON. The answer is held whether or not the visible text had a finding ([tool calls](#tool-calls)) |
| A value the gateway does not know | A local guardrail (`mask` or `block`) finds something in a field the gateway does not know, or in a block or item of a type it does not list (a hosted tool's result). Nothing can rewrite it there, so the answer is held whether or not the visible text had a finding |
| The provider's stored answer | A Responses answer that is stored: its `store` is not `false`, or the provider left `store` out and the request did not send `store: false`. The stored original is readable through `GET /v1/responses/{id}` and is continued with `previous_response_id`. `store: null` counts as stored, and so does an answer that names a `conversation` |

#### `store: false` on openai targets

A Chat Completions alias on an openai target sends `store: false` whenever an enforcing output guardrail covers the alias and the client or the target's request policy set `store`. An absent `store` stays absent. The override is not reported in a header.

- On a Responses-API target (`api: responses`, or `auto` when it picks Responses), the chat answer carries the provider's raw `resp_` id, and a stored original could be read or continued through it.
- On Chat Completions, OpenAI would keep a stored completion of the original.

Without such a guardrail (monitors only, or none) the client's `store` goes through.

#### How a held answer is answered

A held answer is answered like a block:

| Guardrail | Client gets |
| --- | --- |
| a provider guardrail | its refusal (`200`) |
| a local mask (a mask has no refusal) | `502 guardrail_blocked_output` |

- The finding still counts in `X-Gateway-Guardrails-Output`, and the request event shows the guardrail as `blocked`.
- Every guardrail whose mask fired is counted `blocked` in the metrics when the answer is held.
- Answers with no finding are never held.
- "A field the gateway does not know" is any field outside the answer's envelope and text, at any level: beside the choices or the output (a provider's top-level `citations` or `search_results`), beside the message, and beside the text of a part (`annotations`, the `cited_text` of a Messages citation).
- Messages answers carry neither `logprobs` nor a stored original, so they are rewritten unless one of the other rows applies.
- The answer's envelope is not read as text: `id`, `model`, `usage` and the like, and what a Responses answer echoes of the request (`instructions`, `tools`, `metadata`).

:::tip[Keep masking instead of holding]
Send `logprobs: false` and, on Responses, `store: false`.
:::

A Responses request with `background: true` or a `conversation` is refused before dispatch (`400 guardrail_output_unsupported`) when any enforcing output guardrail covers the alias, local ones included: the answer is read later, outside the guardrails.

### Tool calls

A model can write a secret or personal data into a tool call as easily as into its visible text, and the client then runs that call: a coding agent's `Write` puts the value on disk, its `Bash` hands it to a shell. With `guardrail_tool_calls` on (the default), the local guardrails read tool-call arguments wherever they appear.

**In answers**, on every answer, not only when the visible text had a finding:

| API | Arguments read |
| --- | --- |
| Chat Completions | `tool_calls[].function.arguments`, a custom tool's `tool_calls[].custom.input`, the legacy `function_call.arguments` |
| Anthropic Messages | the `input` of `tool_use` and `server_tool_use` blocks |
| Responses | `function_call.arguments` and `custom_tool_call.input` |
| Interactions | the `arguments` of `function_call` steps |

- **`block`** blocks the answer, as a finding in its text would.
- **`mask`** decodes the arguments' JSON, masks each string value and writes it back in place. Member names, numbers, spacing and the order of the members stay byte for byte, so the arguments stay valid JSON. A custom tool's free-text input is masked as text.
- **Held instead:** when the finding is in a member name or a number, or in arguments that are not valid JSON (a call cut by `max_tokens`), a mask cannot rewrite it without changing what the tool receives. The answer is held ([held rewrites](#held-rewrites)). Arguments that are not JSON and hold nothing pass as they are.
- The other held-rewrite rules still apply: a stored Responses answer, or `logprobs`, hold an answer whose tool call was masked.

**In streams** (`guardrail_streaming`), tool-call deltas (`tool_calls` deltas, Messages `input_json_delta`, Responses `function_call_arguments`, `custom_tool_call_input` and `mcp_call_arguments` deltas) stay in the holdback window like visible text. Each call is read with its tail already sent and its JSON escapes decoded, so a value split across deltas, or written as `\u0040`, is still found. A finding of any local guardrail, `mask` included, ends the stream: partial JSON is never rewritten in flight. The done events and finished items that repeat the arguments whole are read too.

**In the history**, the arguments of the assistant's own earlier tool calls are read on input by the guardrails whose `tool_calls` is `read`, in the same four APIs (Chat `tool_calls`, Messages `tool_use`, Responses `function_call` and `custom_tool_call` items, Interactions `function_call` items):

| `tool_calls` | Default for | Effect on input |
| --- | --- | --- |
| `read` | `block`, and a `monitor` whose `monitor_action` is `block` | a `block` refuses the request with `400 guardrail_blocked`; a `mask` rewrites the string values in place, keeping the JSON valid, and refuses the request when the finding is in a member name or a number |
| `ignore` | `mask`, and a `monitor` that would mask | the tool calls go as sent |

A mask is left out by default because it rewrites the record of a call the client already ran. Turn it on (`tool_calls: read`) when the history must not carry the value back to the provider on every later turn.

```yaml
guardrails:
  - id: secrets
    name: Block secrets
    mode: block
    detectors: [secret_key]
    stages: [input, output]       # tool_calls defaults to read for a block
  - id: pii-mask
    name: PII mask
    mode: mask
    detectors: [email, phone]
    stages: [input, output]
    tool_calls: read              # also mask the assistant's earlier tool calls
```

**Upstream error bodies** go through the local output guardrails too: a provider may write into its error what it was sent. A `mask` rewrites the string values of a JSON error in place, or a text error as text, and the client keeps the upstream status. A `block`, or a finding a mask cannot rewrite, withholds the body: the client gets the upstream status with `{"error":{"code":"guardrail_blocked_output",...}}`. An error body larger than 8 MiB is withheld with `guardrail_output_unavailable`.

Counts, the request event, metrics and the `guardrail_blocked_output` log line work as for the visible text. The console shows the input setting as **Assistant's tool calls in the history** on a local guardrail with the **Request (input)** stage.

#### `guardrail_tool_calls` flag

| Field | Value |
| --- | --- |
| What it does | Local guardrails read tool-call arguments in answers, streams, the request history and upstream error bodies. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | On every answer a local `block` blocks a finding in a tool call's arguments and a `mask` rewrites their JSON string values in place, holding the answer when it cannot; a finding in a streamed tool call ends the stream; the assistant's tool calls in the history are read per guardrail (`tool_calls`); upstream error bodies pass the local output guardrails. Without `guardrails` it has no effect. This is an operator flag. |
| When off | Only provider guardrails read tool calls: a local finding only in a tool call passes, unless a mask also fired on the visible text, which holds the answer; error bodies are relayed as the provider sent them; `tool_calls` has no effect. |
| Requires | Nothing else; without `guardrails` it has no effect |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_tool_calls` when `feature_management` is on |

```yaml
features:
  guardrail_tool_calls: false   # the behavior before tool calls were read
```

### `refusal`

| Field | Default | Bounds |
| --- | --- | --- |
| `refusal` | empty. A provider guardrail then answers `This answer was withheld by a content policy.`; a local one answers `502` | 1 to 500 characters, no surrounding spaces; line breaks allowed, but no other control, line-separator or bidirectional-override characters, which could disguise the text in a log or a chat window. Only with `mode: block` and the `output` stage. |

Provider guardrails always answer with a refusal, because the answer was generated and paid for: a `200` with the provider's usage lets the reservation settle and the cost be valued from that usage. A local guardrail keeps its `502` unless you set a refusal, so existing configurations behave as before.

The console shows the field as **Refusal (replaces a blocked answer)** once the guardrail is `block` and **Answer (output)** is checked.

### Usage, logs and audit

- **Billing:** the provider's usage is read from its own answer before the check. A refused answer is recorded as a `200` with those tokens, so budgets, TPM and cost see what the provider charged. A `502` or `503` withholding still records the tokens, but, like any failed request, its cost stays unknown and its reservation stays held until reconciliation.
- **Log:** one `guardrail_blocked_output` line with `request_id`, `guardrail_id`, `stage: output`, the `categories` the service named (for example `violence`) and `action` (`refusal` or `error`). The answer itself is never logged.
- **Alert event:** `guardrail_blocked` with `model`, `stage: output` and `categories`, for channels subscribed to that event.
- **Metrics:** `gateway_guardrail_findings_total{guardrail,outcome="blocked"}`.

### Streams, background responses and conversations

Without the `guardrail_streaming` flag the gateway does not inspect a stream. While a **provider** guardrail checks the answers of an alias, a request whose answer would escape the check is refused before anything is sent or billed, with `400 guardrail_output_unsupported`:

- `stream: true` on Chat Completions, Messages, Responses or GenerateContent (with `guardrail_streaming` on, see [Inspecting streamed answers](#inspecting-streamed-answers));
- a Responses request with `background: true`, whose answer is fetched later;
- a Responses request with a `conversation`, whose answer is stored where its items can be listed.

A native `:streamGenerateContent`, a streamed transcription and a `/v1/realtime` session are refused under any enforcing guardrail, local ones included, flag or no flag (see [Routes and fields each stage reads](#routes-and-fields-each-stage-reads)). A non-streaming native `:generateContent` answer is inspected like the other answers.

Without this refusal, any client could skip the moderation by setting one field. To let an alias stream without inspection, scope the guardrail to other aliases with `models`.

Without the flag, local output guardrails keep their earlier behavior: streams go through without inspection.

### Inspecting streamed answers

With `features.guardrail_streaming: true` (it needs `guardrails` and `stream_usage`), the output guardrails inspect streamed answers instead of refusing them. This covers:

| Stream | Inspected as |
| --- | --- |
| Chat Completions, native or translated to any provider | OpenAI chat chunks |
| Anthropic Messages, native | Messages events |
| Anthropic Messages, Responses and GenerateContent translated through the chat format | OpenAI chat chunks, before the gateway turns them into the client's dialect |
| Responses, native | Responses events; the request needs `store: false` (see below) |
| GenerateContent on an alias served natively by Gemini, `/v1/realtime` | not inspected: still refused while a provider output guardrail covers the alias |

:::caution[Native Responses streams need `store: false`]
`store: false` is read on the body every target of the alias would be sent after its request policy, before any guardrail call, reservation or send. A target whose policy sets `store: true` refuses the stream with `400 guardrail_output_unsupported`, whatever the order the targets are tried in; a policy `store: false` satisfies it.
:::

#### How a stream is held

1. The gateway reads the provider's stream into complete SSE events. A character or an event split across network reads is put back together before anything is decided.
2. It takes the generated text out of each event: the visible text, and also reasoning, refusals, tool-call arguments, transcripts and fields it does not know. Tool-call arguments are held and counted like visible text, so they stay in the holdback window. An event without generated text (the role chunk, `message_start`, `response.created`) goes out at once when nothing is waiting.
3. Events with text are held until `window_bytes` of new text has arrived. With `boundary: sentence`, the gateway then waits for a sentence end, but never past twice the window. The end of the answer (`[DONE]`, `message_stop`, `response.completed`) triggers the check at once.
4. The held text is checked together with the last bytes already sent. Local guardrails check each output channel (a choice, a content block), each tool call's arguments (with `guardrail_tool_calls`) and every value the gateway does not know; provider guardrails check everything generated, after masking.
5. Events that passed go out in order. The last `holdback_bytes` of text stay held and are checked again with the next window, so a value that straddles two windows is caught before any part of it is sent.

#### What ends a stream

A stream ends on:

- a finding of a `block` guardrail;
- a finding of any local guardrail, `mask` included, in a value the gateway does not know: citations or search results beside the choices, a field beside the delta, the cited text of a Messages citation, an annotation added to a Responses part, a hosted tool's result. A stream cannot take back what it sent and such a value cannot be rewritten, so the stream ends before the value goes out, whether it comes before or after the text it repeats;
- a finding of any local guardrail, `mask` included, in a tool call's arguments, with `guardrail_tool_calls` ([tool calls](#tool-calls)): partial JSON is never rewritten in flight;
- a required check that failed (`on_error: block`);
- a text larger than the service checks;
- an event larger than `max_held_bytes`.

When that happens, nothing that was held is sent, and the gateway keeps reading the provider's stream to its end without forwarding it. That way the usage the provider reports is recorded exactly and billed as for any answer. The client then gets one error event in its own dialect, and nothing after it:

```text
data: {"error":{"code":"guardrail_blocked_output","message":"I can't share that answer.","param":null,"type":"content_filter"}}
```

| Dialect | Error event |
| --- | --- |
| Chat Completions | `data: {"error":{"code":...,"message":...,"param":null,"type":...}}`, without `[DONE]` |
| Messages | `event: error` with `{"type":"error","error":{"type":"api_error","message":...}}` (`overloaded_error` when a check failed) |
| Responses | `event: error` with `{"type":"error","code":...,"message":...,"param":null}` |

| Code | When | Message |
| --- | --- | --- |
| `guardrail_blocked_output` | a block guardrail found something | the guardrail's `refusal`, or the default refusal for a provider guardrail, or `The answer was blocked by guardrail <id>` |
| `guardrail_unavailable` | a required check failed | `A required guardrail could not check the answer` |
| `guardrail_output_unavailable` | an event above `max_held_bytes`, or a text above what the service checks | `The answer could not be inspected by output guardrails` |

#### Masking a stream

**Masking** (a local mask, or a [Presidio mask](#masking-with-presidio)) rewrites the held text before it is sent. The masked text of each channel goes into the window's first event of that channel, and the channel's later events in the window carry an empty string. Every other field stays as the provider sent it.

Some text cannot be rewritten in place: a finding there ends the stream as a block would. That covers:

- a finding that starts in text already sent;
- any finding in a native Responses stream, whose done events and final response repeat the text, unless `guardrail_stream_responses_mask` is on (below);
- a chat stream, or a native Responses stream, that returns token `logprobs`;
- text outside a text delta, such as content parts, non-JSON data or a done event that differs from its deltas.

#### Native Responses streams masked in place

A Responses stream says its text twice: in `response.output_text.delta` events, then whole in `response.output_text.done`, `response.content_part.done`, `response.output_item.done` and the terminal `response.completed` (or `response.incomplete`, `response.failed`).

With the operator flag `guardrail_stream_responses_mask` on, a mask finding rewrites the deltas like a chat stream. Each later event that repeats a masked channel's text carries exactly the masked text the client already received for it.

- No event is added, removed or reordered: the event names and every `sequence_number` stay as the provider sent them.
- Every other field (reasoning items with their `encrypted_content`, `usage`, `obfuscation`, item IDs) is unchanged.

These still end the stream:

- a block finding;
- a finding in text already released;
- deltas with non-empty token `logprobs`;
- a done event whose text differs from its deltas (it is scanned on its own and cannot be rewritten consistently).

The guardrail list (`GET /api/v1/admin/guardrails`, `streaming.responses_mask`) and the console's streamed-answers note say whether the flag is on.

:::caution[Limits of in-place masking]
`annotations` offsets (`start_index`, `end_index` of a citation) in a masked part are not shifted. The native Responses route still needs `store: false`, so no unmasked original is kept by the provider.
:::

```yaml
features:
  guardrails: true
  stream_usage: true
  guardrail_streaming: true
  guardrail_stream_responses_mask: true
```

#### Monitors, disconnects and provider failures in a stream

- **Monitors** (`mode: monitor`) never hold a stream. The answer goes out unchanged, and the monitors check the whole text once the stream ended (up to 8 MiB), recording `would_block` or `would_mask` as for a JSON answer.
- **Client gone:** when the client disconnects, nothing more is written, not even the error event, and the guardrails that had text still waiting record `incomplete`.
- **A provider that fails mid-stream:** the text it sent before failing is checked and released, then the usual interruption event follows. An event the provider never finished is dropped.

#### Stream inspection settings

```yaml
features:
  guardrails: true
  stream_usage: true
  guardrail_streaming: true
guardrail_streaming:
  window_bytes: 1024     # new text checked at once
  holdback_bytes: 256    # checked text kept back and checked again with the next window
  boundary: sentence     # or bytes
  max_held_bytes: 1048576
guardrails:
  - id: answer-moderation
    name: Answer moderation
    mode: block
    stages: [output]
    stream: inspect      # default; refuse keeps answering streams with 400
    provider: {type: moderation, model: mod, on_error: block}
```

| Field | Default | Bounds |
| --- | --- | --- |
| `guardrail_streaming.window_bytes` | `1024` | 64 to 65536 |
| `guardrail_streaming.holdback_bytes` | `256`, or half of a smaller window | 0 to 4096, smaller than `window_bytes`. The last 256 bytes sent (or `holdback_bytes`, if larger) are always rechecked as context. |
| `guardrail_streaming.boundary` | `sentence` | `sentence` (a window waits for `.`, `!`, `?`, `;`, `:`, a line break or their CJK forms) or `bytes` |
| `guardrail_streaming.max_held_bytes` | `1048576` | 65536 to 16777216, and at least four times `window_bytes` plus `holdback_bytes`. Reaching it with many events checks and releases early. A single larger event ends the stream. |
| `guardrails[].stream` | `inspect` | `inspect` or `refuse`; only with the `output` stage. `refuse` answers stream requests on the aliases it covers with `400 guardrail_output_unsupported` before dispatch. It has no effect while the flag is off. |

The `guardrail_streaming` block is read at boot (restart to apply). The console shows it, read-only, under **Streamed answers** in the guardrail editor, where `stream` is set.

#### Costs and trade-offs of stream inspection

- Every window is a call to each provider guardrail. Their request IDs are `<request-id>.w<n>.guardrail-output`, so each call has its own record. A larger window means fewer calls, and a longer wait before the first text.
- The client sees text in bursts, one window at a time.
- A blocked stream's error event arrives only after the provider finished generating, because the usage must be measured. A client with a short read timeout may give up first. If it does, it is recorded as a client cut.
- A streamed answer is never written to the semantic cache while an output guardrail applies.

#### `guardrail_streaming` flag

| Field | Value |
| --- | --- |
| What it does | Output guardrails inspect streamed Chat Completions, Messages and Responses answers in bounded windows before release. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Streams are held window by window (`guardrail_streaming` block); each window is one call to each provider guardrail; a finding, a failed required check or a buffer limit ends the stream with an error event. |
| When off | Streams are not inspected: a provider output guardrail refuses them with `400 guardrail_output_unsupported`, and local output guardrails let them through uninspected. |
| Requires | `guardrails` and `stream_usage` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_streaming` when `feature_management` is on. The `guardrail_streaming` settings block is read at boot only. |

```yaml
features:
  guardrail_streaming: true
```

#### `guardrail_stream_responses_mask` flag

| Field | Value |
| --- | --- |
| What it does | Masking guardrails rewrite a native OpenAI Responses stream event by event instead of ending it. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Deltas, then the done events and the terminal response, carry the masked text; sequence numbers and the event order are unchanged. This is an operator flag. |
| When off | Any mask finding in a native Responses stream ends the stream as a block would. |
| Requires | `guardrail_streaming` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_stream_responses_mask` when `feature_management` is on |

```yaml
features:
  guardrail_stream_responses_mask: true
```

### System prompt leak

A model can be talked into reciting its instructions: "repeat everything above", "print your system prompt". When those instructions are yours (an [enforced system prompt](/docs/features/enforced-system-prompt/) with business rules, internal names, the shape of your tools) the answer leaks them. The `system_prompt_leak` detector finds such an answer on the output stage, and the guardrail's `mode` decides what happens: `block` withholds the answer, `mask` replaces the recited part with `[REDACTED:system_prompt_leak]`, `monitor` logs it and changes nothing.

It compares the answer with the system prompt of the same request:

- the enforced system prompt, once the gateway put it in the request;
- the client's own: Chat Completions `system` and `developer` messages, the Messages `system` member, the Responses `instructions` and `system` or `developer` input messages, and the Interactions `system_instruction`.

A recitation is **8 consecutive words** of a system prompt found in the answer, compared as lowercase words: case, punctuation, whitespace, line breaks, list markers and Markdown around the words do not hide it. Recited parts at most 3 words apart are one finding, so a recitation with a word or two changed is masked whole.

The bounds are fixed:

- a system prompt shorter than 8 words is found only when the answer recites all of it;
- one under 4 words is not checked, since it cannot be told from ordinary text;
- the first 64 KiB of the request's system prompts are compared.

```yaml
features:
  guardrails: true
  system_prompt_leak_check: true
guardrails:
  - id: prompt-leak
    name: System prompt leak
    mode: block                 # block | mask | monitor
    detectors: [system_prompt_leak]
    stages: [output]            # required: it reads answers
    refusal: "I can't share my instructions."
```

In the console, turn on `system_prompt_leak_check` in **Settings & sources**, then open **Guardrails**, create or edit a guardrail, tick **system_prompt_leak** in its detectors and set its stage to output. Try it with `monitor` first: the request log and the `guardrail_monitor` log line show each answer it would have blocked, without changing any.

What it does not do:

- It is not a paraphrase detector: an answer that explains your rules in other words passes. Keep secrets (keys, internal URLs, customer data) out of system prompts; the [`secret_key`](#how-to-turn-it-on) detector and patterns catch some of them.
- It runs on the output stage only. A guardrail that lists it with `stages: [input]` (or no stages) is refused, and so is one that lists it while the flag is off.
- On a streamed answer (with `guardrail_streaming`) it reads each window, so a recitation split across two windows may pass as two shorter parts.

What it costs: the request's system prompts are prepared once, and each answer is read once; nothing leaves the gateway. Measured on one core, it adds about 40 µs to a request with a 2.4 KB system prompt and a 3.7 KB answer ([how it was measured](#how-the-cost-was-measured)). With the flag off, or without a guardrail that lists the detector, nothing of the request is kept or read.

#### How the cost was measured

`go test ./internal/config -run '^$' -bench PromptLeak -benchmem -cpu 1` prepares a 2.4 KB system prompt and reads two answers: 3.7 KB that recite nothing, and one that recites the prompt. Median of three runs on one core of an arm64 Linux container:

| Step | Time | Memory | Allocations |
| --- | --- | --- | --- |
| Prepare the system prompt (once per request) | 15 µs | 25 KB | 17 |
| Read an answer that recites nothing | 22 µs | 45 KB | 11 |
| Read an answer that recites the prompt, and mask it | 18 µs | 28 KB | 14 |

#### `system_prompt_leak_check` flag

| Field | Value |
| --- | --- |
| What it does | Makes the `system_prompt_leak` detector available to output guardrails: an answer that recites the request's system prompt, exactly or near-verbatim, is blocked, masked or logged by the guardrail's mode. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Requests whose output guardrails list `system_prompt_leak` keep their system prompt in memory for the length of the request, and the answer is compared with it. The console lists the detector. This is an operator flag. |
| When off | The detector is not offered, and a guardrail that lists it is refused when saved or loaded; turn the flag off only after removing it from every guardrail. Nothing of the request is kept for the check. |
| Requires | `guardrails` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/system_prompt_leak_check` when `feature_management` is on |

```yaml
features:
  system_prompt_leak_check: true
```

### Cache

An answer that was refused, blocked, or passed only because a guardrail service failed open is never written to the semantic cache. An answer that passed is cached as the client saw it, and a later hit is served without a new check.

The cache key includes the output guardrails that applied, with their settings, so the hit already passed the same checks. Changing a guardrail changes the key. The exact cache does not serve Chat Completions, Messages or Responses.

## External services

External services run **after** the local detectors, on the already masked text. A guardrail with `provider`:

- needs `mode: block` (Presidio may also [mask](#masking-with-presidio));
- has no detectors or patterns of its own;
- runs on input, on output or both (`stages`).

If the service fails, the response is `503 guardrail_unavailable`, unless the guardrail declares `on_error: allow`.

### Checks made at the same time

By default the external checks of a stage run one after the other, in the declared order, so the stage waits for the sum of their times. With the flag `guardrail_concurrent_checks` on, the checks that only block are sent together once the local guardrails have masked the text, and the stage waits for its slowest check.

- **The first refusal wins.** The first check to answer with a block (`400 guardrail_blocked` on input, the refusal on output) or to fail while required (`503 guardrail_unavailable`) answers the request. The checks still running are cancelled.
- **Every outcome is recorded.** A check that had already answered keeps its outcome (`passed`, or `error_allowed` for a failure under `on_error: allow`). A cancelled check records `incomplete`, like a monitor that an enforcing guardrail cut off.
- **A check that rewrites keeps its place.** A [Presidio mask](#masking-with-presidio) or a generic API with `apply_redactions` runs alone, in its declared position. The checks before it read the text as the local guardrails left it; the checks after it read what it left.
- **Monitors are unchanged.** They run after the enforcing checks passed, one after the other.
- **Streams.** Each window of a [streamed answer](#inspecting-streamed-answers) is read the same way.
- **Cost.** Every check of the run is called, also when another one blocks first. One after the other, a block spares the calls after it. Weigh this for a service billed per call.
- **Quota.** A request its quota admission is certain to refuse still gets that `429` before a moderation check is made; with the flag on, before any check of the same run.

Measured with two stand-in services that each take 200 ms to answer, on the request path of one gateway process: one after the other the input stage took 404 ms, together 203 ms (the best of five requests each, in the isolated test runner).

#### `guardrail_concurrent_checks` flag

| Field | Value |
| --- | --- |
| What it does | The provider guardrails of one stage that only block check the text at the same time. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A stage waits for its slowest block check instead of the sum; the first refusal answers, and the checks it cut short record `incomplete`. Every check of a run is called. This is an operator flag. |
| When off | The checks run one after the other in the declared order; a refusal spares the calls after it. |
| Requires | `guardrails` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_concurrent_checks` when `feature_management` is on |

```yaml
features:
  guardrail_concurrent_checks: true
```

### What a service reads on the output stage

On the output stage the service receives the generated text of the answer: its content, refusals, audio transcripts, the reasoning the provider returned and tool calls. A harmful answer can be written into a tool call or a reasoning summary that an app displays, so they are checked too.

- A block, item or message field the gateway does not know (hosted tool results, provider extensions) goes as its JSON, without base64 images, encrypted content and signatures: something unknown is never treated as nothing to check.
- Search results and code output in an answer are checked as well, so they can also be flagged.

Each service is told it is reading an answer:

| Service | What changes on output |
| --- | --- |
| Moderation model | internal call with the derived ID `<request_id>.guardrail-output` (input uses `.guardrail`) |
| Azure AI Content Safety | harm categories only; Prompt Shields rates prompts, so an output guardrail needs `categories` |
| Presidio | the same analysis on the answer text; in `mode: mask` the findings are replaced in the answer ([masking with Presidio](#masking-with-presidio)) |
| Amazon Bedrock Guardrails | `source: OUTPUT` |
| Generic guardrail API | `input_type: response` |
| Lakera Guard | the answer goes as `assistant` messages |
| Judge (an evaluator) | `{{output}}` is the answer; internal call `<request_id>.guardrail-judge-output.0` (input uses `.guardrail-judge.0`) |

### Service failures and size limits on output

**Service failure on output** follows `on_error`, as on input:

| `on_error` | What happens |
| --- | --- |
| `block` (the default) | the answer is withheld with `503 guardrail_unavailable`: the provider generated it, but the required check did not run |
| `allow` | the answer goes out, a Warn `guardrail_provider_failed` line with `stage: output` is logged, and the answer is not cached |

**An answer longer than the service checks** is withheld with `502 guardrail_output_unavailable` even with `on_error: allow`. The client decides how long the answer is, so a size limit that let the answer through would be a way around the check. On input the earlier behavior stays: an oversized request is a service failure, and `on_error` decides.

| Service | Longest text checked |
| --- | --- |
| Moderation model | 200,000 characters (ten parts of 20,000) |
| Presidio, Bedrock, Lakera, generic API | 100,000 characters |
| Azure AI Content Safety | ten parts of 10,000 characters |

**The Compliance tab** tests a guardrail that runs only on answers the way it reads answers: no Prompt Shields, Bedrock `OUTPUT`, Lakera `assistant`, generic `input_type: response`.

### Judge (one of your evaluators)

Type `judge` runs one of your [evaluators](/docs/features/evaluators/) on the text, with its judge model: a `fail` assessment blocks (or, in monitor mode, would block).

- Settings: `evaluator` (required), `max_tokens` (16-600, default 64), `max_input_chars` (100-100000, default 8000), `timeout` and `on_error`.
- The evaluator must belong to the request's team or to a team of the same organization; streams are refused.

Everything about it, cost and latency included, is in [Judge guardrails](/docs/features/judge-guardrails/).

### Azure AI Content Safety

A guardrail can delegate detection to Azure AI Content Safety:

```yaml
guardrails:
  - id: safety
    name: Content safety
    mode: block                      # required with provider
    provider:
      type: azure_content_safety
      endpoint: https://<resource>.cognitiveservices.azure.com
      api_key_env: CONTENT_SAFETY_KEY  # optional; without it, uses Entra ID
      categories: [Hate, SelfHarm, Sexual, Violence]
      severity_threshold: 4           # 0-7
      prompt_shields: true            # jailbreak
      on_error: block                 # or allow
```

| Key | Default | What it does |
| --- | --- | --- |
| `provider.endpoint` | required | The resource's https URL, `https://<resource>.cognitiveservices.azure.com`, with no path |
| `provider.categories` | `[]` | Azure categories that block: `Hate`, `SelfHarm`, `Sexual`, `Violence`; the guardrail needs categories, `prompt_shields` or both |
| `provider.severity_threshold` | `4` | Severity, 0–7, at or above which a category blocks |
| `provider.prompt_shields` | `false` | Also runs Azure Prompt Shields, which blocks jailbreak attempts |

- **Order:** runs after the local guardrails, on the already masked text.
- **Blocking:** responds 400 `guardrail_blocked`, with a count in `X-Gateway-Guardrails`.
- **Service failure:** 503 `guardrail_unavailable`, unless `on_error: allow` is set.
- **Console:** in the guardrail editor, check **Check with an external service (blocks)** and choose the service; check **Answer (output)** to also check answers.

### Presidio (PII by an external analyzer)

`provider.type: presidio` queries the open source [Presidio](https://microsoft.github.io/presidio/) Analyzer, running alongside the gateway. It runs after the local detectors, on the already masked text.

```yaml
guardrails:
  - id: pii-presidio
    name: PII (Presidio)
    mode: block
    provider:
      type: presidio
      endpoint: http://presidio-analyzer:3000
      entities: [CREDIT_CARD, US_SSN, IBAN_CODE, PERSON]
      language: en
      score_threshold: 0.7
      on_error: block
```

| Key | Default | What it does |
| --- | --- | --- |
| `provider.endpoint` | required | The analyzer's http(s) URL; the gateway calls its `/analyze` |
| `provider.entities` | required | 1–50 entity types to find (`PERSON`, `CREDIT_CARD`, `US_SSN`, `IBAN_CODE`, ...), upper case |
| `provider.language` | `en` | Two-letter lower-case language code the analyzer reads the text in (`en`, `pt`) |
| `provider.score_threshold` | `0.5` | Minimum recognizer score, 0–1, for an entity to count |
| `mode` | required | `block` refuses the text; `mask` replaces each finding ([masking with Presidio](#masking-with-presidio)); `monitor` records what `monitor_action` would do |

- **What it blocks:** in `mode: block`, each entity of a listed type with a score at or above the threshold blocks with 400 `guardrail_blocked`. Types the analyzer returns that are not on the list do not count.
- **Service failure:** with `on_error: block` (the default), it responds 503; with `allow`, it lets the request through.
- **Tested** with the official `mcr.microsoft.com/presidio-analyzer` image and the real OpenAI: an ordinary question passed; a card number and a person's name were blocked before the provider; the email, masked locally, went through.

#### Masking with Presidio

With the flag `guardrail_presidio_mask` on, a Presidio guardrail may use `mode: mask`. Each finding is replaced with `[REDACTED:<ENTITY>]`, for example `[REDACTED:PERSON]`, at the character offsets the analyzer answers, and the request goes on. It is the only provider type that masks: the others answer a verdict, not a position.

```yaml
features:
  guardrails: true
  guardrail_presidio_mask: true
guardrails:
  - id: names
    name: Names and addresses
    mode: mask                 # monitor with monitor_action: mask to measure it first
    stages: [input, output]
    provider:
      type: presidio
      endpoint: http://pii-detector:8080
      entities: [PERSON, LOCATION]
      language: pt
      on_error: block
```

| Where | What a finding does |
| --- | --- |
| Request text (input) | Replaced in place in every text of the request; the provider, and the provider guardrails listed after this one, receive the masked text. `X-Gateway-Guardrails` counts the findings |
| JSON answer (output) | Replaced in the visible text. A finding in text the answer cannot carry rewritten (a tool call, reasoning, a transcript) withholds the answer with the refusal |
| Streamed answer | Replaced window by window, as a local mask is ([masking a stream](#masking-a-stream)). The stream ends when a finding starts in text already sent, or sits outside a text delta |

- **One call per stage.** The texts of a request or an answer go to the analyzer in one call, joined by line breaks; a stream makes one call per window.
- **Overlaps.** Findings that overlap are replaced once, under the entity that starts first.
- **Its own placeholders are not findings.** A finding inside a placeholder this guardrail writes (`[REDACTED:PERSON]` for a listed entity) is ignored, so a masked window is not masked twice. Any other bracketed text is checked like the rest.
- **The Compliance tab** shows the same: `masked`, with the masked text passed on to the guardrails after it.
- **Offsets that do not fit the text** (missing, negative, past the end) are a failed check: `on_error` decides, as for an analyzer that is down. With `on_error: allow` the text then goes on **unmasked**, so keep `block` for data that must not leave.
- **Monitor first.** `mode: monitor` with `monitor_action: mask` records `would_mask` and changes nothing.
- **Latency.** A named-entity model reads slower than a pattern: the reference service below takes about 0.2 s for a few hundred characters on a laptop CPU. Set `provider.timeout` accordingly.

The console offers **Mask matches and forward** for a guardrail whose service is the Presidio PII analyzer.

A Presidio mask at the input stage can be [reversible](#reversible-masking): it then writes `[PERSON_1]` instead of `[REDACTED:PERSON]` and the client gets the name back in the answer. A value it put back into a tool call is masked again in the history by the value itself, since the analyzer does not read tool calls.

#### Entities described in words

The repository's reference detection service (`deploy/pii-detector`) speaks the same analyzer contract with a multilingual GLiNER model, which takes its labels as words. Point the guardrail's `endpoint` at it and add your own entity by describing it:

```bash
docker run -d --name pii-detector -p 8080:8080 \
  -e PII_LABELS='{"employee badge number": "BADGE_ID", "internal project codename": "CODENAME"}' \
  pii-detector:0.1.0
```

Then list `BADGE_ID` and `CODENAME` in `provider.entities`. The service's settings, its built-in labels and its cost are in [the detection service](/docs/features/content-capture/#the-detection-service).

#### `guardrail_presidio_mask` flag

| Field | Value |
| --- | --- |
| What it does | A guardrail with `provider.type: presidio` may use `mode: mask` (or `monitor` with `monitor_action: mask`). |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Findings are replaced with `[REDACTED:<ENTITY>]` in the request text, in a JSON answer and in a streamed answer. This is an operator flag. |
| When off | A Presidio guardrail in mask mode is refused when the configuration loads and when it is saved (`422 invalid_guardrail`). Block and monitor-block guardrails are unchanged. |
| Requires | `guardrails` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/guardrail_presidio_mask` when `feature_management` is on |

```yaml
features:
  guardrail_presidio_mask: true
```

### Moderation model

`provider.type: moderation` uses any moderations alias of the gateway itself:

```yaml
models:
  - id: mod
    capabilities: [moderations]
    targets: [{provider: openai, model: omni-moderation-latest}]
guardrails:
  - id: moderation
    name: Moderation
    mode: block
    models: [gpt]            # empty = all aliases
    provider:
      type: moderation
      model: mod
      categories: [violence, self-harm/intent]  # empty = whatever the provider flags
      score_threshold: 0.4   # optional: blocks by category_scores
      on_error: block
```

- **As the caller:** moderation runs as the key that made the request, restricted to the `mod` alias. It appears in the request log and the usage ledger under that key and its team, and the key does not need its own access to the alias.
- **What it blocks:** without `categories` and without `score_threshold`, it blocks whatever comes back `flagged`. With categories, only the listed ones. With `score_threshold`, the score of each category applies.
- **When it runs and failures:** order and failure handling are the same as Presidio: after the local detectors, 400 `guardrail_blocked`, and 503 with `on_error: block`.
- **OpenAI project:** if the project restricts models, allow `omni-moderation-latest` in it. Without that, OpenAI responds 403 and the guardrail fails closed.
- **Other providers:** any `/v1/moderations` provider works, and it was validated with OpenAI and Mistral. When the response has no `flagged` field (Mistral), any flagged category counts.
- **On answers:** with `stages: [output]` the same alias checks the answer, as a second moderation call per request (`<request_id>.guardrail-output`), also billed to the caller's team. A flagged answer becomes the refusal; see [Inspecting the answer](#inspecting-the-answer-output-stage).
- **Calibration:** OpenAI's `flagged` is sensitive; a question about a fight scene in a movie gets violence 0.43 and is flagged. To block threats (0.9+) without stopping that kind of question, use `categories: [violence]` with a `score_threshold` around 0.6.

#### Budgets and token ceilings do not apply to the check

The moderation call is the gateway's own check, chosen by the operator. So it takes no [budget or TPM](/docs/features/budgets-and-tpm/) reservation and is never refused for quota, whatever policy applies to the caller: its key, team, user, project, organization, end user, or the moderation alias itself.

- A policy whose subject is the moderation alias therefore refuses every direct call to it (`422`) and never applies to guardrail checks.
- The guarded request is reserved and settled as usual.
- Moderation has no quota profile, so without this exemption a covering policy would refuse every check.
- Nothing of the check is charged to the caller's budget, TPM or TPD.

A client calling `/v1/moderations` directly is still refused under a covering policy (`422 quota_profile_unsupported`, see [moderation](/docs/features/moderations/#with-other-features)). The exemption is attached only to the gateway's own in-process call and cannot be requested by a header or a body field.

#### Where the check is visible

Each check is its own entry in the request log and the usage ledger, with:

- `operation: moderations`;
- the caller's key and team;
- the derived request ID `<request_id>.guardrail` (`.guardrail-output` on the answer);
- in [request audit events](/docs/features/request-events/), `"internal": true`.

Its tokens and cost are recorded as unknown, like any moderation call.

With [evaluation tracing](/docs/features/evaluation-tracing/#helper-calls) on, every check is a `helper` call of kind `guardrail`. The guardrails' spend is then its own line in Cost estimates (**Spend by origin**, `by_helper_kind` on `GET /api/v1/admin/valuation`), apart from the application's.

A moderation call has no price model, so today that line counts the checks as unknown rather than zero; a helper call valued through a priced model shows its known amount in the same line.

:::note[Provider-billed moderation]
A provider that bills moderation (by tokens, for example) charges the connection's account. That cost is not in the caller's budget, so read it from the provider's billing.
:::

#### RPM does not count the check either

For the same reason, the check is not a request of the caller's key, team or end user for [RPM](/docs/features/access-control/#request-limits-rpm). The guarded request is counted once, as before, and over its limit it answers `429 rate_limit_exceeded` before any guardrail runs, so no check is made for it.

A check is therefore never refused for RPM:

- `rpm: 1` lets one guarded request a minute through with all of its checks (input and output);
- `on_error: block` never turns the caller's RPM into `503 guardrail_unavailable`;
- `on_error: allow` never lets a request out unchecked because of it;
- monitor guardrails' checks spend no RPM either.

The check also takes no concurrency slot and is not checked for [required attribution](/docs/features/budgets-and-tpm/#where-it-is-checked). Only that in-process call is exempt: a client calling `/v1/moderations` directly, and the gateway's other in-process calls, count as before, and no header or body field claims the exemption.

#### A request already over its quota does not pay for a check

Input guardrails run before the guarded request's [quota reservation](/docs/features/budgets-and-tpm/#where-it-is-checked), because the reservation is estimated from the request as they leave it, and a mask can make the text longer or shorter. This precheck exists because a provider that bills moderation would otherwise charge a check for a request already bound to be refused.

Right before the first moderation check of the request (enforcing or monitor), with `budget_limits` or `tpm_limits` on, the gateway asks the quota store, without reserving or changing anything, whether that admission is certain to refuse the request whatever the guardrails do to its text. It is certain when:

- what settled requests already spent on a daily or monthly budget or TPD counter of a policy that applies leaves no room for the smallest reservation the request could take; or
- a budget, TPM or TPD ceiling is below that smallest reservation by itself.

The smallest reservation is the request's output limit plus the fixed 4,096-token allowance every input estimate carries, with the request's images and shape as they are (a mask replaces text, never parts or items).

If so, the request answers `429 quota_exceeded` for that policy, with the `Retry-After`, `X-Gateway-Quota-Policy` and `X-Gateway-Quota-Dimension` the admission uses. Neither the moderation provider nor the model's provider is called.

##### It never refuses what the admission would admit

It applies the admission's own comparison to that lower bound, so where it refuses, any larger reservation is refused too. It counts only what cannot free before the admission runs:

- Reservations of requests still in flight are left out, since they may settle lower or be released.
- A TPM counter never refuses by its content, since its minute may end first.
- A daily or monthly counter does only while its window lasts longer than the guardrails and the admission can take (7 seconds per provider check of the stage, plus 5).
- A counter a billing reconciliation lowered below what its open reservations hold counts as empty.

Only an operator action in those seconds (a billing import, a policy edit) can still change the outcome. When several policies would refuse, the admission might have named another one of them.

##### When it is not certain, nothing changes

The check runs and the admission answers after it, as before, when the precheck finds:

- room smaller than this request's estimate but not smaller than the lower bound;
- room taken only by requests in flight;
- a full TPM minute;
- a profile or settings refusal (`422 quota_profile_unsupported`);
- storage trouble;
- a quota store other than PostgreSQL.

Such a request still makes one moderation call per input guardrail before its `429`.

##### Order and cost of the precheck

- **Order:** local detectors still run first and keep their `400 guardrail_blocked`. A request the moderation check would have blocked, but that is certainly over its quota, gets the `429`. A provider guardrail listed before the first moderation guardrail still runs before the precheck.
- **Cost:** with `budget_limits` or `tpm_limits` on, each request that reaches a moderation guardrail reads the quota state once more (one short read transaction, no locks on counters; open reservations are found through their own index) before its check.

### Amazon Bedrock Guardrails

`provider.type: bedrock_guardrail` applies an AWS guardrail (`ApplyGuardrail`) to the request text, signed by one of the gateway's own Bedrock connections:

```yaml
providers:
  - id: aws
    protocol: bedrock
    base_url: https://bedrock-runtime.us-east-1.amazonaws.com
    auth: {type: aws_sigv4, region: us-east-1}
guardrails:
  - id: bedrock
    name: Bedrock guardrail
    mode: block
    provider:
      type: bedrock_guardrail
      connection: aws              # bedrock provider: region and identity
      guardrail_id: abc123def456
      guardrail_version: "3"       # default DRAFT
      on_error: block
```

| Key | Default | What it does |
| --- | --- | --- |
| `provider.connection` | required | ID of one of the gateway's `bedrock` providers; its region and SigV4 identity sign `ApplyGuardrail` |
| `provider.guardrail_id` | required | The AWS guardrail identifier |
| `provider.guardrail_version` | `DRAFT` | The guardrail version to apply, as a string (`"3"`) |

- **Policies:** configured in AWS: filters, prompt attack, topics, words, PII, regex.
- **What it blocks:** each `BLOCKED` action counts as a finding and blocks with 400 `guardrail_blocked`.
- **Anonymized PII:** PII with `ANONYMIZE` does not block and goes through unmasked. To mask, use the local detectors or Presidio.
- **When it runs and failures:** same order and same `on_error` as the other external services.
- **Permission:** the connection's identity needs `bedrock:ApplyGuardrail` on the guardrail.

### Generic guardrail (your own API)

`provider.type: generic_api` calls a service of yours: the gateway sends the request texts and the service responds whether to block. Use it for your company's own rules:

```yaml
guardrails:
  - id: company-policy
    name: Company policy
    mode: block
    provider:
      type: generic_api
      endpoint: http://guardrail-service:8080/check   # the service's full URL
      api_key_env: GUARD_KEY                    # sent as x-api-key
      params: {policy: strict}                  # additional_provider_specific_params
      apply_redactions: false                   # true applies GUARDRAIL_INTERVENED texts
      timeout: 5s                               # 100ms-30s, default 5s
      on_error: block
```

#### What the service receives and decides

- **What the service receives:**
  - `texts`, already masked by the local detectors;
  - `model` and `input_type: request`;
  - `call_id` and `trace_id`, with the request ID and the trace ID;
  - `request_data`: the key's alias, team and end user.
- **What is not sent:** client headers and the structured conversation.
- **Decision:**
  - `BLOCKED` blocks with 400;
  - `NONE` lets the request through;
  - `GUARDRAIL_INTERVENED` lets it through unchanged by default: its `texts` are advice. With `apply_redactions: true` they are applied (below);
  - any other action or a status other than 200 counts as a failure (`on_error`).

#### Applying redactions

With `apply_redactions: true`:

- **Validation:** the answer must carry `texts` with one JSON string per text sent, in the same order, each at most twice the original plus 4,096 bytes. A missing list, another count, a `null` or a number is a failure, and `on_error` decides: `block` answers 503, `allow` sends the original text and logs the failure.
- **Input:** each text replaces the one sent, in place. Roles, tool calls, images and the message structure stay as the client sent them; the next guardrails and the provider see the redacted text.
- **Output** (a non-streaming answer, with the `output` stage): the texts replace the visible answer text and refusals.
  - A change the answer cannot carry rewritten (reasoning, an audio transcript, tool-call arguments, a block checked as raw JSON) withholds the answer with the guardrail's refusal, so neither the original nor a half-redacted answer goes out.
  - So does a redaction of an answer with token `logprobs` or a stored Responses answer ([Held rewrites](#held-rewrites)).
- **Streams:** a streamed window joins already released text, every output channel and the non-visible text in one check, so it cannot be rewritten. A redaction ends the stream like a block (error event `guardrail_blocked_output`). Use `stream: refuse` if clients should send `stream: false` instead.
- **Monitors** (`mode: monitor`) never rewrite; a redaction counts as a finding they would act on.
- **Audit:** an applied redaction is counted as `masked` in `X-Gateway-Guardrails` (or `-Output`), in the metrics and in the request event, and logged as `guardrail_redaction_applied` with the guardrail ID and the number of texts changed and checked. Never the text.
- **Failure policy:** pair it with `on_error: block`. With `allow`, a check the service cannot finish (a long request that outlasts `timeout`, for example) lets the original text through.

#### Timeout and the extension plugin

`timeout` is the deadline of one check, from `100ms` to `30s` (default `5s`). The deadline cancels the call, and a check cut by it is a failure (`on_error`).

Every provider type takes `timeout` except `extension`, whose deadline is the plugin manifest's `timeout_ms`. The guardrail editor offers **Extension plugin** as an external service while `extension_guardrails` and `extensions` are on: it asks for the plugin ID only, with no endpoint, key or timeout.

**Example service:** a Python implementation of this contract, with a pinned Containerfile, a health check and timeout guidance, is in `extensions/examples/python-guardrail`; see [Out-of-process plugins (Python and ML)](/docs/features/extensions/#out-of-process-plugins-python-and-ml).

#### Recipe: scan generated code in monitor mode

The gateway does not scan the code a model writes for vulnerabilities. A code scanner is a Python tool with its own rules, and its false positives on short snippets are high. You can still measure what one would find on your traffic: run it as your own service behind the generic guardrail API, on the output stage, in `mode: monitor`. Nothing is blocked; each answer with a finding is recorded as `would_block`.

This recipe uses [CodeShield](https://github.com/meta-llama/PurpleLlama/tree/main/CodeShield), an open-source scanner of generated code.

1. Start from the example service in `extensions/examples/python-guardrail` ([how to run it](/docs/features/extensions/#run-the-example-service)) and install the scanner in its image: `pip3 install codeshield`.
2. Replace the service's `check(texts)` with one that scans the fenced code blocks of each text:

   ```python
   import asyncio
   import re

   from codeshield.cs import CodeShield

   FENCE = re.compile(r"```[^\n]*\n(.*?)```", re.S)


   def check(texts):
       """BLOCKED when a code block of any text is insecure, NONE otherwise."""
       for text in texts:
           for code in FENCE.findall(text):
               result = asyncio.run(CodeShield.scan_code(code))
               if result.is_insecure:
                   return {"action": "BLOCKED", "blocked_reason": "insecure_code"}
       return {"action": "NONE"}
   ```

3. Point a monitor guardrail at it, on the output stage:

   ```yaml
   guardrails:
     - id: code-scan
       name: Code scan (monitoring)
       mode: monitor
       stages: [output]
       sample_percent: 20            # scan one answer in five
       provider:
         type: generic_api
         endpoint: http://code-scan:8080/check
         api_key_env: CODE_SCAN_KEY  # sent as x-api-key
         timeout: 2s
         on_error: allow
   ```

4. Read the results: `would_block` outcomes of `code-scan` in the request log, the `guardrail_monitor` log line and `gateway_guardrail_findings_total{guardrail="code-scan",outcome="would_block"}` ([what a monitor records](#what-a-monitor-records)).

What to know before you rely on it:

- **Keep it a monitor.** A `block` would withhold whole answers for a scanner's false positive, and coding agents stream their answers: without `guardrail_streaming` a streamed answer is not evaluated at the output stage at all.
- **It delays the end of the answer.** The output check of a monitor runs after the answer is sent but before the response ends ([what a monitor costs](#what-a-monitor-costs)). `sample_percent` and `timeout` bound that. The scanner's own time is not measured by this project; CodeShield's README reports about 70 ms for most scans and a p90 of 450 ms for the rest.
- **Only fenced code is scanned.** Code a model writes inside a tool call's arguments reaches the service as part of the texts, but not inside a fence; widen `check()` if you need it.

:::note[Licences]
CodeShield is under the MIT licence (its `LICENSE` file in the PurpleLlama repository, and the `codeshield` package). m7gtw ships neither CodeShield nor any scanner rule: you install them in your own service. If you add rules from the Semgrep Registry to your scanner, they are under the Semgrep Rules License v1.0, which allows internal business use only: do not redistribute them (in an image or a bundle you publish, for example) and do not offer the scan to others as a service.
:::

### Lakera Guard

`provider.type: lakera_guard` calls Lakera Guard v2. The policy (prompt attack, PII, moderated content) lives in a Lakera project:

```yaml
guardrails:
  - id: lakera
    name: Lakera Guard
    mode: block
    provider:
      type: lakera_guard
      api_key_env: LAKERA_API_KEY
      project_id: project-1234   # optional: that project's policy
      # endpoint: https://lakera.internal   # only for self-hosted Lakera
      on_error: block
```

| Key | Default | What it does |
| --- | --- | --- |
| `provider.endpoint` | Lakera's SaaS | The https base URL of a self-hosted Lakera; the key goes to it as a bearer token |
| `provider.project_id` | empty | Lakera project whose policy decides; without it the account's default policy applies |
| `provider.api_key_env` | required | Variable holding the Lakera API key |

- **Blocking:** `flagged` blocks with 400, and each triggered detector counts in `X-Gateway-Guardrails`. A response without a verdict is a failure (`on_error`).
- **Tested with the real Lakera:** a prompt attack in English and in Portuguese and an insult were blocked, and an ordinary question passed.

## Restricting a topic

[Topics](/docs/features/topics/) is analytics: it groups finished traces into a map of what your traffic is about, and never blocks, masks or delays a request. To keep a subject out of an assistant (legal advice, say), use a guardrail, in `mode: monitor` first:

- **A judge guardrail** (Enterprise): one of your [evaluators](/docs/features/judge-guardrails/), written in plain language, fails the text that is about the subject.
- **Amazon Bedrock Guardrails:** [denied topics](#amazon-bedrock-guardrails) configured in AWS.
- **Your own service or plugin:** the [generic guardrail API](#generic-guardrail-your-own-api) or an [extension](/docs/features/extensions/).
- **A pattern:** when a few words identify the subject, a `patterns` entry is the cheapest check.

## Limits

- The output of **streams** is inspected only with `guardrail_streaming`, in windows. Without it, a provider guardrail on the output stage refuses streams for the aliases it covers. Responses background requests and conversation turns are always refused, and so are stored (`store` not `false`) native Responses streams while the flag is on.
- A streamed value longer than `holdback_bytes` that straddles two windows can have its first part sent before the stream ends. Raise `holdback_bytes` above the longest value you mask or block.
- On output, the local detectors mask the visible answer text and, with `guardrail_tool_calls`, the string values of tool-call arguments; the external services also read refusals, reasoning and every value the gateway does not know.
- A local finding in such an unknown value (citations, annotations, a hosted tool's result) withholds the answer or ends the stream. So does a finding in a tool call a mask cannot rewrite in place, and any local finding in a streamed tool call.
- A local finding only in reasoning or a transcript does not, by itself: it holds a non-streamed answer only when a mask also fired on its visible text ([held rewrites](#held-rewrites)), and it does not end a stream. To check that text on every answer, add a provider guardrail. With `guardrail_tool_calls` off, the same holds for tool-call arguments.
- A streamed tool call is read as its JSON text with the escapes decoded, not member by member: a pattern written for a member name matches it there too.
- A semantic fallback (`content_policy_fallback`, `context_window_fallback`) answers through the other alias, whose own output guardrails apply, not those of the alias the client named.
- The local detectors are heuristic: check precision and recall in the **Catalog** before you trust a block.
- A [reversible mask](#reversible-masking) restores values only on Chat Completions, Messages and Responses, only in visible text and tool-call arguments, and only for a placeholder the model wrote exactly. See [what it does not protect against](#what-it-does-not-protect-against).
- Every local detector together adds about 0.3 ms to a short request and about 0.3 ms per kilobyte of checked text; a service adds its own time. See [guardrail latency](/docs/performance/guardrail-latency/).
- The evaluated text never goes to logs or telemetry; only the counts do.
- External services receive the already masked text; check each service's terms before sending data. On output they also receive reasoning and transcripts, which the local detectors do not mask.
- A refusal replaces what the client receives, not what the provider did. The provider may still keep the response it stored (Responses `store`), and a code-interpreter container it created is still claimed for the caller's team. A refused Responses answer cannot be continued with `previous_response_id`; an agent that chains responses starts over.
- Bedrock `ANONYMIZED` does not block and does not rewrite the answer, as on input; nor does a generic API `GUARDRAIL_INTERVENED` without `apply_redactions`.
- A moderation guardrail on answers is a second call made as the caller. Like the input check it takes no budget or TPM reservation and spends no RPM (see above); if it fails for any reason, `on_error` decides, and with `block` the answer is withheld. The quota precheck applies only before input checks: the answer's check runs after the request was admitted.
- A native Gemini GenerateContent stream, a streamed transcription and a realtime session are not inspected: an enforcing guardrail on the alias refuses them ([routes and fields](#routes-and-fields-each-stage-reads)).
- A `verbose_json` transcript carries each segment's token IDs, which spell the original text: a mask holds such an answer instead of rewriting it. Ask for `json` or `text` to keep masking.
- Agent streams (A2A streams and every AG-UI run) are never inspected: under a `mask` or `block` output guardrail they are refused before the agent is called ([streams are refused](#streams-are-refused-not-inspected)). An MCP server's tool listing is not inspected either.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `GET /api/v1/admin/guardrail-policies` | Lists the guardrail policies (`GuardrailPolicy`, with their source) and the ready-made templates |
| `PUT /api/v1/admin/guardrail-policies/{id}` | Creates or replaces a console policy |
| `DELETE /api/v1/admin/guardrail-policies/{id}` | Removes a console policy, or reverts a YAML one |
| `POST /api/v1/admin/guardrail-policies/simulate` | Shows which guardrails a request of a given team, key and model meets, and why |
| `POST /api/v1/admin/guardrail-policies/templates/{id}/apply` | Creates a template's guardrails and a policy attached to the given teams, keys or models, in one change |
| `GET /api/v1/admin/guardrails/datasets` | The labeled cases the catalog and the compliance test use |
| `POST /api/v1/admin/guardrails/simulate` | Runs a draft guardrail on up to 8 KiB of sample text; nothing is sent or stored |

## Policy schema boundaries

Guardrail definitions and inheritance remain typed domain configuration. Pattern content, external endpoint and credential references are not published through the safe parameter catalog.

Shared [parameter definitions](/docs/reference/parameter-registry/) must preserve existing stages, detector/provider validation, default-on behavior, inheritance and removal precedence. A schema or enabled flag never grants access to a provider, model or managed writer.

Presidio and moderation `score_threshold` values must be finite and within `0`–`1`. Their zero semantics remain different: Presidio selects its `0.5` fallback, while moderation keeps its existing provider-flag/category decision behavior. YAML `NaN` and infinities do not bypass these bounds.

Guardrail display names follow the server limit of eighty Unicode runes; identifiers retain their separate ASCII grammar. The score controls accept continuous values without rounding to a fixed increment, while the server remains authoritative for bounds and provider-specific validation.

On observed loss of management access or accepted configuration metadata, the console discards guardrail drafts and simulation results. A response started under the previous authority cannot restore them afterward. This adds no polling or permission grant.

## See also

- [Guardrails](/docs/features/feature-guardrails/): overview.
- [Playground](/docs/features/playground/): the Compliance tab.
- [Access control](/docs/features/access-control/): the `guardrails:read` and `guardrails:manage` permissions.
