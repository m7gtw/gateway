---
title: "Guardrail presets named GDPR, PCI and HIPAA"
description: "Three policy templates select the local detectors for personal, card and health-related identifiers. They are presets to start from, not compliance statements."
date: 2026-12-12
author: team
category: article
tags: [security, configuration]
docs:
  - title: Policy templates
    href: /docs/features/guardrails/#policy-templates
  - title: Policies per team, key or model
    href: /docs/features/guardrails/#policies-per-team-key-or-model
  - title: Local detectors
    href: /docs/features/guardrails/#local-detectors
draft: false
---

A team that handles card payments knows which regulation it answers to before it knows which detectors to tick. Three new guardrail policy templates start from the regulation's name and select the detectors for it.

## The three presets

| Template | Masks |
|---|---|
| `gdpr-preset` | E-mail, phone, IBAN, payment cards, Spanish DNI and NIE, IPv4 and IPv6 addresses |
| `pci-preset` | Payment card numbers that pass the Luhn check |
| `hipaa-preset` | E-mail, phone, US Social Security numbers, card and bank account numbers, IPv4 and IPv6 addresses |

Each one creates a mask guardrail, off by default, and a policy attached to the teams, keys or models you name. On the **Policies** tab it is one card and one button. Over the API:

```bash
curl -X POST "$GATEWAY/api/v1/admin/guardrail-policies/templates/pci-preset/apply" \
  -H "Content-Type: application/json" -H "X-CSRF-Token: $CSRF" -b "$COOKIE" \
  -d '{"version": 12, "teams": ["payments"]}'
```

From then on, a request from the payments team reaches the provider with `[REDACTED:credit_card]` where a card number was.

## Presets, not compliance

The names say what the presets are for, not what they achieve. No set of patterns makes a deployment compliant with GDPR, PCI DSS or HIPAA: that depends on the whole system, its contracts and its processes.

Each preset also says what it leaves out. Patterns find values with a recognizable shape. They do not find a person's name, a postal address, a date of birth or a medical record number. For those, add a detection service such as Presidio next to the preset.

## Start by watching

The guardrail a preset creates is an ordinary guardrail. Set it to `mode: monitor` first, read in the request log what it would have masked on your traffic, add the detectors your data needs, then switch it to `mask`.

The templates are part of guardrail policies, an Enterprise feature. The detectors they select are in both editions, so the same guardrail can be written by hand in Community.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
