---
title: "Prompt revisions on traffic, and labels to deploy them"
description: "Each request records the prompt revision it was built from, the prompt page compares revisions on live traffic, and a label moves a revision to production."
date: 2026-12-04
author: team
category: article
tags: [evals, observability, feature-flags]
docs:
  - title: Prompt revision on traffic
    href: /docs/features/prompt-registry/#prompt-revision-on-traffic
  - title: Prompt events
    href: /docs/features/prompt-registry/#prompt-events
  - title: Labels and Deploy to
    href: /docs/features/prompt-registry/#labels-and-deploy-to
  - title: Improve
    href: /docs/features/prompt-registry/#improve
  - title: Prompt variants in the Playground
    href: /docs/features/playground/#prompt-variants
  - title: The cost of the prompt traffic reads
    href: /docs/performance/prompt-traffic/
draft: false
---

The prompt registry already stores and publishes prompt revisions. Five new flags connect those revisions to what happens after publishing: which revision produced each answer, how revisions compare on live traffic, who changed a prompt, and which revision each environment runs.

## Which revision produced this answer

With `prompt_tracking`, rendering a published prompt answers a signed token in `X-Gateway-Prompt-Render`. Send it back on the inference request and the gateway records the prompt, the revision and the source `rendered`:

```sh
curl -sS "$BASE_URL/v1/chat/completions" \
  -H "Authorization: Bearer $GATEWAY_API_KEY" -H 'Content-Type: application/json' \
  -H "X-Gateway-Prompt-Render: $TOKEN" \
  --data-raw "{\"model\":\"chat-default\",\"messages\":$(jq -c .messages rendered.json)}"
```

A client that renders the prompt itself sends `X-Gateway-Prompt-Id` and `X-Gateway-Prompt-Revision`, recorded as `declared`. The request log row and the request span keep the three fields, never the text, the variables or the answer.

The prompt page gains **Traffic by revision**: requests, errors, p50 and p95 latency, tokens, cost and the pass rate of every evaluator, one card per revision, with **Compare revisions** and the template diff. Evaluators can read the prompt's variables, such as `{{prompt.variables.<name>}}`.

Once the flag is on, the gateway builds two partial indexes on the request log. At 2 million requests on PostgreSQL, one prompt's figures over 30 days went from about 300 ms to about 8 ms.

## A label per environment

With `prompt_labels`, a label such as `production` or `staging` points at one stored revision. An application renders by label, so **Deploy to** changes what it gets without a new deployment:

```bash
curl -sS -X PUT "$GATEWAY/api/v1/admin/prompts/support/labels/production" \
  -H "Cookie: $SESSION" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  --data-raw '{"from_label":"staging","expected_revision":2}'
curl -sS -X POST "$GATEWAY/v1/prompts/support/render" -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' \
  --data-raw '{"label":"production","variables":{"question":"Where is my order?"}}'
```

Every move is audited and is the `prompt_label_deployed` event. A prompt has at most 20 labels.

## Events, variants and Improve

- `prompt_events` records `prompt_created`, `prompt_version_published` and `prompt_deleted` for every path that changes the registry, and delivers them on alert channels. The detail holds identifiers, never the text.
- `playground_prompt_variants` adds a Playground tab with up to three revisions of one prompt side by side, drafts included, each on its own model.
- `prompt_improve` adds an **Improve** panel: a model's suggestion for a draft, shown as a diff. Accepting it saves a new draft; publishing stays a separate action. The call goes through the chat alias the team chose, under its budget, and there is no default alias.

## Flags and editions

```yaml
features:
  prompt_tracking: true
  prompt_events: true
  playground_prompt_variants: true
  prompt_improve: true
  prompt_labels: true
```

All five are off by default. `prompt_labels` is Enterprise; the other four are Community. `prompt_tracking` and `prompt_events` require `prompt_registry`, `prompt_improve` and `prompt_labels` also require `prompt_management`, and `playground_prompt_variants` requires `playground_prompts`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
