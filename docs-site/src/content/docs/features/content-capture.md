---
title: "Content capture"
description: "Content capture stores the request and response bodies of a team's inference requests in PostgreSQL, encrypted, for a bounded time. It is off by default."
---

Content capture stores the request and response bodies of a team's inference requests in PostgreSQL, encrypted, for a bounded time. It is off by default.

- **Default:** the gateway keeps no prompt and no answer. Logs, traces, request events and the request log carry metadata only.
- **Why turn it on:** some operators must keep what their users sent and received, for example for a regulatory audit. Content capture is that option.
- **Who reads it:** what each person reads follows the content permissions of their role, from the whole record at the top down to metadata only.
- **Audit:** every read is recorded.

Related pages: [Data inventory](/docs/security/data-inventory/) · [Cryptography](/docs/security/cryptography/) · [Access control](/docs/features/access-control/)

:::caution[Turning this on changes your data profile]
Captured prompts and answers can contain personal data, secrets and anything else your users type. The gateway then holds that data for the retention you choose, in your database and in its backups.

Decide with whoever is accountable for privacy and audit: which teams, which side (request, response or both), for how long, and who may read it. Prefer short retentions and few readers.
:::

## How it works

1. The operator turns on the flag `content_capture` and configures the content key.
2. A team gets a **capture policy** (YAML or console). Without a policy nothing is captured, even with the flag on.
3. For each chat, Messages, Responses or generateContent request of that team the policy selects, the gateway copies what the client sent and what the client received, bounded, and after the answer is complete writes one encrypted record.
4. People read according to their role ([who can read](#who-can-read)):
   - an administrator reads the whole record;
   - a team administrator reads the request after guardrail masking and the answer;
   - a viewer reads the record's metadata only.
5. A global administrator can **grant** `content:read` to a named console user, for some teams or all of them, to give that user the whole record of those teams.
6. A reader opens a request in **Logs → Requests**, clicks **Show captured content**, and the gateway records the read in the audit log before returning the content.
7. Records are deleted when their retention ends, or earlier by hand.

Three optional parts, each behind its own flag and off by default, add to what a record keeps:

- [captured images and audio](#captured-images-and-audio-content_capture_media);
- [the model's reasoning](#the-models-reasoning-content_capture_reasoning);
- for teams that keep no content at all, [the shape of the conversation on the span](#structural-items-on-the-span-span_structural_items).

### When the record is written

The record is written in two steps under the same ID:

1. **Before the provider is called**, the request side (the received and sent copies the policy keeps), with no answer yet: `captured` is `request` and `status` is `0`.
2. **When the request ends**, the full record replaces it: the answer, the status and the media.

A request the gateway process dies during keeps the first step, so it can still be read and [replayed](/docs/features/traces/). The first write costs one database write before the send for the requests the policy samples.

## Enable it

### `content_capture` flag

| Field | Value |
| --- | --- |
| What it does | Opt-in audit capture of request and response bodies for teams with a capture policy, encrypted with `storage.content_encryption_key_env`, read only by users whose permissions or grant cover it, every read audited |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Each request a team's policy selects writes one encrypted record after the answer is complete, bounded to 3 seconds on the request's goroutine ([runtime cost](#runtime-cost)); records hold personal data for the policy's `retention_days` |
| When off | Nothing new is captured; the content capture admin routes answer `404 feature_disabled` (*Content capture is disabled*), except deletion, which keeps working; the expiry purge keeps running; records already stored stay until they expire or are deleted |
| Requires | [`console_users`](/docs/features/access-control/#console_users-flag), PostgreSQL and a content key of 32 bytes in hex ([startup refusals](#what-the-gateway-refuses-at-startup)) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/content_capture` when `feature_management` is on; the same checks refuse the change |

### Turn it on

Set the flags and the key's variable, and give a team a policy:

```yaml
features:
  console_users: true      # required: every read is attributed to a named user
  content_capture: true    # default false (operator control)
storage:
  content_encryption_key_env: GATEWAY_CONTENT_ENCRYPTION_KEY
  content_encryption_previous_key_env: ""   # only during a key rotation
content_capture:
  policies:
    - team: support
      capture: both          # request | response | both
      sample_rate: 1         # (0, 1]
      retention_days: 30     # 1 to 3650
      max_bytes: 65536       # per side, 1024 to 1048576
      keys: []               # optional: only these key IDs
      models: []             # optional: only these model aliases
```

Generate the key once and keep it in your secret store, next to the database backup procedure:

```sh
openssl rand -hex 32
```

### What the gateway refuses at startup

The gateway refuses to start (or a console change to the flag is refused) when `content_capture` is on and any of these holds:

| Condition | Error |
| --- | --- |
| The key is missing or is not 32 bytes in hex | `content_capture requires storage.content_encryption_key_env with a 32-byte hex key` |
| `console_users` is off | `content_capture requires console_users: every read is attributed to a named user` |
| There is no database | `PostgreSQL is required: set …` with the variable that names the database URL |

The key is read like every other secret: environment variable, `<NAME>_FILE` with [`secret_files`](/docs/operate/secret-managers/), or a [secret manager](/docs/operate/secret-managers/).

### Content key settings

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `storage.content_encryption_key_env` | `GATEWAY_CONTENT_ENCRYPTION_KEY` in the shipped YAML | an environment variable name; its value 64 hex characters | The current content key: wraps new records and reads them; read at write and read time |
| `storage.content_encryption_previous_key_env` | empty | an environment variable name, value 64 hex characters, different from the current key | A second key used for reads only, during a [key rotation](#rotating-the-content-key) |

A key reference that is not a variable name is refused with `storage content encryption key references must be environment variable names`.

### Policy fields

The same fields apply in the YAML (`content_capture.policies[]`), the API (`PUT /api/v1/admin/content-capture/policies/{team}`) and the console.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `content_capture.policies[].team` | required | team ID; one policy per team | The team whose keys are captured |
| `content_capture.policies[].capture` | `both` | `request`, `response`, `both` | Which side is stored |
| `content_capture.policies[].sample_rate` | `1` (also when `null`) | greater than 0 and at most 1; `0` is refused | Share of the team's requests captured, drawn at random per request |
| `content_capture.policies[].retention_days` | `30` | 1 to 3650 | Days a record is kept; fixed when it is written |
| `content_capture.policies[].max_bytes` | `65536` | 1024 to 1048576 | Bytes kept per side; a longer body is cut and marked `truncated` |
| `content_capture.policies[].keys` | empty (every key) | up to 50 key IDs | Only requests made with these keys |
| `content_capture.policies[].models` | empty (every model) | up to 50 aliases | Only requests that named these aliases (the name the client sent) |
| `content_capture.policies[].disabled` | `false` | boolean | Keeps the policy but captures nothing; use it to switch a YAML policy off from the console |
| `content_capture.policies[].identifiers` | `plain` | `plain`, `hashed` | How the team's organization, team and key IDs leave the gateway in [provider request labels](/docs/features/provider-request-labels/#plain-or-hashed-values): as they are, or as keyed digests. It applies whenever the team has a policy, also a `disabled` one and with `content_capture` off; it captures nothing |
| `content_capture.policies[].request_view` | follows `purposes` | `received`, `sent`, `both` | Which copies of the request a record keeps; applies with `content_capture_evaluation` ([one policy for audit and evaluation](#one-policy-for-audit-and-evaluation-content_capture_evaluation)) |
| `content_capture.policies[].purposes` | `[audit]` | `audit`, `evaluation`, `app_spans`, each at most once | Who may use a record; applies with `content_capture_evaluation` |
| `content_capture.policies[].operations` | all four | `chat`, `messages`, `responses`, `generate_content` | The operations the policy captures; applies with `content_capture_evaluation` |
| `content_capture.policies[].media` | defaults below | object | The bounds of the team's captured images and audio; applies with `content_capture_media` ([captured images and audio](#captured-images-and-audio-content_capture_media)) |

A policy out of these bounds is refused, in the YAML at startup and through the API with `400 invalid_content_capture_policy`, by a message that names the field, for example:

- `content_capture.policies[].sample_rate must be in (0, 1]; use disabled to capture nothing`;
- `content_capture.policies[].retention_days must be 1 to 3650`;
- `content_capture.policies[].max_bytes must be 1024 to 1048576`;
- `content_capture.policies[] has one entry per team`.

How a console policy relates to the YAML:

- A console policy replaces the team's YAML entry until it is removed; removing it returns to the YAML entry or to no capture.
- A change applies at once on the replica that saved it and within 30 seconds on the others.
- Records already written keep their retention.

## One policy for audit and evaluation (`content_capture_evaluation`)

Audit and evaluation want different copies of the same request:

- An auditor needs what the user really submitted.
- A judge model, and the person reviewing its verdicts, must not see a secret that an input [guardrail](/docs/features/guardrails/) masked before the request went to the provider.

With the flag `content_capture_evaluation` one team policy says which copies a record keeps and who may use them, and [live evaluation](/docs/features/evals/#evaluating-real-traffic-eval_capture) reads the content store instead of keeping a second one.

### `content_capture_evaluation` flag

| Field | Value |
| --- | --- |
| What it does | Gives a team's content capture policy `request_view`, `purposes` and `operations`, so one policy serves audit and live evaluation, and folds the separate evaluation capture policies into content capture |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Live evaluation rules judge chat, Messages, Responses and generateContent requests, streamed ones included, from the sent view and the answer, never from the received view; the first use [folds the evaluation capture policies](#the-evaluation-capture-policies-move-here); each request span says whether its content was captured and for what |
| When off | The three fields are stored but not applied, and never widen a policy ([what each policy captures with the flag off](#rules-the-gateway-enforces)); live evaluation returns to its own capture; folded policies stay as written |
| Requires | `content_capture` (otherwise the gateway refuses to start: `content_capture_evaluation requires content_capture`); [`eval_capture`](/docs/features/evals/#eval_capture-flag) only if rules should judge the captured requests |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/content_capture_evaluation` when `feature_management` is on |

### Turn on one policy for audit and evaluation

Turn it on after `content_capture` works for you:

```yaml
features:
  content_capture: true
  content_capture_evaluation: true   # default false (operator control); requires content_capture
  eval_capture: true                 # only if rules should judge the captured requests
content_capture:
  policies:
    - team: support
      capture: both
      purposes: [audit, evaluation]  # default [audit]
      request_view: both             # default follows the purposes
      operations: [chat, responses]  # default: all four
      evaluation:                    # optional limits of the evaluation purpose
        sample_rate: 0.1             # evaluate a tenth of what is captured
        retention_days: 14           # evaluation reads a record for 14 days
        models: []                   # default: every captured model
        operations: [chat]           # default: every captured operation
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `request_view` | `received` for `[audit]`, `sent` for `[evaluation]`, `both` for the two | `received`, `sent`, `both` | Which copies of the request a record keeps |
| `purposes` | `[audit]` | `audit`, `evaluation`, `app_spans` | Who may use a record |
| `operations` | all four | `chat`, `messages`, `responses`, `generate_content` | The operations the policy captures |

What each `request_view` value keeps:

| `request_view` | The record keeps |
| --- | --- |
| `received` | The request exactly as the client sent it |
| `sent` | The request as the gateway holds it after its input stage: after a mandatory system prompt was added and the input guardrails masked it |
| `both` | The two, as two copies |

What each of the `purposes` allows:

| Purpose | Meaning |
| --- | --- |
| `audit` | The record is kept for the people whose [permissions](#who-can-read) cover it |
| `evaluation` | Evaluators, review queues, session transcripts and dataset imports also read its sent view and its answer |
| `app_spans` | The message content of the team's [OTLP-ingested application spans](/docs/features/otlp-ingest/#content) is stored, normalized to role and content, readable under the same grants as audit. A policy with `app_spans` alone captures no inference request |

### Limits of the evaluation purpose

Audit usually wants everything, for a long time. Evaluation usually wants a sample, for a short time.

The `evaluation` block gives the evaluation purpose its own limits inside the same policy. Each one is optional, and none can be wider than the policy:

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `content_capture.policies[].evaluation.sample_rate` | all captured requests | greater than 0 and at most 1 | Share of the captured requests that also carry the evaluation purpose. It is decided by the request ID, so the same request always decides the same way on every replica |
| `content_capture.policies[].evaluation.retention_days` | the policy's `retention_days` | 1 to the policy's `retention_days` | Days judges and evaluation reviewers may read a record. After that the record stays for audit until it expires |
| `content_capture.policies[].evaluation.models` | every captured model | up to 50, each a model the policy captures | Only these models are evaluated |
| `content_capture.policies[].evaluation.operations` | every captured operation | among the policy's `operations` | Only these operations are evaluated |

A captured request the limits leave out is an audit record and nothing else:

- its `purposes` say `audit`;
- no rule is queued on it;
- no `skipped` result is written;
- the evaluation screens do not list or open it.

So a team can audit every request for a year while its evaluation reviewers read one request in ten, of one model, for two weeks. The limits need the `evaluation` purpose (otherwise `400`: `content_capture.policies[].evaluation limits need the evaluation purpose`).

### Rules the gateway enforces

- **Evaluation never reads the received view.** A judge prompt, a review queue item, a session transcript and a dataset built from captures get the sent view and the answer, whatever else the record holds.
- **The `evaluation` purpose needs `capture: both` and `request_view: sent` or `both`.** A judge reads the masked request and the answer; a policy that keeps neither is refused with `400` (`content_capture.policies[] with the evaluation purpose needs capture both and request_view sent or both`) instead of producing rules that skip every request.
- **A request the input guardrails refused has no sent view**: nothing was sent on.
  - Its record keeps the received view (when the policy asks for it) and the refusal the client got.
  - It is not an evaluation record: its `purposes` say `audit` only, whatever the policy says.
- **The sent view has one shape whether or not a guardrail changed the request.** It is the body the input stage let through.
- **A [reversible mask](/docs/features/guardrails/#reversible-masking) leaves its placeholders in the record.** The sent view and the captured answer hold `[EMAIL_1]`, never the value the client got back: the values are put back after the capture reads the answer, and are not stored anywhere. Only the received view holds what the client sent.
  - It is in the Chat Completions shape when the gateway translated a Messages, Responses or generateContent request before its guardrails ran (`dialect: chat`), so a judge reads the same structure for every request.
  - A native generateContent request no input guardrail rewrote is sent as received: its sent view is the received body, stored once (`same_as_received: true`) when the record keeps both. One a mask rewrote keeps the body as sent.
- **A policy for evaluation alone stores only what a judge can read**: served requests (status 200) with a sent view and an answer.
  - Refused and failed requests of such a team leave no record.
  - With the `audit` purpose every outcome is recorded.
- **Streams and every captured operation are judged.** A streamed answer is judged from the text the stream carried. A cache hit is captured as the client received it and judged like any other answer.
- **A record kept for audit alone is not a judge's to read.** When a rule matches such a request, its result is `skipped` with the reason `content_not_captured`, so the gap is visible instead of silent.
- **A request or an answer longer than `max_bytes` is `skipped` with `content_truncated`.** Raise `max_bytes` (up to 1 MiB) for teams with long conversations.

**With the flag off the three fields are stored but not applied, and never widen a policy.**

| Policy, with the flag off | What it captures |
| --- | --- |
| Has the `audit` purpose, keeps the received view and covers all four operations | The request as received, for audit, as it always did |
| Any other policy (evaluation alone, the sent view alone, some operations) | Nothing while the flag is off |

Turning the flag off never starts storing a copy or an operation the policy was written to leave out.

### What a span says about its content

Each request span says what happened to its content, never the content itself:

- the attribute `capture_state` is `not_captured`, `audit_only` or `evaluation`;
- `capture_id` names the record.

Both are on stored spans on both span engines, and as `gateway.capture.state` / `gateway.capture.id` on the exported OTLP server span. **Logs → Requests → Open trace** shows it as *Content*.

### What evaluation readers see

The evaluation screens show the sent view and the answer of a team's records that carry the `evaluation` purpose. Those screens are a capture in **Evals → Live**, a review queue item, a session transcript and a dataset built from captures.

They need `evals:manage` for the team, and they follow the same [ladder](#who-can-read) as every other read:

| To read | The reader needs, of the record's team |
| --- | --- |
| The sent view and the answer | `content_sent:read` |
| The model's reasoning | `content_reasoning:read` |
| Image and audio parts | `content_media:read` |

Without the last two permissions those parts are marked as withheld. The built-in team administrator holds all three.

The evaluation screens never show the received view, whatever the reader holds: they show what a judge reads.

**Every read is audited.** Each such read is written to the audit log (`content_capture.read`, with what was shown in its target, for example `view:sent+reasoning+media`) before the content is decrypted. When the audit row cannot be written the read is refused.

A judge's own read is not audited row by row: the purpose on the policy is the authorization, and every judge call is a request in the request log.

:::caution[The evaluation purpose opens every captured record]
Add the `evaluation` purpose only for teams whose masked requests those people may read. Unless you set [limits](#limits-of-the-evaluation-purpose), every record the policy captures, for its whole retention, becomes readable by them, not only the requests a rule samples.
:::

### The evaluation capture policies move here

With this flag off, live evaluation has its own capture policy per team (Evals → Live) and its own store.

The first time the gateway runs with `content_capture_evaluation` on, it folds each of those policies into the team's content capture policy, once. It reports the fold under **Content capture → Moved from evaluation capture** (and in `migrated` of `GET /api/v1/admin/content-capture`).

No capture becomes broader than either policy allowed:

| The team had | Result | Outcome |
| --- | --- | --- |
| An evaluation policy and no active content policy | A console policy for evaluation alone: `capture: both`, `request_view: sent`, `purposes: [evaluation]`, `operations: [chat]` (the only operation the evaluation capture covered), the evaluation policy's sampling, models and retention, `max_bytes` 524288; disabled if the evaluation policy was. A disabled console policy it replaces is kept in the report | `created` |
| An evaluation policy and a content policy that captures both sides | The content policy keeps its sampling, retention, `max_bytes`, keys and models, and gains `purposes: [audit, evaluation]` with `request_view: both` (a policy that kept only the sent view keeps only it). The evaluation purpose gets the evaluation policy's own [limits](#limits-of-the-evaluation-purpose): its sampling, its models, its retention and `operations: [chat]`. No rule changes | `merged` |
| A policy that could not be written (it would not validate) | Nothing changes; the reason is in the report | `skipped` |
| An evaluation policy and a content policy that captures one side, that does not capture chat or that shares no model with it, or a disabled evaluation policy beside a content policy | Nothing changes; the team's requests are no longer judged until an administrator adds the `evaluation` purpose | `kept_audit` |
| Only a content policy, or no policy | Nothing changes | (not listed) |

#### A team that had both policies loses nothing

**The fold is lossless for a team that had both policies.**

- **Audit** goes on exactly as the audit policy said.
- **Judges and evaluation reviewers** read what the evaluation capture let them read and no more: the same share of requests (chosen by the request ID, as before, among the requests the audit policy captures), the same models, for the evaluation policy's retention.
- **Two things are new for those requests**, and they are the point of this feature: a streamed answer and a cache hit are now judged too.

To evaluate Messages, Responses or generateContent requests, or more of the traffic, widen the evaluation limits yourself; the console asks you to confirm.

#### Policies that live in the YAML

A content policy that lives in the YAML cannot be edited by the gateway: the fold copies it into a console policy that adds the purpose. To keep the YAML as the source, add `purposes` and `request_view` to the YAML entry and remove the console policy.

#### After the fold

- **The old policy API is closed.** `PUT /api/v1/admin/evals/capture-policies/{team}` answers `409 capture_policy_moved`. `GET /api/v1/admin/evals/capture-policies` is a deprecated, read-only view of the content policies that carry the `evaluation` purpose.
- **Older captures stay where they are.** Captures the evaluation capture wrote before stay encrypted under the providers key, and stay readable by rules, review queues and dataset imports until they expire (at most 90 days). They are not copied or re-encrypted.
- **New captures** are written only to the content store, under the content key.
- **The fold starts on first use.** The first request, or the first read of the Content capture page, after the flag is on starts the fold. Requests do not wait for it: for the moment it takes, capture goes on under the policies as they were.

Turning the flag off again:

- returns plain audit policies to their audit behaviour and live evaluation to its own capture;
- leaves the folded policies as written (those for evaluation alone idle).

A team is folded once. When the flag comes back, only evaluation policies created meanwhile are folded, and a change made to an already folded team through the old API while the flag was off is not carried over.

## What is captured

| Route | Operation |
| --- | --- |
| `POST /v1/chat/completions` | `chat` |
| `POST /v1/messages` | `messages` |
| `POST /v1/responses` | `responses` (stateless and stored responses; not the Conversations and Containers routes) |
| `POST /v1beta/models/{model}:generateContent` and `:streamGenerateContent` | `generate_content` |

### The request side

The record keeps the body exactly as the client sent it, before any input guardrail masks it. An audit record of a masked prompt would not show what the user submitted.

If a team must not keep data that a masking guardrail removes, capture only `response` for it, or, with [`content_capture_evaluation`](#one-policy-for-audit-and-evaluation-content_capture_evaluation), keep only the `sent` view.

### The response side

The record keeps the body exactly as the client received it.

**For a stream**, the record keeps the **text** the stream carried (the content deltas of Chat Completions, Messages, Responses and generateContent), joined at the end, with `format: stream_text`.

- The raw events and tool call arguments are not kept.
- A stream with no text stores an empty text.
- Reasoning deltas are never part of that text: they are dropped, or kept as their own part with [`content_capture_reasoning`](#the-models-reasoning-content_capture_reasoning).

**Output guardrails ([guardrails](/docs/features/guardrails/)).** An answer blocked at output is stored as the refusal the client got, never as the blocked text, and the record has `output_blocked: true`. A masked answer is stored masked.

### Every outcome is captured

- A request refused after authentication (guardrail, budget, provider error) is captured with its status and the error the client got.
- A request refused before its body was read stores an empty request side.

### What is not captured

- Requests the gateway makes for itself: batch items, eval runs and judges, m7 ai, auto-routing classification, semantic fallbacks, moderation guardrail calls, vector store embeddings.
- Realtime sessions, embeddings, media and the other operations.

Two neighbouring cases:

- Batch input files are kept by the Files API under its own lifecycle.
- Playground calls use a client key and are captured like any other request of its team.

### MCP operations

With [`mcp_request_replay`](/docs/features/trace-explorer/#mcp_request_replay-flag) on, the MCP operations of a team are recorded too, so they can be [replayed](/docs/features/trace-explorer/#replay-an-mcp-operation): operation `mcp_tools_list`, `mcp_tools_call`, `mcp_resources_list` or `mcp_resources_read`, through the REST routes, the ingress and composition. The steps of a code mode run are not recorded: they share the run's request ID, and a replay resends operations, never a step of a program.

- A record is written when the team's policy keeps the `sent` view for the `audit` purpose (with `content_capture_evaluation`), under its `keys`, `sample_rate`, `max_bytes`, `retention_days` and redaction, and when the team's plan includes `mcp_request_replay`. A policy narrowed to some `models` or some `operations` keeps no MCP operation, which names neither.
- It keeps the sent view only, in the `mcp` dialect: the server, the method, the tool and its arguments after the input guardrails, the address of an app resource, and the called tool's `readOnlyHint` and `destructiveHint`. An [`artifact_publish`](/docs/features/artifacts/#tools) keeps its other arguments and the page's size in bytes (`omitted_bytes`), never the page.
- It never keeps the answer: no tool result and never an app document. A record is for audit only, never for evaluation.

### The task of an agent run

With [`agent_recognition`](/docs/features/agent-recognition/#task-capture) and `agent_recognition.task_capture` set to `preview` or `full`, the first 200 or 2,000 characters of the text a user typed to start a coding-agent run are kept with the run.

It is kept only when both hold:

- **The team's policy here keeps requests:** `capture: request` or `both`, not `disabled`.
- **The policy covers the run's first call:** its key, model and operation when the policy lists `keys`, `models` or `operations`, and the policy's `sample_rate`.

The task text is content of the sent view:

- sealed with the content key like a record, and bound to its run;
- expiring after the policy's `retention_days`;
- read with `content_sent:read`, and audited.

It is stored in the run's row of `gateway_agent_runs`, not as a capture record, so it is not in the captures list. With `content_capture` turned off, the text already kept is shown to nobody.

### Metadata kept in clear

Each record has metadata in clear:

- ID, request ID, team, key ID, model and operation;
- HTTP status, which sides were captured and whether it was a stream;
- the original size of each side, truncation and `output_blocked`;
- the reference of the key that wrapped it;
- when it happened and when it expires.

With `content_capture_evaluation` it also has:

- `request_view` (`received`, `sent`, `both`, or `none` when the record keeps no copy of the request);
- `purposes`;
- the size and truncation of the sent view.

The content itself is only in the encrypted envelope.

## Captured images and audio (`content_capture_media`)

A request with an image, or an answer with audio, is mostly base64.

- **Without this flag** the record keeps those bytes inside the body, up to `max_bytes`, so a multimodal request is usually cut and cannot be judged.
- **With the flag `content_capture_media`** the gateway moves each image and audio out of the body into a **media store**: the body keeps a short reference in its place, and the bytes become attachments of the record.

### `content_capture_media` flag

| Field | Value |
| --- | --- |
| What it does | Keeps the images and audio of a captured request or buffered answer as attachments beside the record, encrypted under the record's own data key and expiring with it |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | For every team with a policy, attachments are stored within the `media` bounds below (by default 4 per record, 2 MiB each, 1 GiB per team); a request holds its decoded attachments in memory until the record is written |
| When off | Images and audio stay inside the body, up to `max_bytes`; the `media` fields are stored and not applied; the attachment route answers `404` |
| Requires | `content_capture` (otherwise the gateway refuses to start: `content_capture_media requires content_capture`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/content_capture_media` when `feature_management` is on |

### Media settings

```yaml
features:
  content_capture: true
  content_capture_media: true   # default false (operator control); requires content_capture
content_capture:
  policies:
    - team: support
      media:
        max_items: 4              # attachments kept per record
        max_item_bytes: 2097152   # one attachment, decoded
        max_team_bytes: 1073741824  # everything the team's records keep at once
        disabled: false           # true: keep no media for this team
```

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `content_capture.policies[].media.max_items` | `4` | 1 to 16 | Attachments stored per record, request and answer together. Further ones are named in the record (type, size, hash) and not stored |
| `content_capture.policies[].media.max_item_bytes` | `2097152` (2 MiB) | 1024 to 10485760 | Size of one attachment, decoded. A larger one is named by its type and size and not stored (nor decoded, so it has no hash); it is never cut, because half an image is no image |
| `content_capture.policies[].media.max_team_bytes` | `1073741824` (1 GiB) | 1048576 to 107374182400 | Everything the team's retained records keep in the store. When a new record would pass it, the record is written without media and names each attachment as not stored (`team_limit`), until older records expire |
| `content_capture.policies[].media.disabled` | `false` | boolean | Keeps this team's media out of the store with the flag on |

The same fields are in the YAML, in `PUT /api/v1/admin/content-capture/policies/{team}` and in the policy form of the **Content capture** page (**Captured images and audio**). With the flag off they are stored and not applied.

### What is taken out of the body

Inline images and audio in the four captured dialects:

- `data:` URLs of `image/*` and `audio/*` (Chat Completions `image_url`, Responses `input_image`);
- `input_audio` data;
- Messages base64 `image` sources;
- generateContent `inlineData`;
- the `audio` of a Chat Completions answer;
- a generated image of a Responses answer.

What stays in the body:

- **Past the 64th attachment.** At most 64 attachments per body are looked for, stored or not; anything after that stays in the body as it came.
- **Other media types.** A media type must be a plain `image/…` or `audio/…` type (letters, digits, `.`, `+`, `-`); anything else stays in the body.
- **Images referenced by URL** are not fetched: the URL stays in the body.
- **Other files** (a PDF, a video) stay in the body.

### What the record keeps for each attachment

**The record keeps a reference and a hash.** In the stored body each attachment is replaced by `gateway-media:<id>`. The record's `media` list says, for each one:

- `id`;
- `source` (`request` or `response`);
- `kind` (`image` or `audio`);
- `content_type`, `bytes` and `sha256` of the bytes;
- `stored`;
- `reason` when it was not stored: `item_too_large`, `record_limit`, `team_limit`, or `store_failed` when the attachments could not be written in time and the record was kept without them.

The hash is inside the encrypted record, never in a clear column.

### How the media store behaves

- **The record comes first.** If writing the attachments fails, the record is written again without them, so an audit record is never lost to its media.
- **Media is never on a span**, in a log line or in OTLP.
- **Request media is taken after the input guardrails.** A request the guardrails refused keeps no media.
  - The sent view, without the media's base64, is then usually whole, so a multimodal request can be judged from its text.
  - The received view stays the bytes as the client sent them, within `max_bytes`.
- **Answer media** is taken from a buffered answer the gateway could read whole: up to `max_bytes` plus 8 MiB.
  - A larger answer is cut and keeps no media.
  - The audio or images of a streamed answer are not captured.
- **Encryption.** Each attachment is sealed with AES-256-GCM under its record's own data key, bound to its record, team, request, type and size, so it cannot be moved to another record or relabelled.
  - A [key rotation](#rotating-the-content-key) rewraps one key per record and the media follows; there is nothing more to rewrap.
- **Retention.** An attachment lives exactly as long as its record: the retention purge, a deletion by hand and the end of the evaluation purpose apply to both.
- **Isolation.** Every row carries the request ID, team, organization, key and principal of its request. A reader of another team or organization gets 404 for it, also when the attachment ID is known.
- **Judges.** An evaluator with `multimodal: true` gets the record's stored images back in place of their references (up to five). Any other judge reads the text and the references.
- **Datasets.** An item built from a capture keeps text and tool traffic only: each image or audio becomes a text part `[media not imported]`, so the item never points at an attachment that will expire.

### Read an attachment

```http
POST /api/v1/admin/content-captures/{id}/media/{media_id}
X-CSRF-Token: ...
```

It needs `content_media:read` of the record's team ([who can read](#who-can-read)). It answers the bytes with these headers:

- their stored `Content-Type` (`application/octet-stream` for anything that is not a plain image or audio type);
- `Content-Disposition: attachment`;
- `X-Content-Type-Options: nosniff`;
- `Cache-Control: no-store`;
- `X-Gateway-Media-Kind`.

Like a reveal, it is a POST with the CSRF token and writes its audit row (`content_capture.media.read`) in the transaction that reads the attachment.

| Status | When |
| --- | --- |
| 404 | With the flag off, for an unknown attachment and for one outside the reader's teams |
| 403 | Without the permission |

### Status fields

`GET /api/v1/admin/content-capture` adds these members:

- `media` and `reasoning` (the two flags);
- `media_usage` (attachments and bytes stored per team);
- `media_limits` (the bounds above).

## The model's reasoning (`content_capture_reasoning`)

Models that reason before answering return that reasoning beside the answer. With the flag `content_capture_reasoning` a record keeps it as **its own part**, apart from the answer, for streamed and buffered answers alike:

| Client API | Buffered answer | Streamed answer |
| --- | --- | --- |
| Chat Completions | `message.reasoning_content` (or `reasoning`) | `delta.reasoning_content` (or `delta.reasoning`) |
| Messages | `thinking` blocks | `thinking_delta` |
| Responses | `reasoning` items (summary and reasoning text) | `response.reasoning_summary_text.delta`, `response.reasoning_text.delta` |
| generateContent | parts marked `thought` | parts marked `thought` |

Every provider the gateway translates reaches the client in one of these four shapes, so the same capture covers them all.

### `content_capture_reasoning` flag

| Field | Value |
| --- | --- |
| What it does | Keeps the model's reasoning or thinking, streamed or buffered, as its own part of a captured record, apart from the answer, within the policy's `max_bytes` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Records of policies that capture the response keep a reasoning part, shown only to readers with `content_reasoning:read`; a judge reads it only when its evaluator sets `include_reasoning` |
| When off | Reasoning deltas of a stream are dropped from the captured text; a buffered answer's raw body, which may hold reasoning, is still shown only to readers who hold the reasoning permission |
| Requires | `content_capture` (otherwise the gateway refuses to start: `content_capture_reasoning requires content_capture`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/content_capture_reasoning` when `feature_management` is on |

```yaml
features:
  content_capture: true
  content_capture_reasoning: true   # default false (operator control); requires content_capture
```

### What is stored

- The part is bounded by the policy's `max_bytes`, like each side, and marked `truncated` when cut.
- It is stored only for policies that capture the response, and not for an answer an output guardrail blocked.
- Reasoning the provider returns encrypted or as a signature is not text and is not captured.

### Who gets the reasoning

- **Only readers with `content_reasoning:read`** get it ([who can read](#who-can-read)): `reasoning` in a reveal and in the evaluation screens.
  - A reader without it gets the answer as text and, in a conversation, a mark where reasoning was.
  - This holds for records written before the flag too: a buffered answer's raw body, which may hold reasoning, is shown only to readers who hold the reasoning permission.
- **Judges do not read reasoning unless their evaluator asks.** An evaluator has `include_reasoning`, `false` by default (**Evals → Evaluators → Include the model's reasoning**, or the field in `POST /api/v1/admin/evals/evaluators`).
  - When it is true, a live rule's judge gets the reasoning after its prompt, labelled as not part of the answer.
  - Without it the judge also reads the conversation without the reasoning of earlier turns (thinking blocks, reasoning items, thought parts a client sent back).
  - Code evaluators take no reasoning.
- **Datasets never keep reasoning**: an item built from a capture is the conversation and the answer as text.
- A reasoning part cut at `max_bytes` is shown to readers as truncated and is not given to a judge.

## Redaction of stored content (`stored_content_redaction`)

With the flag `stored_content_redaction` a team's records keep **markers instead of personal data**. The provider still receives the request as your application sent it, and the client still gets the answer as the provider wrote it. Only what the gateway stores changes:

```text
received:  "Sou José Antônio, CPF 529.982.247-25, e-mail maria@example.com"
stored:    "Sou [PERSON_1], CPF [BR_CPF_1], e-mail [EMAIL_ADDRESS_1]"
```

- **Numbered per record.** The same value is always the same marker within a record, in the request, the answer and a tool call's arguments alike. A CPF with or without its dots, or an e-mail in any case, counts as the same value. A reader can still follow who is who.
- **Everything that reads a record reads the markers.** That includes the reveal, the console, judges and reviewers, datasets built from captures, and the text search.
- **Application spans too.** The content of spans your applications send to the [OTLP endpoint](/docs/features/traces/) is redacted the same way.
- **The shape is kept.** In a JSON body, only string values change: keys, numbers and order stay. A string that holds JSON, such as a tool call's arguments, is redacted inside.

### `stored_content_redaction` flag

| Field | Value |
| --- | --- |
| What it does | Replaces personal data in what content captures store with typed markers numbered per record, before the record is encrypted |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | Every team policy applies its `redaction` block; a policy without one gets the `essential` level. The provider request, usage, budgets and analytics do not change |
| When off | Records are stored as captured; a policy's `redaction` block is kept and not applied. Records already stored keep their markers |
| Requires | `content_capture` (otherwise the gateway refuses to start: `stored_content_redaction requires content_capture`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/stored_content_redaction` when `feature_management` is on |

```yaml
features:
  content_capture: true
  stored_content_redaction: true   # default false (operator control); requires content_capture
content_capture:
  redaction:                       # only for the strict level
    url: http://pii-detector:8080/analyze
  policies:
    - team: support
      capture: both
      redaction:
        level: strict              # off | essential (default) | strict
        allow: ['ORD-\d+']        # values kept as they are
```

### The two levels

- **`essential` (the default).** Local detectors inside the gateway, with no external call. The identifiers below are matched by pattern and confirmed by their check digit, so a look-alike order number is not taken for a document.
  - Detected: e-mail, phone numbers written as phones, payment cards (Luhn), IBAN (mod 97), IPv4 and IPv6, Brazilian CPF, CNPJ and CNS (the national health card), US SSN, Spanish DNI and NIE, and secrets: private key blocks and every [secret rule](/docs/features/guardrails/#secret-rules) of the guardrails (cloud, source-control, messaging, payment and AI-provider credentials, signed tokens, URLs with a password).
  - Not detected: names, street addresses and documents without a check digit. Those need the strict level.
  - Shared with guardrails: the rules for secrets, cards, IBAN, IPv6, CPF, CNPJ, CNS, US SSN and DNI/NIE are the ones the inline [local detectors](/docs/features/guardrails/#local-detectors) run, so a value a guardrail masks before the provider is also redacted in what is stored.
  - Cost: about 0.1 ms per 1,000 characters.
- **`strict`.** The local detectors, then a detection service for names, addresses, passports and other identity numbers. A value a local detector proved wins over the service where they overlap.
  - If the service fails or times out, the record still gets the essential level and is marked incomplete: `redaction.incomplete` in the record, the log event `content_redaction_incomplete` and the metric below.
  - The record is written once the client has the answer. The request side is not written before the provider call, as it is for the other levels ([when the record is written](#when-the-record-is-written)), so the service never delays a request; a request the process dies during leaves no record.

### The detection service

The strict level calls `content_capture.redaction.url` once per record, with every text of the record. The service speaks the analyzer contract of Microsoft Presidio: `POST {"text": "...", "language": "auto"}` answers `[{"entity_type": "PERSON", "start": 9, "end": 21, "score": 0.93}]`, with offsets in characters. So you can run the reference service, a Presidio analyzer, or any service that answers the same way.

- **Reference service.** `deploy/pii-detector` builds a container with a multilingual GLiNER PII model (Apache-2.0), on CPU, that needs no network once built.
  - Build it with `docker build -t pii-detector:0.1.0 deploy/pii-detector`.
  - The image is about 3.7 GB, and the service uses about 1.7 GB of memory.
  - On a 12-core Apple Silicon CPU, a record of a few hundred characters took 0.2 s and one of 7,000 characters 2.9 s. Long texts are read in overlapping windows of 250 words.
  - Raise `timeout_ms` for teams whose records are long: each side of a record holds up to the policy's `max_bytes`.
  - **Your own entities.** The model takes its labels as words, so an entity is added by describing it. `PII_LABELS` holds a JSON object from a description to the entity type it is reported as, for example `{"employee badge number": "BADGE_ID"}`; `PII_LABELS_FILE` names a file with the same object (a mounted ConfigMap). A `null` value removes a built-in label. Stored-content redaction keeps its own entity types, so a new type serves [Presidio guardrails](/docs/features/guardrails/#entities-described-in-words); a label reported as an existing type (`ID_NUMBER`, `PERSON`) widens that type everywhere.
  - **Entities filter.** A request may send `"entities": ["PERSON"]`: only the labels of those types are asked of the model, which is faster. A type no label reports is refused with `400` naming it, so a guardrail that lists `US_SSN` here fails its check (and `on_error` decides) until you add a label for it. `GET /health` lists the entity types the service reports.
- **Presidio.** Its default models are English, it has no Brazilian recognizers and no street-address recognizer. The local detectors cover the Brazilian identifiers either way.
- **The service sees the clear text.** Run it in your own network, next to the gateway. The gateway follows no redirect from it and logs nothing it returns.

| Setting | Default | What it does |
| --- | --- | --- |
| `content_capture.redaction.url` | none | The analyze endpoint; `http` or `https`, without credentials. A policy with `level: strict` is refused at startup without it |
| `content_capture.redaction.timeout_ms` | `5000` | Time for one call, 1 to 60000 |
| `content_capture.redaction.threshold` | `0.5` | Lowest score kept, in (0, 1] |
| `content_capture.redaction.language` | `auto` | Sent with every call: `auto`, or a code such as `pt` or `en` |

### Policy settings

| Field | Default | What it does |
| --- | --- | --- |
| `policies[].redaction.level` | `essential` | `off` stores the team's records as captured; `essential` or `strict` as above |
| `policies[].redaction.entities` | all of the level | Only these entity types: `EMAIL_ADDRESS`, `PHONE_NUMBER`, `CREDIT_CARD`, `IBAN_CODE`, `IP_ADDRESS`, `BR_CPF`, `BR_CNPJ`, `BR_CNS`, `US_SSN`, `ES_NIF`, `SECRET`, `PERSON`, `LOCATION`, `PASSPORT`, `ID_NUMBER` |
| `policies[].redaction.allow` | none | Up to 50 RE2 patterns; a value a pattern matches whole is kept as it is |

The reference service reads its own settings from its environment:

| Variable | Default | What it does |
| --- | --- | --- |
| `PII_LABELS` | none | JSON object of label to entity type, added to the built-in labels; `null` removes one. A label is 1–100 characters; an entity type is upper case (`^[A-Z][A-Z0-9_]{1,39}$`); 1–64 labels in all. A wrong entry stops the service at start, naming it |
| `PII_LABELS_FILE` | none | A file holding the same object, read before `PII_LABELS` |
| `PII_THRESHOLD` | `0.5` | Lowest score reported when a request sends no `score_threshold` |
| `PII_WINDOW_WORDS` | `250` | Words read at a time |
| `PII_OVERLAP_WORDS` | `30` | Words two windows share |
| `PII_MAX_BODY_BYTES` | `8388608` | Largest request body |
| `PORT` | `8080` | Listening port |

Built-in labels: `person` (`PERSON`), `street address` (`LOCATION`), `passport number` (`PASSPORT`), `national id number`, `tax identification number`, `health insurance number` and `driver's license number` (`ID_NUMBER`), `phone number` (`PHONE_NUMBER`), `email` (`EMAIL_ADDRESS`), `credit card number` (`CREDIT_CARD`), `iban` (`IBAN_CODE`), `cpf` (`BR_CPF`) and `cnpj` (`BR_CNPJ`).

The console sets the same fields in the capture policy form (**Content capture → Capture policies**), shown while the flag is on.

### What the record says

A redacted record carries a `redaction` part, read with the rest of the record. It holds the level, the markers written per entity type, and, when part of the record was not redacted, `incomplete` and the reason:

```json
"redaction": {"level": "strict", "counts": {"PERSON": 2, "BR_CPF": 1}}
```

Metrics, while the flag is on:

- `gateway_content_redaction_markers_total{entity}`: values replaced.
- `gateway_content_redaction_incomplete_total`: records stored with part of their content unredacted.
- `gateway_content_redaction_failures_total`: records not stored because they could not be redacted.

### Limits

- **No way back.** The original values are not kept anywhere: nobody, the gateway included, can see them again.
- **Detection is not perfect.** The local detectors find only what their patterns and check digits prove. The reference service found about nine in ten names and addresses on a small sample in Portuguese, English and Spanish, and it can mark a word that is not personal data.
- **Binary bodies are stored as they are.** An audio upload, for example, cannot be read for personal data, and the record is marked incomplete. Use `media.disabled` or a policy without that side if that matters.
- **Media attachments are not redacted**, and neither are the metadata kept in clear.
- **Only new records.** Records stored before the flag, or under `level: off`, keep their content.
- **Datasets you import are not redacted.** Only content the gateway captured is.

## Structural items on the span (`span_structural_items`)

A team that captures no content can still record the **shape** of each conversation, without a word of it. With the flag `span_structural_items` the request span gets one bounded `structure` attribute, and the exported OTLP server span the same as `gateway.structure.*` attributes:

| Item | Stored span (`structure`) | OTLP attribute |
| --- | --- | --- |
| Number of messages | `messages` | `gateway.structure.messages` |
| Roles, in order | `roles`: one letter per message (`s` system, `d` developer, `u` user, `a` assistant, `t` tool, `o` other), at most 32, then `+` | `gateway.structure.roles` |
| Messages per role | `role_counts` | `gateway.structure.role.<role>` |
| Tools declared | `tools_declared`, `tool_names` (at most 16 names, sorted) | `gateway.structure.tools_declared`, `gateway.structure.tool_names` (comma separated) |
| Tool calls in the conversation | `tool_calls`, `tool_call_names` (at most 16) | `gateway.structure.tool_calls`, `gateway.structure.tool_call_names` |
| Attachments by type | `attachments`: `image`, `audio`, `file`, `video` | `gateway.structure.attachments.<type>` |
| File parts that name a slice or a resolution ([file inputs](/docs/features/file-inputs/)) | `file_slices` | `gateway.structure.file_slices` |
| Token split | `tokens`: `input`, `output`, `cached_input`, `reasoning`, `cache_write`, as far as the provider reported them | `gateway.structure.tokens.<name>` |

### `span_structural_items` flag

| Field | Value |
| --- | --- |
| What it does | Records the conversation's shape, without any content, on the request span and the exported OTLP server span: message count and roles, declared tools and tool calls by name (bounded), attachment counts by type and the token split |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | The span gets the `structure` attribute above, under 4 KiB; tool names your application chose leave the gateway with an exported span |
| When off | Spans carry no `structure` attribute |
| Requires | Nothing else to switch on; it needs a reader to be visible: the [span store](/docs/features/traces/) (`span_store`) or the OTLP trace export ([`otlp_traces`](/docs/features/observability/#otlp_traces-flag)). It does not need `content_capture` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/span_structural_items` when `feature_management` is on |

```yaml
features:
  span_structural_items: true   # default false (operator control)
```

:::caution[Tool names leave the gateway with the span]
They are names your application chose; with `otlp_traces` they are exported to your OpenTelemetry receiver like the rest of the span. Leave the flag off if tool names are confidential.
:::

- **No content.** A tool name is recorded only when it is a short identifier (letters, digits, `_ - . : /`, at most 64 bytes); any other name is counted and not recorded. Role values outside the known ones are counted as `other`. Nothing else of a message is read.
- **Bounded.** The attribute stays under 4 KiB whatever the conversation. None of it becomes a metric label.
- **Where it is read.** It needs a reader: the [span store](/docs/features/traces/) (`span_store`, on either span engine) or the OTLP trace export (`otlp_traces`).
- **In the console**, **Logs → Requests → Open trace** shows *Conversation*, *Tools declared*, *Tool calls in the conversation*, *Attachments* and *Token split* on the request span.
- **Who sees it.** Readers with `content_structure:read` of the span's team, the lowest rung of the [ladder](#who-can-read). For anyone else the attribute is left out of the span.
- **No capture needed.** It does not need `content_capture`, and it records the request as the input guardrails let it through; a request refused before them has no structure.
- **Which tool calls are counted.** The ones in the conversation the client sent (earlier turns). The calls of the answer being produced are not read, since nothing of the answer is kept: they appear on the next turn's span.

## Encryption

Each record has its own random 256-bit data key (envelope encryption):

1. The content is sealed with AES-256-GCM under that data key.
2. The data key is sealed with AES-256-GCM under the content key.

The record stores only a 16-character reference of the key (an HMAC of a fixed label under the key), never the key. Details in [cryptography](/docs/security/cryptography/).

### What the seals are bound to

Both seals are bound to the record by associated data:

| Seal | Associated data covers |
| --- | --- |
| Both seals | The record's ID, request ID, team, key, model, operation, status, sides, sizes, truncation, `output_blocked`, time and expiry |
| The wrapped data key, also | The key reference |
| A record written with `content_capture_evaluation`, also | Its request view, its purposes, the size of its sent view and the end of its evaluation purpose, so nobody can add the `evaluation` purpose to a stored audit record |

Moving a ciphertext to another row, or changing any of that metadata in the database, makes decryption fail instead of returning the content under a false label.

### Why the content key is a key of its own

The content key is not the providers key because it can be rotated or destroyed on its own. Destroying it makes every capture unreadable at once (a cryptographic erase), without touching provider secrets.

### Rotating the content key

There are two ways: rewrap the stored records under the new key with `gateway content-rewrap`, or let the old records expire.

#### `content_key_rotation` flag

| Field | Value |
| --- | --- |
| What it does | Content key rotation with an online, resumable rewrap (`gateway content-rewrap`), per-key record counts, and a startup refusal while any record still needs a key that is not configured |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` also sets `false` |
| When on | `gateway content-rewrap` runs; every replica checks at startup that no unexpired record names an unconfigured key ([what the retirement check refuses](#what-the-retirement-check-refuses)); `key.rotation` reports the counts |
| When off | `gateway content-rewrap` exits `1` (flag off); there is no retirement check at startup |
| Requires | `storage.content_encryption_key_env` with a 32-byte hex key and a database, even when `content_capture` itself is off. Otherwise the gateway refuses to start: `content_key_rotation requires storage.content_encryption_key_env` (or `… with a 32-byte hex key`) |
| Change it | Restart only: a boot operator flag, set in the YAML and rolled out |

```yaml
features:
  content_key_rotation: true
```

#### Rewrap with `content_key_rotation`

A rewrap changes only the record's key reference and its 60-byte wrapped data key. The content ciphertext, the metadata and the expiry are never rewritten, so the command is fast and can run while the replicas keep serving.

1. **Back up.** Take and verify a PostgreSQL backup, and keep the old key with it ([backup and recovery](/docs/security/business-continuity/)). A backup without the key that wrapped its records cannot be read.
2. **First rollout.** Generate the new key (`openssl rand -hex 32`). Keep the old key as the current key, add the new one as `content_encryption_previous_key_env` and set `content_key_rotation: true`. Every replica can now read both keys and still writes with the old one.
3. **Second rollout.** Swap the two references, so the new key is current and the old one is previous. A replica still on the first step writes with the old key, but every replica reads both, so no record becomes unreadable during the rollout.
4. **Rewrap.** Run `gateway content-rewrap --check` (read-only, exit 3 while records need a rewrap), then `gateway content-rewrap --apply` beside the serving replicas, with the same key configuration as them. Run it again until it exits 0 ([how the rewrap runs](#how-the-rewrap-runs)).
5. **Check.** Look at **Content capture** in the console, or `key.rotation` in `GET /api/v1/admin/content-capture`:
   - `current_records`, `previous_records` and `unknown_records` are live counts (expired records awaiting the purge included);
   - `complete` is true when every record uses the current key.
6. **Retire the old key.** Remove `content_encryption_previous_key_env` and roll out ([what the retirement check refuses](#what-the-retirement-check-refuses)).
7. **Keep the old key** as long as a backup taken before step 6 might be restored.

<a id="how-the-rewrap-runs"></a>

**How the rewrap runs (step 4).**

- Each batch of `storage.reencrypt.page_size` records commits on its own, with one `content_key.rewrap` audit row.
- An interrupted, cancelled or timed-out run keeps the batches it committed, and running it again resumes.
- The rewrap never waits on a record that a reveal, a deletion or another run holds: it skips it, and the next run picks it up.
- Run it again until it exits 0: skipped records and records that a replica on the first step wrote during the run are found by the next run.

The same pass rewraps the task texts of [agent runs](/docs/features/agent-recognition/#task-capture), which the content key wraps too:

- they are counted with the records in every figure of the command and of `key.rotation`;
- an unexpired task text blocks the retirement of its key in step 6 like an unexpired record.

<a id="what-the-retirement-check-refuses"></a>

**What the retirement check refuses (step 6).** With the flag on, a replica refuses to start (`content key check failed: content key retirement refused`) while any unexpired record names a key that is not configured.

- Expired records are never revealed and do not block the start; the purge removes them.
- Restore the key instead of working around the refusal.
- If the check itself cannot run, the error says `content key usage could not be checked` instead.

:::caution[The retirement check runs at startup only]
The retirement check runs when a replica starts. Serving replicas resolve the content keys again on each capture and reveal, so a key removed from a secret file or a secret manager without a restart is not refused: reveals of its records answer `503 encryption_unavailable` until it is restored. Change content keys only through a rollout.
:::

**The target key comes from the command's own environment.** `--apply` refuses (`current_key_unused`) when stored records exist but none uses its current key yet. Nothing then shows that the serving replicas hold that key: moving every record to a key they lack would make all of them unreadable.

Usually a replica on step 3 has already written a record with the new key. When capture is quiet, or for a rollback, confirm the replicas run that key and pass `--apply --unused-current-key`.

**Rollback.** Until the old key is retired, swap the two references back and run `--apply --unused-current-key` again: the records are rewrapped to the old key in the same way.

**Exit codes of `gateway content-rewrap`.**

| Exit | Meaning |
| --- | --- |
| `0` | No record left on another key |
| `3` | A check found records to rewrap, or an apply finished while records written meanwhile with the previous key remain: run it again |
| `1` | Invalid configuration, flag off, no current key, an unused current key without acknowledgement, database or schema unavailable, cancellation or timeout, an uncertain commit, or records left untouched |
| `2` | Invalid syntax: only `--check`, `--apply` and `--apply --unused-current-key` are accepted |

**Log lines.** Each run logs one line and never logs a key, a ciphertext or content:

- `content_rewrap_checked` or `content_rewrap_applied`, with counts (`scanned`, `pending`, `rewrapped`, `already_current`, `unknown_key`, `unreadable`, `vanished`, `batches`, `remaining`);
- or `content_rewrap_failed` with a finite `reason`.

`commit_outcome_unknown` means the connection ended during a batch commit, which may have succeeded: run a check before anything else.

**Configuration and schema.** The command reads `storage.reencrypt.page_size` and `storage.reencrypt.timeout`, and never applies a schema migration: run `gateway migrate` first.

**Failing closed.** Before writing, the command authenticates every wrapped data key with the key its record names.

| What the command finds | Counted as | What happens |
| --- | --- | --- |
| A wrong previous key, which has another reference | `unknown_key` | The records are left untouched, and the boot is refused |
| A key that claims the right reference but is not that key, or a record altered in the database | `unreadable` | Left exactly as it was |

Nothing is deleted to make a run look complete. Each update is a compare-and-swap on the old reference and wrapped key, on a locked record, so a reveal, a deletion or a second run at the same time never sees a mixed record.

**Recovery.** Restore the backup with the keys it needs, both of them for a backup taken during a rotation, and run `--check` and `--apply` again: a backup taken mid-rotation resumes like an interrupted run. Starting a restored database with only the new key is refused and changes nothing.

#### Rotate by retention

1. Generate a new key. Set it as the current key and the old one as `content_encryption_previous_key_env`, and roll out. New records use the new key; old records stay readable.
2. Wait for the longest `retention_days` of your policies. Every record written with the old key has then expired and been purged.
3. Remove `content_encryption_previous_key_env` and destroy the old key.

Because the expiry is bound to the ciphertext, a record's retention cannot be changed in place. A record whose key is no longer configured answers `503 encryption_unavailable` when revealed.

## Who can read

What a person reads of captured content follows the permissions of their role. There are five content permissions, and they form a ladder: the top role holds all of them and each role below holds fewer.

| Permission | What it lets a person read |
| --- | --- |
| `content_structure:read` | The metadata of a record (the list) and the [structural items](#structural-items-on-the-span-span_structural_items) of a span. No content |
| `content_sent:read` | The sent view (the request after the input guardrails) and the answer, as text |
| `content_reasoning:read` | The model's [reasoning](#the-models-reasoning-content_capture_reasoning) |
| `content_media:read` | Captured [images and audio](#captured-images-and-audio-content_capture_media) |
| `content_received:read` | The received view: the request exactly as the client sent it, before any guardrail masked it |

Which built-in role holds which:

| Role | Reads | Of which teams | Structure | Sent view | Reasoning | Media | Received view |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `admin` | Everything | Every team | yes | yes | yes | yes | yes |
| `org_admin` | Everything | The teams of its organization | yes | yes | yes | yes | yes |
| `team_admin` | The sent view, reasoning and media | The teams it administers | yes | yes | yes | yes | no |
| `team_viewer` | Metadata only | Its teams | yes | no | no | no | no |
| `user` | Metadata only | Its teams | yes | no | no | no | no |
| `operator` | Metadata only | Every team | yes | no | no | no | no |
| `viewer` | Metadata only | Every team | yes | no | no | no | no |

The rules behind the table:

- **A reader of text is shown only what is known to be text.** Without the reasoning or the media permission, a conversation is narrowed to text parts, tool calls and tool results; any other part or field, including one a provider adds later, is replaced by a mark (`{"type": "withheld", "kind": "media" | "reasoning" | "other"}`) or left out.
- **One rule for every screen.** Every screen asks the same function what the session's permissions cover of the record's team. That is: the reveal in the request details, the media read, the evaluation screens, the review queue, a session transcript, a dataset built from captures, a judge's reasoning on an evaluation result and the structural items of a span.
- **Organizations are never crossed.** A role scoped to teams reads only its own teams; an [organization admin](/docs/features/organization-admins/) reads only the teams of its organization.
  - A record of another team or organization answers 404, like a record that does not exist.
  - `admin`, `operator` and `viewer` are the gateway's own roles and read every team.
- **With [`membership_roles`](/docs/features/access-control/#membership_roles-flag)**, a team a team administrator only belongs to (association `member`) gives the member's share: metadata.
- **The operator reads no content.** It changes routing and provider credentials and reads no request log, so of captured content it holds metadata only. An operator who must read content needs a role that does, or a `content:read` grant.
- **An evaluator** is, in the built-in roles, the team administrator: it is the role that holds `evals:manage`. To give someone the review screens with less, bind a [custom role ceiling](/docs/features/custom-roles/) on `team_admin` that withholds what they should not read.
- **The received view names a person.** A session opened with the shared admin token is audited as that token, which names nobody: it reads what the administrator reads except the received view. The shared viewer token reads metadata.

### Custom role ceilings

**A custom role ceiling can withhold any of the five and never adds one.** The catalog offers each content permission only to the base roles that hold it:

| Content permission | Offered to |
| --- | --- |
| `content_structure:read` | All five bases |
| `content_sent:read`, `content_reasoning:read` and `content_media:read` | `team_admin` alone |
| `content_received:read` | None |

What a ceiling then reads:

| The ceiling | Reads |
| --- | --- |
| Allows only `content_structure:read` | Metadata |
| Keeps `content_sent:read` without the other two | The conversation and the answer as text |
| Lists none of them | Nothing |

Because a ceiling that lists none reads nothing, add `content_structure:read` to a ceiling whose users should see the capture state details.

### The `content:read` grant

Below the administrator, the received view is not part of any role. A global administrator can give it to one named person for some teams:

| Permission | Who has it | What it allows |
| --- | --- | --- |
| `content_capture:manage` | the global `admin` role | Policies, reader grants, deletion |
| `content:read` | **nobody by role**; a named console user with an explicit grant | All five content permissions, so the whole record, for the teams of the grant |

- **Who grants.** A grant is given by a **named** global administrator to **another** console user: the shared admin and viewer tokens cannot grant, and an administrator cannot grant themselves. The grantor and the reader both appear in the audit log.
- **Which teams.** A grant covers a list of teams or all teams.
  - For a role scoped to teams it applies only to teams the user already belongs to, so it never takes anyone outside their teams or organization.
  - For `viewer` and `operator` it applies to the teams it names.
- **Ceilings.** A grant does not raise a custom role ceiling: a ceiling is a restriction.
- **Disabled users.** A disabled console user loses access at once; the grant is kept and applies again if the user is enabled again. Revoke the grant when someone no longer needs it.

:::caution[Review grants and new users together]
Review `content_capture.reader.grant` and `user.create` rows together: whoever holds `users:manage` can create console users and sign in as them, so the audit log, not the grant rule, is what shows a misuse.
:::

### Ask what a session reads

`GET /api/v1/admin/content-access` tells any session what it reads. It grants nothing. It answers:

- the ladder above (`ladder`);
- for the session, its level and permissions for every team (`all_teams`, for a gateway-wide role) and per team (`teams`).

## Read a capture in the console

1. Open **Logs → Requests** and select a request. The request details show the captured records of that request (what was kept, how many media attachments, whether reasoning was kept apart).
2. When your permissions cover more than metadata there is a **Show captured content** button. Nothing is fetched until you click: the click is the audited read.
3. The content then appears with *This read was recorded in the audit log. You were shown …* and, when the record holds more than you may read, *Not shown with your permissions: …*.

What you see depends on what you hold:

| You hold | The console shows |
| --- | --- |
| What a reader of text holds | The conversation and the answer as text, with a mark where media or reasoning was |
| Metadata only | No button |
| No `content_structure:read` | Nothing: the console never asks for captures |

### The Content capture page

The **Content capture** page (Settings) is for the global administrator. It has:

- the key status;
- the policies with their source (YAML or console);
- **Who reads what** (the table above, as the server computes it);
- the reader grants;
- the deletion form.

With `content_capture_evaluation` the policy form also has **Purposes**, **Request view** and **Operations**, and the page lists the evaluation capture policies it moved.

### Saving a wider policy asks twice

Saving a policy that captures more than the team's current one asks for a second click. The console names what widens and saves only after **Confirm and save**. What counts as wider:

- a team that starts being captured;
- another side or view of the request;
- the `evaluation` purpose;
- another operation;
- a higher sample rate;
- a longer retention;
- a larger `max_bytes`;
- a key or model filter removed.

A narrower policy is saved at once. Every save is a `content_capture.policy.set` row in the audit log either way.

## API

All under `/api/v1/admin`, with the console session cookie; writes need `X-CSRF-Token`.

| Method and path | Permission | What it does |
| --- | --- | --- |
| `GET /content-capture` | `content_capture:manage` | Policies (effective, with `source` and the YAML entry they replace), grants, key status (`configured`, `current_ref`, `previous_ref`) and bounds |
| `PUT /content-capture/policies/{team}` | `content_capture:manage` | Store the console policy of a team (body: the policy fields) |
| `DELETE /content-capture/policies/{team}` | `content_capture:manage` | Remove the console policy |
| `PUT /content-capture/readers/{user}` | `content_capture:manage`, named session, not oneself | `{"teams": ["support"]}` or `{"all_teams": true}` |
| `DELETE /content-capture/readers/{user}` | `content_capture:manage` | Revoke a grant |
| `GET /content-captures?request_id=&team=&limit=` | `content_structure:read` | Metadata of the visible records, newest first, 1 to 200 (default 50), and `levels`: for each record ID, what a reveal would show this session (`received`, `sent`, `text` or `structure`) |
| `POST /content-captures/{id}/reveal` | a content permission beyond structure, or a grant | The content the session's permissions cover, audited; 403 with structure alone |
| `POST /content-captures/{id}/media/{media_id}` | `content_media:read` | One attachment, audited ([captured images and audio](#captured-images-and-audio-content_capture_media)) |
| `GET /content-access` | any console session | The ladder, and what this session reads per team |
| `DELETE /content-captures/{id}` | `content_capture:manage` | Delete one record |
| `POST /content-captures/delete` | `content_capture:manage` | `{"team": "...", "request_id": "...", "before": "RFC 3339"}`; `team` required |

A reveal answers, with `Cache-Control: no-store`:

```json
{
  "capture": {"id": "cc_5f0c...", "request_id": "req-42", "team_id": "support", "operation": "chat", "status": 200, "captured": "both", "stream": false, "request_truncated": false, "response_truncated": false, "output_blocked": false, "occurred_at": "2026-11-08T13:37:30Z", "expires_at": "2026-12-08T13:37:32Z"},
  "request": {"content_type": "application/json", "format": "body", "encoding": "utf8", "body": "{\"model\":\"chat-default\",\"messages\":[...]}", "truncated": false},
  "response": {"content_type": "application/json", "format": "body", "encoding": "utf8", "body": "{\"id\":\"chatcmpl-...\",\"choices\":[...]}", "truncated": false}
}
```

A side the policy did not capture is absent. `encoding` is `base64` when the bytes are not valid UTF-8.

### A reveal with the sent view

With `content_capture_evaluation`, `request` is the received view and a third member, `request_sent`, is the sent view.

- It has the same fields plus `dialect`: `chat`, `messages`, `responses` or `generate_content`. That is the API shape of the body, which is `chat` when the gateway translated the request before the guardrails ran.
- For a native generateContent request in a record that keeps both views it is `same_as_received: true` with an empty `body`.

```json
{
  "capture": {"id": "cc_5f0c...", "request_view": "both", "purposes": ["audit", "evaluation"], "sent_bytes": 118, "sent_truncated": false},
  "request": {"format": "body", "encoding": "utf8", "body": "{\"messages\":[{\"role\":\"user\",\"content\":\"Reply to ana@example.com\"}]}", "truncated": false},
  "request_sent": {"format": "body", "encoding": "utf8", "dialect": "chat", "body": "{\"messages\":[{\"role\":\"user\",\"content\":\"Reply to [EMAIL]\"}]}", "truncated": false},
  "response": {"format": "body", "encoding": "utf8", "body": "{\"choices\":[...]}", "truncated": false}
}
```

### What each reader gets from a reveal

What a reveal answers depends on the reader. `level` names it and `withheld` lists what the record holds that this reader was not shown:

| `level` | Reader holds | Members |
| --- | --- | --- |
| `received` | `content_received:read` (and the rest) | `request`, `request_sent`, `response`, `reasoning`, `media` |
| `sent` | sent view, reasoning and media | `request_sent` (with its body, also when it is the same as the received one), `response`, `reasoning`, `media`; `withheld: ["received"]` |
| `text` | the sent view, with one or none of reasoning and media | `input` (the conversation as a list of messages, with `{"type": "withheld", "kind": "media"}` or `"reasoning"` in place of the parts not shown), `output` (the answer's text), `output_truncated`, plus `reasoning` or `media` for the one permission held |

```json
{
  "capture": {"id": "cc_5f0c...", "request_view": "both", "media_count": 1, "reasoning_bytes": 212},
  "level": "text",
  "withheld": ["received", "reasoning", "media"],
  "input": [{"role": "user", "content": [{"type": "text", "text": "What is in this picture, [EMAIL]?"}, {"type": "withheld", "kind": "media"}]}],
  "output": "A red square.",
  "output_truncated": false
}
```

`reasoning` has the fields of a side (`format: text`). Each entry of `media` is a reference:

```json
{"id": "cm_...", "source": "request", "kind": "image", "content_type": "image/png", "bytes": 48213, "sha256": "...", "stored": true}
```

## Audit

Every action is a row of the control audit (the **Admin audit** tab and `GET /api/v1/admin/audit`), never with content:

| Action | Target | Actor |
| --- | --- | --- |
| `content_capture.read` | `capture:<id> request:<request_id> team:<team> view:<what was shown>`, for example `view:received+sent+reasoning+media` for an administrator, `view:sent+reasoning+media` for a team administrator and `view:sent` for a reader of text; the same through a reveal and through an evaluation screen | The reader |
| `content_capture.media.read` | `capture:<id> media:<media_id> request:<request_id> team:<team> view:media` | The reader |
| `agent_run_task.read` | `run:<run_id> team:<team> view:sent`: the task text of an [agent run](/docs/features/agent-recognition/#task-capture), one row per run shown | The reader |
| `content_capture.route_tuning` | `teams:<all or the team IDs> alias:<router alias> view:<received+sent or sent>`: one row per [tuning](/docs/features/auto-routing/#tune-from-logged-prompts) suggest or replay run, with the widest copy the reader may be handed; the number of records read is in `version`. Each record whose text a suggestion shows (a prompt as an example, a word as a keyword) also gets a `content_capture.read` row ending in `via:route_tuning` | The reader |
| `evaluation.reasoning.read` | `team:<team> view:sent`; the number of results whose judge explanation was shown is in `version` | The reader |
| `content_capture.policy.fold` | `<team> <outcome>` (the fold of an evaluation capture policy) | `upgrade` |
| `content_capture.reader.grant` / `.revoke` | The user ID | The administrator |
| `content_capture.policy.set` / `.delete` | The team | The administrator |
| `content_capture.delete` | `capture:<id>`, or `team:<team>` with the request and time filters; the count is in `version` | The administrator |
| `content_capture.purge` | `expired`; the count is in `version` | `retention` |

The read is written in the same transaction that reads the record and is committed before anything is decrypted: no content leaves without its audit row. A read that then fails to decrypt is still recorded.

## Retention and deletion

### Expiry and the purge

- A record expires `retention_days` after it is written. From then on it is invisible to every read.
- A purge, at startup and then every minute on every replica, deletes expired records in batches of 1,000 (up to 200,000 per minute).
- The purge runs whether the flag is on or off, and also during the emergency stop.

### Deletion by hand

- Deletion by hand works with the flag off too, so turning capture off never prevents erasing what was stored.
- Shortening a policy's retention does not shorten records already written; delete them by team and time if needed.
- Deleting a team does not delete its records; they expire with their retention, or delete them by team.
- Backups of the database keep records until those backups expire. Destroying the content key makes every copy unreadable.

### The task text of an agent run

The task text of an [agent run](/docs/features/agent-recognition/#task-capture) expires with the `retention_days` of the policy that allowed it and is removed within a minute of that. Deletions reach it as follows:

| Deletion | Removes the task text? |
| --- | --- |
| A team's captures (`POST /api/v1/admin/content-captures/delete` with the team, also with `before`) | Yes, for that team's runs; those that began before `before` when it is sent |
| A deletion narrowed to one request, or of one capture | No |
| An [end-user deletion](/docs/features/data-governance/#end-user-deletion) | Yes, for the runs whose first request it erases |

The run and the keyed hash of its task stay.

## Limits and risks

### Privacy and access

- **Personal data.** This is the only place where the gateway keeps prompts and answers on purpose. Update your records of processing and inform your users as your law requires.
- **Where the capture appears.** It never appears in the request log, logs, traces, [request events](/docs/features/request-events/) or exports; only the reveal endpoint returns it.
- **Everyone with the database and the key** can decrypt. Keep the key out of the database host and its backups.
- **A shared token reads without a name.** Its reads are audited as `bootstrap_admin`. Turn `admin.token_login` off, or keep the shared token for recovery only, when every read must name a person.

### Runtime cost

- **Write latency.** The record is written after the client has the complete answer, on the request's own goroutine, bounded to 3 seconds. A failure is logged (`content_capture_failed`, without content) and the request is not affected. A failed write loses that record.
- **Memory.** A captured request holds up to `max_bytes` per side; before its key is known, up to 1 MiB of request body.
- **Key wrap volume.** Each record seals a data key under the content key with a random 96-bit nonce. Rotate the content key well before 4 billion records (at 100 records per second, about a year).
- **Consistency across replicas.** A policy change reaches other replicas within 30 seconds.

### What a policy covers

- **Model filter.** `models` compares the name the client sent; a [model alias](/docs/features/model-aliases/) of a listed model is not covered unless listed too.
- **The sent view is the request after the gateway's input stage**, not the exact bytes on the provider's wire.
  - It includes a mandatory [system prompt](/docs/features/enforced-system-prompt/), which is added before the guardrails.
  - A [context overflow](/docs/features/prompt-compression/#when-the-prompt-exceeds-the-window-context-overflow) summary and the translation to the provider's own protocol happen after it and are not part of it.
- **Two views are two copies.** A record that keeps `both` views holds two copies of the request: keep only `sent` when an audit of the masked request is enough.

### Evaluation

- **Evaluation needs text or tool calls.** An answer of tool calls only (not streamed) is judged as one `tool call: name(arguments)` line per call; the tools the request offered are `{{tools}}` ([evaluators](/docs/features/evaluators/#variables)).
  - A streamed answer with no text, or an output a guardrail blocked, is not judged.
  - Reasoning is read only for an evaluator with `include_reasoning`.
- **Rules are queued on captured requests only.** A request the policy's sampling left out, or of a team with no capture policy, is neither judged nor reported as skipped.
  - In **Evals → Live**, the rule form warns when the chosen team is not captured for evaluation, or when the team's capture policy keeps fewer models than the rule reads.

### Media and reasoning

- **Only inline images and audio are stored.** Images by URL are not fetched, and other file types stay in the body.
- **Large and streamed answers.** Media of streamed answers, and of buffered answers larger than `max_bytes` plus 8 MiB, is not captured.
- **Native generateContent.** A native generateContent request keeps its media inline in the received view as well (within `max_bytes`), because no input stage rewrites it.
- **Memory for media.** While a team's media is captured, a request holds its decoded attachments in memory until the record is written (at most `max_items` × `max_item_bytes`), and a buffered answer up to `max_bytes` plus 8 MiB.
- **The media bound of a team is checked when a record is written.** Records that expire free their room at the next purge, within a minute.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `PUT /api/v1/admin/content-capture/policies/{team}` | Stores a team's console capture policy, replacing its YAML entry |
| `DELETE /api/v1/admin/content-capture/policies/{team}` | Removes the console policy, so the YAML entry applies again |
| `PUT /api/v1/admin/content-capture/readers/{user}` | Grants `content:read` to a console user, for every team or for up to 200 listed teams |
| `DELETE /api/v1/admin/content-capture/readers/{user}` | Revokes that grant at once |
| `GET /api/v1/admin/content-captures` | Lists the metadata of the captures the caller may see, never their content |
| `POST /api/v1/admin/content-captures/{id}/reveal` | Decrypts what the reader's permissions cover of one capture, and audits the read |
| `POST /api/v1/admin/content-captures/{id}/media/{media}` | Answers one captured image or audio to a reader with `content_media:read`, and audits the read |
| `GET /api/v1/admin/content-access` | The content ladder, and what the session reads per team |
| `DELETE /api/v1/admin/content-captures/{id}` | Deletes one capture and audits the deletion; it works with the flag off |

## See also

- [Agent runs](/docs/features/agent-recognition/): the typed task of a coding-agent run as captured content
- [Data inventory](/docs/security/data-inventory/)
- [Cryptography](/docs/security/cryptography/)
- [Access control](/docs/features/access-control/)
- [Guardrails](/docs/features/guardrails/)
