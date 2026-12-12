---
title: "Named secret rules for guardrails, each one measured"
description: "The secret_key detector becomes twelve named, prefix-anchored rules for cloud, source-control, payment and AI-provider credentials, JWTs and URLs with a password."
date: 2026-12-12
author: team
category: article
tags: [security, configuration]
docs:
  - title: Secret rules
    href: /docs/features/guardrails/#secret-rules
  - title: Local detectors
    href: /docs/features/guardrails/#local-detectors
  - title: Catalog with metrics
    href: /docs/features/guardrails/#catalog-with-metrics
draft: false
---

People paste credentials into prompts: a key in a stack trace, a token in a shell history, a database URL in a configuration file. The gateway's `secret_key` detector caught four shapes of them. It now runs twelve named rules, and each is a detector you can list on its own.

## The rules

Every rule is anchored on the prefix its issuer gives every credential of that kind. That is what keeps the list precise: `AKIA` followed by sixteen capitals and digits is an AWS access key ID and very little else.

| Detector | What it finds |
|---|---|
| `aws_access_key` | AWS access key IDs, long-lived and temporary |
| `google_api_key`, `google_oauth_token` | Google API keys and OAuth access tokens |
| `azure_storage_key` | The account key of an Azure storage connection string |
| `github_token`, `gitlab_token` | Personal, OAuth, app and refresh tokens |
| `slack_token` | Bot, user and app tokens |
| `stripe_key` | Secret and restricted keys, live and test |
| `ai_provider_key`, `huggingface_token` | The `sk-` family and the other AI-provider prefixes |
| `jwt` | A signed JSON Web Token |
| `credential_url` | `scheme://user:password@host` |

`secret_key` still exists and runs all twelve. A guardrail that wants fewer lists them by name:

```yaml
guardrails:
  - id: cloud-and-git-keys
    name: Cloud and source-control keys
    mode: block
    detectors: [aws_access_key, google_api_key, azure_storage_key, github_token, gitlab_token]
```

## Why names matter

Two of the rules match values applications send on purpose. An agent may pass a session JWT to a tool, and a prompt about a migration may hold a database URL. With one opaque pattern the choice was all or nothing. With names, a team blocks cloud keys everywhere and leaves `jwt` out where tokens are part of the work.

Names also make each rule measurable. The catalog in **Guardrails › Catalog** shows precision and recall per rule against labeled cases, including text that only talks about keys ("a GitHub token starts with `ghp_`") and placeholder URLs (`postgres://user:password@localhost`), which must pass.

## What an existing guardrail sees

A guardrail that already lists `secret_key` finds more from this version on, and a `block` guardrail refuses requests it used to pass. Its counts and masks keep the name `secret_key`. If the wider set is too wide for a route, replace `secret_key` with the rule names you want.

The `private_key` detector changed too: a mask now replaces the whole PEM block, not just its header line.

## Cost, and what is not here

A rule's pattern runs only on text that holds one of its prefixes. Text without credentials costs a few substring searches, so the wider list does not slow ordinary requests.

There is no rule for a plain password, and no new dependency: the rules are the gateway's own RE2 patterns. The same list now also redacts secrets in stored content.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
