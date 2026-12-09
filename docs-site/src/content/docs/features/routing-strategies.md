---
title: "Cost, occupancy, tags and semantic fallbacks"
description: "Four ways to decide which target serves a request, beyond the declared order and weights:"
---

Four ways to decide which target serves a request, beyond the declared order and [weights](/docs/features/routing-and-admission/):

| Feature | What it does | Flag |
| --- | --- | --- |
| `cost` strategy | Tries the cheapest target first | `routing_strategies` |
| `least_busy` strategy | Tries the target with the fewest in-progress requests first | `routing_strategies` |
| Tag routing | Reserves targets for requests with certain tags (for example, enterprise customers) | `tag_routing` |
| Semantic fallbacks | Sends to another alias when the request exceeds the context or hits the content policy | `semantic_fallbacks` |

## Flags that turn the strategies on

### `routing_strategies` flag

| Field | Value |
| --- | --- |
| What it does | Applies an alias's `routing_strategy`: `cost` (cheapest resolved price first) or `least_busy` (fewest in-flight requests first) |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Stateless calls of an alias with `routing_strategy: cost` or `least_busy` try targets in that order; stateful calls keep the declared order; the routing status (`GET /api/v1/admin/routing-status`) reports the flag |
| When off | Every alias uses the declared target order; `routing_strategy` is still validated but not applied |
| Requires | Nothing else. With [plans](/docs/features/entitlements/), an alias that sets `routing_strategy` needs the team's `routing_strategies` entitlement |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/routing_strategies` when `feature_management` is on |

```yaml
features:
  routing_strategies: true
```

### `tag_routing` flag

| Field | Value |
| --- | --- |
| What it does | Reserves targets with `targets[].tags` for requests whose usage tags (header and team defaults) carry them; untagged targets are the general pool |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | Tagged targets serve only matching requests; with no eligible target the answer is `403 no_target_for_tags` |
| When off | `targets[].tags` is ignored for routing: every target of the alias serves every request |
| Requires | [Usage tags](/docs/features/usage-tags/#usage_tags-flag) so requests carry tags; a target tag must be a permitted usage tag (validation) |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/tag_routing` when `feature_management` is on |

```yaml
features:
  tag_routing: true
```

### `semantic_fallbacks` flag

| Field | Value |
| --- | --- |
| What it does | Retries a chat request once on `context_window_fallback` or `content_policy_fallback` when the provider refuses it for context length or content policy |
| Edition | [Community](/docs/operate/editions/) |
| Default | `false` when omitted (compiled default); the shipped `config/gateway.yaml` sets `true` |
| When on | One second attempt on the fallback alias, admitted like a direct request of the same key and recorded as a separate request (`<request id>.fallback`) |
| When off | The provider's refusal comes back to the client unchanged; the fallback fields are kept in the configuration but not used |
| Requires | Nothing else. With [plans](/docs/features/entitlements/), an alias with a fallback needs the team's `semantic_fallbacks` entitlement |
| Change it | YAML; at run time from the console (**Settings & sources**) or `PUT /api/v1/admin/features/semantic_fallbacks` when `feature_management` is on |

```yaml
features:
  semantic_fallbacks: true
```

## Parameters

| Parameter | Default | Allowed values | Effect |
| --- | --- | --- | --- |
| `models[].routing_strategy` | `ordered` | `ordered`, `cost`, `least_busy` | Target order for stateless calls; `cost` and `least_busy` need two or more targets and no weights, `latency_routing` or `auto_route` |
| `targets[].tags` | none | Map of usage tag name to value, at most 8 per target; each pair must be a permitted usage tag (`usage_tags.allowed_values`) | Reserves the target for requests carrying every listed name and value |
| `models[].context_window_fallback` | none | Another chat alias, not auto-routed and not a wildcard | Alias that serves a request too long for the model's context window |
| `models[].content_policy_fallback` | none | Another chat alias, not auto-routed and not a wildcard | Alias that serves a request the provider refused for its content policy |

A configuration that breaks these rules fails to load with, for example, `model "chat": routing_strategy "cost" needs two or more targets and no weights, latency_routing or auto_route` or `model "chat": fallback "chat" must be another chat alias that is not auto-routed or a wildcard`.

## By cost or by occupancy

```yaml
features:
  routing_strategies: true
models:
  - id: chat
    routing_strategy: cost        # or least_busy; ordered is the default
    targets:
      - {provider: openai, model: gpt-4.1-mini}
      - {provider: groq, model: llama-3.3-70b-versatile}
```

- **`cost`:** the lowest-priced target goes first. The price is input + output per million tokens, from the price book or [automatic pricing](/docs/features/automatic-pricing/). A target without a price goes last.
- **`least_busy`:** the target with the fewest in-progress requests on this replica goes first. It is the default of the alias a [local inference](/docs/features/local-inference/) pool generates, where a replica that is not ready goes last.
- The other targets remain as fallbacks, in the strategy's order.

In the console, the model editor shows the **Routing strategy** section when the alias has two or more targets and no weights.

Limits:
- requires two or more targets;
- does not combine with weights, [latency](/docs/features/latency-routing/) or [automatic routing](/docs/features/auto-routing/);
- the Responses route keeps the declared order.

## By tags

Useful for giving a group of customers a dedicated deployment without creating another alias:

```yaml
features:
  tag_routing: true
models:
  - id: chat
    targets:
      - {provider: dedicated, model: gpt-4.1, tags: {tier: enterprise}}
      - {provider: shared, model: gpt-4.1}
usage_tags:
  allowed_values: {tier: [enterprise, free]}
  defaults_by_team: {acme: {tier: enterprise}}
```

`targets[].tags` reserves a target for requests whose usage tags carry every listed name and value. Tags come from the `X-Gateway-Tags` header and from the team defaults (see [usage tags](/docs/features/usage-tags/)).
- Targets whose tags match the request's come first.
- Targets without tags form the general pool.
- With no eligible target, the response is `403 no_target_for_tags`.

In the console, each target has the **Reserved for tags** field.

## Semantic fallbacks

A request too long for the model, or refused by the provider's content policy, can go on to another alias instead of coming back as an error:

```yaml
features:
  semantic_fallbacks: true
models:
  - id: chat
    context_window_fallback: chat-long    # context overflow
    content_policy_fallback: chat-safe    # refusal by content policy
    targets: [{provider: openai, model: gpt-4.1-mini}]
```

- `context_window_fallback` names the alias that serves a request too long for the model's context window, and `content_policy_fallback` the alias that serves a request the provider refused for its content policy; both need `semantic_fallbacks`.
- The second attempt happens only once. Its answer carries `X-Gateway-Fallback: <kind>:<alias>` (`context_window:chat-long`).
- Other 400 errors come back as they were.
- With `targets[].max_input_tokens` declared, a request clearly too long for a target is caught **before** it is sent: the target is skipped without a provider call, the next target is tried, and when none is left the request goes to `context_window_fallback` the same way. See [context window check before dispatch](/docs/features/context-window-check/).

The fallback alias is admitted exactly like a direct request of the same key, so a fallback can never reach a model, budget or plan the key could not reach on its own:

| Check on the fallback alias | Applies when |
| --- | --- |
| The key's `allowed_models` (and access groups) | Always |
| The team policy | [`team_policy_enforcement`](/docs/features/access-control/#team_policy_enforcement-flag) is on |
| The organization ceiling | [`organizations`](/docs/features/organizations/#organizations-flag) is on |
| Plan entitlements for the alias's features (routing strategy, retries, semantic cache and so on) | [`feature_plan_entitlements`](/docs/features/entitlements/#feature_plan_entitlements-flag) is on |
| Rate limits, including per end user | [`rate_limits`](/docs/features/rate-limits/#rate_limits-flag) / [`end_user_rate_limits`](/docs/features/rate-limits/#end_user_rate_limits-flag) are on |
| Budgets and TPM/TPD, including model, team and end-user policies, with an approved rate for the fallback's target | [`budget_limits`](/docs/features/budgets-and-tpm/#budget_limits-flag) / [`tpm_limits`](/docs/features/budgets-and-tpm/#tpm_limits-flag) are on |
| Input guardrails of the fallback alias | [`guardrails`](/docs/features/guardrails/#guardrails-flag) is on |

The second attempt carries the client's `X-Gateway-End-User`, `X-Gateway-Session-Id`, `X-Gateway-Tags`, `X-Gateway-Cache` and `X-Gateway-Timeout-Ms` headers, so end-user and tag budgets, tag-reserved targets, cache directives and the client's timeout apply to it too. It is a separate request in usage and budgets, with the request ID `<request id>.fallback`. The refused first attempt keeps its own record and reservation under the usual rules.

When the fallback alias gets no provider answer, there is no fallback. That covers a refusal by the gateway before dispatch (access, plan, rate limit, budget, guardrail, quota or policy storage unavailable) and a provider that could not be reached or timed out. The client then gets the original provider error unchanged, which names the real cause (the prompt is too long, the content was refused), and the header `X-Gateway-Fallback-Refused: <kind>:<code>` with the gateway code of the refusal:

```http
HTTP/1.1 400 Bad Request
X-Gateway-Fallback-Refused: context_window:model_forbidden

{"error":{"code":"context_length_exceeded","message":"This model's maximum context length is 8192 tokens"}}
```

Common codes are `model_forbidden` (key, team policy or organization), `entitlement_forbidden`, `rate_limit_exceeded`, `quota_exceeded` (see [budgets and TPM](/docs/features/budgets-and-tpm/)), `guardrail_blocked`, `quota_unavailable`, `upstream_error` and `request_timeout`. The header never names the fallback alias, which the key may not be allowed to know. The refusal is also logged as `semantic_fallback_refused` with the kind and code. If the fallback's provider answers with an error, that answer is returned as it is, with `X-Gateway-Fallback`.

## See also

- [Weights and per-target capacity](/docs/features/routing-and-admission/).
- [Automatic routing](/docs/features/auto-routing/): choosing the alias by the request's content.
- [Circuit breaker](/docs/features/resilience/): taking a failing target out of rotation.
