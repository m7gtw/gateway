---
title: "The organization total, for its administrator"
description: "An organization administrator's Usage now opens on all teams: the organization's total, each team's share, and the same slice in exports and cost estimates."
date: 2026-12-04
author: team
category: article
tags: [frontend]
docs:
  - title: An organization administrator's view of Usage
    href: /docs/features/analytics-experience/#an-organization-administrators-view
  - title: Organization admins
    href: /docs/features/organization-admins/
  - title: When a team moves
    href: /docs/features/organizations/#when-a-team-moves
draft: false
---

An organization administrator runs one organization and its teams. Until now the console opened their Usage on the first team, with a team selector and no way to see every team at once. The organization's own total was on no screen.

Usage now opens on **All teams**.

## What the screen shows

- **The total.** Requests, tokens, latency and errors of every team of the organization, for the period and filters you chose.
- **Each team's share.** A table lists the teams with their requests, share of the organization, tokens and error rate. It lists the 20 teams with the most requests; the total counts every team.
- **One team.** **Show this team**, or the Team selector, narrows every tab to that team. **Reset analytics filters** goes back to all teams.

Daily rollups, the CSV export and **Cost estimates** read the same slice, so a number in the export matches the number on the screen.

## The organization is the boundary

The console asks the usage routes for the administrator's own organization:

```text
GET /api/v1/admin/analytics?organization=<its organization>&from=...&to=...
```

The server answers only for the organization of the session. Another organization's ID answers `403 organization_forbidden`, and a team role that names an organization answers `400 invalid_filter`. A team role is never offered the view.

A request counts for the organization it ran in. A team that moved away is still listed with what it recorded while it was there, and nothing it records since.

## What stays per team

Two things read one team at a time, and the screen says so instead of showing one team's numbers under an all-teams label:

- **Savings** are computed per team. In the all-teams view the tab asks you to choose a team.
- **The request log** reads one team. **Inspect requests** is on each team's row, not on the whole selection.

With feature plans, the organization total needs usage analytics in the plan of the organization and of each of its teams. When one is left out, the screen says so and shows the first team whose plan includes it.

## Turning it on

There is nothing new to turn on. The view is part of `organization_admins`, an Enterprise flag, with `usage_analytics`. An organization administrator sees it after the upgrade.

:::reproduce
The two-organization test is `TestOrganizationUsageTotalPostgres` in `internal/gateway/organization_usage_total_postgres_test.go`. The console's behaviour is in `web/tests/browser/organization-usage.spec.mjs`.
:::

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
