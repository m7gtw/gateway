# Console guide

Read this with the [contributor guide](../AGENTS.md) before changing `web/`, the native console: its source, build, byte budget and browser tests. Every rule of the contributor guide applies here as well, the console's session, CSRF, CSP and server-side permission rules included; this file adds the console's own rules and never relaxes one.

## Tests and Go

The repository writes new tests in Go where Go fits ([contributor guide](../AGENTS.md), "New tests are written in Go where Go fits"). The console's browser tests are the exception: they stay on Playwright, in JavaScript, because Go has no fitting equivalent, and the console's unit tests stay in JavaScript beside the code they test.

## Desktop first

The console is a desktop product: its users run the gateway from a computer. Layout, visual review, screenshots and polish are judged at desktop widths (1280 to 1440 px, both themes, scrolled and at the top). The phone layout (850 px and below) only has to keep working: content readable, nothing cut off, the rail a drawer. It gets no dedicated polish rounds, and a flaky phone-only browser test is fixed in the test, not by redesigning the phone view.

## Console performance

Every console change keeps the byte budget its build enforces (`web/scripts/check-bundle-budget.mjs`) and is measured before and after on a slow-phone profile. The console page is served Brotli/gzip-encoded and revalidated by `ETag`; touch screens get only transform and opacity animations, which pause out of sight and stop under reduced motion; lists filter with a short debounce; nothing shifts at rest.

How to measure, the budgets and their thresholds are in the [frontend performance skill](../skills/frontend-performance/SKILL.md).
