---
title: "Providers"
description: "A provider is a connection to an AI service: OpenAI, Anthropic, Bedrock in your AWS account, a vLLM on your network. This guide shows how to connect, authent..."
---

A **provider** is a connection to an AI service: OpenAI, Anthropic, Bedrock in your AWS account, a vLLM on your network. This guide shows how to connect, authenticate and use each provider family.

- The gateway ships **134 presets**, connections already filled in with protocol, URL and authentication method, so you only supply the credential.
- Add a provider from the console or the YAML, then point a model alias at it.

## Add a provider

**From the console** (needs the [`provider_management` flag](#provider_management-flag)):

1. In **Providers → Add provider**, choose a preset or enter the connection details.
2. Continue to **Models** and select **Test connection** to list the account's upstream model IDs before saving. This needs `external_model_catalog`, `provider_model_discovery` and `catalog:read`. You can continue with just the provider when discovery is unavailable or the connection has no listing.
3. With `admin_model_editor` and `models:manage`, select any models to add. Each alias starts with its upstream model ID. On the **Models** step, check **Enable the aliases right away** to activate those aliases on save. The checkbox starts unchecked and **Review** shows the state of each alias. With `wildcard_aliases`, **Expose all models** creates an enabled `<provider>/*` alias.
4. Open **Review** to see the provider and every selected alias. **Preview** shows each item's API body and YAML with credentials masked. **Save** writes the provider first, then each alias. Unavailable discovery and wildcard actions are hidden. If both are unavailable the connection form can save the provider directly.
5. Read the result on each item. **Retry failed** leaves successful items alone and skips alias names already in use. The provider credential is stored encrypted in PostgreSQL. In **Model catalog**, use **Test** on an enabled alias to send an inference request.

**You should see:** the test's status, latency, the provider that answered and the tokens used. **Test** is `POST /api/v1/admin/models/{id}/test` ([admin API routes](#admin-api-routes)): one minimal request through the gateway to the alias, bypassing the cache.

**If it fails:**

- A provider's own refusal shows as the error code `upstream_<status>` (for example `upstream_401` for a wrong credential), with its message cut at 300 characters and any key-like text redacted. Fix the credential in **Providers → Edit** ([keeping or replacing a key](#how-an-edit-is-validated)).
- `409 model_disabled` (`Enable the model before testing it`): enable the alias first.
- `422 not_testable`: only chat and embedding aliases are tested here.

**From the YAML:** a provider can name a preset and inherit the protocol, URL, authentication and the name of the key variable. Whatever you declare on top of it wins:

| Key | What it does |
| --- | --- |
| `providers[].id` | The connection's ID, which model targets name |
| `providers[].protocol` | The wire protocol the gateway speaks to it: `openai`, `anthropic`, `gemini`, `bedrock` and the others below; a preset fills it in |
| `providers[].preset` | Names one of the shipped presets (listed in **Providers → Add provider** and `GET /api/v1/admin/provider-presets`); the provider inherits its protocol, base URL, authentication and key variable, and any key declared next to it wins |

```yaml
providers:
  - id: groq
    preset: groq                      # https://api.groq.com/openai/v1, key in GROQ_API_KEY
  - id: mistral
    preset: mistral
    api_key_env: MISTRAL_KEY_PROD     # overrides the default variable
models:
  - id: chat-rapido
    targets: [{provider: groq, model: llama-3.3-70b-versatile}]
```

`GET /api/v1/admin/provider-presets` lists every preset.

### Add the provider and aliases through the API

1. Read the global `version` from `GET /api/v1/admin/config`. Prepare the body for `PUT /api/v1/admin/providers/{id}`. For the YAML example above, a Groq draft uses `{"version":4,"provider":{"id":"groq","preset":"groq"},"secret":"<provider credential>"}`. Replace the version and placeholder with your own values. Omit `secret` for keyless or cloud-identity auth.
2. Send that body to `POST /api/v1/admin/catalog/models?source=connection&provider_id=groq` to test and list models. The draft check requires `providers:manage` and the discovery access described above. It reads a fresh listing with the draft credential and leaves the configuration and saved-provider listing cache untouched.
3. Send the reviewed body to `PUT /api/v1/admin/providers/groq`. Then send one `PUT /api/v1/admin/models/{id}` per alias. Use the version returned by the last successful write in each next request. Include your session cookie and `X-CSRF-Token` header on these calls. Encode each alias ID as a single URL path segment.

For an exact alias, send `{"version":5,"model":{"id":"chat-rapido","targets":[{"provider":"groq","model":"llama-3.3-70b-versatile"}],"capabilities":["chat"],"disabled":true}}`. For the wildcard, use `id: "groq/*"`, `model: "*"` in the target, and `disabled: false`. The corresponding YAML uses the same model fields under `models` and names the credential's environment variable under `providers`.

### Review model changes

Open **Providers → Manage → Review model changes**, or select **Review model changes** in **Model catalog** and choose a connection. The diff uses the most recent usable listing from the connection cache. A stale or unavailable listing pauses the review. A successful empty listing shows configured targets as missing.

Select listed models to add aliases. For an enabled alias with a missing target, keep it, disable the whole alias, or append a listed backup target from this or another provider. The backup inherits the missing target's routing conditions. Choose which target to back up when the missing targets have different conditions. The configured policy controls target order and fallback eligibility.

To reproduce the diff through the API, compare `GET /api/v1/admin/catalog/models?source=connection&provider_id=groq` with `GET /api/v1/admin/config`. Use `PUT /api/v1/admin/models/{id}` to add each alias or submit its full existing model with `disabled: true` or the additional entry in `targets`. Apply the same edits to the YAML `models` block when GitOps owns an alias. If the configuration changes during review, reload the diff before submitting edits.

### `provider_catalog` flag

| Field | Value |
| --- | --- |
| What it does | Shows the provider inventory in the console: the **Providers** page |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A role with `providers:read` sees the **Providers** page |
| When off | **Providers** shows "Provider catalog is disabled by configuration", unless the [stream-timeout editor](/docs/features/stream-timeouts/) is available there; provider connections keep serving traffic |
| Requires | `ui` (otherwise `console catalogs require ui`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/provider_catalog` when `feature_management` is on |

```yaml
features:
  provider_catalog: true
```

### `provider_presets` flag

| Field | Value |
| --- | --- |
| What it does | Offers the provider form presets and the integrations directory: **Providers → Integrations**, the presets of **Add provider** and `GET /api/v1/admin/provider-presets` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The console lists the [shipped presets](#what-the-presets-include) by group and fills the provider form from the chosen one |
| When off | `GET /api/v1/admin/provider-presets` answers `404 feature_disabled` and the console hides the preset controls; `providers[].preset` in the YAML still expands |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/provider_presets` when `feature_management` is on |

```yaml
features:
  provider_presets: true
```

### `model_test` flag

| Field | Value |
| --- | --- |
| What it does | Allows the explicit minimal provider test of an alias: **Test** in the catalog and `POST /api/v1/admin/models/{id}/test` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each test is one real request through the gateway to the alias (a five-token chat or one embedding), bypassing the cache, and spends provider credit |
| When off | `POST /api/v1/admin/models/{id}/test` answers `404 feature_disabled` ("Model connection test is disabled"); turning the flag on never starts a paid call by itself |
| Requires | Nothing else; the test needs a console session that may write |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/model_test` when `feature_management` is on |

```yaml
features:
  model_test: true
```

### Test targets in bulk

In **Model catalog**, choose **All aliases**, **Selected aliases** or **Previously failed aliases**, then click **Test targets**. For a selection, mark each alias in the catalog. A previously failed alias is checked again across all its targets. The table shows each provider, upstream model, status, latency and error, with search and a status filter. Completed results stay available in the browser tab for your sign-in.

Each check makes a minimal chat or embedding request to one configured target and can spend provider credit. Routing and admission policies can refuse a probe before it reaches the provider. Wildcard declarations and auto-routers have no concrete targets of their own. The ordinary **Test** action still checks the alias through normal routing.

In **Providers**, choose all, selected or previously failed connections. The action checks their configured model targets when `model_test` and `models:manage` allow it. It also runs the existing model-listing check on supported connections when provider discovery is enabled and you have `catalog:read`. The listing result measures access to the model list.

For a single target through the API, send `POST /api/v1/admin/models/{id}/test?target_index=0` with your admin session and CSRF token. The index is zero-based in the resolved model's `targets` array, including for fixed and moving aliases. Omit it to use normal routing. An indexed response identifies the configured target on success or failure. A malformed or repeated index returns 400, and a missing index in the target array returns 422.

## Editing a connection

### `provider_management` flag

| Field | Value |
| --- | --- |
| What it does | Lets the console and the admin API create, edit and remove provider connections |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | **Providers → Add provider** and **Providers → Edit** write versioned overrides through `PUT /api/v1/admin/providers/{id}` and `DELETE /api/v1/admin/providers/{id}`; static credentials are stored encrypted in PostgreSQL |
| When off | Those writes answer `404 feature_disabled` (`Provider management is disabled`); the connections declared in the YAML keep serving, and overrides already stored stay |
| Requires | `ui` (otherwise the configuration is refused with `control plane editing requires ui`), PostgreSQL, and a 32-byte provider encryption key, as 64 hexadecimal characters or as base64 (otherwise `provider_management requires a 32-byte encryption key in hex or base64`) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/provider_management` when `feature_management` is on |

```yaml
features:
  ui: true
  provider_management: true
```

### How an edit is validated

Protocol, authentication choices and HTTP mode use the shared [parameter schemas](/docs/reference/parameter-registry/). Their compiled context matrix describes supported options, not the validity of a particular destination or credential. The backend still validates the complete effective configuration and cloud-host trust. A required protocol has no universal default; a selected preset can supply its protocol and authentication before validation.

The HTTP selector distinguishes omitted automatic behavior from explicit `auto`, while both retain the existing host-specific transport selection. Explicit `http1` or `http2` remains an operator choice. No provider call is made just to select or save these schema values.

With `provider_management` and permission to manage providers, **Providers → Edit** uses the same versioned `PUT /api/v1/admin/providers/{id}` operation as the API. The YAML is the base; a validated PostgreSQL override wins until explicitly reverted. A save validates the complete snapshot and records the actor and request ID. It does not test the credential or make a model call. For keyless or cloud-identity modes, `credential_configured: true` means no stored static credential is required; it does not prove a stored key exists or that a cloud identity is currently valid.

The form keeps the configuration revision you reviewed when opening it. A later refresh does not silently rebase that draft; an HTTP 409 keeps the draft/revision, and closing/reopening explicitly reviews the newer configuration.

The editor retains every supported authentication option when you save without changing it. Controls depend on the authentication type:

- **Bearer or none:** no additional authentication options.
- **Custom header:** `header`.
- **Azure Entra:** `credential` and `scope`.
- **Google ADC:** `credential` and `scope`.
- **AWS SigV4:** `credential`, `region`, `service` and `profile`.
- **OCI API key:** `region`, `profile` and `compartment`.

Nonempty options belonging to another type are rejected; an empty optional field keeps its existing unset/default meaning. An official AWS endpoint can supply its region, so a valid omitted region does not become a required form input. A YAML-only custom Bedrock endpoint still needs an explicit signing region and retains its existing trust restriction. The YAML, API contract and selector cover the same 16 existing wire protocols, including SageMaker and OCI; a listed protocol does not prove that a particular model or cloud credential works.

A preset can define its own authentication. Choosing protocol-default API-key authentication overrides that default explicitly; API callers use `auth: {type: bearer}`. Omitting `auth` lets the preset choose its authentication. The console preserves the mode you selected, including a bearer override of a cloud preset.

**Keeping or replacing a key:** when both the current and saved authentication types use a static key (`bearer` or `header`), an empty key field retains the opaque current credential. Enter a new key to replace it. No read returns that key.

**Valid static credentials.** Static credentials must be valid HTTP header values: ASCII controls `0x00–0x1F` other than horizontal tab, and `0x7F` (DEL), are refused.

- The API accepts at most 2048 bytes for its write-only `secret`; blank retains the current static credential as above.
- Existing scalar environment/file credentials retain their historical length and non-ASCII-byte compatibility; pool entries retain their separately documented 2048-byte/UTF-8 bounds.
- Cloud/no-auth connections do not read inactive scalar material.

YAML references are checked at startup, and the resolved value is captured and checked again before every operation, so an invalid or missing rotated credential fails closed with 503 before any provider send or durable attempt. Correct the external value to recover; no database cleanup or key disclosure is required.

**Switching to identity or no authentication:** the form warns before saving. A successful save removes the connection's stored ciphertext and stops inheriting its YAML key reference. That mode refuses a supplied static key. Returning to bearer/header requires a fresh key; the previous key is not silently restored. Changing the form's type/protocol clears typed secrets and incompatible option drafts. A rejected request or stale version preserves the existing metadata, credential and audit state.

**Revert to YAML** is a separate explicit action. It restores the declared connection, including its operator-owned credential reference when one exists. Removing local ciphertext does not revoke the key at its provider or delete the external secret.

Unknown or unsupported authentication snapshots are read-only in the editor rather than reconstructed into a lossy save. Options that do not belong to the selected authentication type (for example, `credential`/`scope` on header auth or `scope` on AWS auth) are refused. Do not remove consumed options or replace a key just to edit unrelated metadata. See [credential validation](/docs/operate/operations/#provider-credential-validation).

## What the presets include

The **Maritaca AI** preset (`maritaca`) serves Chat Completions, the Responses API and the Batch API, refuses embeddings and image aliases when the configuration loads (Maritaca AI has neither endpoint), and with [`price_source_maritaca`](/docs/features/maritaca/#price_source_maritaca-flag) prices each call from the provider's BRL price list, night hours, Flex and Batch included. See [Maritaca AI](/docs/features/maritaca/).

The **Z.ai** preset (`zai`) also maps the two finish reasons Z.ai sends outside the OpenAI vocabulary: `model_context_window_exceeded` becomes `length` and `sensitive` becomes `content_filter`, in buffered answers and in every chunk of a stream. A client then sees a cut answer as cut, and the Responses and Messages endpoints report it as `incomplete` (`max_output_tokens` or `content_filter`) and `stop_reason` `max_tokens` or `refusal`, instead of a completed answer. Any other value passes through unchanged, and a connection without the preset (a custom `openai` connection to the same URL) keeps Z.ai's own words.

The preset also adapts three request details to what Z.ai's API does (checked against Z.ai on 2026-11-29 with `glm-4.7-flashx`):

- **Output limit.** Z.ai reads only `max_tokens` and ignores `max_completion_tokens` (a limit of 5 answered 425 tokens). The gateway sends the limit as `max_tokens`, the smaller value when a request names both. That covers the client's own field, the Responses `max_output_tokens` and Messages `max_tokens` translations, a target's `max_output_tokens` and an output [request ceiling](/docs/features/request-ceilings/). A Responses request cut by it reports `incomplete` (`max_output_tokens`). `max_tokens` bounds Z.ai's reasoning as well.
- **Thinking and tool streaming.** Z.ai's own `thinking` (`{"type": "enabled"}` or `"disabled"`, with an optional `clear_thinking`) and `tool_stream` (`true` or `false`) pass through as sent. Under [budgets](/docs/features/budgets-and-tpm/) they are admitted, since reasoning is billed as output inside `completion_tokens`, and so is `reasoning_effort` with `max_tokens`. The request is valued. Any other shape of `thinking` is refused under a budget (`unsupported_parameter`) and left unvalued, as on other connections.
- **Pricing.** The community cost map and models.dev both list the GLM models (`glm-4.7-flash` free, `glm-4.7-flashx` US$0.07 in, US$0.01 cached, US$0.40 out per million tokens, matching Z.ai's pricing page). Both list a cache-write price of zero, which needs no cache-write counter. Z.ai reports only `prompt_tokens_details.cached_tokens`, and the answer is valued with the cached share at its own price.
- **Context window.** Z.ai checks the prompt plus `max_tokens` (or its own default limit when none is sent) against the window before it generates. A 199,955-token prompt was refused with `400` code `1261` ("Prompt exceeds max length") with `max_tokens` 6,000 and without one, and the gateway relays that answer. With `max_tokens` 2,000 it ran and ended on `length` at 201,955 tokens. A prompt that size takes about a minute before the first byte, more than the default `network.response_header_timeout` of 30 s.
- **Free models.** `glm-4.7-flash` costs nothing and is valued at zero, but under load Z.ai answers `429` code `1305` ("The service may be temporarily overloaded"), which the gateway relays.

- **OpenAI-compatible:**
  - OpenAI, Groq, Together, Fireworks, DeepSeek, Mistral, xAI, Perplexity, OpenRouter;
  - Cerebras, DeepInfra, SambaNova, Nebius, Hyperbolic, Novita, Moonshot;
  - Alibaba (Qwen), Z.ai, NVIDIA NIM, Hugging Face, Cohere, GitHub Models;
  - DigitalOcean Gradient, [Maritaca AI (Sabiá)](/docs/features/maritaca/), Heroku and others.
- **Native, with translation:** Anthropic, Gemini, Vertex AI, Bedrock (Converse), Cohere v2, SageMaker, OCI, [IBM watsonx.ai](#ibm-watsonxai), [SAP Generative AI Hub](#sap-generative-ai-hub-sap-ai-core) and the [NVIDIA Triton](#nvidia-triton-inference-server) generate extension.
- **Clouds:** Azure OpenAI, Azure AI Foundry, Vertex AI, Bedrock, Databricks and Snowflake Cortex.
- **Local runtimes:** Ollama, vLLM, LM Studio, llama.cpp, llamafile, SGLang, Xinference, TGI, Docker Model Runner, Lemonade, text-generation-webui, Infinity and NVIDIA Triton Inference Server.
- **Embeddings only:** Jina AI and Voyage AI.
- **Media:** ElevenLabs, Amazon Polly and Azure AI Speech (speech), Deepgram (transcription), Stability AI, Replicate, Fal, Black Forest Labs, Recraft and Seedream on Volcengine Ark and BytePlus ModelArk (image) and Runway (video).
- **Generated from the community cost map:** Poe, Meta, Helicone, Vercel v0, Crusoe, GMI, Tencent and others. They carry only the URL and the variable name; they have not been tested with a real key.

## Authentication

| `auth.type` | When to use |
|---|---|
| absent or `bearer` | API key, in the protocol's standard header |
| `header` | Key in a header with a different name: `{type: header, header: api-key}` |
| `none` | Local runtimes without authentication |
| `azure_entra` | Entra ID. `credential: auto` tries client secret, workload identity and the Azure CLI; `managed_identity` is explicit |
| `gcp_adc` | Google Application Default Credentials |
| `aws_sigv4` | AWS IAM. `credential: auto` tries environment variables, IRSA, Pod Identity, ECS and the AWS CLI; `credential: instance` uses the EC2 instance role through IMDSv2, without the CLI; `region` must match the endpoint |
| `oci_api_key` | OCI CLI profile (`~/.oci/config`) |
| `ibm_iam` | IBM watsonx.ai. The IBM Cloud API key in `api_key_env` is exchanged at IBM Cloud IAM for a bearer token, cached and renewed before it expires; `project` is required |
| `oauth_client_credentials` | SAP AI Core. The client secret in `api_key_env` and `client_id` are exchanged at `token_url` for a bearer token, cached and renewed before it expires |
| `client_subscription` | The connection holds no credential: it relays the request of a person signed in to their own plan in the provider's official coding client, to the provider's official host only. Needs `subscription_passthrough`; see [subscription passthrough](/docs/features/subscription-passthrough/) |

The other `auth` keys depend on the type; a nonempty key that belongs to another type is rejected.

| Key | What it does |
|---|---|
| `providers[].auth.header` | The header that carries the key, for type `header` (for example `api-key` on Azure) |
| `providers[].auth.credential` | The identity source for a cloud type: `auto`, `cli`, `client_secret`, `workload_identity` or `managed_identity` on `azure_entra`; `auto`, `env`, `web_identity`, `container`, `instance` or `process` (also `cli`) on `aws_sigv4`; `auto` on `gcp_adc` |
| `providers[].auth.scope` | Overrides the OAuth scope the token is requested for, on `azure_entra` (`https://cognitiveservices.azure.com/.default` or `https://ai.azure.com/.default`) and `gcp_adc` (`https://www.googleapis.com/auth/cloud-platform`); empty keeps the cloud's default |
| `providers[].auth.region` | The region that signs `aws_sigv4` calls and that `oci_api_key` calls go to; an official AWS endpoint supplies it, a custom Bedrock endpoint needs it |
| `providers[].auth.service` | The SigV4 service name for `aws_sigv4`; empty means `bedrock`, or `sagemaker` on a `sagemaker` connection and `polly` on a `polly` connection |
| `providers[].auth.profile` | The AWS CLI profile (`aws_sigv4`, local development) or the OCI config profile (`oci_api_key`) to read; a profile name, never a secret |
| `providers[].auth.compartment` | The OCI compartment the calls run in, for `oci_api_key`; empty uses the tenancy (the root compartment) |
| `providers[].auth.project` | The watsonx.ai project ID (a UUID) the calls run in, for `ibm_iam`; required |
| `providers[].auth.token_url` | The OAuth token endpoint, for `oauth_client_credentials`: the SAP AI Core service key's `url` plus `/oauth/token`, on `*.authentication.<region>.hana.ondemand.com`; required |
| `providers[].auth.client_id` | The OAuth client ID, for `oauth_client_credentials`: the service key's `clientid`; required. The `clientsecret` goes in the variable `api_key_env` names |

Cloud identities obtain their credential from the configured identity/profile and only work with that cloud's official URL. New successful nonstatic saves store no static API key; older unused encrypted keys follow the [explicit cleanup rule](#editing-a-connection). On Kubernetes, prefer workload identity (workload identity on AKS and GKE, IRSA or Pod Identity on EKS); each cloud's CLI is for local development.

```yaml
providers:
  - id: azure
    preset: azure_openai_entra
    base_url: https://contoso.openai.azure.com/openai/v1
  - id: bedrock
    preset: bedrock
    base_url: https://bedrock-runtime.us-east-1.amazonaws.com
models:
  - id: chat
    targets: [{provider: azure, model: gpt-4.1-nano}]   # on Azure, model is the deployment name
```

## Coding tools behind the gateway

### Claude Code

```bash
ANTHROPIC_BASE_URL=https://gateway.example.com \
ANTHROPIC_AUTH_TOKEN=<gateway key> \
ANTHROPIC_MODEL=claude-haiku-4-5 \
ANTHROPIC_SMALL_FAST_MODEL=claude-haiku-4-5 \
claude
```

- The alias needs the `messages` capability, on an `anthropic` provider, and **with the model's real name** (`claude-haiku-4-5`, not `claude`). Claude Code uses the name to decide which features to request.
- A `messages` alias on another provider (OpenAI, Gemini, Bedrock, Cohere) also works, through [protocol translation](/docs/features/protocol-translation/); signed thinking is then left out, prompt cache marks reach Claude on Bedrock (and are left out elsewhere, see [prompt caching](/docs/features/prompt-caching/)), and Anthropic's own tools (web search, computer use) are refused.
- The gateway forwards the `anthropic-beta` header that Claude Code sends to `anthropic` connections, when it is a well-formed list of feature names (up to 1,024 characters; anything else is dropped), and serves `/v1/messages/count_tokens`. Other client headers reach a provider only when its [`forward_client_headers`](#forwarded-client-headers) lists them.
- Anthropic bills Claude Code requests against the account's purchased balance. Promotional credit that does not include Claude Code does not cover them, with or without the gateway.

### Codex CLI

In `~/.codex/config.toml`:

```toml
model = "gpt-4.1-mini"
model_provider = "gw"

[model_providers.gw]
name = "m7gtw"
base_url = "https://gateway.example.com/v1"
env_key = "GW_KEY"          # the variable holding the gateway key
wire_api = "responses"
```

The alias needs the `responses` capability and the model's real name. In non-interactive mode, close stdin (`< /dev/null`). On a non-OpenAI target the alias is translated ([protocol translation](/docs/features/protocol-translation/)): the CLI's `store: false` stateless mode works, and its encrypted reasoning items are left out.

### Codex model picker

Without help, the Codex CLI's model picker (`/model`) lists only the models bundled with the CLI. With the flag `codex_model_catalog` on (operator control, off by default, applies without restart), the gateway answers the CLI's own catalog request, so the picker lists the gateway's aliases instead.

#### `codex_model_catalog` flag

| Field | Value |
| --- | --- |
| What it does | Answers `GET /v1/models` in the Codex CLI's own catalog shape when the request carries its `client_version`, so its model picker lists the Responses aliases the key may call |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A request with `client_version` gets the catalog described below, built from the vendored copy of the CLI's catalog; nothing is fetched at run time |
| When off | Every `GET /v1/models` gets the standard OpenAI list, byte for byte as before |
| Requires | `openai_responses` and aliases with the `responses` capability for the catalog to list anything |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/codex_model_catalog` when `feature_management` is on |

```yaml
features:
  openai_responses: true
  codex_model_catalog: true
```

In `~/.codex/config.toml`, point the provider's `model_catalog_url` at the gateway's `/v1/models`. Without it the CLI never asks the provider for a catalog:

```toml
model = "coder"                 # an alias with the responses capability
model_provider = "gw"

[model_providers.gw]
name = "m7gtw"
base_url = "https://gateway.example.com/v1"
env_key = "GW_KEY"              # the variable holding the gateway key, for example gw_live_...
wire_api = "responses"
model_catalog_url = "https://gateway.example.com/v1/models"
```

**What the CLI sends.** `GET /v1/models?client_version=0.163.0` with the gateway key as `Authorization: Bearer`, `originator: codex_cli_rs` (interactive) or `codex_exec` (`codex exec`), and a matching `User-Agent`. The gateway selects the catalog by the `client_version` query parameter alone (`x.y.z`, optionally followed by a pre-release or build suffix): every front end of the CLI sends it, and the headers vary. Any other request, or the flag off, gets the standard OpenAI list, byte for byte as before. Sending `client_version` from another client changes only the shape of the same authorized list.

**What is listed.** Exactly the aliases the standard list shows the key, narrowed to the ones the CLI can call: the alias has the `responses` capability, `openai_responses` is on, the key (after its team policy) may use `route:responses`, and, with [feature plan entitlements](/docs/features/entitlements/) on, the team's plan grants `openai_responses` for that model. A wildcard alias's own pattern (`openai/*`) is not listed; the names discovered behind it are. Otherwise the list is empty (`{"models":[]}`), never a model the key cannot call. Aliases keep their declaration order. The answer has `Cache-Control: no-store`.

**Each entry.** The gateway ships a copy of the CLI's own model catalog and generic base prompt, taken unchanged from the open-source Codex repository (Apache-2.0, tag `rust-v0.163.0`; source, commit and hashes in [third parties](/docs/security/third-party/#codex-cli-model-catalog)). Nothing is fetched at run time. An alias gets one of two entries.

:::caution[A known entry names the model family]
A known entry tells the CLI user which model family serves the alias (its description, reasoning levels and the CLI's own prompt name it). An override of the base prompt does not hide the rest of the entry, so leave such aliases on the translated entry (different target models) if that must stay private.
:::

- **A model the CLI knows.** When every target of the alias names the same model of that catalog, the entry is the CLI's own entry for that model under the alias name. A provider prefix such as `openai/` is ignored; a name discovered behind a wildcard alias is its own upstream model.
  - **Kept from the CLI:** its reasoning levels, service tiers, tools, truncation policy and the `model_messages` from which the CLI builds that model's own base prompt.
  - **Rewritten:** only `slug` and `display_name` (the alias ID), `priority`, `visibility: list`, `supported_in_api: true`, and `upgrade` and `availability_nux` set to `null` (no nudge toward a model under another name).
  - **Context window:** `context_window` stays the CLI's unless every target declares `targets[].max_input_tokens`; then it is the smallest of them, capped at the entry's `max_context_window`.
  - **When the translated entry is used instead:** the alias's own ID is not evidence, so an alias named like a known model but served by another one gets the translated entry. A CLI older than the entry's `minimal_client_version` also gets the translated entry, which it can decode.
- **Any other model.** A translated entry with the fields the CLI requires (checked against codex-cli 0.163.0; one missing field makes it reject the whole catalog), filled from what the gateway knows, and otherwise with the value the CLI uses for a model it has no metadata for, so no entry claims a reasoning level, tool or verbosity the alias may lack:

| Field | Value | Source |
|---|---|---|
| `slug`, `display_name` | the alias ID | gateway alias |
| `priority` | position in the answer (0, 1, ...) | gateway declaration order; the picker sorts by it |
| `visibility` | `list` | shown in the picker |
| `supported_in_api` | `true` | the alias is called with a gateway key |
| `context_window` | the smallest `targets[].max_input_tokens`, only when every target declares one; omitted otherwise | operator ([context window check](/docs/features/context-window-check/)) |
| `base_instructions` | the CLI's generic base prompt (`prompt.md` of the vendored tag), or `models[].codex.base_instructions` | vendored copy or operator |
| `description`, `default_reasoning_level` | `null` | client default for an unknown model |
| `supported_reasoning_levels`, `experimental_supported_tools` | `[]` | client default |
| `shell_type` | `default` | client default |
| `support_verbosity` | `false` | client default |
| `truncation_policy` | `{"mode": "bytes", "limit": 10000}` | client default |

Optional fields (service tiers, input modalities, compaction limits) are left out of a translated entry and take the CLI's own defaults. A known model's service tiers (the CLI's `/fast`) send `service_tier` upstream; a request for a tier the price set does not approve is refused with `service_tier_not_approved` ([service-tier pricing](/docs/features/service-tier-pricing/)). The CLI drops a catalog larger than 1 MiB; a known entry is 20-65 KB (about 16 of the largest fit), so aliases that do not fit are left out (in declaration order, a warning is logged with the count).

**Base instructions per alias.** `models[].codex.base_instructions` replaces the base prompt the CLI uses with that alias, for both kinds of entry (on a known model it also removes the entry's `model_messages.instructions_template`, which the CLI would otherwise prefer).

- **Value:** non-empty UTF-8 text without NUL, at most 65536 bytes; omitted keeps the CLI's own prompt.
- **Not allowed** on an `alias_of` entry, which uses its canonical model's value.
- **Where to set it:** in YAML or with the admin model API (`PUT /api/v1/admin/models/{id}`, field `codex`). The console model editor has a **Codex base instructions** field for it (shown while `codex_model_catalog` is on, not on an alias; empty removes the block).
- **When it applies:** on the next catalog request; the CLI caches its catalog (see below).

```yaml
models:
  - id: team-coder
    capabilities: [responses]
    targets:
      - {provider: openai, model: gpt-5.5}
    codex:
      base_instructions: |
        You are a coding agent for the platform team. Follow the repository's AGENTS.md.
```

A user-level `model_instructions_file = "/path/to/instructions.md"` in `config.toml` still replaces whatever the catalog says.

**Keys and team policies.** The catalog and the CLI's calls both need `route:responses` in the key's scopes after its team policy. The bundled `config/gateway.yaml` (and the Helm chart's copy) lists it in the example team policy, beside `route:models` and `route:chat`; a policy without it gets an empty catalog and 403 on `/v1/responses`.

**Check it.** `codex debug models` prints the catalog the CLI loaded (it caches it in `models_cache.json` under the CLI's home directory; delete that file to fetch again).

### Orca

[Orca](https://orca.dev) is an agent IDE that starts the official Claude Code and Codex CLIs, unmodified, in its terminals and in its chat view. It makes no model call of its own for them, so both connect as described above, and the gateway sees Claude Code and Codex themselves.

Set them up **on the machine where Orca's agents run**: your computer for a local workspace, the server for a Remote Orca Server or an SSH host. That machine must reach the gateway, and a setting made on your laptop does not carry over to a server.

Checked with Orca 1.4.293 (the headless Linux server, `orca-ide serve`), Claude Code 2.1.332 and Codex CLI 0.174.0, in terminals and in chats.

**Claude Code.** Give it the four variables of [Claude Code](#claude-code) in either place:

- Orca's launch defaults for Claude (**Settings → Agents**, the agent's environment): `ANTHROPIC_BASE_URL`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_MODEL` and `ANTHROPIC_SMALL_FAST_MODEL`.
- Claude Code's own file, the `env` block of `~/.claude/settings.json`. Orca keeps its hooks and status line in that file; add `env` beside them:

  ```json
  {
    "env": {
      "ANTHROPIC_BASE_URL": "https://gateway.example.com",
      "ANTHROPIC_AUTH_TOKEN": "<gateway key>",
      "ANTHROPIC_MODEL": "claude-haiku-4-5",
      "ANTHROPIC_SMALL_FAST_MODEL": "claude-haiku-4-5"
    }
  }
  ```

**Codex in a terminal.** Keep the gateway in a Codex profile, so your `config.toml` and its default provider stay as they are. Write `~/.codex/m7gtw.config.toml`:

```toml
model_provider = "m7gtw"
model = "gpt-5.4-mini"          # an alias with the responses capability

[model_providers.m7gtw]
name = "m7gtw"
base_url = "https://gateway.example.com/v1"
wire_api = "responses"
env_key = "M7GTW_GATEWAY_KEY"   # the variable holding the gateway key
```

Then, in Orca's launch defaults for Codex:

- add `--profile m7gtw` to the agent's **Arguments**;
- give it the key: `M7GTW_GATEWAY_KEY` in the agent's environment, or exported by your login shell's profile, which Orca's terminals and chats read (checked with bash and `~/.bashrc`).

**Codex in Orca's chat view.** A Codex chat does not receive the saved arguments: Orca starts it without `--profile`, so it uses the provider that `config.toml` selects. With the profile file alone, a Codex chat does not go through the gateway.

- To cover chats, select the provider in `~/.codex/config.toml` itself, as in [Codex CLI](#codex-cli): the `model_provider` and `model` lines at the top of the file and the `[model_providers.m7gtw]` table at its end. Terminals then need no argument.
- While `config.toml` selects a custom provider, Orca does not add further Codex sign-ins to its account switcher; the system default account keeps working.

**What to expect.**

- The request log shows each request with its key, alias and tokens. With [agent recognition](/docs/features/agent-recognition/) on, the work appears under **Agent runs** as `claude-code` or `codex`, with its turns and tool steps.
- Orca names a new chat with a separate short call through the same CLI, with a model Orca picks (`gpt-5.6-terra` for Codex in this version). When the key may not call that model, the gateway answers `403 model_forbidden`, Codex repeats the call a few times, and the chat keeps its default name. Serve an alias of that name to the key, or choose another naming agent in Orca (**Settings → Chat → Advanced**).
- A machine that keeps Codex's shared background server (`codex app-server`, the daemon behind remote control) serves `codex` from that server, with the configuration and environment it started with. After changing the provider or the key variable, restart it from a shell that has the key, or run `codex --no-daemon`; until then requests arrive without the gateway key. Check which `codex` runs with `type -a codex` when the machine has two installs.
- Codex warns that it has no model metadata for an alias outside its bundled catalog. The answer is not affected; [Codex model picker](#codex-model-picker) describes serving the catalog from the gateway.

To use your own Claude or ChatGPT plan instead of a provider key, see [subscription passthrough from Orca](/docs/features/subscription-passthrough/#use-it-from-orca).

### Bots and agent apps

Personal agents, self-hosted bots and desktop AI teammates (OpenClaw, Hermes Agent, nanobot, Nod, Tucano, OpenBot) connect with their own base URL setting or through the coding client they drive. Each has verified settings in [bots and agent apps](/docs/features/bots-and-agent-apps/).

## Per-provider notes

### OpenAI Responses API as an upstream

An `openai` target takes `api: chat_completions`, `api: responses` or `api: auto`. With `api: responses`, Chat Completions (and the Messages and GenerateContent routes) are sent to `/responses`, for models that only exist there; with `api: chat_completions`, a `responses` alias is served by a server that only has `/chat/completions`. `stop`, `n`, `logprobs`, `seed` and the penalties have no Responses equivalent and are refused with 422; the request goes with `store: false` unless the client asked to store. Details in [protocol translation](/docs/features/protocol-translation/#openai-targets-chat-completions-or-responses).

`api: auto` picks the API per request: Responses when Chat Completions would refuse the request (`reasoning_effort: max` or in its object form, function tools with a reasoning effort other than `none`) and the translation carries every field, Chat Completions otherwise. It suits current reasoning models, which accept those requests only on Responses, without moving every request there ([the rules](/docs/features/protocol-translation/#api-auto-the-api-chosen-per-request)). The server must have both APIs: an OpenAI-compatible server without `/responses` (many self-hosted ones) should keep `api: chat_completions`.

### OpenAI output limit

On Chat Completions, OpenAI's current models refuse `max_tokens` with `400 unsupported_parameter` and ask for `max_completion_tokens`. Many OpenAI-compatible clients still send the older name, because other servers read only that one.

On a connection to OpenAI itself the gateway sends the limit as `max_completion_tokens`, the smaller value when a request names both. That is a connection from the `openai` preset, or one without a preset whose base URL is `api.openai.com` or a regional host under it. Nothing else in the request changes, and a request without a limit gains none.

- Any other `openai` connection (a model server you host, another OpenAI-compatible provider) keeps the field as the client wrote it. Azure OpenAI connections are not included.
- A target on the Responses API keeps its own translation, where the limit is `max_output_tokens`.

Checked against OpenAI on 2026-12-06 with `gpt-5.4-mini`: a request with `max_tokens` answered 400 before and 200 after.

### Anthropic

A `chat` alias with an `anthropic` target is translated to the Messages API, and the response comes back in Chat Completions format.

| Chat Completions | At Anthropic | Note |
|---|---|---|
| `system`, `developer` | `system` | |
| text and image | `text` and `image` blocks | image only as a data URL; a remote URL gives 422 |
| `tool_calls` and `tool` | `tool_use` and `tool_result` | `arguments` must be a JSON object |
| `max_tokens` | `max_tokens` | default 4096 |
| `tools`, `tool_choice` | `tools`, `auto`/`any`/`none`/`tool` | |
| `reasoning_effort` | `thinking` with a budget of 1024, 2048 or 4096; with `thinking_mode: adaptive` on the target, adaptive thinking with that effort ([Claude thinking mode](/docs/features/protocol-translation/#claude-thinking-mode)) | returned in `reasoning_content` |
| `cache_control` on a part, a message or a tool | `cache_control` on the matching block or tool | `{"type": "ephemeral"}` with `ttl` `5m` or `1h`; at most four ([prompt caching](/docs/features/prompt-caching/)) |
| `n`, `logprobs`, `seed`, penalties, `response_format` | — | rejected with 422 before the call |

- **Cache tokens:** appear in `prompt_tokens_details.cached_tokens` (reads) and `cache_creation_tokens` (writes). With `prompt_cache: {mode: auto}` on the target the gateway marks the cache points when the client marks none ([prompt caching](/docs/features/prompt-caching/)).
- **Truncated stream:** a stream that ends without `message_stop` is cut off without `[DONE]`, so the client does not take the truncated response for a complete one.
- **Route choice:** an alias serves `chat` or `messages`, never both.
- **Limit:** the signature of reasoning blocks does not fit in the Chat format. In a round that continues a tool call, Anthropic responds without reasoning.

### Gemini and Vertex AI

- **Gemini:** an alias with a `gemini` provider serves Chat Completions translated to `generateContent`. The same provider serves the native route `/v1beta/models/{alias}:generateContent`. The translation covers:
  - tools, with the Gemini 3 reasoning signature preserved across rounds. The signature rides inside the tool call ID, and the gateway removes it when the same conversation goes to another provider, through a fallback or a model switch, since OpenAI accepts IDs of at most 64 characters and Anthropic refuses `~`;
  - `json_schema`, `reasoning_effort` and images as data URLs;
  - streaming with usage. A stream that carries an error event, or ends without a finish reason, is cut off without `[DONE]`, so neither the client nor the semantic cache takes it for a complete response.
- **Vertex AI** (preset `vertex_ai`): the same, with a Google token instead of a key, plus embeddings.

```yaml
providers:
  - id: vertex
    preset: vertex_ai
    base_url: https://aiplatform.googleapis.com/v1/projects/my-project/locations/global/publishers/google
models:
  - id: chat
    targets: [{provider: vertex, model: gemini-3.5-flash-lite}]
```

- **Vertex URL:**
  - the `global` location uses `aiplatform.googleapis.com`; a regional one uses `<location>-aiplatform.googleapis.com`;
  - the `us` and `eu` multi-region locations use `aiplatform.us.rep.googleapis.com` and `aiplatform.eu.rep.googleapis.com`;
  - a mismatched host and location are rejected in the configuration;
  - model availability varies by location.
- **Priority PayGo:** with `vertex_priority_paygo`, a connection at `global`, `us` or `eu` can ask Google to serve its calls at the priority tier; see [Vertex AI Priority PayGo](#vertex-ai-priority-paygo).
- **Partner and open models** (Llama, gpt-oss, Qwen and the other Model Garden models named `<publisher>/<id>`): the `vertex_openai` preset, Vertex AI's OpenAI-compatible endpoint, serves them. They also run as [provider batches](/docs/features/batches/#vertex-ai-partner-and-open-models) there.
- **Vertex embeddings:**
  - up to 2048 texts, `dimensions` and `input_type` (`RETRIEVAL_QUERY`, `RETRIEVAL_DOCUMENT`...);
  - `gemini-embedding-*` models take one text per Vertex call, as Google documents, so a list of texts becomes one call per text, one after the other; other models take up to 250 texts per call;
  - text above the model's limit is rejected, not silently truncated;
  - with automatic pricing, `gemini-embedding-*` models are valued from the community cost map (which files them apart from the language models); `text-embedding-*` and the other models billed per 1,000 characters are not, since no token count measures them.
- **Pricing:** a Vertex AI connection is priced as the `vertex_ai` preset at every location, `global` included, whether or not it names `preset: vertex_ai`.
- **Listing:** Vertex does not list models, so discovery responds 422.
- **Request labels:** with `provider_request_labels`, generateContent calls to Vertex AI carry the caller's organization, team and key ID as labels for the Google Cloud bill; see [provider request labels](/docs/features/provider-request-labels/).

#### Vertex AI Priority PayGo

Priority PayGo is Google's pay-as-you-go tier with higher priority than standard traffic, at a higher price. Google asks for it with two request headers, not a body field. A Gemini on Vertex AI connection asks for it with `priority_paygo`, while the `vertex_priority_paygo` flag is on.

- **Where:** the `global` location and the `us` and `eu` multi-regions. A connection at another location with `priority_paygo` set is refused when the configuration loads.
- **What is sent:** on every `generateContent` and `streamGenerateContent` call of the connection (Chat Completions translated to Gemini, the native route, streams). Never on `:predict` (embeddings).
- **What is billed:** the answer names how Google served it in `usageMetadata.trafficType`. `ON_DEMAND_PRIORITY` is valued at the priority price. `ON_DEMAND` means Google downgraded the call to standard, and it is valued at the standard price. The request log records `service_tier: priority` for the first.
- **Downgrades happen.** Google downgrades when traffic is above the organization's limit or comes in bursts. In the run of 2026-11-29, 2 of 6 calls sent one after another were served at priority; spread traffic over the minute.

| `priority_paygo` | Headers sent | Effect |
| --- | --- | --- |
| `off` (default, also when omitted) | none | Standard pay-as-you-go |
| `on` | `X-Vertex-AI-LLM-Request-Type: shared` and `X-Vertex-AI-LLM-Shared-Request-Type: priority` | Priority PayGo only, never the project's Provisioned Throughput |
| `provisioned_first` | `X-Vertex-AI-LLM-Shared-Request-Type: priority` | Provisioned Throughput first, then Priority PayGo for the overflow |

The gateway owns these two header names on the connection: a fixed header of the same name in `providers[].headers` is replaced by the mode.

##### `vertex_priority_paygo` flag

| Field | Value |
| --- | --- |
| What it does | Sends Google's Priority PayGo request headers on the generateContent calls of every Gemini on Vertex AI connection that sets `providers[].priority_paygo` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each call of such a connection asks for Priority PayGo. Answers served at priority cost more and are valued at the priority price; downgraded answers are valued at the standard price |
| When off | No priority header is sent; `priority_paygo` is still validated when the configuration loads |
| Requires | A Gemini on Vertex AI connection at `global`, `us` or `eu`. For a budget to settle priority answers, its approved rate needs a `priority` tier (`quotas.rates[].service_tiers.priority`); otherwise such an answer stays held as unknown. Operator control |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/vertex_priority_paygo` when `feature_management` is on; applies to the next request |

```yaml
features:
  vertex_priority_paygo: true    # default false (operator control)
providers:
  - id: vertex-us
    protocol: gemini
    base_url: https://aiplatform.us.rep.googleapis.com/v1/projects/my-project/locations/us/publishers/google
    auth: {type: gcp_adc}
    priority_paygo: on           # off (default), on or provisioned_first
models:
  - id: chat-priority
    targets: [{provider: vertex-us, model: gemini-3.5-flash-lite}]
```

To serve some traffic at priority and the rest at standard, declare two connections to the same location, one with `priority_paygo: on`, and point each alias at the one it needs. In the console, **Providers → edit a Gemini connection → Vertex AI Priority PayGo** sets the mode; the API field is `provider.priority_paygo` of `PUT /api/v1/admin/providers/{id}`.

| Common failure | Cause and fix |
| --- | --- |
| `Vertex AI serves Priority PayGo at the global, us and eu locations only` | The connection is regional: use `global`, or the `us` or `eu` host |
| `Vertex AI location "us" is served by aiplatform.us.rep.googleapis.com` | The `us` and `eu` locations have their own hosts, not `us-aiplatform.googleapis.com` |
| Answers valued at the standard price | Google downgraded them (`trafficType: ON_DEMAND`); check the request log's `service_tier` |
| Budget holds stay `unknown` | The approved rate has no `priority` tier: add it at Google's published priority prices |

### Amazon Bedrock

The `bedrock` protocol translates Chat Completions to the Converse API and gives access to all of Bedrock's chat models (Claude, Llama, Mistral, Nova and others). The target's model is the Bedrock ID, such as `anthropic.claude-haiku-4-5:0` or a `us.…` inference profile.

- **Chat:**
  - stream, tools, `stop`, `max_tokens`, `temperature` and `top_p`;
  - images only as data URLs;
  - fields that Converse does not honor are rejected with 422.
- **Reasoning:** `reasoning_effort` becomes *thinking* on Claude and the model's own control on gpt-oss; it is returned in `reasoning_content`. In a family without that control, the response is 422.
- **Embeddings:** Titan Text (v1 and v2) and Cohere (v3 and v4), up to 512 texts per request, as `float` or `base64`. If part of the batch fails, the client receives the error, never an incomplete list.
- **Guardrails:** Bedrock Guardrails plugs in as an external guardrail ([guardrails](/docs/features/guardrails/)).
- **Messages, Responses and GenerateContent:** the same Converse adapter serves those routes through [protocol translation](/docs/features/protocol-translation/).
- **Usage:** prompt-cache reads and writes (`cacheReadInputTokens`, `cacheWriteInputTokens`) count in `prompt_tokens`, with `cached_tokens` for the reads and `cache_creation_tokens` for the writes.
- **Prompt caching:** on a Claude model, `cache_control` marks become `cachePoint` blocks, and `prompt_cache: {mode: auto}` places them when the client marks none; other models do not receive them ([prompt caching](/docs/features/prompt-caching/)).

#### Custom endpoint

By default a `bedrock` connection only accepts `https://bedrock-runtime.<region>.amazonaws.com`, so a configuration typo can never send an AWS credential elsewhere. To use a VPC interface endpoint, a corporate proxy or a test mock, state it explicitly in the YAML:

```yaml
providers:
  - id: bedrock-private
    protocol: bedrock
    base_url: https://vpce-0abc123-xyz.bedrock-runtime.us-east-1.vpce.amazonaws.com
    custom_endpoint: true
    auth: {type: aws_sigv4, region: us-east-1}
```

- **YAML only.** The admin API and the console cannot set `custom_endpoint`; a console edit of this connection (a rotated key, for example) keeps it only while the `base_url` stays the one in the YAML. The console shows the flag read only.
- **https is required.** `allow_insecure_http: true` accepts `http://` for local tests and mocks, and only on `localhost`, `127.0.0.1` or `host.docker.internal`.
- **The signing region is required** with `aws_sigv4`, since a custom host carries none. A Bedrock API key (`api_key_env`) also works.
- The URL may carry a path prefix, never a query, a fragment, user info, or a link-local or cloud metadata address. Redirects are never followed.
- **SigV4 signs the custom host and the full path.** The endpoint must accept the request as signed: a VPC interface endpoint does, and so does a proxy that verifies or re-signs it. A proxy that forwards to AWS unchanged, or strips a path prefix, breaks the signature. For an egress proxy that only relays traffic, keep the official `base_url` and set the HTTP proxy instead (`network.proxy_url_env`).
- Model discovery is not available on a custom endpoint, and the automatic price of the official host is not inherited.
- **Know the risk:** the host receives the signed request, which AWS accepts for several minutes, plus the session token; with an API key, it receives the key. Point it only at a host you control ([security](/docs/security/security/#cloud-credentials-and-custom-endpoints)).

### Cohere v2

The `cohere_v2` preset uses Cohere's native API:
- **chat** with stream, tools, `json_schema`, `reasoning_effort`, `documents` and citations;
- **embeddings** in batches of 96;
- **rerank.**

The `cohere` preset uses the OpenAI-compatible endpoint.

### SageMaker

The `sagemaker` protocol calls endpoints whose container speaks the OpenAI messages API (LMI, TGI, vLLM, llama.cpp). The target's model is the endpoint name, and authentication is IAM, with no static key. Chat only, with streaming.

```yaml
providers:
  - id: sagemaker
    protocol: sagemaker
    base_url: https://runtime.sagemaker.us-east-1.amazonaws.com
    auth: {type: aws_sigv4, region: us-east-1, credential: auto}
models:
  - id: chat-sagemaker
    targets: [{provider: sagemaker, model: meu-endpoint}]
```

### OCI Generative AI

The `oci` protocol calls Oracle Cloud's GENERIC models (Meta, OpenAI gpt-oss, Google, xAI), signing each request with an OCI CLI profile. The private key stays in the file. Chat only, without tools; OCI's Cohere models are rejected.

```yaml
providers:
  - id: oci
    protocol: oci
    base_url: https://inference.generativeai.sa-saopaulo-1.oci.oraclecloud.com
    auth: {type: oci_api_key, profile: DEFAULT}
models:
  - id: chat-oci
    targets: [{provider: oci, model: meta.llama-3.3-70b-instruct}]
```

### IBM watsonx.ai

The `watsonx` preset calls watsonx.ai's text chat and text embeddings APIs on IBM Cloud. Chat streams, takes tools and `response_format`, and reports usage. Embeddings take a string or a list of up to 1,000 strings.

What you need, from IBM Cloud:

1. An **IBM Cloud API key** (Manage, Access (IAM), API keys). Put it in the variable the connection names, `WATSONX_API_KEY` by default.
2. The **project ID** of a watsonx.ai project that has a watsonx.ai Runtime service associated (Project, Manage, General). It goes in `auth.project`.
3. The **region URL** of that project, such as `https://us-south.ml.cloud.ibm.com`, `https://eu-de.ml.cloud.ibm.com` or `https://jp-tok.ml.cloud.ibm.com`.

```yaml
providers:
  - id: watsonx
    preset: watsonx
    base_url: https://us-south.ml.cloud.ibm.com
    auth: {type: ibm_iam, project: 00000000-0000-0000-0000-000000000000}
models:
  - id: granite
    targets: [{provider: watsonx, model: ibm/granite-3-8b-instruct}]
  - id: granite-embed
    capabilities: [embeddings]
    targets: [{provider: watsonx, model: ibm/granite-embedding-278m-multilingual}]
```

The target model is the watsonx.ai model ID (`ibm/granite-3-8b-instruct`, `meta-llama/llama-3-3-70b-instruct`, `mistralai/mistral-large`). The gateway sends it as `model_id` with the project, and maps `tool_choice` `auto`, `none` and `required` to watsonx.ai's `tool_choice_option`. Fields watsonx.ai does not take are refused with `422` before any call, so nothing is billed for them.

Pricing comes from the community cost map, which publishes IBM's per-token rates under `watsonx` (`ibm/granite-3-8b-instruct` at US$0.20 per million tokens in and out). A model the cost map does not list needs a manual price book entry.

Common failures:

- **`502` "Provider unavailable", and nothing reaches watsonx.ai:** the API key exchange at IBM Cloud IAM failed. Check the key and that `api_key_env` names the variable that holds it. The gateway log says `provider_auth_failed` with the token endpoint's status.
- **An error from watsonx.ai naming the project or the model:** the project ID is wrong, the project has no watsonx.ai Runtime associated, or the model is not offered in the project's region. watsonx.ai's own message reaches the client.

### SAP Generative AI Hub (SAP AI Core)

The `sap_ai_core` preset calls an **orchestration deployment** of SAP AI Core. One deployment serves every model of the Generative AI Hub (OpenAI, Anthropic, Google, Mistral, Amazon, Meta and SAP models) with one schema, so one connection reaches all of them and the target model is the hub's model name. Chat streams, takes tools and `response_format`, and reports usage.

What you need, from the SAP BTP cockpit:

1. A **service key** of your SAP AI Core instance. It holds `clientid`, `clientsecret`, `url` (the token host) and `serviceurls.AI_API_URL`.
2. A **running orchestration deployment** in a resource group. Find its URL with the token and the resource group:

```bash
curl -s "$AI_API_URL/v2/lm/deployments?scenarioId=orchestration&status=RUNNING" \
  -H "Authorization: Bearer $TOKEN" -H "AI-Resource-Group: default"
```

The answer's `resources[].deploymentUrl` is the connection's `base_url`.

3. Put `clientsecret` in the variable the connection names (`AICORE_CLIENT_SECRET` by default), and `clientid` and `url` plus `/oauth/token` in `auth`.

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
models:
  - id: sap-gpt
    targets: [{provider: sap, model: gpt-4o}]
  - id: sap-claude
    targets: [{provider: sap, model: anthropic--claude-4-sonnet}]
```

Every call carries the `AI-Resource-Group` header: `default` unless `headers` sets another group. The gateway sends the messages as the prompt template and the sampling fields as the model's parameters, with model version `latest`. `tool_choice` other than `auto` is refused, since the orchestration service lets the model choose. The orchestration service reads `{{?name}}` in a message as a template placeholder.

SAP prices the hub in capacity units under your contract, and no public catalog lists per-token rates, so a model alias on this connection needs a [manual price book](/docs/features/automatic-pricing/) entry to be valued. Without one, its cost stays unknown.

### NVIDIA Triton Inference Server

The `triton` preset calls a Triton server you run, through its **generate extension**: `POST /v2/models/<model>/generate`, and `generate_stream` for streaming. It works with any model that takes a `text_input` input and returns `text_output`: the vLLM and TensorRT-LLM backends, an ensemble or a Python backend model. Chat only.

```yaml
providers:
  - id: triton
    preset: triton
    base_url: http://triton.internal:8000   # the HTTP port; default http://localhost:8000
models:
  - id: llama-triton
    targets: [{provider: triton, model: vllm_model}]   # the model's name in the repository
```

How a request is translated:

- **Prompt.** The text of the messages, a blank line apart, becomes `text_input`. The model's chat template is not applied, and tools, images and `tool` messages are refused with `422`.
- **Options.** The gateway reads the model's metadata (`GET /v2/models/<model>`, cached 5 minutes) and sends `max_tokens`, `temperature`, `top_p`, `seed`, `stop` and the penalties as inputs where the model declares them (`random_seed` and `stop_words` on TensorRT-LLM), and as request `parameters` otherwise, which the vLLM backend reads.
- **Output.** A model that declares `exclude_input_in_output` gets `true`, so the answer is only the completion. `stream` is set when the model declares it.
- **Usage.** A model that declares `return_num_input_tokens` and `return_num_output_tokens` (the vLLM backend) reports its token counts, which become the answer's usage. Other models report none, and the usage stays unknown rather than zero.

Authentication is `none` by default; a Triton behind a proxy that checks a token takes `bearer` or `header` with `api_key_env`. A self-hosted server has no published price; add a manual price book entry to value its calls.

If your Triton runs its **OpenAI-compatible frontend** (in beta, shipped in Triton's vLLM and TensorRT-LLM images, port 9000 by default), use a plain `openai` connection to `http://<host>:9000/v1` instead: the frontend applies the model's chat template and serves tools.

### Predibase

Predibase is not offered as a preset. Rubrik acquired it in 2025, and on 2026-11-29 `predibase.com` redirected to Rubrik Agent Cloud while the serving hosts (`serving.app.predibase.com`, `app.predibase.com`) had no DNS records. A connection to it would have nothing to reach. LoRAX, Predibase's open-source server, speaks the OpenAI API and works as an `openai` connection to `http://<host>:<port>/v1`.

### Media: image, speech, transcription and video

ElevenLabs (speech), Deepgram (transcription) and Stability, Replicate, Fal and Black Forest Labs (image) have adapters that translate the OpenAI routes (`/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/images/generations`). Whatever the provider does not accept is rejected before the call. Recraft already speaks the OpenAI format. The price per image, character or second comes from the catalog ([automatic pricing](/docs/features/automatic-pricing/)).

Speech has its own page: how a clip is streamed, cut and charged, voice discovery, and the Amazon Polly, Azure AI Speech and Gemini text to speech targets, each behind its own flag ([speech](/docs/features/speech/)).

Once Stability, Replicate, Fal or Black Forest Labs accepts an image (a task ID or an answer with the image), it is billed: if polling or reading the answer fails afterwards, the client gets an error and the request is **not** sent to the alias's next target. A refusal before acceptance (429, 5xx) still falls back. Replicate is asked to wait for the prediction (`Prefer: wait`) only as long as fits inside `network.response_header_timeout`, at most 60 seconds; with the default of 30 seconds the wait is 25.

Runway generates video as an asynchronous job: the gateway records the intent, returns the job, and the client follows it at `/v1/video-jobs`. See [asynchronous video](/docs/features/quota-video/).

```yaml
providers:
  - id: runway
    protocol: runway
    base_url: https://api.dev.runwayml.com/v1
    api_version: "2024-11-06"
    api_key_env: RUNWAY_API_KEY
models:
  - id: video-runway
    capabilities: [video]
    targets: [{provider: runway, model: gen4.5, paths: {video: /text_to_video}}]
```

### Seedream images on Volcengine Ark and BytePlus ModelArk

The `volcengine` and `byteplus` presets serve ByteDance's Seedream image models on `/v1/images/generations` and `/v1/images/edits`. Both regions speak one API, `POST /images/generations`, with the key as a Bearer token.

| Preset | Region | Base URL | Key |
| --- | --- | --- | --- |
| `byteplus` | International (BytePlus ModelArk, `ap-southeast`) | `https://ark.ap-southeast.bytepluses.com/api/v3` | `ARK_API_KEY` |
| `volcengine` | China (Volcengine Ark, `cn-beijing`) | `https://ark.cn-beijing.volces.com/api/v3` | `ARK_API_KEY` |

A key belongs to one region. To use both, give each connection its own variable with `api_key_env`.

```yaml
providers:
  - id: ark
    preset: byteplus
models:
  - id: seedream
    capabilities: [images, image_edits]
    targets: [{provider: ark, model: seedream-4-5-251128}]
```

The preset fills in the protocol (`openai`), the base URL and `api_key_env: ARK_API_KEY`. Keep `preset` on the connection: it is what turns on the edit mapping below. The model is the provider's model ID, or an inference endpoint ID (`ep-...`) of your account.

| Model | BytePlus ModelArk ID | Volcengine Ark ID |
| --- | --- | --- |
| Seedream 5.5 | `dola-seedream-5-5-261028` | `doubao-seedream-5-5-261028` |
| Seedream 5.0 pro | `dola-seedream-5-0-pro-260628` | `doubao-seedream-5-0-pro-260628` |
| Seedream 5.0 flash | `dola-seedream-5-0-flash-260915` | `doubao-seedream-5-0-flash-260915` |
| Seedream 5.0 lite | `seedream-5-0-260128` | not listed |
| Seedream 4.5 | `seedream-4-5-251128` | not listed |
| Seedream 4.0 | `seedream-4-0-250828` | `doubao-seedream-4-0-260415` |

The IDs are the ones each provider's model list showed on 2026-12-04; check the [BytePlus model list](https://docs.byteplus.com/en/docs/ModelArk/1330310) or the [Volcengine model list](https://www.volcengine.com/docs/82379/1330310) before you configure one.

**Generation.** The request passes through with only the model replaced, so the provider's own fields work as documented:

| Field | Values | Notes |
| --- | --- | --- |
| `prompt` | Text | Required |
| `size` | A preset the model lists (`1K`, `1.5K`, `2K`, `3K`, `4K`) or `<width>x<height>` | Width times height is at least 921,600 on Seedream 5.5, 5.0 pro, 5.0 flash and 4.0, and at least 3,686,400 on 5.0 lite and 4.5, where the provider refuses `1024x1024` |
| `image` | One URL or data URL, or a list | Reference images: up to 10 (Seedream 5.5, 5.0 pro, 5.0 flash) or 14 (5.0 lite, 4.5, 4.0) |
| `response_format` | `url` (default) or `b64_json` | A URL expires 24 hours after generation |
| `watermark` | `true` (default) or `false` | `true` stamps the image as AI generated |
| `sequential_image_generation` | `disabled` (default) or `auto` | Seedream 5.0 lite, 4.5 and 4.0: several related images in one answer |
| `sequential_image_generation_options.max_images` | 1 to 15, default 15 | Reference images plus generated images stay at 15 or fewer |
| `output_format` | `png` or `jpeg` | Seedream 5.5, 5.0 pro and 5.0 flash |

The API has no `n`, `quality` or `style`. Send one request per image, or use `sequential_image_generation` where the model has it. Sent anyway, they are ignored: a request with `n: 2` and `quality: high` returns one image, billed as one (checked against BytePlus ModelArk on 2026-12-04).

**Streaming.** A generation with `stream: true` passes through. The provider answers with server-sent events, one `image_generation.partial_succeeded` per image and an `image_generation.completed` event with `usage.generated_images`; the gateway prices the count in that last event.

**Edits.** The provider has no edit endpoint and takes no upload. The gateway turns an `/v1/images/edits` request into the same generation call: each `images[].image_url` reference, or each uploaded `image` / `image[]` file as a `data:image/<format>;base64,` URL, goes into `image`. Every other field passes through.

Refused with `422 unsupported_on_provider`, before any call:

- `mask` or `markup`: describe the region to change in the prompt instead;
- `n` other than 1;
- `stream: true`;
- an uploaded file that is not JPEG, PNG, WebP, BMP, TIFF, GIF, HEIC or HEIF.

The gateway's 8 MiB body limit for the image routes bounds an upload or a data URL; the provider itself accepts up to 30 MB per image. Send an `https` URL for a larger image.

**Prices.** No catalog prices these models per image, so add a [media price](/docs/features/pricing/#media-models-no-catalog-prices) for each model you serve. BytePlus ModelArk listed these prices per output image on 2026-12-04, with input images free:

| BytePlus model ID | USD per image |
| --- | --- |
| `dola-seedream-5-0-flash-260915` | 0.018 |
| `seedream-5-0-260128` | 0.035 |
| `seedream-4-5-251128` | 0.04 |
| `seedream-4-0-250828` | 0.03 |

```yaml
price_book:
  - provider_id: ark
    model_id: seedream-4-5-251128
    unit: per_image
    unit_price: "0.04"
    effective_from: "2026-12-04T00:00:00Z"
    source_url: https://docs.byteplus.com/en/docs/ModelArk/1544106
```

The gateway counts the images the answer delivers, whatever its size (a 1K image in `b64_json` is about 280 KiB). An image the provider refused inside a group answer carries an `error` instead of an image, is not billed by the provider and is not counted.

:::caution[Models with tiered prices]
Seedream 5.5 and 5.0 pro charge by output resolution and per input image, which one `per_image` price cannot express. Leave them without an entry and their cost stays unknown, or enter the highest tier and read the cost as an upper bound.
:::

Volcengine Ark prices in yuan (0.12 per image for Seedream 5.0 flash and 0.20 for Seedream 4.0 on 2026-12-04, from its [price list](https://www.volcengine.com/docs/82379/1544106)). The price book is in USD: convert at the rate your finance team uses and record the source.

## Advanced features

### All of a provider's models (wildcards)

An alias ending in `/*` exposes all of a provider's models without registering them one by one:

```yaml
models:
  - id: local/*
    targets: [{provider: local, model: "*"}]
```

With this, `local/Qwen/Qwen2.5-7B-Instruct` goes to the provider with the model `Qwen/Qwen2.5-7B-Instruct`.
- **Precedence:** an exact alias beats the wildcard, and among wildcards the longest prefix wins.
- **In the allowlist:** of a key or a team, `local/*` allows the whole prefix, and `local/modelo-x` allows a single model.
- **Pricing, fallback and quotas:** apply per concrete model.

#### `wildcard_aliases` flag

| Field | Value |
| --- | --- |
| What it does | Resolves wildcard aliases (an ID ending in `/*`) at run time |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | A request for `local/<model>` resolves through the `local/*` alias with the precedence above, and `/v1/models` and `/v1/model/info` list wildcard aliases |
| When off | Wildcard declarations stay valid, but no request resolves through them, including the literal wildcard ID, and they are not listed; ordinary aliases keep working |
| Requires | Nothing else |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/wildcard_aliases` when `feature_management` is on |

```yaml
features:
  wildcard_aliases: true
```

### Discover a connection's models

With `provider_model_discovery`, the console catalog lists what each connection serves, using the connection's own authentication:

- OpenAI-compatible: `{base_url}/models`;
- Anthropic and Gemini: each one's listing;
- Azure: the deployments;
- Bedrock: `ListFoundationModels`.

The `/v1/models` of a key with a wildcard also lists the concrete models.

#### `provider_model_discovery` flag

| Field | Value |
| --- | --- |
| What it does | Lists the models each configured connection serves, with its own authentication, and expands `provider/*` aliases in `/v1/models` |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | The console lists saved connections with `GET /api/v1/admin/catalog/models?source=connection` and tests new drafts with `POST` on the same endpoint. A key's `/v1/models` lists concrete models behind its wildcard aliases. A failing listing keeps the plain wildcard and is retried after a minute |
| When off | The connection listing answers `404 feature_disabled` (`Provider model discovery is disabled`), and `/v1/models` shows a wildcard alias as its own pattern only |
| Requires | `external_model_catalog` for the console listing, whose route it shares; nothing else for the wildcard expansion |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/provider_model_discovery` when `feature_management` is on |

```yaml
features:
  provider_model_discovery: true
```

### Fixed headers

`headers` sends non-secret headers on every call to the provider. Examples:
- `anthropic-workspace-id`, for Anthropic user keys;
- `OpenAI-Organization` and `OpenAI-Project`;
- the routing of a corporate gateway in front of the provider.

```yaml
providers:
  - id: anthropic
    preset: anthropic
    headers:
      anthropic-workspace-id: wrkspc_01ABC
```

Up to 16 headers. Credentials, tracing and AWS signing headers are rejected, and the values are visible to administrators: do not use them for secrets.

### Forwarded client headers

By default the gateway sends a provider only the headers it builds itself:

- the connection's credential and the content type;
- the trace context and `X-Request-Id`;
- the fixed `headers` above;
- two protocol headers on `anthropic` connections: `anthropic-version` from `api_version`, and the client's `anthropic-beta` when it is a well-formed list of feature names.

Nothing else the client sends reaches the provider, with one exception: the [realtime](/docs/features/realtime/) WebSocket handshake relays the client's headers (feature headers such as `OpenAI-Beta` travel with the upgrade). It leaves out hop-by-hop and WebSocket extension headers, `X-Forwarded-For`, and every credential, cookie, `X-Gateway-*`, `Proxy-*` and `x-amz-*` header, plus the connection's own `auth.header`.

`forward_client_headers` names the client headers to copy, as the client sent them, to a given provider:

```yaml
providers:
  - id: openai
    preset: openai
    forward_client_headers: [OpenAI-Beta, Idempotency-Key]
  - id: internal-router
    protocol: openai
    base_url: https://llm-router.example.com/v1
    forward_client_headers: [x-tenant-route]
```

| Field | Default | Contract |
| --- | --- | --- |
| `providers[].forward_client_headers` | empty: nothing forwarded | Up to 16 distinct header names (letters, digits and `-`, 1–64 characters, case-insensitive), each copied with all its values when the client sent it; a header the client did not send is not added |

Why an allowlist per provider: a header the client chooses can turn on provider features (`OpenAI-Beta`), select a tenant or route behind a corporate router, or attribute usage (`anthropic-workspace-id`). Each is a decision for one connection, not a default for every provider an alias may fall back to, so each provider lists only what it should receive.

What is forwarded and when:

- On every call to that provider made while serving the client's request on `/v1/...` or the native `/v1beta/...` routes:
  - each attempt, retries and fallbacks included (a fallback to another provider sends that provider's own list);
  - realtime connections;
  - the calls the gateway makes for that same request, such as a [provider guardrail](/docs/features/guardrails/) check, a semantic fallback or an automatic routing classifier, when their connection lists the header.
- Work the gateway runs on its own (model discovery, catalog refreshes, evaluations, batch items) carries no client headers.
- A value above 8 KiB (all values of the header together) is not forwarded, and the forwarded headers of one request stay under 8 KiB together: past that, further listed headers are left out. Load balancers in front of providers commonly refuse larger header blocks, and their refusal would trigger retries and fallbacks.
- Model discovery and catalog listings are shared by every caller, so they never carry a client's headers, even when a `/v1/models` request triggers the refresh.
- The exact and semantic answer caches include the forwarded values in their keys, so an answer produced for one value is never served for another; requests without forwarded headers keep their keys.
- The header is set before the connection's credential, so the credential always wins.

Names that are refused, at load time in the YAML and with 422 in the provider API and console, because forwarding them would let a client replace the gateway's credential, corrupt the request the gateway rebuilt, or break tracing and signing:

- credentials: `Authorization`, `Proxy-Authorization`, `x-api-key`, `api-key`, `x-goog-api-key`, `x-key`, `Ocp-Apim-Subscription-Key`, `X-Forwarded-Authorization`, and this connection's own `auth.header`;
- cookies: `Cookie`, `Set-Cookie`;
- hop-by-hop and proxy headers: `Connection`, `Keep-Alive`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade`, `Expect`, `Host` and every `Proxy-*`;
- framing and encoding: every `Content-*` and `Accept-Encoding` (the gateway rewrites the body and decodes compressed answers itself);
- tracing: `traceparent`, `tracestate`, `baggage`, `X-Request-Id`, `X-Correlation-Id`, `X-Idempotency-Key`;
- the gateway's own `X-Gateway-*` headers, `Sec-WebSocket-*`, every AWS signing header (`x-amz-*`) and `anthropic-version` (set from `api_version`);
- a name listed twice, a name that is also a fixed header (keep one source), and `anthropic-beta` on an `anthropic` connection: the gateway forwards it there after validation on the Messages and token-count routes, and only there (a Chat Completions or Responses request translated to Anthropic does not carry it).

:::caution[Forwarded values are not inspected]
Values are not inspected beyond size: whatever the client sends in a forwarded header reaches the provider, so list only headers the provider treats as preferences or routing, never as authority.

Some allowed names select whose account or project is billed or attributed (`OpenAI-Organization`, `OpenAI-Project`, `anthropic-workspace-id`, `x-goog-user-project`): forwarding one lets every client of the alias choose it among those the connection's credential can reach. Prefer a fixed `headers` entry for those, and forward them only when every client may make that choice.
:::

Changes apply on the next request, with no restart. The console's provider form has a **Forwarded client headers** field (one name per line) and the provider API takes `forward_client_headers`.

### HTTP version

`providers[].http_version` is `auto` (the default), `http1` or `http2`. With `auto` it is HTTP/2, except for the Google API, which goes over HTTP/1.1 because it responds faster that way under concurrency.

### Model server metrics

For a self-hosted model server (vLLM, llama.cpp), `providers[].metrics_path` opts the connection into the scrape of the server's own Prometheus metrics, which then appear in the gateway's `/metrics` and OTLP export with the connection ID as the `provider` label. It needs the [`provider_metrics_scrape` flag](/docs/features/observability/#provider_metrics_scrape-flag) (off by default).

`providers[].metrics_credential: true` also sends the connection's bearer secret with the scrape, for a server that protects its metrics with its key. The path is read on the host of `base_url` and never on another one. Setup, bounds and the series are in [Model server metrics](/docs/features/observability/#model-server-metrics).

### Model servers you host

To put llama.cpp, MLX, Ollama or vLLM replicas behind the gateway with health checks, routing by replica load and optional supervision, declare a [local inference](/docs/features/local-inference/) pool instead of one connection per replica. The connections such a pool derives (`<pool>-r<n>`) appear in this list and are changed through the pool, not here.

## Admin API routes

Every route below needs a console session or an admin Bearer token, the role's permission and, for writes, the `X-CSRF-Token` header; the full contract is in the [API reference](/docs/api/).

| Route | What it does |
| --- | --- |
| `POST /api/v1/admin/models/{id}/test` | Sends one minimal request through the gateway to the alias (a five-token chat or one embedding) and returns latency and result |

## See also

- [Capabilities](/docs/features/capabilities/): what each alias can serve.
- [Routing and resilience](/docs/features/feature-routing/): several providers on the same alias.
- [Automatic pricing](/docs/features/automatic-pricing/): each model's price, without a manual table.

## Multiple credentials on one connection

An optional [credential pool](/docs/features/provider-credentials/) names an explicit stable primary and statically authenticated alternatives. Separate runtime flags enable relative weights and response-signal cooldown only for qualified basic-text Chat execution; native/account-bound/unclassified paths retain primary. Pool metadata and write-only per-ID secrets use the existing provider API/console CAS and encrypted PostgreSQL persistence. Legacy single-secret providers remain unchanged. Primary changes are account-identity changes, not automatic resource migration; configured presence is not health.
