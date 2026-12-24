---
title: "Enforced system prompt"
description: "An enforced system prompt attaches a reviewed prompt registry publication to a Chat alias with models.system_prompt, and the gateway applies it even when the..."
---

An enforced system prompt attaches a reviewed [prompt registry](/docs/features/prompt-registry/) publication to a Chat alias with `models[].system_prompt`, and the gateway applies it even when the client does not request a template.

- The default `replace` mode removes client system and developer messages, then inserts the published system messages before the rest of the conversation.
- `prepend` keeps the client's system and developer messages after the published ones.

:::caution[What it does not guarantee]
This controls the request sent to a provider; it does not guarantee model obedience or keep instructions secret from a model's output.
:::

## Configure and publish

The shipped profile enables `features.system_prompt` and `features.prompt_registry`. To apply a system prompt, publish a revision and bind it to a Chat alias. The registry requires the console and PostgreSQL.

Use the registry to create and publish a **static, system-only** `flat_strings_v1` prompt, owned by an existing active team. No variables or typed input schema are accepted in this policy profile.

```yaml
features:
  ui: true
  prompt_registry: true
  prompt_management: true
  system_prompt: true
prompts:
  - id: support-policy
    team: team_platform   # replace with your existing team's ID
    name: Support policy
    schema_profile: flat_strings_v1
    messages:
      - role: system
        content: Answer clearly and identify uncertainty.
    variables: {}
models:
  - id: support-chat
    capabilities: [chat]
    system_prompt:
      prompt_id: support-policy
      owner_team: team_platform
      revision: 1         # the actual current published revision
      position: replace
    targets:
      - provider: openai  # an existing configured connection
        model: gpt-4o-mini
```

### Publish, then reference the exact revision

YAML stages the reference, but does not publish a draft automatically.

1. Publish the prompt in **Prompt registry**.
2. Confirm its revision.
3. Use that exact revision in the alias's `system_prompt.revision`.

A new publication requires updating the reference; the gateway refuses a stale reference instead of silently using different instructions. A YAML base change likewise requires the registry's normal publication/review flow.

### Ownership

The authenticated key must belong to `owner_team`, and that team must own the prompt. A supplied team name, metadata field or header cannot change this ownership.

The policy does not grant model access or a prompt-content read scope. Existing authorization, plans, guardrails and quota ceilings still apply.

### `system_prompt` flag

| Field | Value |
| --- | --- |
| What it does | Enforces a published, team-owned, static system prompt on Chat aliases that declare `models[].system_prompt`. |
| Edition | [Community](/docs/operate/editions/) |
| Default | `true` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Each request on a bound alias checks the current publication and active owner in PostgreSQL before it is served, and the injected messages count in guardrail input and the token/cost reservation. Semantic answer caching is bypassed for the alias. |
| When off | A request on an alias that declares a binding is refused before the provider ("a disabled policy/registry prerequisite"). |
| Requires | `prompt_registry` (which requires `ui`); the gateway refuses to start with `system_prompt` on and `prompt_registry` off |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/system_prompt` when `feature_management` is on |

```yaml
features:
  system_prompt: true
```

## Parameters and defaults

| Parameter | Default | Accepted value |
| --- | --- | --- |
| `features.system_prompt` | `false` | Operator feature switch; requires `prompt_registry` |
| `models[].system_prompt` | Absent | Optional reference; explicit null is invalid |
| `prompt_id` | Required | Existing registry ID, 1–64 ASCII characters, starting with a letter or digit; remaining characters may include `.`, `_`, `-` |
| `owner_team` | Required | Exact nonempty registry team ID, up to 128 UTF-8 bytes |
| `revision` | Required | Integer 1–100 asserting the current published revision |
| `position` | `replace` | `replace` or `prepend` |
| `playground_mcp_servers` | Empty | Up to eight distinct MCP server IDs to offer in Agent builder’s Chat test. Tests still use live server and tool grants. |

Unknown, duplicate, case-aliased or incorrectly typed fields are rejected. The reference contains no prompt text or variable values. Existing registry bounds govern static text, messages and rendering. Existing model-write/request size limits continue to apply.

### `replace` and `prepend`

`prepend` retains client system/developer messages after the published system messages. Choose it only when keeping those instructions is intentional; conflicting messages remain possible.

Neither mode changes user, assistant, tool or multimodal message members. Malformed or ambiguous messages are refused rather than inspected one way and forwarded another.

## Supported routes and composition

This profile requires an alias with **only the `chat` capability**. It supports streaming and non-streaming Chat, including the existing Chat encoders for Anthropic and Gemini.

Native Messages, Responses, GenerateContent, realtime, media and resource routes do not acquire this policy implicitly; incompatible alias declarations are rejected.

### Auto-routing

An alias with `auto_route` cannot also declare this policy. A concrete destination chosen by an auto-router may declare it; it is applied after destination selection, before its guardrails, token/cost reservation and provider call.

Earlier helper/classifier calls use their own configured aliases and policies. They do not inherit a parent's private prompt or an applied marker.

### Semantic fallbacks

An enforced alias's semantic fallback destinations must carry the **same normalized reference**, including revision, owner and position. This prevents a context-window or content-policy fallback from escaping mandatory instructions.

- Fallback starts from the original client messages and applies the destination policy once.
- An unbound source may fall back into an enforced destination, subject to its ownership and access checks.

To change the API revision of a fallback pair sequentially:

1. Temporarily remove the fallback edge.
2. Update both references.
3. Restore the edge once they match.

The individual protected aliases remain enforced throughout. Exact current-publication assertions can refuse traffic while the new publication/reference is being coordinated; no zero-downtime publication switch is promised.

### Aliases and other controls

`alias_of` inherits the canonical alias's policy; it cannot override it. Conditions, rate limits, provider selection and existing financial proof still apply independently.

## Failure, cache and privacy

The gateway checks the current publication and active owner in PostgreSQL before serving the protected request, including before any cache answer.

- Deleted, disabled, unpublished, changed-base, invalid-shape and stale-revision prompts never fall back to an older draft or cached copy.
- Foreign or missing caller teams are denied without exposing private prompt content.
- A disabled policy/registry prerequisite or unavailable storage refuses the request before the provider.

### Guardrails, quotas and cache

Injected messages are included in guardrail input and token/cost reservation. The original raw request fast path is invalidated so the provider receives the same effective messages that those controls evaluated.

Semantic answer caching is bypassed for an enforced answer alias. Existing exact-cache profiles remain embeddings/moderations only and cannot declare this Chat policy.

### Who sees the binding

References are visible only in private global model administration. Team/public model inventories and the public hub exclude them.

Request/trace IDs correlate normal logs and usage; telemetry does not record prompt text or raw policy values. Optional captured-content behavior retains its separate explicit consent and access controls.

## Console and API

Use **Model catalog → Edit routing → System prompt**. A global administrator can select an active published registry entry and review its owner/revision and mode. The picker reads inventory metadata, not template text.

Publication alone does not certify a static system-only template. Saving validates the reference and model compatibility. Publication, active ownership and static content are checked on every inference; a successful Save does not certify readiness.

### Who may change a binding

Adding, changing, removing or restoring a different binding requires a global administrator. An operator may preserve an identical normalized binding while making an otherwise authorized model edit; applicable license checks still apply.

Omitting `position` is equivalent to `replace` for that comparison. The fixed publication-only unpublish operation preserves the binding and its existing recovery behavior.

### The model API

The existing model API accepts the same reference inside the complete `model` object in `PUT /api/v1/admin/models/{id}`. No new endpoint is needed.

1. Fetch the current global configuration version first.
2. Send the complete model. PUT is a full replacement: omitting `system_prompt` removes it, and therefore requires binding-change authority.
3. On a version conflict (`409`), reload and review instead of overwriting another change.

DELETE restores the YAML model and its reviewed binding.

### Parameter catalog versions

This finite profile is in parameter catalog V20 (108 definitions) and later; the current console uses V21 (109 definitions), with the same prompt contract. Lower selectors and the default V1 do not include it.

`system_prompt_access.write` describes binding-write authority independently of whether the operational flag is enabled. Missing metadata/capability never enables an editor by guesswork.

## Recovery

Back up the configuration and database. To restore service after publication changes, publish/review the intended static revision and update the alias reference with a current version.
