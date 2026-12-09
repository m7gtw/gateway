---
title: A performance budget for every surface
description: How m7gtw measures its landing page, docs, blog and console on a slow phone, what each surface may spend, and which optimizations held up.
date: 2026-11-28
author: team
category: article
tags: [performance, frontend, testing]
docs:
  - title: Design system
    href: /docs/design/overview/
  - title: Motion
    href: /docs/design/motion/
  - title: Cards, with the page's one image
    href: /docs/design/cards/
---

"Frontend is beauty and speed": on 28 November 2026 the project's owner made performance a requirement of every change to m7gtw's web surfaces, checked like correctness. A regression is a defect. The method lives in the repository as a skill, `skills/frontend-performance/SKILL.md`, and the results are recorded in the standing rules.

## Measure on a slow phone, not on the dev machine

The first rule is to measure before and after, never guess, and never on the machine the code is written on: it hides almost everything. The reference profile is a slow phone, driven through Playwright and the Chrome DevTools protocol:

- the CPU slowed four times;
- 1.6 Mbps down, 750 kbps up and 150 ms of round trip;
- a 390 × 844 screen at device pixel ratio 3, with touch.

WebKit on iPhone profiles covers scrolling and Safari's layout, and a 1440 px desktop covers wide layouts.

## A budget per surface

Each surface has its own row, and a gate enforces it, because a gate that only warns decays:

| Surface | Bytes | Lab targets on the slow phone |
| --- | --- | --- |
| Landing and legal pages | JavaScript ≤ 100 KB, CSS ≤ 50 KB (gzip) | LCP < 2.0 s, CLS < 0.05, INP < 150 ms |
| Docs | no new third-party script; images sized, lazy, WebP | LCP < 2.5 s, CLS < 0.1, INP < 200 ms |
| Blog | as the landing; images ≤ 200 KB, WebP or SVG | LCP < 2.5 s, CLS < 0.1 |
| Console | one closed bundle, nothing external | INP < 200 ms on the busiest screens |

On the landing, docs and blog rows, no task may run over 250 ms, and total blocking time stays under 200 ms. The byte budgets fail the site build (`site/scripts/check-site.mjs`). For the landing, the Quickstart and the blog, the lab targets fail the browser suite (`web/tests/docs-site/vitals.spec.mjs`), which loads each page cold three times and takes the median.

## What held up, with its numbers

Each change was measured alone, before and after:

- **Prefetch on intent.** Speculation rules fetch the docs and the Quickstart when a link is hovered or touched. On the slow phone, the Quickstart's LCP after a tap went from 640 to 404 ms.
- **Long tables render when near.** `content-visibility: auto` on the docs tables. Blocking time fell from 339 to 50 ms on the benchmark reproduction page, and from 288 to 167 ms on API evals.
- **Images sized, lazy and in WebP.** The one image on Design → Cards went from 318 KB with the page to 50 KB, loaded near the screen.
- **Reserved heights.** The landing's gateway diagram keeps every route's line in its status box, so the card no longer grows: desktop CLS of 0.07 per route cycle went to 0.
- **The console's background stays put.** It no longer moves on load: desktop CLS went from 0.32 to 0.0007.
- **Debounced filters.** A console list's text filter waits 200 ms after the last key: typing one word sent 11 requests and now sends 1.

::link{href="https://m7gtw.com/docs/design/cards/"}

## What was measured and turned down

A rejected idea keeps its numbers, so nobody measures it again without a reason:

- **Font fallback metrics.** With `font-display: optional` the font never swaps in after the first paint, and CLS was already 0.
- **Preloading the heading's font.** It makes the first view use the brand font, but the landing's LCP went from 604 to 704 ms. Both are inside the budget, so it is a design trade-off, and the maintainers' call.
- **Virtualized console lists.** No list renders more than 100 rows, and typing with 50 rows costs 24 to 64 ms of interaction time.

:::reproduce
From a clone of the repository, build the site, then run the lab vitals in the docs-hosted browser suite:

```sh
scripts/build-site.sh
npm --prefix web run test:docs-hosted -- vitals.spec.mjs
```

Each test's report carries the three runs' numbers, so you can see how far each page sits from its budget.
:::

## What is still open

The console is the outlier. Its 4.0 MB of HTML, with the whole bundle inline, goes out uncompressed: on the slow phone the first paint comes at 19.3 s, and about 5 s is expected with gzip. Compressing it, auditing its 3.4 MB of JavaScript and 0.6 MB of CSS, and measuring real visits instead of the lab are each their own task, and each will be measured the same way.
