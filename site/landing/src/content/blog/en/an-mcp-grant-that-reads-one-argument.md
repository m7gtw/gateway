---
title: "An MCP grant that reads one argument"
description: "A tool grant can now restrict named arguments of a call to a list of exact values or a numeric ceiling, with a refusal code of its own and no expressions."
date: 2026-12-12
author: team
category: article
tags: [mcp, security, feature-flags]
docs:
  - title: Argument conditions
    href: /docs/features/mcp-execution/#argument-conditions
  - title: Why there is no policy language
    href: /docs/features/conditional-routing/#why-there-is-no-policy-language
  - title: MCP execution audit
    href: /docs/features/mcp-execution-audit/
draft: false
---

An MCP grant in m7gtw says which teams may call which tool. For many tools that is the right size. For some it is too wide. A team should open issues with `create_issue`, but only in its own repositories. A team may run `export_rows`, but never a million at a time. Until now the choice was to grant the whole tool or none of it.

With the new Community flag `mcp_argument_conditions`, a grant can restrict named arguments of the call.

## What a condition looks like

```yaml
features:
  mcp_argument_conditions: true
mcp_execution:
  servers:
    - id: tracker
      endpoint_url: https://tracker.example.com/mcp
      tools:
        - name: create_issue
          allowed_team_ids: [team_web]
          arguments:
            - name: repo
              allowed_values: [acme/web, acme/design-system]
        - name: export_rows
          allowed_team_ids: [team_web]
          arguments:
            - name: limit
              max: 1000
```

A condition names one top-level argument and takes one of two forms: a list of up to 32 exact strings, or a numeric ceiling. A grant takes up to eight conditions, and all of them must hold.

For a server managed from the console, the reviewer sets the same conditions per tool in the review screen. They are stored with the approval, shown with the server's grants and kept in every grant revision.

## A call must prove it is inside

The check fails closed. A call is refused when the conditioned argument is absent, appears twice in the arguments object, is of another JSON type, is a string outside the list or is a number above the ceiling. A value that differs only in case, or that has a listed value as its prefix, is outside the list.

The refusal is `403 mcp_argument_denied`. It names the argument, which is the operator's own word, and never the value the client sent. Nothing reaches the server and no budget is charged. The code is different from a schema error and from a guardrail block, so a client and an auditor can tell an authorization refusal from the other two. With the execution audit on, the call's record ends with that code.

## No expressions, on purpose

Other gateways solve this with an expression language evaluated per call. m7gtw does not have one, here or anywhere else. A condition has no operator to choose, no pattern, no wildcard and no path into nested values. That keeps every condition bounded, readable in a review screen by someone who did not write it, and checkable when the configuration loads.

The flag itself follows the same caution. With it off, a configuration or an approval that carries conditions is refused, never ignored. Conditions already stored with an approval stay enforced: turning a flag off never widens a grant.

Shipped in [m7gtw 0.1.5](https://github.com/m7gtw/gateway/releases/tag/v0.1.5).
