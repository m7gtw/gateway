---
title: "Your policy server can refuse gateway requests"
description: "An Enterprise flag asks a policy server such as Open Policy Agent for one decision per request. It fails closed, sends no content and can only refuse."
date: 2026-12-12
author: team
category: article
tags: [security, feature-flags]
docs:
  - title: External authorization
    href: /docs/features/external-authorization/
  - title: Why there is no policy language
    href: /docs/features/conditional-routing/#why-there-is-no-policy-language
  - title: Request events
    href: /docs/features/request-events/
draft: false
---

m7gtw has no policy language. Keys, team policies, organizations, rate limits and budgets are typed lists with bounds, checked when you save them. That is a decision we explain in the docs, and it stays.

Some teams already keep their authorization rules in a policy server, most often Open Policy Agent, and want model, tool and agent traffic to obey the same rules as everything else they run. For them there is a new Enterprise flag, `external_authorization`. The language stays where it already lives, outside the gateway. The gateway asks it one question per request.

## One question, asked last

```yaml
features:
  external_authorization: true
external_authorization:
  endpoint: http://127.0.0.1:8181/v1/data/m7gtw/authz/allow
  timeout: 100ms
```

For every client request that counts in a key's limits, the gateway sends one `POST` in the shape of the Open Policy Agent Data API and reads `result`.

The service is asked last: after the key was authenticated and the gateway's scopes, team policy, organization ceiling, concurrency caps and rate limits admitted the request. Two things follow.

- **It can only narrow.** A request the gateway refuses on its own is never sent to the service, and an allow adds nothing to what the gateway's policies already decided.
- **A refused request has counted.** It took its place in the key's limits like all traffic, so a client that keeps sending refused requests spends its own quota.

## What the service is told

The input is typed and holds no content: the request ID, the key and its kind, the principal, the team, the organization, the operation, the HTTP method, the route's pattern and the admitted usage tags.

There is no prompt in it, no body, no header, no client address and no tool argument. The model alias is not in it either, because the decision is taken before the body is read. Content stays with guardrails and model access with model lists.

## It fails closed

Only the boolean `true` allows, as `{"result": true}` or `{"result": {"allow": true}}`. Any other answer refuses with `403 external_authorization_denied`, including an undefined rule.

No decision refuses too: a timeout, a failed connection, a redirect or a status other than 200 answers `503 external_authorization_unavailable`. There is no setting that lets requests through when the service is down, so run it where the gateway always reaches it. A sidecar on loopback is the usual choice, and the only place where plain `http` is accepted.

The flag and the block are boot trust. They are set in YAML and change with a rollout: the console and the API can neither turn the check off nor point it at another service.

## Where to look afterwards

Each request event carries `external_authorization` with the decision and how long it took. The docs page has an example policy that refuses MCP tool calls from teams outside a list, with the four commands to try it.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
