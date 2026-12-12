---
title: "An auto route keeps a conversation on its model"
description: "Semantic and complexity auto routes can hold a session on the tier or route that served it, so a short follow-up no longer drops to a cheaper model."
date: 2026-12-12
author: team
category: article
tags: [routing, feature-flags]
docs:
  - title: Session hold
    href: /docs/features/auto-routing/#session-hold
  - title: Session hold settings
    href: /docs/features/auto-routing/#session-hold-settings
  - title: Shared routing state
    href: /docs/features/routing-and-admission/
draft: false
---

An auto-routed alias decides each request on its own. In a conversation that has a cost nobody asked for. After a hard question, the follow-up is often five words long. Alone, it scores `simple`, so the router sends it to the small model. That model has never seen the conversation, and a provider's prompt cache is per model: the whole context is paid for again, and once more when the next long question goes back up.

With the new Community flag `auto_route_session_hold`, a semantic or complexity auto route can hold a session where its earlier requests were served. A session never routes down while its hold lives.

## Turn it on

```yaml
features:
  auto_routing: true
  auto_route_session_hold: true
models:
  - id: auto
    auto_route:
      strategy: complexity
      default: small
      tiers: {simple: small, complex: mid, reasoning: big}
      session: {}
```

The client sends one value per conversation in `X-Gateway-Session-Id`. Every setting has a default: the header name, a lifetime of one hour after the session's last request, and 10,000 sessions tracked per replica for the alias.

## Two modes

- **`hold_highest`** is the default on a complexity router. The session is served by the highest tier any of its requests reached. A request that scores higher still moves the session up, and it stays there.
- **`pin_first`** keeps the session on the first tier or route decided for it. It is the only mode on a semantic router, because routes have no order. A pinned request runs no scoring, no embedding call and no classifier call, so the hold also removes the router's own cost from every turn after the first.

On a semantic router a session is pinned by the first request that matches a route. A greeting that falls to the default pins nothing.

## What a hold never does

- It never widens access. A held alias the key may not call is not served, and the request is decided on its own.
- It never keeps an input move. With modality routing on, an image sent to a session held on a text-only alias moves that one request.
- It never crosses a boundary. A hold belongs to the session value under one key, one team and one organization.

## Where it is kept

A hold is one small record per session, in a bounded table on each replica. With `shared_routing_state` on, it is shared across replicas and survives restarts. The stored row is a keyed digest and 32 opaque bytes: it names no session, key or model.

The response says when the hold chose the alias: `X-Gateway-Auto-Route-Reason: session_hold`, and the same word in the request log. The routing status page counts the sessions held and the requests that came without a session header, so a client that forgot the header is visible. In the model editor, **Test routing** has **As a session holding**, which shows what a request of a held session would get without writing anything.

The `trajectory` strategy keeps its own holds, which move with what an agent's tools return.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
