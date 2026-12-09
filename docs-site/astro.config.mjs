import { defineConfig } from "astro/config";
import starlight from "@astrojs/starlight";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { navigation } from "./navigation.mjs";
import { apiAreas } from "./scripts/api-reference.mjs";
import { buildTarget, SITE_ORIGIN } from "./scripts/target.mjs";
import { writeSearchIndex } from "./scripts/search-index.mjs";

// gateway (default) or hosted (scripts/target.mjs). The hosted build is
// m7gtw.com/docs: it knows its public address, so Starlight writes canonical
// URLs, Open Graph addresses and the sitemap, and its pages carry structured
// data and the first-party analytics (src/components/Head.astro). It is
// written to dist-hosted/docs, which scripts/hosted-finish.mjs turns into
// the Cloudflare Pages deploy directory dist-hosted/.
const hosted = buildTarget() === "hosted";

// The hosted site draws text in the fallback font until the brand fonts are
// in the cache, instead of swapping them in mid-read: a swap after the first
// paint moved an API page by CLS 0.21, and preloading the fonts to beat the
// paint pushed LCP past 2 s on Lighthouse's mobile profile. "optional" keeps
// the first view stable and fast; the next page, and any reader whose
// connection fetches the fonts within the first ~100 ms, gets them.
const fontDisplayOptional = {
  postcssPlugin: "font-display-optional",
  AtRule: {
    "font-face": (rule) => {
      rule.walkDecls("font-display", (decl) => {
        decl.value = "optional";
      });
    },
  },
};
// After Starlight's search index (its own build:done hook, which runs first):
// the same index written from the pages in path order, so that one commit
// builds the same bytes on every checkout (scripts/search-index.mjs).
const sortedSearchIndex = {
  name: "sorted-search-index",
  hooks: {
    "astro:build:done": async ({ dir, logger }) => {
      const pages = await writeSearchIndex(fileURLToPath(dir));
      logger.info(`search index written again from ${pages} HTML files in path order`);
    },
  },
};

const areas = apiAreas(readFileSync(new URL("../api/openapi.yaml", import.meta.url), "utf8"));

// A page in a subdirectory of docs/ is named by its file name (sync-docs.mjs).
const pageSlug = (name) => name.split("/").pop().toLowerCase().replace(/[^a-z0-9_\- ]/g, "").replace(/ /g, "-");

// Plain text served without a charset is read as Latin-1 by browsers, which
// garbled every accent of llms.txt and the per-page Markdown. The dev server
// gets the charset here; static hosting gets it from public/_headers.
const utf8Text = {
  name: "utf8-text",
  hooks: {
    "astro:server:setup": ({ server }) => {
      server.middlewares.use((req, res, next) => {
        const path = (req.url || "").split("?")[0];
        const type = path.endsWith(".md")
          ? "text/markdown; charset=utf-8"
          : path.endsWith(".txt")
            ? "text/plain; charset=utf-8"
            : path.endsWith(".yaml")
              ? "application/yaml; charset=utf-8"
              : "";
        if (type) {
          const setHeader = res.setHeader.bind(res);
          res.setHeader = (name, value) =>
            setHeader(
              name,
              name.toLowerCase() === "content-type" ? type : value,
            );
        }
        next();
      });
    },
  },
};

// Product documentation. Content comes from ../docs through
// scripts/sync-docs.mjs; ../docs stays the single source. Both builds live
// under /docs: a gateway serves the gateway build from docs_site.dir next to
// its own Swagger UI at /docs/swagger/, and m7gtw.com serves the hosted one.
// The API reference is rendered into the site from api/openapi.yaml
// (scripts/api-reference.mjs), so it works without a gateway behind it.
export default defineConfig({
  base: "/docs",
  ...(hosted
    ? {
        site: SITE_ORIGIN,
        outDir: "./dist-hosted/docs",
        // Every stylesheet is a file: the hosted policy allows no <style>
        // element (scripts/hosted-finish.mjs writes it).
        build: { inlineStylesheets: "never" },
        // Fonts stay files: Vite would inline the smaller subsets as data:
        // URIs, which the policy refuses (font-src 'self'). Small scripts are
        // still inlined, each allowed by its hash: a file per script costs
        // the first view more round trips than their bytes.
        vite: {
          build: { assetsInlineLimit: (file) => (/\.(woff2?|ttf|otf)$/.test(file) ? false : undefined) },
          css: { postcss: { plugins: [fontDisplayOptional] } },
        },
      }
    : {}),
  integrations: [
    utf8Text,
    starlight({
      title: "m7gtw",
      // Brand symbol (brand-identity skill): the static m7, drawn inline by
      // the SiteTitle override from the console's m7 modules, floating and
      // blinking in CSS only; the favicon is the same mark as a file. The
      // MarkdownContent override draws the benchmark reproduction's charts.
      // ThemeProvider and ThemeSelect make light the theme of a reader who
      // never chose one; Starlight's own follow the system. Footer
      // adds the product name and the contact address under every page.
      components: {
        SiteTitle: "./src/components/SiteTitle.astro",
        MarkdownContent: "./src/components/MarkdownContent.astro",
        ThemeProvider: "./src/components/ThemeProvider.astro",
        ThemeSelect: "./src/components/ThemeSelect.astro",
        MobileMenuToggle: "./src/components/MobileMenuToggle.astro",
        Footer: "./src/components/Footer.astro",
        // Markdown twin link on every build; structured data and analytics
        // on the hosted one.
        Head: "./src/components/Head.astro",
      },
      // The social card of every page of the hosted site.
      head: hosted
        ? [
            { tag: "meta", attrs: { property: "og:image", content: `${SITE_ORIGIN}/docs/og.png` } },
            { tag: "meta", attrs: { property: "og:image:width", content: "1200" } },
            { tag: "meta", attrs: { property: "og:image:height", content: "630" } },
            { tag: "meta", attrs: { property: "og:image:alt", content: "m7gtw, the self-hosted AI gateway" } },
            { tag: "meta", attrs: { name: "twitter:image", content: `${SITE_ORIGIN}/docs/og.png` } },
          ]
        : [],
      favicon: "/favicon.svg",
      // tokens.css is generated from design-tokens/tokens.json and must
      // come first: m7gtw-theme.css maps its values onto Starlight.
      customCss: ["./src/styles/tokens.css", "./src/styles/m7gtw-theme.css", "./src/styles/bench-charts.css", "./src/styles/editions.css"],
      defaultLocale: "root",
      locales: { root: { label: "English", lang: "en" } },
      // The sidebar follows navigation.mjs, the same list that decides what
      // is published, so the two never disagree.
      sidebar: navigation.map((section) => ({
        label: section.label,
        items: [
          // sync-docs.mjs writes /docs/features/, the list of every feature page.
          ...(section.slug === "features" ? [{ label: "All features", slug: "features" }] : []),
          ...(section.items || []).map((file) => ({ slug: `${section.slug}/${pageSlug(file)}` })),
          ...(section.groups || []).map((group) => ({
            label: group.label,
            collapsed: true,
            items: group.items.map((file) => ({ slug: `${section.slug}/${pageSlug(file)}` })),
          })),
          ...(section.slug === "reference"
            ? [
                {
                  label: "API reference",
                  collapsed: true,
                  items: [
                    { label: "Overview", slug: "api" },
                    ...areas.map((area) => ({ label: area.name, slug: `api/${area.slug}` })),
                    { label: "Schemas", slug: "api/schemas" },
                  ],
                },
                // A gateway serving this build also has the interactive
                // Swagger UI; m7gtw.com has no gateway behind it.
                ...(hosted ? [] : [{ label: "API (Swagger)", link: "/swagger/" }]),
              ]
            : []),
        ],
      })),
    }),
    sortedSearchIndex,
  ],
});
