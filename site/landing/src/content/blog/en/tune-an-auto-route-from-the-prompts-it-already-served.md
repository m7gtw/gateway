---
title: "Tune an auto route from the prompts it already served"
description: "The gateway reads a router's logged prompts, proposes examples and keyword rules, and replays your draft to show which requests move and what that costs."
date: 2026-12-12
author: team
category: article
tags: [routing, feature-flags, observability]
docs:
  - title: Tune from logged prompts
    href: /docs/features/auto-routing/#tune-from-logged-prompts
  - title: Content capture
    href: /docs/features/content-capture/
  - title: How much the router saved
    href: /docs/features/auto-routing/#how-much-the-router-saved
draft: false
---

An auto route in m7gtw decides, for each request, which model serves it. A semantic route compares the prompt with the examples you wrote for each route. A complexity route scores the prompt and picks a tier, with keyword rules as shortcuts. Both start as guesses: you write the examples and the rules before any traffic arrives.

After a week the answers are in your own logs. The new Community flag `auto_route_tuning` reads them for you.

## Suggest

Open the router in **Model catalog → Edit routing** and click **Suggest changes** under **Tune from logged prompts**. The gateway reads the newest requests the alias routed, 200 from the last seven days unless you choose otherwise, and proposes changes to the saved policy.

- **For a semantic route:** prompts that fell to the default just under a route's threshold. They are grouped by similarity, and a group of at least three requests proposes one of its prompts as a new example of that route.
- **For a complexity route:** words that mark the requests where the classifier's answer differed from the local score. A word is proposed as a keyword rule only when it goes with the same tier in at least 90% of the sampled requests that carry it.

Each suggestion says how many requests back it. **Add to draft** puts it in the editor, and nothing is saved.

## Replay

**Replay with this draft** decides the same requests again, once under the saved policy and once under your draft. It answers three questions: how many requests another alias would serve, which ones, and what that costs.

```json
{
  "replayed": 200,
  "moved": 14,
  "agrees_with_log": 196,
  "moves": [
    {"from_route": "default", "from_target": "general", "to_route": "billing", "to_target": "finance", "requests": 14, "cost_before_usd": 0.021, "cost_after_usd": 0.19}
  ],
  "cost": {"before_usd": 1.84, "after_usd": 2.01, "delta_usd": 0.17, "priced_requests": 200, "unpriced_requests": 0}
}
```

The cost uses the tokens each request logged and the price of the alias that would serve it, the same prices the router's savings report uses.

The replay calls no provider. A complexity draft is scored locally. A semantic draft is scored from the vectors your own suggest run already paid for. A request the policy would send to the classifier keeps the answer the log recorded; where the log has none, the replay says so and shows the local score.

## Only what you may read

Tuning needs [content capture](https://m7gtw.com/docs/features/content-capture/): a request can be read only if its team's capture policy recorded it, and only by someone whose content permissions cover that team. A session scoped to one organization never reads another's prompts. Every run writes one audit row with the alias, the teams and the number of records, and no prompt. A prompt shown to you as a suggested example is audited as a read of its record.

A suggested example is a real prompt. Read it before you save it, and edit it if it holds something that should not sit in a configuration.

## Nothing goes live until you save

Suggestions and replays write nothing. The draft becomes the policy when you save the model, through the same versioned and audited save as any other edit. With the flag off the panel and the two API routes are absent, and routing is the same either way.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
