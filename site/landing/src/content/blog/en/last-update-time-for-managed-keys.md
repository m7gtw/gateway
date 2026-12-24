---
title: "Last update time for managed keys"
description: "See when a managed virtual key or service account was last changed in the console and admin API."
date: 2026-12-15
author: team
category: article
tags: [security]
docs:
  - title: Virtual keys
    href: /docs/features/access-control/#virtual-keys
draft: true
---

Open **Virtual keys → Columns** and select **Updated** to sort keys by their last recorded change. Open a key to see the timestamp next to **Created** in its overview. The admin key directory and detail responses expose the same timestamp as `updated_at`.

New managed keys start with their creation time. An older key shows a dash until a change is recorded, and a key declared in YAML always shows a dash. The API returns `null` when there is no recorded time.
