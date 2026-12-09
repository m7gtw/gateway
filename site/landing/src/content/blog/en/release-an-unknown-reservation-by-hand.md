---
title: "Release an unknown reservation by hand"
description: "An administrator can give back the budget an unknown reservation holds, with a written reason and an audit trail. A late provider charge goes back into the budget."
date: 2026-12-04
author: team
category: article
tags: [budgets, security, feature-flags]
docs:
  - title: Releasing an unknown reservation by hand
    href: /docs/features/quota-finance/#releasing-an-unknown-reservation-by-hand
  - title: The quota_manual_release flag
    href: /docs/features/quota-finance/#quota_manual_release-flag
  - title: Organization admins
    href: /docs/features/organization-admins/
draft: false
---

A reservation ends `unknown` when the gateway cannot prove what the provider charged. Most are settled later by reconciliation against the provider's bill. Some never can be: the provider gives no native request ID to match a charge line against, or you have no billing export for the account. Their hold lasted until each window rolled over, and forever on a lifetime budget.

With `quota_manual_release` on, an administrator gives those holds back and writes down why.

```yaml
features:
  quota_finance: true
  quota_manual_release: true
```

## What a release is, and is not

The gateway never releases by itself: no timer, window end, import or restart does it.

:::caution[The provider may still have charged]
A release proves nothing about the provider. Every answer and record says so. Cost reports show the budget charge of a released reservation as unknown, never as zero.
:::

## Releasing

In the console, open **Budget & TPM → Finance & reconciliation → Unknown reservations**, filter, tick the reservations, write the reason and confirm. Over the API, list them with `GET /api/v1/admin/quota-finance/unknown-reservations`, then:

```json
{
  "id": "release-vertex-2026-11",
  "version": 12,
  "reason": "Vertex stream cut before the fix; no native ID to reconcile",
  "confirmation": "RELEASE_UNKNOWN_PROVIDER_MAY_HAVE_CHARGED",
  "reservation_ids": ["0f3a...", "9b1c..."]
}
```

sent to `POST /api/v1/admin/quota-finance/release-unknown`. One call releases 1 to 100 reservations, by ID or by a filter with the count you reviewed, in one transaction. The same operation `id` with the same content is idempotent.

Each release writes a finance-trail row (who, when, the reason, the amount and every window given back) and an audit row, `quota.reservation.release_unknown`. The trail is `GET /api/v1/admin/quota-finance/manual-releases`.

## Who can

The permission is `quota_reservations:release`. The global admin holds it for every organization. An [organization admin](https://m7gtw.com/docs/features/organization-admins/) holds it for reservations of its own organization, under **My organization**. A custom role cannot receive it. A reservation that has a validated measurement or an attested provider charge is refused: it settles by reconciliation.

## When the charge arrives afterwards

A release is not the last word. If you later import a charge line matched to that call and attest it with `POST /api/v1/admin/quota-finance/reconcile-charge`, the charged amount goes back into every money window the release gave back that is still the current one. A window that rolled over is skipped and recorded as such. Token windows are never held again. The evidence moves from `manual_release_unproven` to `manual_release_charge_attested`.

The flag is off by default, requires `quota_finance` and is in the Community edition.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
