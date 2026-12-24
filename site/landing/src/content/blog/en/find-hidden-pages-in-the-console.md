---
title: "Find hidden pages in the console"
description: "See which console pages are hidden and what access or configuration each one requires."
date: 2026-12-17
author: team
category: article
tags: [frontend, feature-flags]
docs:
  - title: How the console menu is organized
    href: /docs/features/console/#how-the-menu-is-organized
draft: true
---

If a page you expect is missing, open **And more…** at the bottom of the console menu. Hidden pages are listed in their usual menu groups. Select a group to see which feature flags, permissions, licence or account requirements affect access.

If a runtime flag is off and your role can open **Settings & sources**, follow the settings link. Feature flags there use the same menu groups. A flag marked **Rollout** takes effect after you change the gateway YAML and restart it.
