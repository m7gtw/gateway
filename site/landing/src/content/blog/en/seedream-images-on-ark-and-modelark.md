---
title: "Seedream images through the gateway, edits included"
description: "The Volcengine Ark and BytePlus ModelArk presets now serve Seedream on both image routes, with edits mapped to the provider's one endpoint and a price per image."
date: 2026-12-04
author: team
category: article
tags: [providers, configuration]
docs:
  - title: Providers, Seedream images
    href: /docs/features/providers/#seedream-images-on-volcengine-ark-and-byteplus-modelark
  - title: Pricing, media models no catalog prices
    href: /docs/features/pricing/#media-models-no-catalog-prices
  - title: Image generation and edits
    href: /docs/features/image-generation/
draft: false
---

ByteDance's Seedream image models are sold in two places: Volcengine Ark in China and BytePlus ModelArk elsewhere. The gateway's `volcengine` and `byteplus` presets now serve them on `/v1/images/generations` and on `/v1/images/edits`.

## One endpoint, two routes

Both regions speak one API: `POST /images/generations`, with the key as a Bearer token and an answer in the Images API's own shape. A generation therefore passes through with only the model replaced, and the provider's fields (`size: "2K"`, `watermark`, `sequential_image_generation` on the models that have it) work as documented.

Edits are different. The provider has no edit endpoint and takes no upload: the images to change travel in the generation body's `image` field, as URLs or data URLs. The gateway does that rewrite. Each `image_url` reference, or each uploaded file, becomes one entry of `image`. Keep `preset` on the connection: it is what turns this mapping on.

```yaml
providers:
  - id: ark
    preset: byteplus
models:
  - id: seedream
    capabilities: [images, image_edits]
    targets: [{provider: ark, model: seedream-4-5-251128}]
```

What the API cannot do is refused with `422 unsupported_on_provider` before any call: a `mask` or `markup`, `n` other than 1 and a streamed edit.

## A price per image

No public catalog prices these models per image, so the cost comes from a media entry of the price book, read while `manual_price_catalog` is on (the shipped configuration has it on). On 2026-12-04 BytePlus listed Seedream 4.5 at $0.04 per output image, with input images free:

```yaml
price_book:
  - provider_id: ark
    model_id: seedream-4-5-251128
    unit: per_image
    unit_price: "0.04"
    effective_from: "2026-12-04T00:00:00Z"
    source_url: https://docs.byteplus.com/en/docs/ModelArk/1544106
```

The gateway counts the images an answer delivers. In a group answer, an image the provider refused carries an `error` instead of an image: the provider does not bill it, and the gateway does not count it.

:::caution[Tiered models]
Seedream 5.5 and 5.0 pro charge by output resolution and per input image. One `per_image` price cannot express that, so their cost stays unknown unless you enter the highest tier as an upper bound.
:::

## What was tested

There is no key for this provider on our machines yet. The tests run against a fake upstream that checks the exact request the gateway sends (path, `Authorization`, every body field) and answers in the documented shape. A call against the real API is still pending.

:::reproduce
From a clone of the repository:

```sh
git clone https://github.com/m7gtw/gateway.git
cd gateway
go test ./internal/gateway -run 'Ark' -count=1
```
:::

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
