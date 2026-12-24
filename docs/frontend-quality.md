# Frontend: layout, filters and regression

[Console](console.md) · [AGENTS](../AGENTS.md) · [Browser tests](../web/tests/browser/console.spec.mjs)

## Layout per component

The `.panel` class describes the visual surface. Color, border, shadow and transparency can be shared; `display`, direction, columns and alignment belong to the component. A surface rule with `display: flex` caused the regression that squeezed headers, filters and data onto a single line. Removing only the login from that selector left the cause in the other menus; the current fix removes the flow from the shared rule.

Header, filters, results and paging follow a vertical order. Grids use columns that can shrink, long names/IDs wrap when needed and large tables scroll inside the panel. From 851 px up the console is a frame the size of the window: the document does not scroll, the sidebar is as tall as the window on every page and only the page's scroll area below the top bar scrolls, so scrolled content never shows behind the bar or above it. Below that width the sidebar is a drawer and the document scrolls. The sidebar has its own scroll, and switching menus returns the page to the top. The mobile menu closes after you choose a screen and can be closed from the backdrop.

## Filter matrix

| Screen | Controls | Where it filters |
| --- | --- | --- |
| Overview | Period and membership when the role is team-scoped; pulse and shortcuts | API/SQL, independent state |
| Analytics | Relative/custom period up to 90 days, principal, model, team, provider, key_id, operation; tabs, attribution, apply/reset and drill-down | API/SQL; search/sorting only over the authorized top 20 |
| Request logs | Relative/custom period, result, HTTP code, team, principal, key, model, provider, operation, request ID and trace ID | API/SQL, before paging |
| Administrative audit | Relative/custom period, request ID, actor, action and target | API/SQL, before paging |
| Model catalog: discovery | Source/connection, provider/mode when published, modality, minimum context, sorting and search | Advisory snapshot of the source, before paging |
| Model catalog: configured | Alias/upstream ID/provider/capability, status and capability | Authorized configuration snapshot |
| Providers | ID/protocol/URL, connection protocol and credential presence | Authorized snapshot; the text search also narrows the integrations directory |
| API access | Title/path/scope/flag, category, HTTP method and availability | OpenAPI catalog and authorized configuration state |
| API keys | Alias/ID/principal/model/scope/team, type, team and active/expired/revoked status | Authorized key list |
| Teams | Name/ID/policy and YAML/console origin | Authorized team list |
| Console users | Name/ID/team/role, role and state | Authorized administrative list |
| Rate policies | ID/subject, subject type and state | Authorized policy snapshot |
| MCP registry | Name/ID/URL/scopes and state | Authorized inventory |
| Settings & sources | Flag name/description/group, group and Enabled/Disabled | Authorized flag catalog |

Local searches are case-insensitive, combine terms and show a count and a clear action. They do not widen authorization or the API's completeness. Each control inherits the menu's operational flag; no visual option grants a role or access to another team. Credential presence reports configuration only, without vouching for validity or exposing the secret.

## Themes and the layout probe

The console has a dark and a light theme ([design system](design-system/overview.md)). The suite runs in the dark theme: the wrapper stores that choice, together with open filter panels, in the browser state it gives Playwright. Three specs set their own state:

- `theme-switch.spec.mjs`: with no stored choice the console is light on a dark system, at 1440 and 390 px, and stores nothing; Dark and System work when chosen, System following the system live; the page is light before any script runs; a stored choice wins and the site's old empty value is not one; the switch offers System, Light and Dark, stores the choice and keeps it across a reload; the menu works from the keyboard; the sign-in screen has the same switch; the rail stays dark in the light theme, and the three font families are embedded with no external request.
- `layout-themes.spec.mjs`: part of the layout audit below.
- `console-ux.spec.mjs`: the request log's six filters and **More filters**, and a key row's **Manage** menu with Revoke and Delete beside it.

## Layout audit

No screen of the console may show a broken layout, in either theme, at 1440, 1280 or 390 px. The audit is the check a reader would run by eye, done by the browser suite on every screen the suite opens. It has three parts, and a finding in any of them fails the suite.

1. **Every test ends with it.** The specs take `test` from `web/tests/browser/audited.mjs` instead of from Playwright. When a test passes, the screen it left open is audited at the three widths in both themes: the drawers, dialogs, menus, editors, builders, error states and full tables the specs end on are the audit's screens, with no second set of fixtures to keep. A screen already audited in the same state (the same document, with the same things open, chosen, checked and typed) is not audited twice. A test audits a screen it is about to leave with `auditNow(page)`.
2. **`layout-themes.spec.mjs` walks the rail.** Every page of the rail and every tab of each page (and the tabs a tab reveals), with every flag and permission on, twice: with the requests the fixtures do not know refused (the page's error or empty state) and with them left unanswered (its loading state). The sign-in screen, the request drawer, the theme menu and the Manage menu of the last key row are audited too, and each must be whole inside the window. A new rail page or tab enters this walk by itself.
3. **`layout-audit.spec.mjs` fills the main screens.** Thirteen screens, the ones the shared fixtures feed: their lists grown to what a busy installation shows (60 keys, 24 teams, 40 users, 50 requests, 30 models, 20 providers) with names, identifiers and addresses as long as operators write them. The spec also plants defects for each detector, on a page and in a drawer, and requires the audit to report each and to read clean without it; and it fails when any file of the suite takes `test` from Playwright directly.

`console-shell.spec.mjs` holds the desktop frame beside the audit. At 1440 by 1000 px, in both themes, it walks every page of the rail and every tab and requires that the document is exactly as tall as the window, that the rail (with its gap) and the content column are both that tall, that the top bar stays at the top, and that a page longer than the window scrolls inside the content column to its end; scrolled to its end, no box of the page may be drawn behind the top bar or in the gap above it (the part of it left after every box that clips it). It also presses the page keys with nothing focused, from the rail, from a field and under an open drawer, and checks a rail taller than the window. At 390 px it requires the document to scroll and the rail to be a drawer.

`console-controls.spec.mjs` holds the controls that had been made smaller than the rest: the flag actions of Settings & sources, the Evals sections, the API reference groups, the Agent runs filters, the Skill registry search, the Budget & TPM tabs, the Customer portal's checkbox lines, the icon buttons of Logs, Traces and Agent runs, the Reload buttons and folding heads of Settings & sources, the row buttons of Usage, the folding heads of Logs and Model catalog, the Playground's actions and every field of Traces, Agent usage, Settings & sources, Usage, Model catalog, Playground, Console users, Customer portal, Data governance, Team MCP and MCP registry must be at least 44 px high (inline text links are not held to it); the Model catalog's selects keep their arrow and its search is the 14 px filter field; a Customer portal checkbox sits on its label's line. It also requires the compact standard heading on Traces and Agent runs, the Span store and OTLP ingest panels of Request logs after the results panel and not inside it, and the invitation test address labelled over its field like the form's other fields.

### What a finding is

The probe is `web/tests/browser/layout-probe.mjs`. Each finding names the element, the classes of the boxes around it, and the screen.

| Finding | Meaning |
| --- | --- |
| `scroll` | The page is wider than the window (the finding names the innermost boxes past the edge), or a drawer or dialog scrolls sideways inside. |
| `clipped`, `cut` | Text cut off by its own box or by a box around it, with no ellipsis and no scroll area to reach the rest. |
| `spill` | Text that runs out of its own box where nothing clips it: a long name over the next column, two lines in a one-line button. |
| `overlap`, `covered` | Controls of one row drawn over each other, or text or a control drawn under a neighbour, asked of the browser at three points of each line. A fixed or sticky box, a menu, a dialog or a positioned box lifted with a `z-index` on top is another layer and is there on purpose; a clear box that draws nothing over the text hides nothing. |
| `outside` | A control a reader cannot bring into the window: off the side with no scroll area that really scrolls around it, or in a fixed layer taller than the window that does not scroll. Also a drawer, dialog or menu that leaves the window by a side. |
| `contrast` | Text, a typed value or a placeholder under 4.5:1 against the fills behind it (3:1 for large text), by the [design system's rule](design-system/color.md#contrast): translucent fills are composited over the page, and an `opacity` on the text or on a box around it counts. The finding says the two colors as painted. |

### Working with it

- `LAYOUT_AUDIT_DIR=<dir> npm --prefix web run test:browser` records every finding in `<dir>/findings-*.jsonl` with a full-page screenshot in `<dir>/shots/`, instead of failing each test: the survey before a round of fixes.
- `LAYOUT_AUDIT=on` ends every passing test with the audit of the screen it left open, at three widths and in both themes: a survey of the states only the specs build. By default only the two layout sweeps (`layout-themes.spec.mjs` and `layout-audit.spec.mjs`) audit, once per screen.
- A test that ends on a defect it planted itself (the inverse control of its own detector) calls `await endsOnPlantedDefect(page)` from `audited.mjs` just before planting it: the screen is audited as it is, and the planted one at the end is left out.
- Fix a finding at its cause, in the shared rule when several screens share it. Three shared rules to know: every field starts from one base rule (see [Forms](design-system/forms.md#field)); a table cell is one line unless its screen says a long value wraps (`white-space: normal` with `overflow-wrap`); and a table is at least 1050 px wide unless its screen says otherwise, so it goes inside a `.table-scroll` box.
- An inverse control that adds or removes a stylesheet rule is safe to audit afterwards: the audit makes the browser read its stylesheets again before it measures, and fails with `stale` if the page still has the layout of another width.

### What it does not see

The audit does not replace looking at the page.

- **Screens.** Only the last screen of a test is audited by itself; a dialog a test opens and closes is seen only if the test calls `auditNow(page)`. A screen no spec ends on with data is audited empty, loading and refused only. The walks click tabs (`role="tab"`), not the other view switches of a page.
- **Contrast.** Text over a gradient or an image is skipped, the label of a primary button among them (its pair is checked by `scripts/design-tokens.py`); so are the light of the background field behind glass, borders, focus rings and chart marks.
- **Covering.** A box that takes no pointer events (a sheen, a decorative overlay) is invisible to the browser's hit test, so the audit cannot say what it covers, nor whether a text that takes none is covered. A positioned box with a `z-index` is taken for a layer put there on purpose, whatever it covers. Each line is asked at three points (15, 50 and 85% of its width): a cover that falls between them is not seen.
- **Fields and scroll areas.** A value typed into a field that is wider than the field is not measured; inside an inner scroll area the audit checks what it can scroll through in a few screens; a scroll area of the page that also scrolls sideways is reported only when it is a drawer, a dialog or another layer, because tables and code scroll sideways on purpose.
- **Browsers.** Chromium only.

## Running the tests

Browser tests stay on Playwright, in JavaScript: the repository writes new tests in Go only where Go fits, and Go has no fitting equivalent for these ([AGENTS](../AGENTS.md), "New tests are written in Go where Go fits").

This requires the frontend dependencies and a Playwright browser:

```sh
npm --prefix web ci
PLAYWRIGHT_BROWSERS_PATH="$PWD/web/.playwright-browsers" node web/node_modules/playwright/cli.js install chromium --no-shell
npm --prefix web run build
PLAYWRIGHT_BROWSERS_PATH="$PWD/web/.playwright-browsers" npm --prefix web run test:browser
```

The browser wrapper starts and owns `cmd/console-preview` on a retained dynamic loopback listener, using the application's Go renderer, embedded bundle and CSP. It gives Playwright the exact origin and private synthetic filter preferences, then checks the actual server's exit and cleanup itself; no Playwright-managed web server can swallow a shutdown failure. Temporary state is removed on shutdown. The preview embeds `web/dist` as it is, so the wrapper refuses to start when the bundle is missing or older than any build input (sources, public files, Vite/TypeScript config, package manifests): run `npm --prefix web run build` after editing the console. An explicit `CONSOLE_PREVIEW_PORT` overrides port zero. On a host with Google Chrome installed, `PLAYWRIGHT_CHANNEL=chrome npm --prefix web run test:browser` uses that browser. In Linux CI, install the system dependencies with the official `playwright install --with-deps chromium` command before the gate. See [validation isolation](validation-isolation.md) for gate ownership and cache setup. Do not run browser downloads in the gateway process.

The suite runs in CI only, once a day on `main` (`daily.yml`), not on the pull request; a red daily run opens an issue that the next pull request fixes, and shows as a warning on the next release. The pull request's fast gate keeps the console's build, unit tests and contracts. The m7gtw.com site's browser specs do not run in the fast gate.

## What the suite proves

- Walks through the 14 menus at 1440×1000, 1024×768 and 390×844 px, with long identities, models, names and URLs.
- Detects cards squeezed by an unintended horizontal flow, overlapping panels and page overflow; tables keep internal scrolling.
- Exercises filter composition/clearing, the exact IDs sent to logs/audit, catalog paging and empty results.
- Simulates a catalog error, an expired credential, a login rejected in a short window, a viewer without administrative actions and mobile forms without writes.
- Injects the historical CSS rule as an inverse control: the detector must reject it.

[Fixtures](../web/tests/browser/fixtures.mjs) contain only synthetic data. The administrative API is intercepted in the test browser, write responses are denied and the provider APIs are never called. This tests the frontend; it does not replace the backend's authorization, PostgreSQL and provider tests. The viewer state checks presentation; the security barrier stays on the server.

Failures keep a screenshot and a trace in `web/test-results/`, which is ignored by Git and by the Docker context. The documentation gate ignores these generated artifacts. Do not write storage state or real tokens into the artifacts.

## Visual review

The three captures of the main screens on this page (model catalog, Analytics usage, Analytics on mobile) show the current look. The captures listed under the dated evidence sections below were taken before the redesign and show the screens as they were at that review.

After the gate, walk through the menus with MCP Playwright and examine screenshots on desktop and mobile. For a change to the shared CSS, reviewing only the login is not enough. Also check an open form, the results header above the table, readable filters and `curl` examples with their own width. Geometry tests do not judge every aesthetic choice and do not cover every browser engine.

The capture below uses synthetic test data, with no production metrics:

![Catalog with the fixed layout and synthetic data](images/console-model-catalog.png)

## Intermediate catalog width

Catalog filters keep a readable width between the main breakpoints too. The 632 px regression uses an inverse control that reproduces the old squeezing of the selects; inspecting the real UI complements the fixtures. Surface appearance stays separate from component flow.

## Operational controls and panels

`InsightPanel` keeps the header, refresh button and description of pricing/resilience consistent. The tests measure the rendered style: a button with a rounded border and a minimum height of 36 px, a 16 px title without the native margin, and at least 20 px of separation from the previous block. The inverse control removes the button class and the margin; the detector must flag the native button and the touching blocks. The general suite also rejects native `outset` buttons in the menus and enables pricing/circuits in the fixtures, so new components do not escape review.

Mobile captures wait for `aria-expanded=false` and for the sidebar transition to finish. `toBeVisible` alone does not prove there is no overlap during an animation. Inspect the images as well; geometry and computed style do not certify aesthetics or every possible state. The MCP captures with synthetic data walk through the 14 menus on desktop/mobile; the fixed components have additional cases for 632 px, error, empty, data and filters.

Fixed examples from the Playwright suite with synthetic data; the MCP review complements these checks:

![Pricing with the console's controls and typography](images/console-operational-pricing.png)

![Circuits with a standardized title, action and empty state](images/console-operational-resilience.png)

## Renderer and additional surfaces

The gate opens the UI through the [product renderer](frontend-bundling.md), with the real CSP and a closed bundle; it does not use Vite preview to claim production security. There are regressions for script/style injection and for loading without asset fetches. Playground is the 14th menu; only an explicit Send action can start inference.

Additional cases cover a price book draft with a captured version, rotation/a credential shown once, weight/limit fields, CSV with the report's interval/filters, and valuation with incomplete coverage/absence/error on desktop/mobile. The valuation table scrolls locally; margins cannot increase the document width. MCP execution requires a separate in-memory key, a compatible schema and an explicit action, without turning the console cookie into authorization.

The test preview always starts its own process (`reuseExistingServer:false`), so it never accidentally validates an old Vite server without CSP. Inverse controls change the authorized stylesheet through CSSOM; `addStyleTag` would be blocked by the CSP itself and would not prove the geometry detector. A malformed routing status response must stay contained in its panel and leave the neighboring circuit panel intact.

### Synthetic MCP visual evidence

The capture below was inspected through MCP Playwright at 1440 px; the same panel had a review and a regression test at 390 px. The `.invalid` server, arguments, masked key and result belong exclusively to the synthetic fixture. It is not a capture of a customer session and does not prove an external MCP integration.

![MCP registry and tools with synthetic data](images/mcp-tools-synthetic.png)

## Synthetic evidence — JWT bindings and cache

The Go renderer with the real CSP covers the new JWT bindings, exact cache and circuit policy panels. The local MCP review complemented the denial, conflict, form and viewport tests; the inverse style control detected a native button and the fix was validated in the computed CSS. The images below use synthetic fixtures only, with no real sessions, IDs or credentials.

- [JWT binding on mobile](images/jwt-bindings-synthetic-mobile.png).
- [Per-process cache status](images/cache-synthetic-desktop.png).

The captures are evidence of specific states, not universal proof that no regressions exist for every combination of data or configuration.

## Synthetic evidence — distinct experiences

MCP Playwright walked through Overview and the four Analytics tabs at 1440 and 390 px through the Go/CSP renderer. The review confirmed hierarchy, controls, isolated series markers and local table scrolling. The gate includes applied versus draft filters, out-of-order responses, cost precision/absence, permissions, refresh over a fixed window and dimension truncation.

- [Operational Overview](images/overview-synthetic.png).
- [Analytics — usage and model comparison](images/analytics-usage-synthetic.png).
- [Analytics on mobile](images/analytics-mobile-synthetic.png).

All captures use synthetic fixtures; no capture of the user session on localhost:8080 was exported. The inspection complements the tests and does not certify every possible data combination.

## Visual check of controls and navigation

New inputs/selects need an explicit theme, border, radius, contrast and a visible focus. Check the computed style and an inverse control that removes the style; geometry and a build alone do not prove correct presentation. Shared color tokens live in `web/src/style.css`; do not use a nonexistent CSS variable without a fallback. In mobile screenshots, wait for the sidebar to finish its transform and leave the viewport, and for its state/class to close. Inspect the synthetic images before recording the UI as validated.

## Synthetic evidence — governance and receipts

MCP Playwright checked the plan forms and the Durability panel at 1440 and 390 px, with no document overflow, dark fields, readable text and the sidebar outside the viewport during mobile captures. These are synthetic fixtures with every mutation blocked; they do not certify the external installation. The computed-style tests and inverse controls verify that removing the theme is detectable.

- [Receipts desktop](images/durability-desktop-synthetic.png) · [Receipts mobile](images/durability-mobile-synthetic.png).
- [Plans desktop](images/entitlements-desktop-synthetic.png) · [Plans mobile](images/entitlements-mobile-synthetic.png).


## Synthetic evidence — prompts, retention, latency and tags

The MCP inspections and browser tests use synthetic fixtures, with no real payloads or credentials. Theme, spacing, error/empty states and mobile navigation were checked; they do not certify every possible combination or production performance.

- [Retention desktop](images/retention-desktop-synthetic.png) · [Retention mobile](images/retention-mobile-synthetic.png).
- [Admin prompts desktop](images/prompts-desktop-synthetic.png) · [Admin prompts mobile](images/prompts-mobile-synthetic.png).
- [Latency per alias](images/latency-routing-desktop-synthetic.png) · [Latency mobile](images/latency-routing-mobile-synthetic.png).
- [Tag taxonomy](images/usage-tags-desktop-synthetic.png) · [Tags mobile](images/usage-tags-mobile-synthetic.png) · [Analytics filter mobile](images/usage-tags-analytics-mobile-synthetic.png).


## Synthetic evidence — per-team prompt viewer

MCP Playwright inspected 1440 and 390 px with synthetic templates. The viewer does not mount editing, publishing or rendering; content/history are readable, controls use the theme and mobile navigation closes without covering the document. The footer identifies per-team access, without turning an omitted global inventory into zero.

Eleven independent cases cover the three roles, loss of access, late success/error, responses with an incompatible ID/owner/schema and a new login with a different scope. Browser tests use fixtures and do not prove SQL authorization; that boundary has independent PostgreSQL/race tests. No capture of the real session was exported.

- [Viewer desktop](images/prompts-scoped-desktop-synthetic.png) · [Viewer mobile](images/prompts-scoped-mobile-synthetic.png).

## Synthetic evidence — streaming, defaults and entitlements

An independent report gathers six Node cases, nine Playwright cases and MCP captures of the Playground, default tags and the third entitlement on desktop/mobile. The reviewer reproduced the stale response that preceded the plan cap and verified its fix. Data and credentials are synthetic; SQL authorization has a separate review.

## Budget & TPM

The [quotas](budgets-and-tpm.md) page is part of the all-menus fixture and has its own cases for editing, conflict, error/empty, unknown balances, an approved rate and explicit adoption of a base. A separate visual review must inspect desktop/mobile in the Go/CSP renderer, themed controls and the absence of overflow. Drafts keep the reviewed version/fingerprint, and no action grants permission just because it is visible.


## Identity details

The API keys, Teams and Console users screens open a flag-gated detail view that preserves context when you go back. Test the window, refresh, available/restricted/disabled sections, an error without an old snapshot and an out-of-order response. Long fields wrap; tables have their own scroll. Sorting the inventory changes the SQL query and returns to the first page, without presenting a single-page sort as a global sort. The round's Playwright suites and visual review have evidence in the corresponding checkpoint.

## Evidence — identity, log columns and skills

The checkpoint keeps synthetic screenshots of identity, log columns and the skills catalog/editor on desktop/mobile, inspected by the author, by a separate review and by coordination. The new suites also exercise stale responses, loss of access, an incompatible JSON shape and a download started with a previous filter/scope. The inventory suite checks the theme of the three selects and applies its inverse control to the named selector; it does not assume there will be only one control.
