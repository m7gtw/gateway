---
title: "The cost of a request, in the answer's body"
description: "A new opt-in option writes the valued cost of a buffered answer into its JSON body, for applications whose SDK or pipeline never shows them the response headers."
date: 2026-12-04
author: team
category: article
tags: [configuration]
docs:
  - title: Response headers, in-band cost on buffered answers
    href: /docs/features/response-headers/#in-band-cost-on-buffered-answers
  - title: Response headers, in-band cost on streams
    href: /docs/features/response-headers/#in-band-cost-on-streams
  - title: Request events
    href: /docs/features/request-events/
draft: false
---

m7gtw already tells a client what a request cost: the `X-Gateway-Cost-USD` header on a buffered answer, the same header as a trailer after a stream, and `gateway_cost_usd` on a stream's final usage event. A buffered answer had the cost only in the header. Now it can carry it in the body too.

## Why the header was not enough

Most provider SDKs return the parsed body. Reading a header takes a second, raw-response call path that many applications never write. A pipeline that stores answers for later analysis usually stores bodies, and the header is gone by then.

## One option, one member

```yaml
server:
  response_headers:
    cost: true
    body_cost: true
```

`body_cost` is off by default and requires `cost`. With it on, a buffered JSON answer whose cost is known gains one top-level member, after the provider's own:

```json
{
  "id": "chatcmpl-1",
  "object": "chat.completion",
  "usage": { "prompt_tokens": 9, "completion_tokens": 4, "total_tokens": 13 },
  "gateway_cost_usd": "0.000017"
}
```

It is the header's value, from the same valuation, as a decimal string. It is the member name streams already use, so a client reads one field on both kinds of answer.

## What it never does

- **It never estimates.** No price, no reported usage or an error answer means no member. Unknown is never `0`.
- **It never touches the provider's fields.** The member sits at the top level, outside `usage`, and every other byte of the body stays as the provider sent it. `Content-Length` is the new body's length.
- **It never overwrites.** If the provider's body already has a `gateway_cost_usd`, the body is relayed unchanged.
- **It never rewrites what it cannot hold.** Streams, audio, compressed bodies and answers over 64 KiB pass as before.

## Trust the member only with its header

An answer whose body the gateway wrote carries `X-Gateway-Body-Cost: gateway_cost_usd`. A member of that name without the header did not come from the gateway: ignore it.

## Where it applies

The rule runs where the answer leaves the gateway, so it is the same on every route: Chat Completions, Responses, Messages, Gemini `generateContent`, embeddings, images and audio transcriptions are tested. With the option off, the gateway does no extra work and bodies are relayed byte for byte.

:::reproduce
The route tests run without a database, from a clone of the repository:

```sh
git clone https://github.com/m7gtw/gateway.git
cd gateway
go test ./internal/gateway -run 'BodyCost'
```
:::

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
