---
name: frontend-performance
description: Measure, budget and optimize the performance of m7gtw's web surfaces (the m7gtw.com landing and legal pages, the docs site, the blog and the gateway console). Use before changing any page, component, animation, asset, font, script, third-party tag or bundle, and to audit a surface for regressions.
---

# Frontend performance

Frontend is not only how it looks: it is how fast it loads and how smoothly it answers. Performance is a requirement of every change to a web surface, checked like correctness, and a regression is a defect.

Sources this standard draws on: the Core Web Vitals guidance (web.dev), the Frontend Performance skill of the Skills Directory (per-flow budgets, a blocking gate, diagnosis by sub-part), the Frontend Performance Optimizer listing (measure first, one change at a time), and what m7gtw measured on its own pages (2026-11-28).

## The rules

1. **Measure before and after, never guess.** Record the baseline, change one thing, measure again, keep the numbers with the change. A fix is done when the number moved.
2. **Measure on a slow profile, not a fast development machine.** A recent desktop hides almost everything. Use the profiles below.
3. **Budgets are per surface and per device class**, and a gate enforces them. A gate that only warns decays.
4. **Fix in impact order:** what ships first and blocks the first view, then what runs on every frame, then the rest.
5. **Touch screens get only composited motion** (transform and opacity), no backdrop blur and no moving background (AGENTS.md, public site). Nothing animates out of sight.
6. **Every regression check also covers its edge cases** (below). A fast page that breaks with reduced motion or without JavaScript is not done.

## Profiles

| Profile | How | Use it for |
| --- | --- | --- |
| Slow phone | Chromium through Playwright and CDP: `Emulation.setCPUThrottlingRate` 4, network 1.6 Mbps down, 750 kbps up, 150 ms RTT, 390×844 at DPR 3, touch | LCP, INP, CLS, long tasks, transfer |
| iPhone | Playwright WebKit with the iPhone 14 Pro and 17 Pro Max profiles | Frame pacing while scrolling (rAF deltas), Safari layout quirks |
| Desktop | Chromium, 1440×900, no throttling | Desktop layout and animation cost |
| Field | Real visitors: the `web_vitals` event in the first-party analytics, read as the 75th percentile per page type and device class | The only proof that users feel it |

DevTools throttling holds the document's bytes after the page's own navigation timing, so `responseStart` misses the emulated round trip: read TTFB from the `Network.requestWillBeSent` and `Network.responseReceived` events. Playwright starts Chromium with `--disable-back-forward-cache`; a back/forward check launches its own browser without it (`ignoreDefaultArgs`).

Read paints, layouts and style recalculations from a CDP trace (`Tracing.start` with the `devtools.timeline` category): the trace's paint area reports the layer's interest rect, not the dirty region, so count paints and name the elements that paint.

## Budgets

| Surface | Bytes (first view, all modules a page can import) | Lab targets on the slow-phone profile |
| --- | --- | --- |
| Landing and legal pages | JavaScript ≤ 100 KB gzip, CSS ≤ 50 KB gzip (`site/scripts/check-site.mjs` fails the build); today about 28 KB and 17 KB | LCP < 2.0 s, INP < 150 ms, CLS < 0.05, no task over 250 ms, total blocking time < 200 ms (`vitals.spec.mjs`); at rest after the hero, 0 paints in 2 s; at the top, at most 4 paints and 10 style recalculations in 2 s (touch tests). Measured 2026-11-28: LCP about 0.6 s (the h1), CLS 0, longest task about 110 ms before the first paint, INP 64 ms |
| Docs site | No new third-party script; Pagefind loads only when search opens; images sized, lazy and WebP | LCP < 2.5 s, INP < 200 ms, CLS < 0.1, no task over 250 ms, total blocking time < 200 ms on the Quickstart (`vitals.spec.mjs`). Measured 2026-11-28: LCP 0.6-0.8 s; the longest pages (API evals, 14,000 elements; benchmark reproduction) block 167 and 50 ms after `content-visibility` |
| Blog | Same as the landing's bytes (it shares its stylesheet and script, plus `blog.css`); images ≤ 200 KB each, WebP or SVG, sized and lazy (`site/scripts/check-site.mjs` and the renderer fail the build otherwise) | LCP < 2.5 s, CLS < 0.1, and on the slow phone no task over 250 ms and under 200 ms of total blocking time (`vitals.spec.mjs`). Measured 2026-11-29 (with tabs, diagrams, link cards and related posts): `/blog/` median LCP 608 ms (a card's summary), a post 592 ms (a paragraph; its diagram is lazy), CLS 0, longest task 0-64 ms, no blocking time, 135-137 KB transferred cold; JavaScript 29.4 KB and CSS 20.7 KB gzip. Video is self-hosted with `preload="none"`; no third-party embed. No moving background on the blog |
| Console | One closed inline bundle (`docs/frontend-bundling.md`): no external resource at all. A first visit downloads the whole page: JavaScript ≤ 3,500 KB and CSS ≤ 680 KB uncompressed, the page ≤ 4,200 KB as built, ≤ 1,100 KB with gzip and ≤ 880 KB with Brotli (`web/scripts/check-bundle-budget.mjs` fails `npm run build`). Measured 2026-11-29: JavaScript 3,308 KB, CSS 616 KB (fonts 117 KB), the page 3,924 KB, 1,036 KB gzip, 816 KB Brotli. A repeat visit revalidates (304, about 600 bytes) | First visit: FCP < 5.0 s on the slow phone (the download of the Brotli page is about 4.1 s of it); repeat visit FCP < 1.0 s; INP < 200 ms on the busiest screens (logs, analytics); a list of 10,000 rows stays responsive. Measured 2026-11-29 (`web/scripts/console-load-vitals.mjs`, median of three): first visit FCP 4,164 ms, LCP 4,400 ms, 866 KB transferred (was 19, 244 ms, 19, 488 ms, 4), repeat visit FCP 416 ms, LCP 652 ms; no blocking time after the first paint, longest task about 100 ms (the script's evaluation, before it). Typing in the logs filters 24 ms (slow phone) and 48-64 ms (desktop), CLS 0.0007 on load |

A budget change is a deliberate commit that says why.

## Checklist

Each item says what to do. "Applied" items are already in place: keep them. "Rejected" items were measured and lost, with the numbers; measure again only when what they depended on changes. "Follow-up" items are worth doing and too large for a pass of this skill; each is its own task. "Candidate" items have not been measured yet.

### Loading
- **Applied:** static HTML for the landing and docs (Astro), with no client framework on the landing.
- **Applied:** the m7 ai and contact modules load on first use (`import()`); Turnstile loads only when needed.
- **Applied:** hashed assets under `/_site/` and `/docs/_astro/` with `Cache-Control: public, max-age=31536000, immutable`; HTML revalidates.
- **Applied:** Brotli and HTTP/2 or 3 at the Cloudflare edge; nothing concatenated by hand.
- **Applied:** the presentation video uses `preload="none"` and a poster.
- **Applied:** speculation rules on the landing and legal pages (`prefetch`, moderate eagerness: hover or tap-down) for `/docs/` and `/docs/start/quickstart/`, never for side-effect URLs; allowed by hash in the landing CSP. Slow phone: the Quickstart's LCP after a tap went from 640 to 404 ms (2026-11-28). Gate: `vitals.spec.mjs` checks the prefetch on hover.
- **Not needed today:** `fetchpriority="high"` on the LCP element when it is an image. The LCP element of every page measured is text (the landing's h1, a docs paragraph). Keep: no lazy loading on anything above the fold.
- **Applied (2026-11-29) (console):** the `/ui/` page goes out Brotli- or gzip-encoded by `Accept-Encoding`, from copies made once per process (`console_compression`), and revalidates with an `ETag` instead of `no-store` (`console_revalidation`); a page restored from the back/forward cache reloads. Slow phone, first visit: FCP 19,244 → 4,164 ms, LCP 19,488 → 4,400 ms, 4,029 → 866 KB; repeat visit FCP 416 ms with a 304. Gates: `go test ./web` (each encoding decodes to the hashed page; 304 per encoding; flags off keep `no-store`) and the byte budget below. Measure again with `python3 scripts/with-console-preview.py -- node web/scripts/console-load-vitals.mjs`.

### Fonts
- **Applied:** self-hosted variable fonts (Space Grotesk, Manrope, JetBrains Mono) with `unicode-range` subsets; the console embeds them so it loads nothing external.
- **Applied:** `font-display: optional` on every face (docs-site `astro.config.mjs`, the landing's copies): a font that misses the first ~100 ms is used from the next page on, so nothing swaps after the first paint.
- **Rejected (2026-11-28):** fallback metrics (`size-adjust`, `ascent-override`, `descent-override`). With `optional` the font never swaps in after the first paint, so there is no shift to remove: CLS is 0 on every page on the slow phone, and the one shift on desktop was not text.
- **Rejected (2026-11-28):** preloading the heading's latin subset (Space Grotesk, 22 KB). On the slow phone the first view draws the h1 in the system font, since the font misses the block period; the preload makes it Space Grotesk, but the landing's LCP goes from 604 to 704 ms and the Quickstart's from 652 to 848 ms. Both stay inside budget; it trades a number for the brand font on a first visit.

### Images
- Explicit `width` and `height` (or `aspect-ratio`) on every image; WebP or AVIF; never more than 2x the displayed size; `loading="lazy"` and `decoding="async"` only below the fold.
- **Applied:** a docs image (`/docs/images/`, a file Astro does not process) gets its width and height, `loading="lazy"`, `decoding="async"` and a WebP at quality 90 in a `<picture>`, the PNG as the fallback (`docs-site/scripts/images.mjs`, run by `sync-docs.mjs` and `MarkdownContent.astro`). The one shown today, on Design → Cards, went from a 318 KB PNG to a 50 KB WebP: on the slow phone the page transfers 210 KB instead of 470 KB and its load event comes at 1.6 s instead of 2.8 s (the image sits inside Chromium's lazy-load distance on a phone, so it is still fetched there; farther down a page it waits). Gate: `vitals.spec.mjs`.
- **Not applicable yet:** the presentation video and its poster: `VIDEO` is null, so no file ships. When it does, the poster follows this list.

### JavaScript and CSS
- **Applied:** one small module per page; nothing imported whole for one function.
- **Applied:** no inline script without a CSP hash; no `unsafe-inline` for scripts.
- Do not import a library for what the platform does (IntersectionObserver, `structuredClone`, `Intl`).
- Search fields debounce (about 200 ms) before calling an API; long loops yield every 50 ms.
- **Applied (2026-11-28) (console):** a server list's text filter (`ListView`, e.g. Evals → Scores) waits 200 ms after the last key: typing "helpfulness" sent 11 requests and now sends 1. Already in place elsewhere: the customer portal's member search (250 ms); the request logs, analytics and query bar run on submit; the docs search is Pagefind's own.

### Rendering and smoothness
- **Applied:** on touch screens, only transform and opacity animate; no backdrop blur; no moving background; the background rings are gradients, not 45 px blurs.
- **Applied:** animations pause out of sight (IntersectionObserver) and stop under `prefers-reduced-motion` or the page's motion switch.
- **Applied:** decoration sits in its own elements, not in `::before` or `::after` that already draw something else.
- Never animate `top`, `left`, `width`, `height`, `margin` or `box-shadow`. Use `will-change` only just before an animation.
- **Applied:** `content-visibility: auto` with `contain-intrinsic-size: auto 320px` on the docs tables from the fourth on (screen only; they already scroll in their own box, so nothing is clipped). A table in the first screen was laid out at the placeholder height first and moved the text under it (desktop CLS 0.002), so the first three render as usual; none of the 40 pages with the most tables shifts on load at 1440 or 390 px. Slow phone, total blocking time: benchmark reproduction 339 → 50 ms, API evals 288 → 167 ms, variables 61 → 0 ms; INP of the search 152 → 80 ms; scroll CLS 0, a deep anchor lands where it did, find in page reaches the tables (Chromium and WebKit).
- **Not adopted:** the same on landing sections. The landing has no long task after the first paint and 756 elements; its blocks reveal on scroll, and containment would clip the glass highlights that overflow them.
- **Rejected (2026-11-28) (console):** virtualizing lists. No console list renders more than 100 rows: request logs and traces page 50 at a time, the list views 25, 50 or 100. Typing in the request-log filters with 50 rows costs INP 24 ms on the slow phone and 48-64 ms on desktop, about 32 DOM changes per key; there is nothing for virtualization to win. Revisit if a list ever renders a page over 100 rows.
- **Applied (2026-11-29) (console):** the bundle's syntax targets ES2022, which the console already needed (`structuredClone`): 54 KB less JavaScript. The build prints the heaviest modules (`web/bundle-report.json`) and fails over the byte budget.
- **Rejected (2026-11-29) (console):** Terser (−41 KB of 3,362 KB, −28 KB gzip, a new build dependency and about 5 s per build); Lightning CSS (−4 KB); a CSS purge (about 13 KB of source, part of it classes built at run time). The heaviest modules each serve one screen (endpoint catalog 248 KB, Evals 173 KB, before minification), which a closed single page cannot load later. See `docs/frontend-bundling.md`.
- **Candidate (console):** narrower fonts. The three embedded fonts are 88 KB of the 816 KB Brotli page (a font file does not compress further); narrowing their weight axes or glyphs needs a font tool in the build and touches the brand's type.

### Layout stability (CLS)
- **Applied:** reserved heights for the cards that fill in later; the idle page keeps its height (test).
- Reserve space for anything inserted late; never insert content above what the reader is looking at.
- **Retired (2026-12-06):** the landing's route-cycling gateway diagram, whose status box held every route's line so the card no longer grew (CLS 0.07 every cycle → 0), and its height gate in `vitals.spec.mjs`. Its successor, the request path, changes no text and no size at rest.
- **Applied (2026-12-06):** the request path's pulses are boxes moved by transform and opacity on every screen (`element.animate`), never a dash offset that repaints the drawing; they run only while their layout is on screen, the page is visible and m7 ai is closed; paused, under reduced motion or with a stored pause there are none. Its m7 mark is the still one, since a moving mark nested in the drawing would repaint all of it. Gates: `landing.spec.mjs` (pause, reduced motion, out of sight, an idle phone page keeps its height) and `mobile.spec.mjs` (touch: the five pulses animate transform and opacity only, at most 4 paints at rest at the top).
- **Applied (2026-12-12):** the landing's background (ribbons placed at shares of the page's height) is built only when the page's last element has arrived (`.c-pg:not(:has(>.c-launch)) .c-aur{display:none}`). A browser that paints while the HTML is still arriving moved every ribbon at each paint as the page grew: heights of 80, 749, 8936 and 9677 px during one load under a 6x slower CPU, shifts of 0.52 and 1.0, the field report's CLS of 1.0 on a busy CI runner; after it, at most 0.0006 in twelve such loads. Gate: `vitals.spec.mjs` (the HTML arrives in two parts, the second held until the first is painted: CLS 1.0 before, 0 after). Anything placed at a share of the page's height waits for the whole page, or sits in a box whose height is known from the start.
- **Applied (2026-11-28) (console):** the background field remounts per variant instead of moving the boot screen's blobs to the shell's places: desktop CLS on load 0.32 → 0.0007.

### Third parties
- **Applied:** none on the landing and docs. The Cloudflare Web Analytics beacon is injected by the edge and blocked by the CSP (its injection is being turned off).
- A new third-party origin needs an owner, a measured value and a CSP entry, or it does not ship.

### Navigation
- **Applied (verified 2026-11-28):** the landing and the docs enter the back/forward cache: no `unload` handler, HTML revalidates instead of `no-store`. Chromium restores `/`, `/pt-br/` and the docs on back with no reason against. Gate: `vitals.spec.mjs`. The console's HTML revalidates (`ETag`, 304) and, restored from the back/forward cache, reloads, so a session that ended meanwhile never shows; inside the console, back and forward are hash routes and need no cache.
- **Applied (2026-11-28), cache headers per asset type** (`_headers`, written by `site/scripts/assemble.mjs`): hashed assets (`/_site/*`, `/docs/_astro/*`, Pagefind fragments and index) are immutable for a year; HTML, Markdown twins, `llms.txt`, the sitemaps, Pagefind's entry files, the docs images, `og.png`, the favicon and the downloads revalidate (`max-age=0, must-revalidate`), because their names do not change when their bytes do. Reviewed and kept: a longer `max-age` on unhashed files could serve a stale image or entry file after a deploy.

### Field measurement
- **Applied (2026-11-29):** LCP, INP, CLS, FCP and TTFB of real visits to the landing, the legal pages, the docs and the blog, measured in-house with `PerformanceObserver` (the `web-vitals` method, no dependency; `site/analytics/src/vitals.ts`, about 0.7 KB Brotli per page) and sent as one `web_vitals` event per page view when the page is first hidden, to the first-party analytics at `/_m7/`: values rounded (100 ms, INP 25 ms, CLS 0.01), the page type, `mobile` or `desktop` from the viewport width only, the connection class where the browser has it; sampled (`VITALS_SAMPLE_RATE`, 1 while traffic is small); nothing under Do Not Track or GPC. Umami's own `data-performance` report is off (it fires at 10 s and misses a later INP or shift). Read the 75th percentile per page type and device class, as the maintainers' site analytics notes say. Lab numbers stay the leading indicator; field numbers are what visitors felt. Gate: `web/tests/docs-site/field-vitals.spec.mjs` (Chromium and WebKit).

## Regression gates

| Gate | Where | What it fails |
| --- | --- | --- |
| Byte budgets | `site/scripts/check-site.mjs` (every site build); `web/scripts/check-bundle-budget.mjs` (every console build, so the fast gate) | JavaScript or CSS over budget; the console page over its budget as built, with gzip or with Brotli |
| Touch motion | `web/tests/docs-site/mobile.spec.mjs` | Anything but transform or opacity animating on touch; paints at rest |
| Idle height and reveal | the same suite | A page that moves on its own; blocks shown late |
| Layout audit | `web/tests/browser/` (`docs/frontend-quality.md`) | Overflow and overlapping text on every console screen |
| CSP | `site/scripts/check-site.mjs`, the console's inline check | A script without its hash; an external resource in the console |
| Lab vitals | `web/tests/docs-site/vitals.spec.mjs` (docs-hosted suite, Chromium) | The landing, the Quickstart, the blog index or a blog post over LCP, CLS, longest task (250 ms) or total blocking time (200 ms) on the slow-phone profile, median of three cold loads, one test at a time (the suite runs one worker: beside a second test a page slowed four times shows tasks two to four times longer); the Quickstart not prefetched on hover; a docs image without size, lazy loading or WebP; a page kept out of the back/forward cache (the blog included); the landing's background moving while its HTML is still arriving. Each run's report carries its transfer in bytes. Five runs on 2026-11-28 all passed: landing median LCP 644-660 ms, quickstart 656-748 ms, CLS 0, blocking 0-4 ms |
| Field vitals | `web/tests/docs-site/field-vitals.spec.mjs` (docs-hosted suite, Chromium and WebKit); `site/analytics/test/library.test.ts` (fast gate) | A page view of the landing, the docs or the blog that sends no `web_vitals` event, or more than one; a field outside the catalogue or a value off its step; a CSP violation; anything sent under GPC |

## Edge cases every check covers

- Light and dark themes; `prefers-reduced-motion`; the page's own motion switch; `prefers-reduced-transparency`.
- No JavaScript: the content is there and readable.
- Every iPhone from the X to the newest Pro Max, and 320 px wide; zoom to 200%.
- A slow network: nothing waits on a request that could be skipped; a failed optional request does not block the page.
- A tab in the background: nothing keeps running.
- Back and forward navigation: state comes back without a reload when the page allows it.
- Long content: the longest docs page and a console list of thousands of rows.

## How to apply it to a change

1. Name the surface and the budget row it touches.
2. Baseline on the slow-phone profile (and the iPhone profile for motion), and note the numbers.
3. Make one change. Check the edge cases above.
4. Measure again, and run the gates. If a number got worse, fix it or say why in the change's description.
5. When a candidate is adopted, move it to Applied here and in AGENTS.md, and add its gate.
