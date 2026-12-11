---
title: "The m7gtw.com landing page"
description: "What m7gtw.com holds: the landing page, a 40-second console tour, m7 ai answering from the docs, and one script that builds it all."
date: 2026-12-04
author: team
category: article
tags: [frontend, cloudflare, deploy]
docs:
  - title: Overview
    href: /docs/start/overview/
  - title: Quickstart
    href: /docs/start/quickstart/
draft: false
---

m7gtw.com now opens on a landing page. It says what the gateway does, shows the console, and leads to the Quickstart and the docs, with Terms of Service and Privacy pages beside it. The whole site is in English.

## What is on the page

- What the gateway does, a console view and the drop-in SDK sample.
- The nine steps from the first provider to production.
- m7gtw's own benchmark figures, read from the recorded reproduction data, with links to the full benchmark in the docs and to the public leaderboard.
- The quickstart, the docs, the editions, a FAQ and a contact form.

The dark and light themes share the docs site's stored choice, so the theme you pick on one follows you to the other. Each page has a Markdown twin, structured data and a sitemap entry, and the root `llms.txt` lists the site's pages before the docs.

## A 40-second tour of the console

A "Watch the tour" button under the hero leads to a 40-second video of the real console, with an AI-generated opening.

## m7 ai and the contact form

The site's assistant, m7 ai, answers at `/api/ask` and only about m7gtw. It reads a lexical index of the published docs kept in Cloudflare D1 and answers with Workers AI's `gpt-oss-20b`. Around the model there is a Turnstile check, per-connection limits (6 questions in 10 minutes, 40 a day), an input screen before the model and an output screen after it. A daily ceiling keeps it inside the free allocation; past it, m7 ai says it is back tomorrow. Questions are not stored.

The contact form posts to `/api/contact`, which stores the message in D1 behind Turnstile and a honeypot field.

## One build, one deployment

The landing page, the docs and the two Functions ship as one Cloudflare Pages deployment. Two scripts and a workflow cover it: `scripts/setup-site-resources.sh` creates the resources, `scripts/build-site.sh` builds and checks the site, and `.github/workflows/deploy-site.yml` publishes it.

```sh
scripts/build-site.sh
```

The last line names the deploy directory, `site/dist`. The build runs the offline checks of every page outside the docs (SEO, links, the Content Security Policy hashes, byte budgets) and fails on any of them.

The site has no feature flag: it is not part of the gateway binary. To start with the gateway itself, follow the [Quickstart](https://m7gtw.com/docs/start/quickstart/).
