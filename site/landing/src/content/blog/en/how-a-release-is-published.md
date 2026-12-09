---
title: "How a release is published"
description: "A release of m7gtw waits for a maintainer's approval, its tags cannot move, and every workflow is linted, scanned and pinned before it can run."
date: 2026-12-07
author: team
category: article
tags: [security, deploy]
docs:
  - title: Release publishing controls
    href: /docs/security/secure-development/#release-publishing-controls
  - title: Workflow security lint
    href: /docs/security/secure-development/#workflow-security-lint
  - title: Code scanning (CodeQL)
    href: /docs/security/secure-development/#code-scanning-codeql
  - title: Security policy
    href: /docs/security/secure-development/#security-policy
draft: false
---

A release is the moment a gateway's code reaches other people's machines, so it is where a stolen credential does the most damage. Two supply-chain incidents in other AI projects this year followed that path: one through a poisoned scanner action in continuous integration, one through stolen command-line tokens used to change the release pipeline, approve it and delete its logs. We set up the m7gtw repository so that neither path publishes a release on its own.

## A release waits for an approval

Only one job can write packages: it pushes the image and the Helm chart, signs them keyless and attests their SBOM and build provenance. That job runs in a protected `release` environment that accepts only `v*` tags and waits for a maintainer to approve it. A token that can push a tag still cannot publish without that approval.

## Tags and releases do not move

A ruleset refuses to update or delete any `v*` tag, and only administrators can create one. Releases are immutable once published, and the release page itself is written by the workflow from versioned notes, with the published digests appended, never by a person's token.

## Every workflow is checked before it runs

The repository refuses an action that is not pinned to a commit. Every workflow passes a security lint in every gate run (template injection, excessive permissions, dangerous triggers, cache poisoning), and the push that gates a release reads no cache. CodeQL scans the Go and TypeScript code, the OpenSSF Scorecard grades the repository's practices in public, and a dependency review fails a pull request that adds a vulnerable dependency or a license outside the project's policy.

## Reporting a problem

`SECURITY.md` lists the supported versions and how to report a vulnerability privately through the repository's Security tab. The details of every control are in [secure development](https://m7gtw.com/docs/security/secure-development/#release-publishing-controls).

Shipped in [m7gtw 0.1.0](https://github.com/m7gtw/gateway/releases/tag/v0.1.0).
