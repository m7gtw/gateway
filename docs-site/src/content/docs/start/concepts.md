---
title: "Concepts"
description: "This page defines the vocabulary that appears in the console, the API and the configuration YAML. In short: apps call a model alias with a virtual key owned..."
---

This page defines the vocabulary that appears in the console, the API and the configuration YAML. In short: apps call a **model alias** with a **virtual key** owned by a **team**, and the gateway sends the call to a **provider**, under the **flags** that are on.

## Provider

A connection to an AI service: OpenAI, Anthropic, Bedrock, a vLLM on your network. It has:

- a **protocol**, the format it speaks: `openai`, `anthropic`, `gemini`, `bedrock`...;
- a **base URL**;
- a **credential**, which can be an environment variable, a file, a vault or the cloud identity.

There are 131 **presets**, prefilled connections for well-known providers. To connect one, see [Providers](/docs/features/providers/).

## Model (alias)

The name apps use in the `model` field, such as `chat-default`. An alias points to one or more **targets**, each a provider + provider model pair (`openai` + `gpt-4o-mini`). With more than one target, fallback and routing come into play. The app never needs to know which provider served it. To declare aliases, see [model aliases](/docs/features/model-aliases/).

## Capability

What an alias can do: `chat`, `responses`, `messages`, `embeddings`, `images`, `audio_speech`, `audio_transcriptions`, `video`, `rerank` and others. A request for a capability the alias does not declare is rejected with `422 capability_unsupported` (for chat, `Model does not support chat`). An alias that declares no capability serves `chat` only. [Capabilities](/docs/features/capabilities/).

## Virtual key

The credential an app uses to call the gateway, in place of the provider's key. It belongs to a **team** and defines which **models** and which **routes** (scopes such as `route:chat`) the app can use.

It can also expire, be revoked or be rotated without downtime. The gateway stores only the hash; the value appears once, at creation. [Access control](/docs/features/access-control/).

## Team and organization

The **team** is the unit of ownership and limits: keys, budgets, guardrail policies, eval datasets and captures belong to a team. The **team policy** is the ceiling on what any of its keys can do. **Organizations** group teams under a common model ceiling. [Organizations](/docs/features/organizations/).

## Console user and role

Who signs in to the console: the bootstrap token, named users or SSO (OIDC). The **role** defines what each one can see and change:
- global `admin` and `viewer`;
- `team_admin` and `team_viewer`, limited to their own teams;
- `operator` and `user`.

[Permissions](/docs/features/access-control/).

## Flag

A flag is the on/off switch of one feature, under `features` in the YAML. A flag that is off makes the feature not exist: its routes answer 404 (with the code `feature_disabled` on most), and its console menu disappears. Each flag's own section says exactly what changes.

- **Default:** a flag the YAML omits takes its compiled default, `false` for most; the shipped `config/gateway.yaml` turns several on. [Edition defaults](/docs/operate/edition-defaults/) lists them.
- **Changing it:** most flags also change at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/{id}`, when the `feature_management` flag is on. Startup flags, such as `ui`, `organizations` and `feature_management` itself, change only with a restart.

```yaml
features:
  model_info: true
```

The [flag reference](/docs/reference/inference-flags/) has the list.

:::note[A flag never grants permission]
A flag enables the behavior; who can use it is still decided by key, team and role.
:::

## Configuration: YAML and console

- The **YAML** (`config/gateway.yaml`) is the declarative base, versioned in your repository.
- The **console** and the admin API write **overrides** to PostgreSQL, with versioning and audit, and they can be reverted to the YAML.
- Secrets never live in the YAML: it only references the variable name.

## Request, `request_id` and trace

Every call gets a `request_id`, returned in the `X-Request-Id` header, and a W3C `traceparent`. Both travel all the way to the provider and appear in the logs, the audit and the traces. With either of them, you can reconstruct the whole journey. [Observability](/docs/features/observability/).

## Usage, valuation and budget

- **Usage:** the tokens and latency measured on each call.
- **Valuation:** the call's estimated cost, at the catalog price.
- **Budget and TPM:** limits in dollars and tokens that the gateway **reserves before** sending and settles afterwards, stopping the excess.

[Costs and pricing](/docs/features/feature-costs/).
