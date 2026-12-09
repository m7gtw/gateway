# Documentation site guide

Read this with the [contributor guide](../AGENTS.md) and the [documentation guide](../docs/AGENTS.md) before changing `docs-site/`, the site that publishes `docs/` at m7gtw.com/docs and in a gateway's `docs_site.dir`. Every rule of those two guides applies here as well; this file adds the site's own rules and never relaxes one.

- **The source is `docs/`.** `scripts/sync-docs.mjs` copies each published page into `src/content/docs/`, rewrites its links to site routes, renders the API reference and writes the Markdown twins and `llms.txt` / `llms-full.txt`. Change the page in `docs/` and run `npm run sync` (or `npm run build`); never edit a generated copy.
- **`navigation.mjs` decides what is published.** A page or group listed twice stops the build; a page it does not list is not on the site, and the parameter-coverage and paragraph-length checks do not count it.
- **No broken link ships.** After `npm run build`, `npm run check` (`scripts/check-links.mjs`) fails on any built page or `llms.txt` entry that points at a file the build did not produce.
- **The dependency tree is public.** `package.json`, `package-lock.json` and `.npmrc` are exported with the gateway, because its security gate audits them: pin exact versions and keep the lock file in the same change.
- The landing page and the docs share the light theme by default and the stored theme choice; a layout or style change is checked on phones in WebKit as well as Chromium, with no horizontal panning and nothing shifting at rest.
