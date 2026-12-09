# Console guide

Read this with the [contributor guide](../AGENTS.md) before changing `web/`, the native console: its source, build, byte budget and browser tests. Every rule of the contributor guide applies here as well, the console's session, CSRF, CSP and server-side permission rules included; this file adds the console's own rules and never relaxes one.

## Console performance

Every console change keeps the byte budget its build enforces (`web/scripts/check-bundle-budget.mjs`) and is measured before and after on a slow-phone profile. The console page is served Brotli/gzip-encoded and revalidated by `ETag`; touch screens get only transform and opacity animations, which pause out of sight and stop under reduced motion; lists filter with a short debounce; nothing shifts at rest.

How to measure, the budgets and their thresholds are in the [frontend performance skill](../skills/frontend-performance/SKILL.md).
