# Console guide

Read this with the [contributor guide](../AGENTS.md) before changing `web/`, the native console: its source, build, byte budget and browser tests. See [console security](../AGENTS.md#product-and-security-invariants).

## Tests and Go

Follow [Tests that prove something](../AGENTS.md#tests-that-prove-something). Keep console unit tests in JavaScript beside the code they test. After a failed run, rerun only the failed specs; run the full suite again only when a fix touched shared code (global CSS, `App.tsx`, shared browser fixtures, helpers or the layout probe).

## Desktop first

The console is a desktop product: its users run the gateway from a computer. Layout, visual review, screenshots and polish are judged at desktop widths (1280 to 1440 px, both themes, scrolled and at the top). The phone layout (850 px and below) only has to keep working: content readable, nothing cut off, the rail a drawer. It gets no dedicated polish rounds, and a flaky phone-only browser test is fixed in the test, not by redesigning the phone view.

## Simple by default

A screen is judged by how fast a person finishes its main task.

1. **Essentials first.** A form opens with only what it needs to save, in fill order; optional fields fold under a closed `More` (`web/src/Help.tsx`) named for its content. A required field never folds.
2. **Defaults fill the form.** A choice with one valid answer is preselected; a placeholder fits the current choice.
3. **Explanations behind an icon.** Anything longer than a short phrase goes in `Help` beside its label or heading (next to the `<h1>`, not inside: `PageTitle`). Only what the person must act on stays visible, in one sentence.
4. **Configuration out of the task.** A page's settings and its own flags fold at the end of the page; Home shows none. Integrity flags are never switched from a page: show the state, link to Settings & sources.
5. **Every record opens** a detail view (Overview, Usage, Settings); per-record editors live there.
6. **Aligned.** Content shares its panel's padding and left edge; labels above controls; values align to their column; nothing indented twice.
7. **Parity.** A console field keeps the API/YAML name, default and bounds; a folded field is still sent. Follow [rule 6](../AGENTS.md#working-rules).
8. **Menu follows the journey.** Every console page, including those hidden until their flag is on, belongs to one journey group, in order (`MENU_GROUPS` in `web/src/App.tsx`): Gateway (Home, Virtual keys, Playground, Providers, Model catalog, …), Access control, Policies, Observability, Agents, MCP, Prompts, Skills, Data, Cost attribution, Developer, Settings, Account; a product area keeps all its pages in its own group. Pages hidden from the reader are listed under "And more…" with why. Section names read as headings. Settings & sources uses the same groups, in the same order, for its feature flags and its settings panels, each a closed fold with its on/off count.
9. **One action, one place.** No second button to the same destination, except as the missing next step.
10. **Growing lists are rows** (name and secondary line, key facts, status, actions right), with default columns plus a **Columns** menu (kept in the browser), one filter row above, and **Select** + **Actions** running the existing per-record API call for each, with progress and per-record failures. Cards are for a few fixed items. Columns keep one fixed order in the table and the Columns menu (identity, ownership, reach, spend, dates, metadata), so a column turned on lands in its place. Every row keeps its actions in one **Manage** menu at the right (the same in every list); an action's result or error shows on the row.
11. **Grids are whole:** equal cards filling complete rows, content vertically centred, no holes or large empty areas.
12. **Home is the landing page**, also after sign-in; a direct link opens its page.
13. **No needless scrollbar.** Sections are spaced by the page `gap` only (no section margins); card padding is even.
14. **Names come from the provider.** Upstream model fields suggest the provider's listed models and warn (not block) on others; seeds and examples use listed names. Lists show the real model names a record reaches, never alias names; more than two show as "a, b +N more" with the full list in the tooltip.
15. **Records first, forms in a popup.** A page opens on its records (the list or table), with its one primary action as a button in the header; create and edit forms open in a modal over the page, so the layout never moves, and close after saving. Its secondary panels fold at the end, an empty list is one line plus that action, and no eyebrow label repeats the breadcrumb. Mark the primary records container with `data-records`; only the page header, notices and the records’ own controls may precede it.

## Sizes, density and fields

- **`rem` everywhere**, except hairlines, shadows and `@media`; use the `--density-*` tokens of `web/src/density.css`.
- **Pages use the full width:** content fills the window beside the rail (no centered max-width) with a 1 rem side margin, the top bar on the same edges.
- **One height per row:** every control in a row (button, select, input, segmented chip, menu button) uses the `--control-height` token (36 px desktop, 44 px phone), and inline icons centre on it; panels side by side start and end on the same lines (a notice above one goes above both). `tests/browser/layout-audit` measures it on every page.
- **Desktop density:** 36 px controls, 13 px text, 12 px secondary, 11 px column heads, 22–28 px titles; root 14 px at 1200 px to 16 px from 1600 px. Phones keep 44 px targets. `clamp()` only for the root and large headings/numbers.
- **Fields never cut text:** a select fits its option with the arrow clear of the border; a menu button (Filters, Columns) looks like a select: text left, the same chevron right.
- **Playground: one composer, an endpoint picker.** The model and endpoint pickers sit in the send box; the endpoint sets the input, options and result view (chat, responses, messages, images, embeddings, audio, moderation, rerank, video, realtime, A2A, MCP tool call…). Tabs only for different workflows (Chat, Compare, Compliance, Decisions, Prompts, Agent builder).
- **Copy is an icon:** the two-sheets icon (lucide `Copy`), a check once copied, the name in `aria-label` and tooltip. Code a user opens (snippets) floats in an opaque panel over the page, whole, never adding a scrollbar; a snippet is the basic call only (endpoint, key, model, message), no optional parameters.
- **Filter bars are one static line:** search, the main filters, a **Filters** menu for the rest (with the active count), **Columns**, view tools, count and ✕ clear; every control has a fixed width, so choosing a filter never moves another; only data names (teams, models) may end in an ellipsis.

## Numbers and charts

- **Money:** totals in cents from US$0.01; below, `< US$0.01` with the exact value in the tooltip (`dashboardUSD`); one request's cost in two significant digits (`smallUSD`). A cost is never "—": an `estimated` amount shows an "estimated" chip with its basis in the tooltip, and totals show the estimated share beside them ([pricing invariant](../AGENTS.md#product-and-security-invariants)).
- **Unit cost:** per 1M tokens, with `per request = US$0.000038` under it (two significant digits below a cent), both over requests with a USD valuation.
- **Caches are named apart:** provider prompt cache (`cache_read_tokens` share) vs gateway answer cache (`cache_hits`, flag `cache_hit_savings` + alias cache policy).
- **Home summarizes:** totals with previous-period change, trend lines, "Top 5" lists by name (never an internal ID).
- **Explain every "—"** in a closed fold above the totals: card affected, what the flag measures, what shows while off (or why data is missing, with the fixing link).
- **Buckets:** 1h by minute, 24h and 7d by hour, 30d by day; empty bucket = zero for counts, gap for measurements.
- **Charts:** one measure per chart (no dual axes), gaps for missing values, validated palette in fixed order, legend only for 2+ series, hover tooltip on every plot.

## Review in the browser

Look at every change in the running console before calling it done: touched pages, 1280–1440 px, both themes, top and scrolled.

## Console performance

Every console change stays within the fixed byte budgets enforced by `web/scripts/check-bundle-budget.mjs` and recovers headroom by slimming the bundle. The console page is served Brotli/gzip-encoded and revalidated by `ETag`; touch screens get only transform and opacity animations, which pause out of sight and stop under reduced motion; lists filter with a short debounce; nothing shifts at rest.

How to measure, the budgets and their thresholds are in the [frontend performance skill](../skills/frontend-performance/SKILL.md).

Fetch the endpoint catalog only when the API reference opens and keep the key route metadata derived from that catalog available synchronously.

Use system fonts in the closed console bundle.
