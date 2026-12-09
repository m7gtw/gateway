---
title: "Prompt registry"
description: "Keep your product's prompts in one place, with versions, explicit publishing and history. Flag: prompt_registry."
---

Keep your product's prompts in one place, with versions, explicit publishing and history. Flag: `prompt_registry`.

- **What a prompt is.** Messages with variables (`{{input}}`), an owner (the team) and immutable revisions.
- **What is used.** Only the published revision is used in [eval experiments](/docs/features/evals/) (any stored revision with `prompt_tracking`) and in the preview.
- **What it stores.** Text that you configure. The registry does **not** capture prompts from inference traffic; with [prompt revision on traffic](#prompt-revision-on-traffic) a request records which prompt and revision it was built from (identifiers, never the text).
- **What it never does.** Registry creation alone never injects content. Optional [enforced system prompts](/docs/features/enforced-system-prompt/) explicitly bind a static published system-only revision to a Chat alias.

## Feature flags

Each flag has its own block further down the page; the name links to it.

| Flag | What it enables |
| --- | --- |
| [`prompt_registry`](#prompt_registry-flag) | Inventory and reading; requires `ui` and PostgreSQL |
| [`prompt_management`](#prompt_management-flag) | Save, publish, revert and delete |
| [`prompt_render`](#prompt_render-flag) | Administrative preview of the published revision, without calling a provider |
| [`prompt_json_schema`](#prompt_json_schema-flag) | Default off; typed `json_schema_v1` creation, publication, reads and local rendering; requires `prompt_registry` |
| [`prompt_api`](#prompt_api-flag) | Default off; bearer-key read of the owning team's current publication; requires `prompt_registry` |
| [`prompt_api_render`](#prompt_api_render-flag) | Default off; bearer-key local render; requires `prompt_api` |
| [`prompt_scoped_read`](#prompt_scoped_read-flag) | Reading by members of the owning team |
| [`prompt_scoped_write`](/docs/features/prompt-delegation/#prompt_scoped_write-flag) | Default-off explicit team-delegated draft/destructive actions; never implicitly publishes |
| [`prompt_scoped_publish`](/docs/features/prompt-delegation/#prompt_scoped_publish-flag) | Default-off additional publication boundary, requiring scoped write |
| [`prompt_delegation_management`](/docs/features/prompt-delegation/#prompt_delegation_management-flag) | Default-off admin policy staging, version/base CAS, adoption and revert |
| [`prompt_entitlements`](#prompt_entitlements-flag) | Also requires the `prompt_scoped_read` right in the team's [plan](/docs/features/entitlements/) |
| [`prompt_tracking`](#prompt_tracking-flag) | Default off (tenant action, plan right `prompt_tracking`); the [prompt revision on traffic](#prompt-revision-on-traffic): render tokens, the prompt headers, traffic per revision, the query fields and the prompt variables of evaluators; requires `prompt_registry` |
| [`prompt_events`](#prompt_events-flag) | Default off (operator control); the [prompt events](#prompt-events) on alert channels and alert rules; requires `prompt_registry` |
| [`prompt_labels`](#prompt_labels-flag) | Default off (tenant action, plan right `prompt_labels`); [labels and Deploy to](#labels-and-deploy-to): labels such as `production` pointing at one revision each, read and rendered by label, recorded on traffic; requires `prompt_registry` and `prompt_management` |
| [`prompt_improve`](#prompt_improve-flag) | Default off (tenant action, plan right `prompt_improve`); [Improve](#improve): a suggestion for a draft through the chat alias the team chose, accepted into a new draft; requires `prompt_registry` and `prompt_management` |

The shipped profile turns on the registry, management and the preview:

```yaml
features:
  ui: true
  prompt_registry: true
  prompt_management: true
  prompt_render: true
```

### `prompt_registry` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the inventory and reading of versioned prompts: the console's **Prompt registry** and the read routes of `/api/v1/admin/prompts` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Global administrators read prompts, revisions and history. The registry stores the text you configure, never prompts from inference traffic, and never injects content by itself |
| When off | Every prompt route answers `404 feature_disabled`. The `prompts` YAML is still validated |
| Requires | `ui` and PostgreSQL |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_registry` when `feature_management` is on |

### `prompt_management` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the writes: save, publish, revert and delete |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A global administrator saves drafts, publishes a revision, reverts and deletes; the audit records the action, actor, request ID and version, never the text |
| When off | The write routes answer `404 feature_disabled`; reading keeps working |
| Requires | `prompt_registry` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_management` when `feature_management` is on |

### `prompt_render` flag

| Field | Value |
| --- | --- |
| What it does | Turns on the administrative [preview](#preview) of the published revision, without calling a provider |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A global administrator with `prompts:render` renders the published revision with typed values. Values and result are not stored. Up to four simultaneous previews per process |
| When off | `POST /api/v1/admin/prompts/{id}/render` answers `404 feature_disabled` |
| Requires | `prompt_registry` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_render` when `feature_management` is on |

### `prompt_scoped_read` flag

| Field | Value |
| --- | --- |
| What it does | Lets members of the owning team read their team's prompts |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | `user`, `team_viewer` and `team_admin` read the prompts of active teams they belong to. It grants no render and no write |
| When off | Prompt routes answer a session that is not a global administrator with `404 feature_disabled`; global administrators are not affected |
| Requires | `prompt_registry`, `team_scoped_console` and `console_users` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_scoped_read` when `feature_management` is on |

```yaml
features:
  prompt_registry: true
  team_scoped_console: true
  console_users: true
  prompt_scoped_read: true
```

### `prompt_entitlements` flag

| Field | Value |
| --- | --- |
| What it does | Adds a plan ceiling on scoped reads: the team's [plan](/docs/features/entitlements/) must also include the `prompt_scoped_read` right |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A team member reads a prompt only when the plan grants the right. The flag does not grant access by itself |
| When off | Scoped reads are not checked against the plan, unless `feature_plan_entitlements` is on |
| Requires | `plan_entitlements` and `prompt_scoped_read` |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_entitlements` when `feature_management` is on |

```yaml
features:
  plan_entitlements: true
  prompt_scoped_read: true
  prompt_entitlements: true
```

## How to declare one

```yaml
prompts:
  - id: support-response
    team: existing-team-id     # the ID of the owning team
    name: Support response
    description: Reviewed support text
    schema_profile: flat_strings_v1
    messages:
      - role: system
        content: Answer clearly.
      - role: user
        content: "Help with {{input}}"
    variables:
      input:
        required: true
        min_length: 1
        max_length: 8192
```

| Key | Default | What it does |
| --- | --- | --- |
| `prompts[].id` | required | Identifier used in the API and the console, unique within the YAML; a prompt ID is its team's own ([prompt IDs and teams](#prompt-ids-and-teams)) |
| `prompts[].team` | required | ID of the owning team |
| `prompts[].name` | required | Display name, up to 128 characters of text |
| `prompts[].description` | empty | Up to 2048 characters, shown in the registry |
| `prompts[].disabled` | `false` | Keeps the prompt and its history but refuses renders and reads of its publication |
| `prompts[].schema_profile` | required | `flat_strings_v1` (string variables, below) or `json_schema_v1` (typed variables) |
| `prompts[].messages[].role` | required | `system`, `user` or `assistant` |
| `prompts[].messages[].content` | required | The message text; `{{name}}` inserts a variable |
| `prompts[].variables.<name>.required` | `false` | The render fails when the variable is missing |
| `prompts[].variables.<name>.min_length` | `0` | Fewest Unicode characters the value may have |
| `prompts[].variables.<name>.max_length` | required | Most Unicode characters the value may have, up to 8,192 |
| `prompts[].variables.<name>.enum` | none | The only values the variable accepts |
| `prompts[].variable_roles.<name>` | none | `query` (the user's question) or `context` (the retrieved text), for the evaluators that read `{{prompt.query}}` and `{{prompt.context}}`; names a declared variable (also of `json_schema_v1`); omitted when empty, so a prompt without it keeps its content hash |

Prompts are also created and edited in the console (**Prompt registry**) and in the API (`/api/v1/admin/prompts`). The YAML is validated even when the flags are off.

## Flat string variables

- `{{name}}` inserts the value once. `\{{` in the text produces a literal `{{`.
- An inserted value is never reinterpreted: `{{other}}` inside a value stays as text.
- Variables that are declared but not used, or used but not declared, are refused.
- In `flat_strings_v1`, values are strings. `required`, `min_length`, `max_length` (up to 8,192 Unicode characters) and `enum` are validated. A missing optional variable becomes an empty string.

| Limit | Value |
| --- | --- |
| Messages per prompt | 1 to 32 (`system`, `user`, `assistant`, text only) |
| Variables | up to 64 |
| Template text | 64 KiB |
| Rendered text | 128 KiB decoded, with encoded message JSON also capped at256KiB |
| Prompts | up to 1,000 IDs, counting deleted ones |
| Revisions per prompt | up to 100 |

`flat_strings_v1` is a simple profile, not full JSON Schema.

## Typed JSON variables

Choose `schema_profile: json_schema_v1` explicitly and enable `features.prompt_json_schema: true` (default `false`, requiring `prompt_registry`). The console keeps the existing flat-string preset as its first choice.

The new profile accepts structured values with a closed, bounded subset of JSON Schema2020-12. It validates locally; there is no schema fetching, provider call or executable template language.

### `prompt_json_schema` flag

| Field | Value |
| --- | --- |
| What it does | Turns on typed `json_schema_v1` prompts: creation, publication, reads and local rendering |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A prompt may declare an `input_schema` and receive structured values, validated locally against the hard limits below. The flag does not grant permission |
| When off | Typed creation, save, publication and render, and scoped or bearer typed content, are refused (a typed save answers `404 feature_disabled`). Stored definitions, history and global administrative inspection are kept; delete and revert stay available. Flat-string publications continue to work |
| Requires | `prompt_registry`. With feature plans, typed scoped or bearer access also needs the `prompt_json_schema` right of the team and applicable organization |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_json_schema` when `feature_management` is on |

### A typed prompt in YAML

```yaml
features:
  ui: true
  prompt_registry: true
  prompt_management: true
  prompt_render: true
  prompt_json_schema: true
prompts:
  - id: reviewed-order
    team: existing-team-id
    name: Reviewed order
    schema_profile: json_schema_v1
    messages:
      - role: user
        content: "Customer {{customer}}, orders {{orders}}, approved {{approved}}"
    input_schema:
      type: object
      additionalProperties: false
      properties:
        customer: {type: string, minLength: 1, maxLength: 128}
        orders:
          type: array
          maxItems: 10
          items: {type: integer, minimum: 0, maximum: 1000000}
        approved: {type: boolean}
      required: [customer, orders]
```

Rules for a typed definition:

- Use the owning active team's real ID.
- Omit `variables` (or supply an empty object); `input_schema` is required.
- Root `type: object`, explicit `properties` and `additionalProperties: false` are required.
- Every top-level declared property must occur as a placeholder, and every placeholder needs a declaration.
- There is no nested placeholder traversal.

### How typed values are rendered

The schema editor accepts JSON, while YAML uses a natural mapping. Preview accepts the original JSON object, for example `{"customer":"Ana","orders":[1,2],"approved":true}`.

| Value | What is inserted |
| --- | --- |
| A string | The raw text |
| Any other value | Deterministic compact JSON |
| A missing optional value | Empty text |
| A declared nullable value | Literal `null` |

An inserted `{{other}}` is never rendered again. The preview and bearer APIs always use the **published revision's** profile, even when a newer draft has a different profile.

### Supported schema keywords and defaults

| Keyword | Contract |
| --- | --- |
| `$schema` | Optional at root only, exactly `https://json-schema.org/draft/2020-12/schema` |
| `type` | Required: `string`, `integer`, `number`, `boolean`, `null`, `object` or `array`; nested nodes may use one non-null type plus `null` |
| `properties` | Explicit closed object fields; root names match `[A-Za-z_][A-Za-z0-9_]{0,63}` |
| `additionalProperties` | Required `false` for objects; extra fields are refused |
| `required` | Optional; absent means no required fields; only declared names, without duplicates |
| `items` | Required single schema for arrays; no tuples |
| `minItems`, `maxItems` | Optional array constraints, from0 through64; omitted constraints retain the hard64-item ceiling |
| `minLength`, `maxLength` | Optional string constraints, from0 through8192 Unicode points; omitted constraints retain the hard8192 ceiling |
| `minimum`, `maximum` | Optional inclusive numeric bounds inside the safe numeric domain below |
| `enum` | Optional1–100 individually bounded values; a runtime value must satisfy both enum membership and all other declared constraints |

Only those keywords are supported, and each must apply to its declared type. Unknown and unsupported keywords are refused rather than ignored. Schema numbers and incoming JSON numeric lexemes are checked before conversion.

Not supported:

- references (`$ref`, `$defs`, IDs or anchors) and combinators;
- default injection, patterns, formats and content keywords;
- coercion;
- YAML aliases/merges, and schema network/file loading.

### Hard limits

| Hard limit | Value |
| --- | --- |
| Schema JSON | 64KiB |
| Semantic schema depth / schema nodes | 5 /512; counts schema nodes rather than JSON metadata members |
| Total declared properties / root properties | 128 /64 |
| Input value depth / total nodes | 5 /4096 |
| Items per input array | 64; schema enum metadata independently permits100 |
| String value length | 8192 Unicode points |
| Render request body | 256KiB |
| Template / decoded rendered text / encoded messages | 64KiB /128KiB /256KiB, unchanged |

Schema constraints can narrow the hard bounds, never enlarge them.

### Numbers and refused values

- Numbers must be finite, inside ±9007199254740991, and preserve their mathematical decimal value through an ordinary binary64 JSON round trip. `0.1` is accepted; an overprecise decimal that rounds to another decimal is refused.
- A raw number has at most64 characters and exponent magnitude308.
- Use strings for larger identifiers or arbitrary-precision financial values.
- The editor preserves the raw schema/preview JSON when sending it; it never silently rounds an invalid value into an accepted one.
- Duplicate JSON members, invalid Unicode, wrong case and undeclared null values are refused.

### Publication, flags and plans

Typed prompts follow the same owner, scopes, CAS/version, fingerprint, publication and audit rules as flat ones.

- **Plans.** With feature plans enabled, typed scoped/bearer access additionally requires the team's and applicable organization's `prompt_json_schema` right. The flag does not grant permission.
- **Turning the flag off** preserves stored definitions/history and global administrative inspection for recovery; typed creation/save/publication/render and scoped/bearer typed content are refused. Delete/revert recovery remains available.
- **Flat-string publications** continue to work, including when their latest draft is typed.

Turning the flag on does not change the fingerprints or wire shapes of flat prompts.

Evals share the same published-profile dispatcher; string-valued eval inputs must satisfy the schema, with no implicit text-to-object conversion.

## Versions and publishing

- A **revision** is the immutable content (1 to 100). Saving creates a new revision, as a draft.
- **Publishing** chooses the revision in use. The previous publication stays in effect until you publish another one.
- The **version** is the edit control: every write carries the `version` and the YAML base fingerprint that were read, and a concurrent change gets `409`.
- **Did the YAML change?** A publication based on the old definition stops being valid until you review and publish again; nothing is republished on its own.
- **Reverting** a prompt from the YAML creates a draft from the current YAML and withdraws the publication. **Deleting** a console prompt keeps its owner and history.

## Prompt IDs and teams

A prompt is identified by its owner team and its ID. Two teams, in the same organization or in different ones, may each hold a prompt with the same ID: each is a separate prompt with its own revisions, publication, labels and history, and neither team sees the other's. Creating an ID another team already uses answers exactly like creating an ID nobody uses.

- **The `team` parameter.** Every admin route of one prompt (`/api/v1/admin/prompts/{id}` and its `versions`, `metrics`, `publish`, `render`, `labels` and `improve` sub-routes) accepts an optional `?team=<team ID>` naming the owner team. Without it, the ID names the only prompt of that ID the session may see, stored or declared in the YAML. When several teams hold one, the route answers `409 prompt_ambiguous`: repeat the call with `team`. A team reader or writer resolves among its own teams only, so the answer never reveals another team's prompt.
- **Saving.** A save (`PUT /api/v1/admin/prompts/{id}`) takes the team from the prompt in the body; a `team` parameter, when given, must name the same team (`400` otherwise).
- **The published prompt API** (`/v1/prompts/{id}`) always reads the prompt of the key's team and takes no `team` parameter.
- **YAML.** IDs stay unique within the YAML file. A YAML definition is the base of its own team's prompt only: another team's prompt with the same ID is a console prompt that the definition neither changes nor hides.
- **Enforced system prompts** (`models[].system_prompt`) name the prompt's `owner_team`, and protect that team's prompt only.
- **The console** lists each team's prompt on its own row and names the team in every read and write of one prompt, so a global administrator opens, edits, publishes and labels each of two prompts that share an ID. A link to a prompt (`#/prompts?id=…&team=…`, from a trace or an experiment) carries its team; a link without one opens the only prompt with that ID.

## Preview

The preview renders the published revision with the values you type, without calling a provider. **The values and the result are not stored** in the database, logs, audit or the browser: leaving the screen discards everything.

## Who can do what

| Action | Who |
| --- | --- |
| Read, save, publish, revert, delete | Global admin |
| Preview (`prompts:render`) | Global admin |
| Read their own team's prompts | `user`, `team_viewer` and `team_admin`, with `prompt_scoped_read` |
| Author an owned draft | Existing `user`/`team_admin` with explicit `prompts:write` delegation and all current ceilings |
| Publish an existing owned revision | Explicit `prompts:publish` delegation and publication switch/plan/license; separate from authoring |
| Scoped revert/delete | Explicit `prompts:delete`; publication withdrawal also requires publish authority |
| See prompt content | Global viewer and operator **cannot** |

- Team readers see only prompts of active teams they belong to; any mismatch between the YAML and the stored state hides the prompt from them, for safety. The history they see shows neither the administrative actor nor the request ID.
- Administrative writes and previews require a session, same origin and CSRF. The separate read/render API below uses a scoped gateway key, not a console session. A matching permission name does not grant either credential access to the other interface.
- The audit records the action, actor, request ID and version, **never** the text, the variables or the result.
- Prompts have a comment thread, like eval items.

### Delegated prompt management

See [delegated prompt management](/docs/features/prompt-delegation/) for the complete policy fields, defaults, UI/API, live revocation and operator-pin protection.

- This profile requires identical boot model/system-prompt YAML across replicas sharing control; pause delegated mutations during model-base rollout.
- The shared version fence protects managed model changes, not heterogeneous boot catalogs.
- Global admin and local/bearer rendering keep their existing contracts.

## Limits

- Templates are not a vault: do not put credentials in them.
- Bearer-key access is limited to the active key team and the currently published revision through the API below. No draft/history selector, sync with an external registry, per-prompt ACL or A/B testing.
- Up to four simultaneous previews per process.

## Published prompt API and Python client

Use a server-side gateway key to fetch or render a publication. This does not call a provider, inject prompts into inference automatically or grant access to console administration.

Set it up in this order:

1. Create, edit and publish the template through the existing YAML plus console/API management workflow.
2. Turn on the flags. In the console, **Settings & sources** manages the catalog flags.
3. Give a key the scope: **Virtual keys → Custom routes** selects `prompts:read` and/or `prompts:render`.
4. Call the API. **API access** in the console includes complete bearer-key curl examples.

:::caution[Use a gateway key, not a console token]
Do not copy an administrator console token into an application.
:::

```yaml
features:
  ui: true
  prompt_registry: true
  prompt_management: true
  prompt_api: true          # default false: GET /v1/prompts/{id}
  prompt_api_render: true   # default false: POST /v1/prompts/{id}/render
```

### `prompt_api` flag

| Field | Value |
| --- | --- |
| What it does | Lets an authenticated key of the owning team read the current publication with `GET /v1/prompts/{id}` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The read returns the template messages, variable definitions, schema profile, revision and content hash. No provider is called. Answers are `private, no-store`; telemetry holds metadata and IDs, never template text |
| When off | `GET /v1/prompts/{id}` and the render answer `404 feature_disabled` |
| Requires | `prompt_registry`; the key scope `prompts:read` (a flag never grants the key scope); with feature-plan entitlements, the `prompt_registry` and `prompt_api` rights of the team and organization |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_api` when `feature_management` is on |

### `prompt_api_render` flag

| Field | Value |
| --- | --- |
| What it does | Lets an authenticated key of the owning team render the publication with `POST /v1/prompts/{id}/render` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The render returns the rendered messages with the exact revision and content hash, built locally. No provider is called; variables and rendered content never reach telemetry |
| When off | `POST /v1/prompts/{id}/render` answers `404 feature_disabled`; the read keeps working |
| Requires | `prompt_api`; the key scope `prompts:render`; with feature-plan entitlements, the `prompt_api_render` right as well |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_api_render` when `feature_management` is on |

### What a key may read

- A key's team must be active and own the prompt; the request cannot select another team.
- The registry must be enabled, the template enabled and published, and its current YAML fingerprint must still match the selected publication.
- With feature-plan entitlements enabled, team and organization ceilings must grant `prompt_registry`, `prompt_api` and, for rendering, `prompt_api_render`.
- A flag never grants the key scope.
- The existing `prompt_scoped_read` membership right concerns console readers; it does not replace bearer-key authorization.

### Requests and scopes

| Request | Required key scope | Result |
| --- | --- | --- |
| `GET /v1/prompts/{id}` | `prompts:read` | Current template messages, variable definitions, schema profile, immutable revision and content hash |
| `GET /v1/prompts/{id}?revision=3` | `prompts:read` | Same result, only if revision3 is currently published |
| `GET /v1/prompts/{id}?label=production` | `prompts:read` | With `prompt_labels`: the revision that [label](#labels-and-deploy-to) points at, published or not; the answer adds `label` |
| `POST /v1/prompts/{id}/render` | `prompts:render` | Rendered messages with exact revision and content hash |

The optional `revision` is a **current-publication assertion**, not a historical version selector (a [label](#labels-and-deploy-to) is the way to pin another revision). A mismatched assertion returns409 after ownership checks. The API never substitutes a draft, an older revision or another prompt.

The response carries:

- `id`, `revision`, `content_hash` and `messages`;
- on GET, also `schema_profile` and either `variables` for `flat_strings_v1` (an empty object for a constant prompt), or `input_schema` for `json_schema_v1`; typed responses omit `variables`.

Administrative actor, team inventory and revision history are omitted.

### Render with curl

```sh
BASE_URL='http://localhost:8080'
: "${GATEWAY_API_KEY:?Set a gateway key with prompts:render for the owning team}"
curl --fail-with-body -sS -X POST "$BASE_URL/v1/prompts/support-response/render" \
  -H "Authorization: Bearer $GATEWAY_API_KEY" \
  -H 'Content-Type: application/json' \
  --data-raw '{"revision":3,"variables":{"input":"Where is my order?"}}'
```

Replace the example ID, revision and variable names with your reviewed publication.

### Status codes

| Status | When |
| --- | --- |
| 400 | Malformed input; nonstring flat variables |
| 401 | Invalid credentials |
| 403 | Missing scope or denied plan |
| 404 | Missing/foreign/unpublished/disabled prompts and inactive owners |
| 409 | Current-publication conflict |
| 413 | Excessive request size |
| 422 | Invalid variables/output; typed schema/value violations |
| 503 | Storage/capacity failure |

- A configured request deadline remains a gateway timeout.
- Duplicate or unknown JSON fields and malformed/repeated revision query values are refused.
- All outcomes use `private, no-store`; telemetry contains metadata/IDs, never template text, variables or rendered content.

### Installing the Python client

The versioned source package is `clients/python`, named `m7gtw-prompts`, version `0.1.0.dev0`, Python3.11 or later. It has **no runtime dependencies**.

- Setuptools80.9.0 is a pinned build tool in a separate build environment; it is not part of the gateway or the installed client runtime.

Build a local wheel and install it into your application's environment:

```sh
python3 -m venv /tmp/gateway-prompts-build
/tmp/gateway-prompts-build/bin/python -m pip install setuptools==80.9.0
/tmp/gateway-prompts-build/bin/python -m pip wheel --no-deps --no-build-isolation \
  clients/python --wheel-dir dist/sdk
# In your application's virtual environment:
python -m pip install --no-index --no-deps \
  dist/sdk/m7gtw_prompts-0.1.0.dev0-py3-none-any.whl
```

This package is distributed as a local wheel; no PyPI publication is implied. Application credentials belong in the application's secret mechanism and are passed explicitly:

```python
import os
from m7gtw_prompts import PromptClient

prompts = PromptClient(
    base_url="https://gateway.example.com",
    api_key=os.environ["GATEWAY_API_KEY"],
)
published = prompts.get("support-response")
rendered = prompts.render(
    "support-response",
    {"input": "Where is my order?"},
    revision=published.revision,
)
messages = rendered.as_messages()  # Fresh dictionaries for your application.
# Explicitly pass messages to your chosen inference client if needed.
```

The base URL is the gateway root, not `/v1`.

#### Python client options

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `timeout` | `10.0` seconds | Finite, greater than zero, at most300 seconds | The request timeout |
| `max_response_bytes` | `1048576` bytes | 1 through16777216 bytes | The response ceiling. The1MiB default is a conservative wire ceiling |
| `allow_insecure_http` | `False` | `True` or `False` | HTTPS is required except for loopback development; other HTTP origins require this explicit opt-in |
| `request_id`, `traceparent` (per call) | none | | Each call can supply them for the same end-to-end journey |

Both constructor controls (`timeout` and `max_response_bytes`) are validated by the client.

The gateway separately enforces128KiB decoded rendered text and256KiB encoded message JSON; HTML escaping can reach the encoded ceiling before the text ceiling.

#### What the Python client refuses and validates

- It refuses redirects and URL user info/query/fragment, ignores ambient proxy/credential settings, and performs no automatic retry or caching.
- It validates the response's prompt ID, revision/hash and typed messages.
- `PromptError`, `PromptProtocolError` and `PromptTransportError` carry safe diagnostics rather than response content or credentials.
- Do not put provider keys in this client, and do not persist gateway keys in a browser.

#### What the Python client supports

- The exercised runtime is Python3.14.7 on macOS/ARM64; the package declares Python3.11 or later, without claiming every minor version or OS was certified.
- The synchronous client supports `flat_strings_v1` through `get`/`render`, and `json_schema_v1` through `get`/the explicit `render_json` method.
- Typed GET returns a separate immutable record with `input_schema`; `render` keeps its string-only contract.
- No async client, provider execution, historical/draft selection or client-side template interpreter is advertised.
- Tests with a real gateway and PostgreSQL certify this local client boundary; deterministic loopback failures cover redirects, malformed responses and privacy without consuming provider credits.

### Typed Python rendering

```python
published = prompts.get("reviewed-order")
rendered = prompts.render_json(
    "reviewed-order",
    {"customer": "Ana", "orders": [1, 2], "approved": True},
    revision=published.revision,
)
```

- The client bounds JSON trees and interoperable numbers before transport; the gateway validates the actual published schema.
- The client does not fetch schemas remotely, coerce data, interpret templates or perform inference.
- Use `render` for the unchanged string profile and `render_json` explicitly for structured values; old client versions fail closed on the unknown typed profile.

### TypeScript and Go clients

The same published-prompt contract has two more dependency-free, server-side clients, with the Python client's checks:

- HTTPS except loopback or an explicit opt-in;
- no redirects, no ambient proxy or credential discovery, no retry or cache;
- bounded responses;
- strict response validation (exact fields, no duplicate keys, prompt ID, revision and hash, safe text);
- errors that carry only the status, a known gateway code and a safe request ID, never the response body, the key or a private URL.

Both are local source packages; nothing is published to a registry.

#### TypeScript client

| Property | Value |
| --- | --- |
| Directory | `clients/typescript` |
| Package | `m7gtw-prompts` `0.1.0-dev.0`, `"private": true`, ES module |
| Runtime | Node 22.18 or later, global `fetch`; no runtime dependencies |
| Compiler | TypeScript 5.9.3 |

Build it in the directory, or with the console's pinned compiler:

```sh
npm install && npm run build
# or: ../../web/node_modules/.bin/tsc -p tsconfig.json
```

Install the result from a local tarball in your application:

```sh
npm pack
npm install ./m7gtw-prompts-0.1.0-dev.0.tgz
```

```ts
import { PromptClient, PromptError } from "m7gtw-prompts";

const prompts = new PromptClient("https://gateway.example.com", process.env.GATEWAY_API_KEY!);
const published = await prompts.get("support-response");
const rendered = await prompts.render("support-response", { input: "Where is my order?" }, { revision: published.revision });
const messages = rendered.asMessages(); // fresh objects for your inference client
// Typed publications: prompts.renderJson("reviewed-order", { customer: "Ana", orders: [1, 2] })
```

| Option | Default | Allowed values |
| --- | --- | --- |
| `timeoutMs` | `10000` | at most `300000` |
| `maxResponseBytes` | `1048576` | 1–16777216 |
| `allowInsecureHttp` | `false` | `true` or `false` |
| `revision`, `requestId`, `traceparent` | none | per call |

- **Results** are frozen objects with `id`, `revision`, `contentHash` and `messages`; `get` adds `schemaProfile` and either `variables` (`flat_strings_v1`) or `inputSchema` (`json_schema_v1`).
- **Errors:** `PromptError` (`status`, `code`, `requestId`), `PromptProtocolError` and `PromptTransportError`, none with a `cause`.

#### Go client

| Property | Value |
| --- | --- |
| Directory | `clients/go` |
| Module and package | `github.com/m7gtw/gateway/clients/go`, package `prompts` |
| Runtime | Go 1.26 or later, standard library only |

Use it from this repository with a `replace` directive pointing at the directory:

```go
client, err := prompts.New("https://gateway.example.com", os.Getenv("GATEWAY_API_KEY"))
published, err := client.Get(ctx, "support-response", prompts.RequestOptions{})
rendered, err := client.Render(ctx, "support-response", map[string]string{"input": "Where is my order?"}, prompts.RequestOptions{Revision: published.Revision})
messages := rendered.AsMessages()
// Typed publications: client.RenderJSON(ctx, "reviewed-order", map[string]any{"customer": "Ana"}, prompts.RequestOptions{})
```

| Option | Default | Allowed values |
| --- | --- | --- |
| `prompts.WithTimeout` | 10 s | at most 300 s |
| `prompts.WithMaxResponseBytes` | 1 MiB | 1–16777216 |
| `prompts.WithInsecureHTTP()` | off | set to allow insecure HTTP |
| `RequestOptions` | none | carries `Revision`, `RequestID` and `Traceparent` |

- **Results:** `Get` returns a `*Published` with `SchemaProfile` and `Variables` or `InputSchema`; `Render` and `RenderJSON` return a `*Rendered`.
- **Errors:** `*prompts.Error` (`Status`, `Code`, `RequestID`), `prompts.ErrProtocol` and `prompts.ErrTransport`, never wrapping the cause.
- The client value prints without its key.

#### How the clients are tested

Loopback tests of each client run in every gate:

```sh
node --test clients/typescript/test/*.test.mjs
(cd clients/go && go test ./...)
```

The real-gateway certification (`scripts/verify-prompt-sdk.sh`, full and release gates) starts the built gateway with an owned PostgreSQL and runs the Python checks. It then runs the same published, typed, denial (401, 403, 404, 409, 422), escaped-boundary and request/trace correlation checks through the TypeScript and Go clients against that gateway; no provider is called.

## Prompt revision on traffic

Know which prompt revision produced each answer, and compare revisions on live traffic: volume, errors, latency, tokens, cost and the pass rate of every evaluator, side by side.

Turn it on, then make your inference requests name the revision they were built from.

```yaml
features:
  ui: true
  prompt_registry: true
  prompt_management: true
  prompt_api: true
  prompt_api_render: true
  prompt_tracking: true        # default false
prompt_tracking:
  render_token_ttl: 1h         # default 1h, from 1m to 24h
  declared_headers: true       # default true
```

The flag is read on every request (no restart); the `prompt_tracking` block is read at startup. It needs PostgreSQL. With feature plans on, the team's plan must include `prompt_tracking`.

### `prompt_tracking` flag

| Field | Value |
| --- | --- |
| What it does | Records on each request the registry prompt and revision it was built from, and shows traffic per revision |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The published-prompt render answers a render token; the request log row and the request span record `prompt_id`, `prompt_revision` and `prompt_source`, never the text, the variables or the answer. Saving a definition identical to the current draft creates no revision. The gateway builds two partial indexes on the request log |
| When off | The headers are ignored and the render answers no token. Rows written with the flag off carry no prompt fields. `{{prompt.…}}` in an evaluator is refused when saved |
| Requires | `prompt_registry`; PostgreSQL; with feature plans, the `prompt_tracking` right in the team's plan. Render tokens need the console session key (`admin.session_key_env`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_tracking` when `feature_management` is on. The `prompt_tracking` block is read at startup only |

### `prompt_tracking` block

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `prompt_tracking.render_token_ttl` | `1h` | a duration from `1m` to `24h` | How long a render token stays valid on an inference request |
| `prompt_tracking.declared_headers` | `true` | `true` or `false` | Whether `X-Gateway-Prompt-Id` and `X-Gateway-Prompt-Revision` are read and recorded as `declared` |

`GET /api/v1/admin/prompt-tracking` returns the effective block with each value's source.

### Name the revision on the request

The recommended path is the **render token**: render the published revision through the [published prompt API](#published-prompt-api-and-python-client), send its messages to the model, and send back the header the render answered.

```sh
curl -sS -D headers.txt -X POST "$BASE_URL/v1/prompts/support-response/render" \
  -H "Authorization: Bearer $GATEWAY_API_KEY" -H 'Content-Type: application/json' \
  --data-raw '{"variables":{"input":"Where is my order?"}}' > rendered.json
TOKEN=$(grep -i '^x-gateway-prompt-render:' headers.txt | cut -d' ' -f2 | tr -d '\r')
curl -sS "$BASE_URL/v1/chat/completions" \
  -H "Authorization: Bearer $GATEWAY_API_KEY" -H 'Content-Type: application/json' \
  -H "X-Gateway-Prompt-Render: $TOKEN" \
  --data-raw "{\"model\":\"chat-default\",\"messages\":$(jq -c .messages rendered.json)}"
```

| Header | On | What it does |
| --- | --- | --- |
| `X-Gateway-Prompt-Render` | render answer, inference request | The render token: signed by the gateway for the key's team, the prompt and the revision it rendered, valid for `render_token_ttl`. The request records the revision as `rendered` (observed by the gateway). The render body's fields are the same with the flag on or off |
| `X-Gateway-Prompt-Render-Expires` | render answer | When the token stops being accepted |
| `X-Gateway-Prompt-Id`, `X-Gateway-Prompt-Revision` | inference request | The client's own claim, recorded as `declared`, for prompts the client renders itself; the revision (1–100) is optional. Read while `declared_headers` is `true` |

A request without either keeps the [required system prompt](/docs/features/enforced-system-prompt/) the gateway applied, recorded as `system`. When a request names a prompt and a system prompt was also applied, the named one takes the fields and the span keeps the system prompt as `system_prompt_id` and `system_prompt_revision`.

### When the gateway cannot use what the request sent

The revision is attribution: it never makes the gateway refuse the model call. When it cannot use what the request sent:

- the request is answered as usual;
- it records no prompt revision from it (a declaration sent beside an unusable token is still recorded as `declared`);
- the answer carries `X-Gateway-Prompt-Tracking` with the reason (also logged as `prompt_tracking_ignored`).

| `X-Gateway-Prompt-Tracking` | Why |
| --- | --- |
| `expired` | The token is past `render_token_ttl`: render the prompt again |
| `invalid_signature`, `malformed` | The token is not one this gateway signed (forged, cut, or signed with a session key the gateway no longer has) |
| `other_team` | The token was issued to another team's key |
| `not_entitled` | The team's plan does not include `prompt_tracking` |
| `entitlement_unavailable` | The plan could not be read |

### Requests that are refused

Only a request that is malformed or contradicts itself is refused, before the model is called:

| Answer | When |
| --- | --- |
| `400 invalid_prompt_declaration` | An `X-Gateway-Prompt-Id` that is not a prompt ID or is repeated; an `X-Gateway-Prompt-Revision` outside 1–100; or a declaration that names another prompt or revision than the token it comes with |
| `400 invalid_prompt_render` | Two tokens |

With the flag off the headers are ignored and the render answers no token.

A declaration is never authorization: it is kept only on the rows of the key's own team, so it never reaches another team's prompt page.

### How the token is signed

The token is signed with a key derived from the console session key (`admin.session_key_env`, and its keyring with `session_key_rotation`). Every replica with the same session key accepts the tokens of the others, and a restart keeps them valid.

Without a session key no token is issued (the render answers `X-Gateway-Prompt-Tracking: no_session_key`); declared headers still work.

### Identical saves create no revision

With `prompt_tracking` on, saving a definition identical to the current draft creates no revision (the answer keeps the version): revisions stay the versions that differ, so the traffic of one text is not split across revisions. Any change, re-asserting an older text included, is a new revision.

### What is recorded

| Where | What it gets |
| --- | --- |
| The request log row | `prompt_id`, `prompt_revision` and `prompt_source` (`rendered`, `declared`, `system`) |
| The request span | The same as the attributes `prompt_id`, `prompt_revision` and `prompt_source`, on both span engines |
| The analytics store copy of the request log | The three columns |

Never the text, the variables or the answer. Rows written with the flag off carry none.

### The prompt page

**Prompt registry** → a prompt → **Traffic by revision**, for a reader who may read the prompt and has `analytics:read`:

- one card per revision for the last 24 hours, 7 or 30 days, with:
  - requests, errors and error rate, p50 and p95 latency, input and output tokens per request;
  - the known cost with the unpriced requests apart (with `usage_valuation`);
  - how many requests were rendered, declared or used it as the system prompt;
  - the pass rate (or mean score) of every evaluator over that revision's requests (with `evaluation_results` and `evals:read`);
- **View requests** opens the trace explorer over that revision's request spans (`prompt.id:<id> prompt.revision:<n> span.kind:request`); **View all linked requests** over every revision;
- **Run experiment** opens Evals with a new experiment of that revision (`prompt_revision`, published or not), the prompt's team dataset first;
- **Compare revisions** puts two revisions side by side: requests, p95 latency, tokens per request, the pass rate of each evaluator with the change, and the template diff;
- **Experiments with this prompt** lists the team's runs of it.

The list shows **requests in 7 days** for each prompt. A request span with a prompt revision shows a **Prompt** chip in the trace view that opens the prompt at that revision, saying whether it was rendered, declared or the system prompt.

Everything reads the prompt's own team, in the organization the team is in now; another organization's traffic is never counted, even when it declared the same prompt ID.

### Query and analytics

- Query fields `prompt.id`, `prompt.revision` and `prompt.source` in the request log and the spans scopes of the [query language](/docs/features/query-language/): `prompt.id:support-response prompt.revision:2`.
- Analytics dimensions `prompt_id`, `prompt_revision` and `prompt_source` in `GET /analytics/query` (also as dimensions of the judged request over evaluation results). With results stored in the analytics store, these dimensions are read from its copy of the request log, as every usage dimension of evaluation results is.

### Evaluators read the prompt's variables

An evaluator's prompt may read `{{prompt.query}}`, `{{prompt.context}}`, `{{prompt.variables.<name>}}`, `{{prompt.id}}`, `{{prompt.revision}}` and `{{prompt.source}}`.

The variables are read back from the request's captured content through the revision's template, so mark the roles once in the prompt with `variable_roles` and any hallucination or grounding check reads the right text. See [evaluator variables](/docs/features/evaluators/#variables).

### Indexes for the traffic reads

Once the flag is on, the gateway builds two partial indexes on the request log for the traffic reads: `gateway_usage_events_prompt_idx` and `gateway_usage_events_prompt_time_idx`, only over requests that recorded a prompt.

- They are built `CONCURRENTLY` so writes go on, one replica at a time.
- The build runs apart from the prompt events.
- A failed build is logged as `prompt_index_failed` and tried again after a wait that doubles from one minute up to an hour.
- The analytics store needs no index for these reads.

| One prompt's figures at 2 million requests | Time |
| --- | --- |
| Without the indexes | about 120 ms |
| With the indexes | about 2 ms ([measured](/docs/performance/prompt-traffic/)) |

Each read still stops at 5 seconds (`422 query_too_costly` on the page; the list then shows no count).

## Prompt events

Get a message when a prompt changes, whoever changed it and however.

```yaml
features:
  prompt_events: true          # default false
  alert_channels: true
alerting:
  channels:
    - id: prompt-changes
      name: Prompt changes
      kind: slack
      url_env: PROMPT_SLACK_WEBHOOK_URL
      events: [prompt_created, prompt_version_published, prompt_deleted]
```

### `prompt_events` flag

| Field | Value |
| --- | --- |
| What it does | Records `prompt_created`, `prompt_version_published` and `prompt_deleted` for every path that changes the registry, for alert channels and alert rules |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Each event is written in the same transaction as the change and is also a `prompt_event` log line. The detail holds identifiers, never the text. The first run takes the inventory of the YAML prompts without reporting them |
| When off | No prompt event is recorded or delivered |
| Requires | `prompt_registry`; delivery needs `alert_channels`. An operator control |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_events` when `feature_management` is on |

### Events

| Event | When |
| --- | --- |
| `prompt_created` | A console prompt was created (an ID with no prompt, or only a deleted one), through the console, the admin API or a team-delegated write; or a prompt ID appeared in the YAML file |
| `prompt_version_published` | A revision was published that was not already the publication (publishing a YAML prompt included) |
| `prompt_deleted` | A console prompt was deleted |
| `prompt_label_deployed` | With [`prompt_labels`](#labels-and-deploy-to): Deploy to moved a label to a revision (the detail adds `label`; `previous_revision` is empty for a new label) |

### What reports an event

Each event is written in the same transaction as the change, so a change that fails reports nothing and one that commits reports once. Every write of the registry goes through it:

- the console, the admin API (`path: api`) and team-delegated writes;
- a prompt added to the YAML file (`path: yaml`, reported once across replicas and restarts).

The published prompt clients (Python, TypeScript, Go) only read and render; a client or script that creates prompts calls the admin API and is reported like any other call.

The first run with the flag on takes the inventory of the YAML prompts without reporting them, so turning it on does not announce every prompt you already had.

### What is not reported

- Reverting a prompt to its YAML definition (it withdraws the publication: the revert is in the audit log).
- A publication withdrawn because the YAML definition changed.
- A prompt removed from the YAML file.
- A YAML prompt ID that was removed and added again (an ID is reported the first time it is seen).

### Event detail and delivery

The detail holds `prompt_id`, `team`, `organization`, `revision`, `previous_revision`, `name`, `path`, `actor` and `request_id` (and `label` for a label move); never the text.

- Channels that subscribe receive every prompt event: give them to the operators.
- For a team or an organization, an [alert rule of the prompts signal](/docs/features/alert-rules/#rules-over-prompt-events) matches only its own prompts and delivers to the channels open to it.
- Each event is also a `prompt_event` log line (stdout and OTLP) with the identity fields.

## Labels and Deploy to

With `prompt_labels`, a prompt carries labels: names such as `production`, `staging` or `canary-eu`, each pointing at one stored revision of the prompt, published or not.

An application reads or renders the prompt by label, so moving a label changes what it gets without a new deployment, and each environment can run its own revision.

### `prompt_labels` flag

| Field | Value |
| --- | --- |
| What it does | Turns on prompt labels and **Deploy to**: a label points at one stored revision, and the prompt API reads and renders by label |
| Edition | [Enterprise](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | The prompt page gains the **Labels** panel; every move and removal is audited, and a move is the `prompt_label_deployed` event. With `prompt_tracking`, a request rendered by label records `prompt_label` |
| When off | The label routes, `?label=` on the read and `"label"` on the render answer `404 feature_disabled` |
| Requires | `prompt_registry` and `prompt_management`; under plan entitlements, the `prompt_labels` right in the team's plan |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_labels` when `feature_management` is on |

```yaml
features:
  prompt_registry: true
  prompt_management: true
  prompt_labels: true
```

### See the labels

The prompt page's **Labels** panel and `GET /api/v1/admin/prompts/{id}/labels` show each label with its revision, when and by whom it was last moved. The revision history shows the labels as pills.

### Deploy to: move, create or remove a label

`PUT /api/v1/admin/prompts/{id}/labels/{label}` moves a label, or creates it:

| Body | Effect |
| --- | --- |
| `{"revision": 3}` | Moves the label to that revision |
| `{"from_label": "staging"}` | Moves it to the revision another label points at (promoting staging to production) |
| `expected_revision` (0 for a new label) or `expected_version` | Refuses a move made meanwhile |

- Deploying a label where it already is changes nothing.
- A disabled revision, or one made on another YAML base, is refused.
- **Remove** (`DELETE`) drops a label: requests rendering by it then get 404.
- A label name is 1–32 lowercase letters, digits, `-` or `_`, starting with a letter; a prompt has at most 20.
- **Deleting or reverting the prompt** removes its labels; a prompt live through labels counts as published there, so a team member needs the publish right to delete it.

### Who may read and move labels

- Reading the labels needs the prompt read right.
- Moving one is a publication: a global administrator, or a team member with `prompt_scoped_write` whose current [delegation](#who-can-do-what) lets the team publish the prompt (`prompts:publish`).
- Under [plan entitlements](/docs/features/entitlements/), the team's plan must include `prompt_labels`.
- Labels belong to the prompt's team: another team or organization neither reads, moves nor renders them.

**Audit and events:** every move (`prompt_label.deploy`, with the previous revision) and removal (`prompt_label.remove`) is in the audit log; a move is also the [`prompt_label_deployed`](#prompt-events) event, for alert channels and the prompts signal of alert rules.

### Use a label from an application

`GET /v1/prompts/{id}?label=production` and `POST /v1/prompts/{id}/render` with `"label": "production"` read and render by label (the Python, TypeScript and Go clients take `label=` / `{label}` / `Label`). The answer names the label.

With [prompt tracking](#prompt-revision-on-traffic), the render token carries it too: the request built from it records `prompt_label` beside the revision, on the request log row and the request span (query field `prompt.label`, analytics dimension `prompt_label`).

```bash
curl -sS -X PUT "$GATEWAY/api/v1/admin/prompts/support/labels/production" \
  -H "Cookie: $SESSION" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  --data-raw '{"from_label":"staging","expected_revision":2}'
curl -sS -X POST "$GATEWAY/v1/prompts/support/render" -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' \
  --data-raw '{"label":"production","variables":{"question":"Where is my order?"}}'
```

## Improve

With `prompt_improve`, the prompt page gains an **Improve** panel: a suggestion for the current draft's messages, generated by a model, that you review before anything is saved.

### `prompt_improve` flag

| Field | Value |
| --- | --- |
| What it does | Adds the **Improve** panel: a model's suggestion for a draft, accepted into a new draft and never published by itself |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Each suggestion is a call of the prompt's team through the chat alias it chose: the team's policy, budget and model rules apply, and the call is recorded as a helper call (kind `prompt_improve`) and priced from the price book. The prompt's text goes to the provider behind that alias |
| When off | The Improve routes answer `404 feature_disabled` |
| Requires | `prompt_registry` and `prompt_management`; an Improve alias chosen for the team (no default); `prompts:manage` and the right to save the prompt; under plan entitlements, the `prompt_improve` right in the team's plan |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/prompt_improve` when `feature_management` is on |

```yaml
features:
  prompt_registry: true
  prompt_management: true
  prompt_improve: true
```

### How to improve a draft

1. **Choose the team's alias.** There is no default: the prompt's team uses the chat alias it chose for Improve, and a team without one has no suggestions.

   A global administrator or an administrator of the team picks an enabled chat alias (**Improve alias of the team**, or `PUT /api/v1/admin/prompt-improve/{team}`). The choice is written to the audit log (`prompt_improve.set`, `prompt_improve.delete`).

2. **Ask for a suggestion.** Optionally say what to improve, then **Suggest an improvement of draft N**.

   The gateway sends the draft's messages and declared variables to the team's alias, as a call of that team: its policy, budget and model rules apply. The call is recorded like any helper call (origin `helper`, kind `prompt_improve`, the console request as its parent) and priced from the price book.

3. **Review the diff.** The suggestion is shown as a line diff against the draft, with the model's reason. It is used only when it keeps the same number of messages with the same roles, uses every declared variable and adds none; otherwise the panel says why and shows nothing.
4. **Accept as new draft** saves it through the ordinary save, as a new draft revision. It is never published by itself: publication stays the separate **Publish** action. **Discard** drops it.

### Who may improve

- Improving needs `prompts:manage` and the right to save the prompt (a global administrator, or a team member with `prompt_scoped_write` and a delegation that lets the team write).
- Under [plan entitlements](/docs/features/entitlements/), the team's plan must include `prompt_improve`.

:::note[Where the text goes]
The prompt's text goes to the provider behind the alias the team chose, as any request of the team would.
:::

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `POST /api/v1/admin/prompts/{id}/publish` | Publishes an existing revision as the current one; content history never changes |
| `POST /api/v1/admin/prompts/{id}/render` | Previews the published revision with variables, without calling a provider |
| `GET /api/v1/admin/prompts/{id}/versions` | Lists a prompt's revisions |
| `GET /api/v1/admin/prompts/{id}/versions/{revision}` | Reads the body of one earlier revision |
| `DELETE /api/v1/admin/prompts/{id}` | Restores the YAML prompt as a new unpublished revision, or keeps a tombstone of a console-only prompt |
| `GET /api/v1/admin/prompts/{id}/metrics` | The [traffic by revision](#the-prompt-page) over `from`/`to` (at most 90 days); `prompt_tracking`, `usage_analytics`, a reader of the prompt with `analytics:read` |
| `GET /api/v1/admin/prompt-tracking` | The effective `prompt_tracking` block with each value's source, the headers and the events; `config:read` |
| `POST /api/v1/admin/prompts/{id}/versions/{revision}/render` | Renders any revision the session may read, published or not, for the Playground's [prompt variants](/docs/features/playground/#prompt-variants); `playground_prompt_variants`, `prompts:read`; nothing stored |
| `GET /api/v1/admin/prompts/{id}/requests/{request_id}/variables` | A request's revision and the variables read back from its captured content ([reopen a request](/docs/features/playground/#reopen-a-request)); `playground_prompt_variants`, `prompt_tracking`, `content_sent:read` of the request's team; audited |
| `POST /api/v1/admin/prompts/{id}/versions/{revision}/improve` | A suggestion for the revision's messages through the team's Improve alias ([Improve](#improve)); `prompt_improve`, `prompts:manage`; nothing saved |
| `GET /api/v1/admin/prompt-improve` | The Improve alias of each team the session reads, and the teams it may choose for; `prompts:read` |
| `PUT /api/v1/admin/prompt-improve/{team}` | Chooses a team's Improve alias (an enabled chat alias); a global administrator or an administrator of the team; audited |
| `DELETE /api/v1/admin/prompt-improve/{team}` | Removes a team's choice, and with it Improve for that team; audited |
| `GET /api/v1/admin/prompts/{id}/labels` | The prompt's [labels](#labels-and-deploy-to) and whether the session may move them; `prompt_labels`, `prompts:read` |
| `PUT /api/v1/admin/prompts/{id}/labels/{label}` | Deploy to: move or create a label (`revision` or `from_label`, optional `expected_revision`); the right to publish the prompt; audited, `prompt_label_deployed` |
| `DELETE /api/v1/admin/prompts/{id}/labels/{label}` | Remove a label; the right to publish the prompt; audited |

## See also

- [Evals](/docs/features/evals/): experiments with a published revision, or any stored revision with `prompt_tracking`.
- [Playground](/docs/features/playground/).
- [Plans](/docs/features/entitlements/).

## Prompt schema and private content

- The default prompt profile is `flat_strings_v1`; optional `json_schema_v1` requires its default-off flag.
- Shared [parameter definitions](/docs/reference/parameter-registry/) supply the same required choice to validation and the existing editor.
- A new-draft preset is separate from a backend default.
- Templates, messages and variable definitions remain private typed content, outside global configuration and the safe parameter catalog.
- Metadata names use their existing UTF-8 byte bounds; variable value lengths use Unicode code points.
- Publication, rendering, team scope and plan checks remain separate from schema membership.
