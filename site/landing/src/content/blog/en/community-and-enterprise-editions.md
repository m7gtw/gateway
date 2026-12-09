---
title: "Community and Enterprise editions"
description: "m7gtw ships as one binary in two editions. Every feature flag names its edition, Enterprise code lives under ee/, and a licence key unlocks it in production."
date: 2026-12-04
author: team
category: article
tags: [feature-flags, configuration, docs]
docs:
  - title: Editions and licences
    href: /docs/operate/editions/
  - title: Enterprise license activation
    href: /docs/operate/licensing/
  - title: Subscription terms
    href: /docs/operate/subscription-terms/
  - title: Enterprise modules
    href: /docs/reference/enterprise-modules/
  - title: All variables
    href: /docs/reference/variables/
draft: false
---

m7gtw ships as one binary in two editions. The Community Edition is the whole gateway under the Apache License 2.0: providers, routing, fallbacks, caching, budgets and token limits, keys and teams, usage and cost analytics, logs and traces, basic guardrails, MCP, alert rules and the console. The Enterprise Edition adds what a larger organization needs on top, such as single sign-on and SCIM, organizations and custom roles, evaluations and experiments, audit export, and redaction of stored content.

## Every flag names its edition

Each feature flag belongs to exactly one edition, written in `internal/config/feature_editions.go` and checked at startup and by a test, so a new flag cannot ship without one. Today 80 flags are Enterprise. You can read the edition in three places: the **Edition** column of [all variables](https://m7gtw.com/docs/reference/variables/), the plan catalog, and the command line:

```sh
go run ./cmd/edition -flags
```

## Where the Enterprise code lives

Every Enterprise feature lives in a package under `ee/`, covered by `ee/LICENSE`, the m7gtw Enterprise License. You may read and audit that code, and run and change it for development, testing and the fourteen-day trial. Production use needs a licence key under the [subscription terms](https://m7gtw.com/docs/operate/subscription-terms/). The rest of the repository is covered by `LICENSE`, Apache-2.0.

Community code never imports `ee/`. A test refuses such an import, and another builds the gateway with no Enterprise module linked to prove the Community Edition serves without them. A new module starts with one command, described in [Enterprise modules](https://m7gtw.com/docs/reference/enterprise-modules/):

```sh
python3 scripts/new-ee-module.py costforecast --flag cost_forecast
```

## What the licence key does

A licence key is a signed payload the gateway verifies locally, with no network call. In an official build, which carries the vendor's public key, an Enterprise flag that is on without a licence or trial runs off, and the gateway logs `enterprise_features_suspended` with the flags it switched off. Your YAML and stored settings keep your choice, so the flags come back when a key is activated.

```yaml
features:
  enterprise_license: true
license:
  key_env: M7GTW_LICENSE_KEY
```

A key that expires while the gateway runs switches the Enterprise features off within seconds, without a restart (with PostgreSQL; without it, at the next start), and the gateway keeps serving traffic as Community. A build from source carries no vendor key and enforces nothing in code; the licence terms still apply. The gateway sends no usage data.

## Three promises

1. A free feature never becomes paid.
2. Security fixes ship to both editions at the same time.
3. An expired key falls back to Community.

Contributions are accepted under `CLA.md`: you keep the copyright and grant the right to ship your work in both editions. The `enterprise_license` flag is off by default and is itself Community.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
