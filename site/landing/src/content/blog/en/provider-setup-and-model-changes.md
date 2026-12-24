---
title: "Set up a provider and its first aliases together"
description: "Test a draft connection, select aliases and review changes in the upstream model listing."
date: 2026-12-15
author: team
category: article
tags: [providers, routing]
docs:
  - title: Provider setup
    href: /docs/features/providers/#add-a-provider
  - title: Review model changes
    href: /docs/features/providers/#review-model-changes
  - title: Upstream model listing warnings
    href: /docs/features/model-aliases/#upstream-model-listing-warnings
draft: true
---

Open **Providers → Add provider**, enter the connection details and continue to **Models**. **Test connection** lists models visible to the draft credential. Select model IDs to create individual aliases, or use **Expose all models** to create a wildcard. **Review** shows the changes, with a masked preview of the API bodies and YAML. Save the provider and aliases together and retry any failed writes from the results.

When a provider changes its listing, use **Review model changes** from its **Manage** menu or **Model catalog**. Add aliases for new upstream IDs, disable aliases with missing targets, or append a backup from a connection that lists the model you want. A stale listing pauses the review until a current listing is available.

In the alias editor, the upstream model field suggests IDs from the connection's listing. If a fresh listing omits your target, the editor warns and still lets you save. Use **Test it** on the saved chat or embedding alias to check whether the provider serves it. Model writes return listing warnings in the API, and configuration checks log them in the background.
