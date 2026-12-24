---
title: "Event webhooks"
description: "Send signed gateway events to your own receiver and inspect delivery attempts in the console."
date: 2026-12-15
author: team
category: article
tags: [observability]
docs:
  - title: Event webhooks
    href: /docs/features/alerting/#event-webhooks
draft: true
---

Enable the Community `event_webhooks` flag and open **Settings → Webhooks**. Add an HTTPS endpoint, select its events and save the signing secret in your receiver. Then send a test event and inspect its response in **Deliveries**.

Use the same destination for key lifecycle, budget thresholds, alert rules and provider or model listing events. Each delivery carries a signature and a stable idempotency key that the receiver can use when the gateway retries.
