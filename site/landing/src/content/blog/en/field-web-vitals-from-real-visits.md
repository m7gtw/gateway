---
title: "Field Web Vitals from real visits"
description: "Every page view of m7gtw.com reports LCP, INP, CLS, FCP and TTFB as one first-party event, rounded, with no user agent, and nothing under Do Not Track."
date: 2026-12-04
author: team
category: article
tags: [performance, frontend]
docs:
  - title: Design system
    href: /docs/design/overview/
draft: false
---

The lab numbers of m7gtw.com come from a slow-phone profile, as [a performance budget for every surface](https://m7gtw.com/blog/a-performance-budget-for-every-surface/) describes. That post left one thing open: real visits. Every page view of the landing page, the legal pages, the docs and the blog now reports its LCP, INP, CLS, FCP and TTFB to the site's own analytics.

## One event per page view

The page measures itself with the browser's `PerformanceObserver`, following the method of the `web-vitals` library, written in-house. It adds no dependency and about 0.7 KB (Brotli) per page.

The five values go out as one `web_vitals` event at the first moment the page is hidden. On a phone that is the last reliable moment, since an unload may never run. A page that loads in a background tab reports nothing: its paint times would measure the tab.

| Metric | Rounded to |
| --- | --- |
| `lcp`, `fcp`, `ttfb` | 100 ms |
| `inp` | 25 ms |
| `cls` | 0.01 |

`inp` is left out when the visitor never interacted, and `cls` where the browser has no layout-shift entries, instead of a false 0.

## What the event carries, and what it does not

Each event is labelled with the page type (`landing`, `docs`, `blog`, `blog_post` or `legal`), with `mobile` or `desktop`, and with the network's speed class where the browser has it. The device class comes from the viewport width only, never from the user agent.

Nothing is measured or sent under Do Not Track or Global Privacy Control, and the visit stays anonymous unless the visitor allowed the ID. The analytics tool's own Web Vitals report is off, so a view sends one report, not two. The privacy page says so.

Views can be sampled with `VITALS_SAMPLE_RATE`. The default is `1`, every view, while traffic is small.

## Read the 75th percentile

The target is the 75th percentile of each metric, per page type and device class. Because values are rounded into steps, the event's property report reads as a histogram: add the counts from the smallest value up, and the value where the sum reaches three quarters of the total is the 75th percentile.

```text
lcp  400 (30)  500 (25)  600 (10)  900 (5)   -> 70 views, three quarters is 53, p75 = 500 ms
```

This is part of the site, not of the gateway, so it has no feature flag. The code is `site/analytics/src/vitals.ts`, and the maintainers' site notes document the method.
