---
title: "An opt-in detector for secrets that have no prefix"
description: "The generic_secret guardrail detector finds random-looking values assigned to names like password or api_key. It is off by default and starts in monitor mode."
date: 2026-12-12
author: team
category: article
tags: [security, feature-flags]
docs:
  - title: Generic secrets
    href: /docs/features/guardrails/#generic-secrets
  - title: The generic_secret_detector flag
    href: /docs/features/guardrails/#generic_secret_detector-flag
  - title: Monitor mode
    href: /docs/features/guardrails/#monitor-mode-try-a-guardrail-before-enforcing-it
draft: false
---

A cloud key announces itself with a prefix. A database password does not: `DB_PASSWORD=t7Kq…` is only recognizable by the name it is assigned to and by how random it looks. The gateway now has a detector for that case, and it is deliberately hard to turn on by accident.

## Why it is opt-in

A rule for "something that looks like a password" is where secret scanners meet false positives. Code samples, documentation and test fixtures are full of `password = "..."`, and most of those values are not secrets.

So `generic_secret` is opt-in twice. The flag `generic_secret_detector` is off by default, and with it on, only a guardrail that lists `generic_secret` runs it. The `secret_key` detector never includes it, and no policy template does.

## What it finds

A finding needs all of these:

- a name that says it is a secret: `password`, `secret`, `token`, `api_key`, `credential` and a few more, inside longer names such as `DB_PASSWORD` or `clientSecret`;
- an assignment: `=`, `:`, `:=` or `=>`;
- a value of 8 characters or more that mixes two kinds of character and reaches 3.0 bits of entropy per character.

And it skips what stands in a secret's place: placeholders (`changeme`, `<your-token>`, `${DB_PASSWORD}`), environment variable names (`API_KEY=OPENAI_API_KEY`), references in code (`os.environ["X"]`, `self.session.token`) and file paths.

A mask replaces the value and keeps the name, so the provider still sees which setting was there:

```text
DB_PASSWORD=[REDACTED:generic_secret]
```

## Start in monitor mode

Run it as a monitor first. A monitor records what it would have done and changes nothing:

```yaml
features:
  guardrails: true
  generic_secret_detector: true
guardrails:
  - id: generic-secrets
    name: Generic secrets (monitoring)
    mode: monitor
    monitor_action: mask
    detectors: [generic_secret]
```

After a few days, read the requests it flagged in the request log. If they held secrets, change `mode` to `mask`. Prefer `mask` to `block`: a false positive then costs one replaced value, not a refused request.

## What it misses

A secret written in prose ("the password is …") has no assignment to anchor on. A short or dictionary-like password does not look random. The catalog's labeled cases include one such miss on purpose, so the recall it shows for this detector is below 100% and honest.

For credentials that do have a prefix, the named secret rules remain the precise tool.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
