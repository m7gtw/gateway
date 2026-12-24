---
title: "Recalculate missing usage costs"
description: "Preview and fill missing historical usage estimates when the gateway has a proven measurement and the exact model now has a price."
date: 2026-12-14
author: team
category: article
tags: [observability]
docs:
  - title: Recalculate costs
    href: /docs/features/usage-valuation/#recalculate-costs
draft: true
---

A provider can report how many tokens an answer used before the gateway knows what the model costs. The usage stays in the ledger, and its estimated cost stays unknown. Once you add a manual price or a catalog publishes one, the `usage_revaluation` flag gives you a way to fill that gap.

In **Usage → Cost estimates**, open **Recalculate costs**, choose the dates and preview the total. Apply uses the same selection and rates you reviewed. A changed price or selection asks you to preview again.

The gateway prefers a saved historical manual price when it can identify one. Each estimate records the rate, when it was recalculated and who applied it. Requests with an existing amount keep it, and budget and quota settlement stays tied to the original request.
