---
title: "Version support"
description: "Which m7gtw versions receive fixes, and how a fix reaches you."
---

Which m7gtw versions receive fixes, and how a fix reaches you.

[Editions and licences](/docs/operate/editions/) · [Upgrade test N-1/N](/docs/operate/upgrade-n1-n/) · [Support](/docs/start/support/)

## The policy today

- **Only the latest version receives fixes.** A fix ships in the next version; upgrade to get it. Versions are cut from `main`.
- **Security fixes ship to both editions at the same time.** There is one image and one version number for Community and Enterprise; an Enterprise licence unlocks features, never a different build.
- **Upgrades are tested.** Each release runs the [N-1/N upgrade test](/docs/operate/upgrade-n1-n/): the previous version and the new one share a database during a rolling upgrade.

There is no long-term support line today.

## How a support line would work

The release process already accepts a line, so opening one is a decision, not a project:

1. **A branch per line.** `release/<major>.<minor>` starts from the newest `v<major>.<minor>.<patch>` tag.
2. **Fixes come from `main`.** `scripts/backport.sh <major>.<minor> <commit>...` opens the branch if needed, cherry-picks each fix with a reference to its commit on `main`. It never pushes or tags.
3. **The line is checked like `main`.** Pushes to `release/*` run the same CI checks.
4. **It is released like `main`.** A `v<major>.<minor>.<patch>` tag on the line's branch goes through the same release workflow: the tag must match the declared version, the run of every job on that commit's push must have passed and its pull request (or a manual run) must have built it, and the image is scanned before it is published under its own version only (publishing a release).
5. **One image for both editions.** A line's security fixes would reach Community and Enterprise on the same day, like every other fix.

What a line would cover, and for how long, is not decided yet.
