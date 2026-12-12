---
title: "Conditional target routing"
description: "Use targets.when to restrict which upstream connections may serve an alias for an authenticated key, its team and admitted usage tags, and, with request attr..."
---

Use `targets[].when` to restrict which upstream connections may serve an alias for an authenticated key, its team and admitted usage tags, and, with [request attributes](#request-attributes), for what the request itself carries: tools, images, streaming and its output limit. Conditions narrow destinations; they never grant model access, route scopes, team rights or budget.

## Enable and configure

`conditional_routing` defaults to **false** and can be managed through YAML, the feature API and **Settings & sources**. The example assumes existing provider connections `openai-primary` and `alternate`, plus permitted usage tags:

```yaml
features:
  conditional_routing: true
  usage_tags: true
usage_tags:
  allowed_values:
    region: [eu, us]
models:
  - id: chat-conditional
    capabilities: [chat]
    targets:
      - provider: openai-primary
        model: gpt-4o-mini
        when:
          team_ids: [team_platform]
          key_ids: [service_chat]
          tags:
            region: [eu]
      - provider: alternate
        model: alternate-model
        when:
          tags:
            region: [us]
```

The first target needs **both** the exact authenticated team and key IDs, and an admitted `region=eu` tag. Each key/team list accepts any one of its entries. Each tag value list accepts any one of its entries; every configured tag name must match. IDs are IDs, not display names, and are case-sensitive. A client cannot set its identity with `metadata`, a team header or a body field. Tags can be client-selected within the operator's taxonomy, so do not use a tag as proof of identity.

Team/key-only conditions do not need usage tags. Conditions with tags use the same bounded header, taxonomy and optional team defaults as [usage tags](/docs/features/usage-tags/). Missing or unpermitted inputs never become an unrestricted match.

### `conditional_routing` flag

| Field | Value |
| --- | --- |
| What it does | Typed target eligibility (`targets[].when`) from the authenticated key, its team and admitted usage tags |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | Each request is served only by targets whose conditions match, or that have none; with no eligible target the answer is `403 no_target_for_conditions` |
| When off | An alias that declares conditions answers `503 conditional_routing_disabled` before cache or provider; aliases without conditions route normally; stored conditions are kept and can still be edited |
| Requires | [`usage_tags`](/docs/features/usage-tags/#usage_tags-flag) for conditions on tags (without it such an alias answers `503 conditional_routing_tags_unavailable`); nothing else for key and team conditions. Editing in the console needs `admin_model_editor` and `models:manage`. The flag does not grant any permission |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/conditional_routing` when `feature_management` is on |

```yaml
features:
  conditional_routing: true
```

## Defaults and limits

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `targets[].when` | Absent: unconditional | When present, a nonempty object containing only the three fields below and `request`; explicit null is invalid | Makes the target eligible only for matching requests |
| `when.key_ids` | No key restriction | 1–32 unique exact IDs when present | The request's key must be one of them |
| `when.team_ids` | No team restriction | 1–32 unique exact IDs when present | The key's team must be one of them |
| Each ID | None | 1–256 UTF-8 bytes; nonblank, no surrounding whitespace or controls; historical dots/slashes remain literal | Compared exactly, case-sensitive |
| `when.tags` | No tag restriction | 1–8 names, each with 1–32 unique string values | Every name must match one of its values |
| Tag names/values | None | Existing usage-tag ASCII tokens, 1–64 bytes | Same tokens as [usage tags](/docs/features/usage-tags/) |
| Complete condition | None | At most 16,384 canonical JSON bytes, in addition to the existing model/configuration request bounds | Bounds one target's whole condition |
| `when.request` | No request restriction | A nonempty object of the five [request attributes](#request-attributes) | The request must have every attribute it names |
| `features.conditional_routing` | `false` | `true` or `false` | Runtime operator control; does not grant permission |

Lists, objects and strings cannot be empty or null. Unknown, duplicated or case-aliased fields, malformed types, expressions, regex and wildcards are rejected. The combined condition byte limit applies even when each individual list fits its limit.

:::caution[The request envelope has its own cap]
The full model-write JSON envelope also retains its 400 KiB (409600-byte) bound: combining maximum-size Codex instructions and several conditions can exceed that envelope even when every individual field validates. Keep the whole encoded request within that cap; the per-condition limit does not raise it.
:::

The API and console use the same typed definition, in parameter catalog **V19** (107 definitions) and later; the current console uses **V21** (109 definitions), with the same condition profile. Lower catalog selectors and the omitted V1 response do not include it.

## Request attributes

`when.request` narrows a target by what the request carries. Use it to keep requests that declare tools on the model that handles tools well, to send long answers to a model with a large output limit, or to keep streamed traffic on one connection. It is a list of fixed comparisons, like the rest of `when`: no expression, pattern or path.

```yaml
features:
  conditional_routing: true
  request_attribute_routing: true
models:
  - id: chat
    capabilities: [chat]
    targets:
      - provider: openai-primary
        model: gpt-4.1
        when:
          request: {tools: true}       # requests that declare tools
      - provider: alternate
        model: alternate-model
        when:
          request: {tools: false}      # every other request
```

Each target says both sides on purpose. A target without a condition stays eligible for every request, so leaving the second target unconditional would let it serve requests with tools as well.

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `when.request.tools` | Not compared | `true`, `false` | `true`: the request declares at least one tool (`tools` is a nonempty list, or `functions` on Chat Completions). `false`: it declares none |
| `when.request.images` | Not compared | `true`, `false` | `true`: the request carries image input in any turn, tool results included, or a part the gateway cannot tell is text. `false`: every part is plainly text, tool traffic, audio or a file |
| `when.request.stream` | Not compared | `true`, `false` | `true`: the request asks for a streamed answer (`stream: true`). `false`: it does not |
| `when.request.max_tokens_above` | Not compared | Whole number, 0 to 10,000,000 | The request sets an output limit greater than this number. A request that sets none does not match |
| `when.request.max_tokens_up_to` | Not compared | Whole number, 1 to 10,000,000, greater than `max_tokens_above` when both are set | The request sets no output limit, or one no greater than this number |

- **Every attribute you set must hold,** together with the key, team and tag conditions of the same target. An attribute you leave out is not compared.
- **The two limits split traffic with no gap.** `max_tokens_above: 4096` on one target and `max_tokens_up_to: 4096` on another cover every request once: a request without a limit goes with the second. Set both on one target for a range.
- **The output limit** is `max_completion_tokens` or, when that is absent or null, `max_tokens` on Chat Completions; `max_tokens` on Messages; `max_output_tokens` on Responses.
- **Where it is read:** Chat Completions, Messages and Responses. On every other operation (embeddings, realtime, token counting, native generateContent, passthrough, fine-tuning) nothing is read, and a target with a request condition is not eligible there. It is never treated as unconditional.
- **Images fail closed.** A part of a type the gateway does not know (a video, a new kind), a part with no type that carries media, an image handed over as a data URI and, on Responses, an image in a stored prompt's `variables` all count as images. A target with `images: false` is never chosen for a part that may be one; the price is that an unknown kind goes to the `images: true` target.
- **What never matches:** an output limit that is not a whole number of zero or more (`"2000"`, `1.5`, `-1`) matches neither threshold. With no other eligible target the request answers `403 no_target_for_conditions`; the provider would refuse such a value anyway.
- **Cost:** an alias without a request condition reads nothing. With one, the gateway reads the type of each content part and one number per request; it copies and keeps nothing, and makes no call.
- **Auto routes:** a request condition lives on the targets of the alias a router chooses, not on the router. To move image input between routed aliases, use [modality routing](/docs/features/auto-routing/#image-audio-and-file-input).
- **Upgrade:** nothing changes until an alias declares `when.request`. Turn the flag on before saving the first one.

### `request_attribute_routing` flag

| Field | Value |
| --- | --- |
| What it does | Typed request conditions on target eligibility (`targets[].when.request`): tools, images, stream and the output limit above or up to a number |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `false` |
| When on | A target with `when.request` serves only the requests that match it, on Chat Completions, Messages and Responses |
| When off | An alias that declares `when.request` answers `503 request_attribute_routing_disabled` before cache or provider, also when it is looked at as the home of a new stored object; other aliases are unchanged; stored conditions are kept and can still be edited |
| Requires | [`conditional_routing`](#conditional_routing-flag) (the configuration fails to load with `request_attribute_routing requires conditional_routing`). Editing in the console needs what conditional routing needs |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/request_attribute_routing` when `feature_management` is on |

```yaml
features:
  conditional_routing: true
  request_attribute_routing: true
```

In the console, **Model catalog → Edit routing** shows **Request attributes** under each target's eligibility: three choices of Any, Yes or No and the two limits. Through the API, send `when.request` in `PUT /api/v1/admin/models/{id}`; a member set to null, an unknown member or a member spelled in another case is refused with `400 invalid_model`.

## Why there is no policy language

A condition here is a typed list, not an expression, and that is true of every policy in m7gtw: team policies, guardrail policies, [MCP tool grants](/docs/features/mcp-execution/#argument-conditions), budgets and console roles. The gateway has no rule language, embedded policy engine, regular expression or wildcard in any of them. This is a decision, not a missing feature:

- **A condition can only narrow.** A typed list of key IDs, team IDs or tags, or a fixed comparison on the request, removes targets from what the caller may already use. An expression can be written to do the opposite by accident (a negation, a misplaced `or`), and nothing short of testing every input shows it.
- **Every condition has a bound you can read.** 32 IDs, 8 tag names, five request attributes, 16,384 bytes. The cost of checking one is a few map lookups, the same on every request. An expression's cost depends on what someone wrote.
- **A mistake is refused when you save, not found in production.** An unknown field, a wrong type or an ID that does not exist fails the load or the save with the reason. An expression that is valid and wrong is accepted.
- **The person reviewing is not the person who wrote it.** A list of teams reads the same to both. The console builds its editor from the same typed definition, so there is no second form of the rule to keep in step.
- **There is one source of truth.** Keys, teams and tags live in the gateway's database and change at run time. A policy engine would need a copy of them, pushed on every change or sent on every call.
- **Less code that decides who gets through.** A policy engine is a large dependency on the path that authorizes every request, with its own language, its own advisories and its own audit trail beside the gateway's.

When a condition you need cannot be expressed, the answer is a new typed field with its own bounds, not a language: say what the request carries, what should match and what must never match.

If you already run a policy server and want its rules applied to gateway traffic, [external authorization](/docs/features/external-authorization/) (Enterprise) asks it for one decision per request. That keeps the language where it already lives, outside the gateway, and the answer can only refuse.

## Selection, weights and fallback

A target without `when` is eligible for everyone who is otherwise authorized for the alias. A matching condition makes its target eligible; a nonmatching condition excludes it. There is **no implicit conditional-first priority**. Existing [weights and capacity](/docs/features/routing-and-admission/) and [strategies](/docs/features/routing-strategies/) choose among the eligible set, and fallback/retry cannot reintroduce an excluded target. Existing `target.tags` restrictions also apply.

An unconditional fallback remains eligible and can be chosen by the configured strategy. To enforce a restricted destination, do not add an unrestricted target that contradicts that restriction.

| Situation | Result |
| --- | --- |
| Alias has conditions but `conditional_routing` is off | 503 `conditional_routing_disabled`, before cache/provider |
| No target meets the conditions | 403 `no_target_for_conditions`, without reflecting rule or identity values |
| Required tag capture cannot be used | Refusal before provider; never ignore the tag dimension |
| Alias has no conditions | Existing routing behavior |
| Budget/profile cannot safely protect the resulting operation | Existing quota refusal; conditions do not bypass financial proof |

Selection precedes pricing, durable send and provider attribution. A genuinely single eligible destination may use an existing single-destination financial profile. The feature does not add a new retry/accounting protocol or authorize an uncertain paid replay.

## Cache and helper calls

Exact-cache identity includes the eligible target set, for both memory and remote storage. The stored key uses a private hash, not raw IDs or tags. Changing a condition/tag that changes the eligible pool cannot return an answer from another pool. Unchanged unconditional cache profiles keep their existing behavior.

Semantic answer caching is bypassed when either the answer alias or its embedding alias declares conditions. This preserves routing correctness; it does not claim conditional semantic-cache hits. Auto-router example indexes use a private contextual namespace for conditional embedding aliases and retain their existing bounded lifecycle.

Internal embeddings, classifiers and other alias-based helpers evaluate their own alias using the trusted in-process caller and their own admitted/default tags. They do not silently inherit a parent header that was not forwarded by the existing helper. A denied final destination may still follow earlier, visible and accounted helper work; do not treat every denied outer request as a guarantee of zero helper cost.

Identity follows the accepted authentication snapshot, including any explicitly enabled [managed-key cache window](/docs/features/managed-key-cache/). This feature does not promise a stronger identity freshness boundary than authentication provides.

## Stateful work and realtime

New resource creation and realtime connection establishment apply current eligibility. A new inference that uses a pinned conversation/response provider must also fit the currently eligible pool; it is refused rather than moved to another provider.

Existing signed resources remain bound to their owner and provider. Reading, deleting, polling or settling an already admitted resource does not reroute it because a condition changed. Realtime pins its provider at connection establishment; configuration changes affect new requests/connections, not the destination of an admitted socket. Existing live credential, ownership and quota checks remain applicable.

## API and console edits

Use **Model catalog → Edit routing**. Each target has typed conditions, with explicit key/team ID lists and tag/value lists. The editor preserves conditions on unrelated edits and derives its bounds from exact V19 metadata. Missing metadata or `target_condition_access.write` makes conditional editing unavailable; flag state and write permission are separate, so an authorized operator can stage a model while routing is disabled.

The existing `PUT /api/v1/admin/models/{id}` accepts the full model and reviewed global version. For example, with an existing administrative session cookie and CSRF token:

```bash
BASE_URL=http://localhost:8080
# COOKIE_JAR and CSRF_TOKEN come from the existing administrative login.
VERSION=$(curl --fail-with-body -sS -b "$COOKIE_JAR" \
  "$BASE_URL/api/v1/admin/config?parameter_catalog_version=19" | jq -r '.version')
jq -n --argjson version "$VERSION" '{
  version: $version,
  model: {
    id: "chat-conditional", capabilities: ["chat"],
    targets: [{
      provider: "openai-primary", model: "gpt-4o-mini",
      when: {team_ids: ["team_platform"], tags: {region: ["eu"]}}
    }]
  }
}' | curl --fail-with-body -sS -X PUT -b "$COOKIE_JAR" \
  -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' \
  --data-binary @- "$BASE_URL/api/v1/admin/models/chat-conditional"
```

PUT is a **complete replacement**: omitting `when` removes it; explicit null is rejected. A client that does not send back a target's `when` therefore removes its rule. Use the current editor or retain every target field when automating. `DELETE` reverts the model override to the reviewed YAML base, including its conditions, rather than patching an individual target.

Current identity/role, CSRF, captured version, whole-candidate validation and before/after feature-license checks apply to additions, edits, removals, disabled models and YAML restoration. Stale writes fail with `409`. Read-only inspection does not make Save available; a late response cannot restore lost authority. The fixed publication-only unpublish action remains a recovery action when it leaves conditions identical.

Rule IDs and raw predicates are private administration data. Team/public/hub projections do not expose them, and telemetry never records predicate arrays or raw condition values. Use normal request/trace IDs and existing routing/usage records to follow an admitted attempt.
