---
title: "Tiers built from the rankings you already read"
description: "The auto-route editor can order your aliases by the capability index in the Model catalog and fill the tiers from it. You make the matches; it does the sort."
date: 2026-12-12
author: team
category: article
tags: [routing, configuration]
docs:
  - title: Build tiers from rankings
    href: /docs/features/auto-routing/#build-tiers-from-rankings
  - title: Attributed model rankings
    href: /docs/features/model-rankings/
  - title: Complexity strategy
    href: /docs/features/auto-routing/#complexity-strategy
draft: false
---

A complexity or trajectory router in m7gtw sends each request to a tier: `simple`, `medium`, `complex` or `reasoning`. You decide which alias serves which tier. With three or four models from different providers, the order is not always obvious, and most people open a public leaderboard in another tab to check.

The gateway already shows one. With `model_rankings` on, the **Model catalog** has an attributed general-capability index. The auto-route editor can now use it.

## How it works

1. Open the router in **Model catalog → Edit routing** and click **Build tiers from rankings**.
2. For each alias you want to use, name the published model it stands for. An alias whose upstream model ID is exactly a published one is prefilled.
3. Choose two to four aliases. The helper sorts them by score: the lowest gets `simple`. Two aliases fill `simple` and `complex`, three add `medium`, four use every tier.
4. Click **Fill the tiers**, then save the model.

## You make the matches

The index publishes source identities, not your aliases. The gateway does not guess which published model stands behind an alias called `fast` or `team-default`: you say it. The only prefill is a literal match of the upstream model ID, and you can change it.

The helper also says what the index does not establish. When the published intervals of two neighbouring models overlap, their order is not proven, and the helper names the pair.

## No new moving part

The helper fills the draft's `tiers` map, the same one you could type by hand. There is no new flag, no new setting and nothing read at run time: a saved router does not know its tiers came from a ranking, and a change in the index never changes your routing.

A general index is a starting point. Check the result with **Test routing**, then look at what the router saved on your own traffic.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
