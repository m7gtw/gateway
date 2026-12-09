---
title: "Several budget windows in the customer portal"
description: "Give a customer a daily and a monthly budget at once, read usage by model, search and sort members, and let a trusted key register new organizations."
date: 2026-12-04
author: team
category: article
tags: [budgets, configuration, feature-flags]
docs:
  - title: Several budget windows
    href: /docs/features/customer-portal/#several-budget-windows
  - title: Usage per customer
    href: /docs/features/customer-portal/#usage-per-customer
  - title: Member search and sort
    href: /docs/features/customer-portal/#member-search-and-sort
  - title: Auto-registration of organizations
    href: /docs/features/customer-portal/#organizations
draft: false
---

The customer portal is how a product that resells model access gives each of its own customers a budget. Until now a customer level had one budget with one period. With `customer_budget_windows` on, an organization, customer team, member or budget profile carries up to four budgets with distinct periods, for example 1 USD a day and 5 USD a month. A customer then cannot spend its month in one day, and cannot go over its monthly budget either.

## A daily and a monthly window

```bash
curl -X PUT "$API/organizations/acme/acme-co/members/alice@acme.example" -d '{
  "budgets": [
    {"budget_usd": "1", "budget_period": "day"},
    {"budget_usd": "5", "budget_period": "month"}
  ]}' ...
```

`$API` is `/api/v1/admin/customer-portal` on your gateway.

Every window is reserved in one transaction: the request fits all of them or none, and settlement moves all of them by the same measured amount. When one runs out, the `429 quota_exceeded` names it with `X-Gateway-Quota-Policy: customer:member:day` and `X-Gateway-Quota-Dimension: day`, and `Retry-After` is when that window resets.

One `budget_usd` with `budget_period` is still one window, with or without the flag. Existing records, clients and policy IDs are unchanged. A read returns `effective.windows[]` with the committed spend of each window.

## Usage by model

`GET /customer-portal/usage` takes `by=model` and `by=day,model`, in JSON and CSV: what each customer used of each model, day by day.

```bash
curl "$API/usage?team=acme&org=acme-co&by=day,model" ...
```

The numbers match the structured usage query grouped by `customer_org` and `model`. In the console, the organization page shows **Daily usage by model**.

## Member search and sort

The organization read takes `member_q`, `member_sort` (`id`, `name`, `budget`, `committed`, `utilization`) and `member_order`. `?member_sort=utilization&member_order=desc` lists the members closest to a ceiling first. The console has **Search members** and **Sort members by**.

## Organizations registered by a trusted key

A backend that already knows its tenants does not have to register each one first. With `customer_portal.auto_register_organizations: true`, a trusted key's request that names an unknown organization registers it in the key's own team, with a hard ceiling and a default member profile.

Both amounts of `customer_portal.auto_organization_profile` are required, `organization_budget_usd` and `budget_usd`. The gateway refuses to start without them, so a request never creates an organization that can spend without limit. A team holds at most `customer_portal.max_auto_organizations` such organizations (default 100), and each registration is audited as `customer.org.auto_register`.

`customer_budget_windows` is off by default, requires `customer_portal` and is in the Community edition. Auto-registration is a setting of `customer_portal`, `false` by default and read at startup.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
