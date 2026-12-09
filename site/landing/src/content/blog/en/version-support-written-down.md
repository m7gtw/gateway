---
title: "Version support, written down"
description: "Only the latest m7gtw version receives fixes, security fixes reach both editions the same day, and the release process already accepts a support line."
date: 2026-12-04
author: team
category: article
tags: [deploy, security, docs]
docs:
  - title: Version support
    href: /docs/operate/version-support/
  - title: Upgrade test N-1/N
    href: /docs/operate/upgrade-n1-n/
  - title: Editions and licences
    href: /docs/operate/editions/
draft: false
---

Before you put a gateway in production you want to know which versions get fixes. The [version support](https://m7gtw.com/docs/operate/version-support/) page now states it, in three rules.

## The policy today

- Only the latest version receives fixes. A fix ships in the next version, cut from `main`, and you upgrade to get it.
- Security fixes ship to both editions at the same time. Community and Enterprise are one image with one version number; a licence unlocks features, never a different build.
- Upgrades are tested. Each release runs the [N-1/N upgrade test](https://m7gtw.com/docs/operate/upgrade-n1-n/), where the previous version and the new one share a database during a rolling upgrade.

There is no long-term support line today.

## What a support line would take

The release workflow and CI already accept a release line, so opening one later is a decision and needs no change to them. A line is a branch named `release/<major>.<minor>`, started from the newest tag of that minor version. Fixes come from `main` through one script:

```sh
scripts/backport.sh 1.4 3f2c1ab 9d0e7c4
```

The script opens the branch if it does not exist, cherry-picks each commit with a reference to its original on `main`, and runs the fast gate. It never pushes and never tags.

From there a line is treated like `main`. Pushes to `release/*` run the same CI checks. A version tag on the line's branch goes through the same release workflow: the tag must match the declared version, the push checks must have passed on that commit, and the image is scanned before it is published under its own version only.

## What is not decided

What a line would cover, and for how long, is not decided yet. Until it is, plan on following the latest version.

This is a policy and a script. There is no feature flag, and it applies to both editions.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
