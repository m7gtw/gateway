# Closed console bundling

The Vite build generates `dist/asset-manifest.json` with one JavaScript entry and one CSS stylesheet. The Go package [`web`](../web/inline.go) validates the manifest and embeds both in the HTML. That way, the page loads its code and style from the same image, even while pods of different versions coexist. The admin API stays on the same origin.

## Contract and limits

| Element | Limit or rule |
| --- | --- |
| Manifest / source HTML | 64 KiB each |
| JavaScript | 4 MiB; one ES module entry |
| CSS | 1 MiB; one stylesheet |
| Manifest chunks and imports | Rejected |
| Additional references in the HTML | Rejected |
| CSS `@import` / external URL | Rejected; data URIs and local fragments are allowed |
| CSP | Separate SHA-256 hash of the JS/CSS bytes; no generic inline authorization |
| HTML cache | `no-cache` with an `ETag` of the page's bytes, per encoding (`console_revalidation`, on by default); `no-store` with the flag off |
| HTML encoding | Brotli or gzip by `Accept-Encoding`, from copies made once per process, with `Vary: Accept-Encoding` and the exact `Content-Length` (`console_compression`, on by default); the page as built with the flag off |
| Byte budget | JavaScript 3,500 KB, CSS 680 KB, page 4,200 KB, 1,100 KB with gzip, 880 KB with Brotli; `npm run build` fails over it (`web/scripts/check-bundle-budget.mjs`) |

Line breaks are normalized before insertion and hashing. The hashes belong to the process's immutable build, not to a session. `script-src-attr` and `style-src-attr` are `none`. No secret or session data goes into the generated HTML. Cookie protections, CSRF, sanitization and API authorization remain independent.

Compression and revalidation change how the bytes travel, never which bytes: the browser decodes exactly the page that was built and hashed, and the CSP is the same on every answer (`go test ./web` decodes each encoding and checks the hashes). The page holds no session data, so a size or a validator reveals nothing about a user; a page restored from the back/forward cache reloads (`web/src/main.tsx`). See the [`console_compression`](console.md#console_compression-flag) and [`console_revalidation`](console.md#console_revalidation-flag) flags.

Boot validates the bundle when the `ui` flag is on, and makes the compressed copies when `console_compression` is on: gzip at once, Brotli in the background. `go test ./web` validates the embedded build and the negative scenarios. Playwright starts [`cmd/console-preview`](../cmd/console-preview/main.go), which uses the real Go renderer on loopback and receives no provider or database credentials. The APIs are synthetic fixtures. The CSP regression test proves boot with no requests to the assets and blocks injected script/style without a hash.

## What the bundle weighs

`npm run build` prints the page's weight against its budget and the heaviest modules, from `web/bundle-report.json` (written next to `dist`, never into it, since everything in `dist` is served). Measured 2026-11-29: JavaScript 3,308 KB, 668 KB of it after Brotli; CSS 616 KB, of which the three embedded fonts are 117 KB (88 KB after Brotli, since a font file is already compressed) and the rules 61 KB after Brotli.

Almost all of the JavaScript is the console's own code: React DOM is 135 KB and the icons 57 KB, before minification; no library appears twice. The heaviest modules each serve one screen: the endpoint catalog (248 KB), Evals (173 KB), trace detail (116 KB), dashboards (91 KB). In one closed page a screen's code cannot load later, so they stay.

Not cut, with the reason:

- **A stronger minifier.** Terser saves 41 KB of 3,362 KB (28 KB after gzip) and costs a new build dependency and about 5 s per build.
- **Lightning CSS.** It saves 4 KB of the stylesheet.
- **A CSS purge.** About 13 KB of the stylesheets' source names classes no source file mentions, and some of those classes are built at run time (`tone-${x}`), so removing them blind could change a screen.
- **Smaller fonts.** They are already the latin subsets. Narrowing the weight axes or the glyphs needs a font tool in the build and changes the brand's type; it is a separate decision.

## Exception: API reference at `/docs/swagger/`

Swagger UI is not part of the console bundle. It is a separate page at `/docs/swagger/` that loads the pinned copy of `swagger-ui-dist` (`/ui/swagger-<version>/`, copied at build time by `web/scripts/copy-swagger.mjs`) and `/ui/api-docs.js`. That page's CSP is `script-src 'self'` with neither `unsafe-inline` nor `unsafe-eval`, and `style-src 'self' 'unsafe-inline'`, because Swagger UI uses inline styles. The console remains a closed bundle with hashes. The documentation site, at `/docs/`, has its own CSP, with each page's inline scripts allowed by hash. Only assets with a hash or a version in the path get immutable caching.

The public reader site is not part of the gateway: it is built from `docs-site/` and published on its own (`docs_site.url`), or served from an operator build (`docs_site.dir`, with its constrained root and no fallback). Only the console assets are built before compiling from source. Its page-specific CSP stays separate from the console. See [deployment modes](deployment-modes.md#documentation-site).

## Evolution and rollout

Do not add lazy chunks, fonts or external images without updating this contract, the CSP and the browser tests. The gate must reject an incompatible build before publishing. Self-contained HTML increases the bytes transferred per first visit and reduces the benefit of independent asset caching; compression and revalidation recover most of it (slow phone, first contentful paint of a first visit 19.2 s → 4.2 s, of a repeat visit 0.4 s).

The first migration from a version that emitted HTML with external references must take old tabs and caches into account. After the migration, pages emitted by the new renderer do not depend on another pod's JS/CSS files. API compatibility, PostgreSQL migrations, session and configuration across versions still require their own validation.

See [frontend quality](frontend-quality.md), [Kubernetes profile](kubernetes-availability.md) and [deploy modes](deployment-modes.md).
