---
title: Every feature flag on one page
description: How the list of all of m7gtw's feature flags is generated from the code, checked against the docs on every change, and backed by a startup check.
date: 2026-11-28
author: team
category: article
tags: [feature-flags, configuration, docs]
docs:
  - title: All variables
    href: /docs/reference/variables/
  - title: Build-time feature defaults
    href: /docs/operate/edition-defaults/
  - title: The console's feature management
    href: /docs/features/console/#feature_management-flag
  - title: Trace explorer
    href: /docs/features/trace-explorer/
---

Every capability of m7gtw that can be turned on or off has a feature flag: a switch in the `features:` block of the gateway's YAML. On 28 November 2026 the project's owner asked for two things: every flag described, and one page that lists them all. That page is now [All variables](https://m7gtw.com/docs/reference/variables/), and nobody writes it by hand.

## One page, three sources

The page is `docs/variables.md`, published at `/docs/reference/variables/`. `scripts/render-feature-flags.py` writes it from three sources, none of them copied by hand:

- **the flag catalog**, from `go run ./cmd/edition -flags`: each flag's compiled default, whether it can change while the gateway runs, and the flags it requires;
- **the shipped values**, from the `features:` block of `config/gateway.yaml`;
- **what each flag does**, from its block in the docs: a heading "`<id>` flag" followed by a Field/Value table with the rows *What it does*, *Default*, *When on*, *When off*, *Requires* and *Change it*.

On the day it was written, the page counted 450 flags: 89 on in the shipped configuration, 416 that can change at run time and 34 that take effect only at startup. Those numbers come out of the generator, so they move when the code does.

::link{href="https://m7gtw.com/docs/reference/variables/"}

Turning one on is one line in your YAML:

```yaml
features:
  otlp_logs: true
```

## The check that keeps it true

A generated page can still drift if its sources disagree. So the same script has a `--check` mode, and the repository's fast gate runs it on every change. It fails when:

1. a flag in the catalog has no docs block, or has more than one;
2. a block names a flag the catalog does not know;
3. a block's *Default* row disagrees with the compiled default or the shipped value;
4. a *Change it* row promises a run-time change the code refuses, or hides one it allows;
5. a *Requires* row leaves out a prerequisite the code enforces;
6. `docs/variables.md` is not exactly what the script renders.

A new or changed flag therefore means its docs block first, then one command, and the gate tells you which of the two you forgot.

## Flags that need other flags

Some flags only work with others: the trace explorer needs the span store, for example. Before 28 November, only the configuration bundled with the gateway was checked for this. An operator's YAML that turned the explorer on without the store loaded fine, and the feature silently did nothing.

Now `Validate` in `internal/config/config.go` runs the dependency check last, after the more specific messages, for an operator's YAML and for a change made at run time. The gateway refuses the configuration and names both flags: `edition flag <flag> requires <other>`.

:::::reproduce
From a clone of the repository, with Go and Python 3 installed:

::::tabs
:::tab[The docs check]
```sh
python3 scripts/render-feature-flags.py --check
```

While the docs and the code agree, it prints `feature flags OK: 450 flags, each with one block that matches the code` (the count follows the code) and exits 0.
:::
:::tab[The startup check]
```sh
go test ./internal/config -run TestValidateRefusesFlagWithoutItsPrerequisites
```

The test loads a YAML with `trace_explorer` on and `span_store` off, expects the refusal to name `trace_explorer requires span_store`, then turns the store on and expects that refusal to go away.
:::
::::
:::::

## What this buys an operator

One page answers "what can I turn on, what is on by default, and do I need a restart?", and each row links to the full description of that flag. Because the gate compares the page with the code on every change, what it says about defaults, restarts and requirements is what the code has.
