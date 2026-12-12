---
title: "The documentation site is the user guide"
description: "The docs are published at m7gtw.com/docs with an API reference, and three static checks fail a change that leaves a parameter undocumented."
date: 2026-12-04
author: team
category: article
tags: [docs, testing, configuration]
docs:
  - title: Quickstart
    href: /docs/start/quickstart/
  - title: All variables
    href: /docs/reference/variables/
  - title: Configuration parity
    href: /docs/reference/configuration-parity/
  - title: Serving the documentation site
    href: /docs/operate/deployment-modes/#documentation-site
draft: false
---


The m7gtw documentation is published at `https://m7gtw.com/docs`, and it is the user guide: every parameter has an entry that says what it is, how to use it and where. Three static checks in the fast gate keep it that way.

## The published site

The build produces a static site for Cloudflare Pages with a strict Content Security Policy (inline scripts by hash only, nothing from another origin), HSTS, long caching for hashed files, canonical URLs, a sitemap and a `robots.txt` that admits search and AI crawlers by name. Every guide page has a meta description and a Markdown twin, and `llms.txt` at the root lists them.

## An API reference from the contract

Every build renders `api/openapi.yaml` as pages under `/docs/api/`, one per area, each with its Markdown twin. Links to the contract in the guide open these pages. A gateway still serves its Swagger UI at `/docs/swagger/`.

The gateway binary does not contain the docs. To serve a copy next to the gateway, for example on an installation without internet access, build it and point the gateway at it:

```yaml
docs_site:
  url: ""
  dir: /srv/m7gtw/docs-site/dist
```

## Three checks, about 3 seconds

- **Coverage** (`scripts/check-docs-coverage`): every YAML key, `GATEWAY_*` variable, Helm value, admin route per method and query parameter has a documented entry. When the check landed that was 959 YAML keys, 123 Helm values, 393 routes and 344 query parameters; the script prints the current counts, which grow with the code.
- **Parity** (`go run ./scripts/check-docs-coverage config-parity`): what YAML can set, the admin API and the console can set too, with written exceptions. The baseline of known gaps could only shrink, and `scripts/config-parity-baseline.json` is now empty.
- **Feature flags** (`go run ./scripts/check-docs-coverage feature-flags`): every flag is documented and controllable in the console. A [separate post](https://m7gtw.com/blog/every-feature-flag-on-one-page/) covers the page that lists them.

About 500 missing reference rows, route lines and OpenAPI parameter descriptions were written to make the checks pass the first time.

## A Quickstart that runs in CI

The [Quickstart](https://m7gtw.com/docs/start/quickstart/) was rewritten around getting the image, Compose, the first call, the console, an app key and choosing a deploy. Its commands are run by `scripts/run-quickstart.py` in CI whenever the page or the deploy inputs change, so a command that stops working fails a build before it reaches a reader.

:::reproduce
From a clone of the repository:

```sh
go run ./scripts/check-docs-coverage
go run ./scripts/check-docs-coverage config-parity
go run ./scripts/check-docs-coverage feature-flags
```
:::

The published site has no feature flag. A gateway serves its own copy only when `docs_site.dir` is set and the `docs_site` flag is on. That flag is in the Community edition, on by default, and requires `ui`.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
