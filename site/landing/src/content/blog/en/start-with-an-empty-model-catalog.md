---
title: "Start with an empty model catalog"
description: "Run the gateway with no providers, models, keys or team policies in YAML and add the first ones from the console."
date: 2026-12-17
author: team
category: article
tags: [providers, configuration, frontend]
docs:
  - title: Start with an empty model catalog
    href: /docs/start/quickstart/#start-with-an-empty-model-catalog
draft: true
---

You can now start the gateway with empty `providers`, `models`, `keys` and `team_policies` lists in YAML. Everything is then created in the console or through the admin API and stored in PostgreSQL. This needs `provider_management` and `admin_model_editor`, which the shipped configuration turns on.

Health and readiness answer `200` from the first boot. Until an alias exists, `GET /v1/models` returns an empty list and inference answers `404 no_models_configured` with the steps to add one. Each refusal carries its request ID and trace, like any other request.

Add a provider from **Providers**, then an alias from **Model catalog**. The new alias serves traffic right away, without a restart. Every page shows its empty state with the action that fills it, so the first setup starts from the screen you are on.
