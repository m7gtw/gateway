---
title: "Gateway identity on the Google Cloud bill"
description: "Vertex AI calls can carry the caller's organization, team and key ID as request labels, plus static labels per connection, so the bill groups per team."
date: 2026-12-04
author: team
category: article
tags: [providers, configuration, feature-flags]
docs:
  - title: Provider request labels
    href: /docs/features/provider-request-labels/
  - title: Static labels per connection
    href: /docs/features/provider-request-labels/#static-labels-per-connection
  - title: Plain or hashed values
    href: /docs/features/provider-request-labels/#plain-or-hashed-values
  - title: Read the labels in the bill
    href: /docs/features/provider-request-labels/#read-the-labels-in-the-bill
draft: false
---

The gateway's reports already say which organization, team and key spent what. The cloud bill does not: Vertex AI charges a project, and its billing export has one line per model and day. With `provider_request_labels` on, every generateContent call the gateway sends to a Gemini on Vertex AI target carries the caller's organization, team and key ID as request labels. Vertex AI copies request labels to its billing export, so the bill in BigQuery can be grouped by the same hierarchy.

## The caller's labels

```yaml
features:
  provider_request_labels: true
provider_request_labels:
  organization: organization
  team: team
  key_id: key_id
  values: policy        # policy | hashed
```

A chat request from a key of team `support` in organization `acme` reaches Vertex AI with:

```json
{"labels": {"organization": "acme", "team": "support", "key_id": "key_7f3a"}}
```

This applies to requests translated from Chat Completions, Messages or Responses and to native `generateContent` and `streamGenerateContent`. On the native route a client's own labels are kept, except under the gateway's three keys: those are removed, so a caller cannot charge its usage to another team.

Team and key IDs are internal names, and the billing export often has more readers than the gateway has administrators. With `values: hashed`, or `identifiers: hashed` on one team's content capture policy, the IDs go out as keyed digests of 32 hexadecimal characters.

## Static labels per connection

Some labels do not depend on the caller: the application, the environment, a cost center. With `provider_static_labels` on, a Vertex AI connection declares them once.

```yaml
features:
  provider_static_labels: true
providers:
  - id: vertex
    protocol: gemini
    base_url: https://us-central1-aiplatform.googleapis.com/v1/projects/my-project/locations/us-central1/publishers/google
    auth: {type: gcp_adc}
    request_labels:
      app: m7gtw
      env: prod
```

A connection takes up to 61 static labels, which with the three caller labels stays within Vertex AI's 64. A static key equal to one of the caller's three is refused, and so is `request_labels` on a connection whose API cannot carry labels.

## Limits worth knowing

- Vertex AI generateContent only. Nothing is sent to the Gemini API, to Vertex embeddings, to the OpenAI-compatible Vertex endpoint or to any other provider.
- Three caller labels, these three. The end user, usage tags and request IDs are not sent.
- The labels are not stored, logged or part of any metric, and they never change routing, quota or price.

Both flags are off by default, require nothing else and are Community flags; they apply to the next request, with no restart. [Provider request labels](https://m7gtw.com/docs/features/provider-request-labels/) lists which calls carry them and has a BigQuery query per team.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
