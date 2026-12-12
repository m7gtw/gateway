---
title: "Five more local guardrail detectors, shared with stored redaction"
description: "Guardrails now find IBANs, IPv6 addresses, US SSNs, Brazilian health cards and Spanish DNI and NIE numbers in process, with the same rules stored redaction runs."
date: 2026-12-12
author: team
category: article
tags: [security, configuration]
docs:
  - title: Local detectors
    href: /docs/features/guardrails/#local-detectors
  - title: Catalog with metrics
    href: /docs/features/guardrails/#catalog-with-metrics
  - title: Redaction of stored content
    href: /docs/features/content-capture/
draft: false
---

A guardrail that masks personal data before a provider sees it is only as wide as its detectors. Until now the local ones covered e-mail, phone, payment cards, IPv4 and the two Brazilian taxpayer numbers. Five more now run in process, with no external call.

## The new detectors

| Detector | What it finds | Check |
|---|---|---|
| `iban` | International bank account numbers, together or in groups of four | Mod 97 |
| `ipv6` | IPv6 addresses, compressed forms included | The address parses, and has a digit |
| `us_ssn` | US Social Security numbers written `123-45-6789` | Never-issued ranges refused |
| `cns` | Brazilian national health card numbers | Mod 11 |
| `dni_nie` | Spanish DNI and NIE identity numbers | Control letter |

List them like any other detector, in YAML, the guardrail API or the console's guardrail editor:

```yaml
features:
  guardrails: true
guardrails:
  - id: bank-and-identity
    name: Bank and identity numbers
    mode: mask
    detectors: [iban, us_ssn, dni_nie, cns]
```

A request that carries `GB82 WEST 1234 5698 7654 32` reaches the provider with `[REDACTED:iban]` in its place. There is no new flag: the detectors run under `guardrails`, and a guardrail runs only the ones it lists.

## One implementation for two features

The redaction of stored content already recognized these values at its `essential` level. The inline guardrails did not, so a team could redact an IBAN in what the gateway kept and still send it to a provider.

Both now run the same rules from one place. A value a guardrail masks on the way out is the value redaction replaces in the record, and a fix to one reaches the other. Writing the shared tests found one such fix: an IPv6 address compressed in the middle was missed by stored redaction, and is now found by both.

## Measure before you block

Not every check is equally strong. An IBAN's mod 97 leaves one random match in 97, and a US Social Security number has no check digit at all, so any number of that shape matches.

The catalog in **Guardrails › Catalog** measures each detector against labeled cases, including look-alikes: a time, a MAC address, a tracking code. Start a new detector in `mode: monitor`, read what it would have done on your own traffic, then switch it to `mask` or `block`.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
