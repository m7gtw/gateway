# Documentation site guide

Read the [contributor](../AGENTS.md) and [documentation](../docs/AGENTS.md) guides before editing `docs-site/`, which publishes `docs/` at m7gtw.com/docs and via `docs_site.dir`. All rules in both guides apply here.

- **The source is `docs/`.** Edit there and run `npm run sync` or `npm run build`. `scripts/sync-docs.mjs` copies each published page into `src/content/docs/`, rewrites its links to site routes, renders the API reference and writes the Markdown twins and `llms.txt` / `llms-full.txt`. Never edit generated copies.
- **`navigation.mjs` decides what is published.** Duplicate pages/groups fail the build. Unlisted pages are excluded from the site and parameter-coverage/paragraph-length checks.
- **No broken link ships.** After `npm run build`, `npm run check` (`scripts/check-links.mjs`) fails on any built page or `llms.txt` entry that points at a file the build did not produce.
- **The dependency tree is public.** `package.json`, `package-lock.json` and `.npmrc` are exported with the gateway, because its security gate audits them: pin exact versions and keep the lock file in the same change.
- The landing page and the docs share the light theme by default and the stored theme choice; a layout or style change is checked on phones in WebKit as well as Chromium, with no horizontal panning and nothing shifting at rest.
