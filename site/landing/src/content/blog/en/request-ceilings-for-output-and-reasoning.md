---
title: "Request ceilings for output tokens and reasoning effort"
description: "Cap the output tokens and the reasoning effort of one request per organization, team, key and end user, and give requests without a model a default one."
date: 2026-12-04
author: team
category: article
tags: [configuration, feature-flags, budgets]
docs:
  - title: Request ceilings
    href: /docs/features/request-ceilings/
  - title: Request parameter policy
    href: /docs/features/request-parameter-policy/
  - title: Request ceilings in a Realtime session
    href: /docs/features/realtime/#request-ceilings-in-a-session
draft: false
---

A budget limits what a team spends over a month. It does not stop one request from asking for 128,000 output tokens or `xhigh` reasoning. With `request_ceilings` on, the gateway limits what a single request may ask for, by who is calling: the organization, the team, the key and the end user.

## The three ceilings

- `max_output_tokens`: a larger output limit is lowered to it, and a request without one gets it. It never raises a limit the client set lower.
- `reasoning_effort`: a higher effort is lowered to it, and so is each provider's own thinking control. It never turns reasoning on.
- `default_model`: fills `model` in a Chat Completions, Responses or Messages request that leaves it out. The alias is then access-checked, rate-limited and budgeted like one the client named.

```yaml
features:
  request_ceilings: true
request_ceilings:
  - organization: acme
    max_output_tokens: 8000
  - team: support
    reasoning_effort: low
    default_model: chat-default
  - key: ci-runner
    max_output_tokens: 2000
```

## The tightest level wins

A request collects the ceilings of its organization, team, key and end user. The smallest output cap and the lowest effort word apply, so a child never loosens its parent: a team set to 20,000 output tokens inside an organization set to 8,000 gets 8,000.

The ceiling is applied at admission, so the budget reservation and the guardrails see the capped request, and again on each attempt. A fallback to another target or a retry cannot raise it.

When a ceiling changed the request, the response carries `X-Gateway-Request-Ceiling`, for example `max_output_tokens=4000, reasoning_effort=low`. A default model that filled the request shows in `X-Gateway-Default-Model`.

## Where to set them

The YAML list above, the admin API and the console. In the console, the row menu of **Organizations**, **Teams** and **Virtual keys** has **Request ceilings**, with the subject's own values and the effective result. End users are set through the API and the YAML.

```bash
curl -X PUT https://gateway.example.com/api/v1/admin/teams/support/request-ceiling \
  -H "Cookie: $SESSION" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -d '{"version":0,"max_output_tokens":4000,"reasoning_effort":"low"}'
```

## Limits worth knowing

The end user is declared by the client, so an end-user ceiling only narrows. Put hard limits on the key, the team or the organization.

Native passthrough forwards the client's bytes unchanged, so it is refused with `422 request_ceiling_unsupported` for a caller with an output or effort ceiling. A [Realtime session](https://m7gtw.com/docs/features/realtime/#request-ceilings-in-a-session) is capped event by event.

The flag is off by default, requires nothing else and is in the Community edition. Ceilings stored from the console or the API need PostgreSQL; without it the YAML list applies alone.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
