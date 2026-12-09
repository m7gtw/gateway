---
title: "Choose the models m7 ai may use"
description: "Two optional settings pick the model the m7 ai panel preselects and limit which models it may call, from YAML, the console or the admin API."
date: 2026-12-04
author: team
category: article
tags: [configuration]
docs:
  - title: Default and allowed models
    href: /docs/features/ask-ai/#default-and-allowed-models
  - title: The ask_ai flag
    href: /docs/features/ask-ai/#ask_ai-flag
  - title: Limits and cost
    href: /docs/features/ask-ai/#limits-and-cost
draft: false
---

m7 ai is the assistant in the console that answers questions about your gateway's usage. Until now it listed every eligible model and preselected the first one. Two settings now let an administrator pick the default and limit the list.

## Two optional settings

An eligible model is a declared model or alias that is enabled, serves chat and is not auto-routed.

- `ask_ai.model` is the model the panel preselects, and the one `POST /api/v1/admin/ask` uses when the request names none.
- `ask_ai.models` holds up to 200 eligible model IDs. They are the only models the panel lists and the API accepts, in that order.

```yaml
ask_ai:
  model: gpt-4o-mini
  models: [gpt-4o-mini, claude-sonnet]
```

With both empty, m7 ai behaves as before.

## What changes once they are set

The panel lists only the allowed models. A model remembered in a browser that is no longer allowed gives way to the default. An API request with a model outside the list answers `400 invalid_model` before any provider call.

An unknown or ineligible model, a duplicate, or a default outside the list is a configuration error that names the setting and the model, for example `ask_ai.model: "embed" does not serve chat`. The gateway refuses to start with it. A later change that would strand m7 ai, such as disabling an allowed model, is refused the same way until you change `ask_ai` first.

## Change them without a restart

In the console, open **Settings & sources → m7 ai models**, tick the allowed models, pick the default and save. The panel shows where the value comes from: default, YAML or a console override. The same through the API:

```text
GET    /api/v1/admin/ask/settings
PUT    /api/v1/admin/ask/settings
DELETE /api/v1/admin/ask/settings
```

Reading needs `models:read` and changing needs `models:manage`. A save applies to the next question, and each change is versioned and audited as `ask_ai.set` or `ask_ai.revert`. `DELETE` removes the override and returns to the YAML.

The settings are gateway-wide, like the models themselves. A scoped session still sees only the allowed models it could already see.

There is no new flag. The settings apply when `ask_ai` is on, and `ask_ai` is a Community flag.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
