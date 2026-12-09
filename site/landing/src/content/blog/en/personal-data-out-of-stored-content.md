---
title: "Personal data out of what the gateway stores"
description: "Captured prompts and answers can now keep typed markers instead of names, documents and e-mails, while the provider still gets the request as sent."
date: 2026-12-03
author: team
category: article
tags: [security, configuration]
docs:
  - title: Redaction of stored content
    href: /docs/features/content-capture/#redaction-of-stored-content-stored_content_redaction
  - title: Content capture
    href: /docs/features/content-capture/
draft: false
---

Content capture keeps a team's prompts and answers, encrypted, for an audit or for evaluation. Those records hold whatever users typed: names, documents, e-mails, addresses. With `stored_content_redaction`, an Enterprise flag that is off by default and requires `content_capture`, the record keeps a marker in place of each value.

```text
received:  "Sou José Antônio, CPF 529.982.247-25, e-mail maria@example.com"
stored:    "Sou [PERSON_1], CPF [BR_CPF_1], e-mail [EMAIL_ADDRESS_1]"
```

The provider still receives the request as your application sent it, and the client still gets the answer as the provider wrote it. Only what the gateway keeps changes.

## Markers you can still read

Markers are numbered per record. The same value is the same marker in the request, the answer and a tool call's arguments, so a judge or a reviewer can still tell who is who. A CPF with or without its dots counts as one value. JSON bodies keep their keys, numbers and order: only string values change.

## Two levels

- **Essential**, the default: detectors inside the gateway, about 0.1 ms per 1,000 characters. E-mails, phones, cards, IBAN, IP addresses, secrets, and the identifiers confirmed by their check digit: CPF, CNPJ, CNS, SSN, DNI and NIE.
- **Strict**: the same, then a detection service for names, street addresses and passports. The repository ships one in `deploy/pii-detector`, a multilingual GLiNER model on CPU, and a Presidio analyzer answers the same contract. If the service fails or times out, the record keeps the essential level and is marked incomplete.

The level is set per team, in the capture policy:

```yaml
features:
  content_capture: true
  stored_content_redaction: true
content_capture:
  redaction:
    url: http://pii-detector:8080/analyze
  policies:
    - team: support
      capture: both
      redaction:
        level: strict
        allow: ['ORD-\d+']
```

A value that an `allow` pattern matches whole, such as an order number, is kept as it is.

Detection is not perfect. On a small sample in Portuguese, English and Spanish, the reference service found about nine in ten names and addresses, and it can mark a word that is not personal data. On a 12-core Apple Silicon CPU, a record of a few hundred characters took 0.2 s and one of 7,000 characters took 2.9 s.

## What it does not do

The original values are not kept, so nobody can see them again. Binary bodies are stored as they are and the record is marked incomplete. Media attachments are not redacted. Records stored before the flag keep their content.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
