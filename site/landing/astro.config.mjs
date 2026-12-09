import { defineConfig } from "astro/config";

// The m7gtw.com landing and legal pages: static HTML at the root of
// the Cloudflare Pages project "m7gtw", next to the hosted docs at /docs
// (scripts/build-site.sh joins the two into site/dist/). Stylesheets and
// fonts are files, never inlined, because the page policy allows styles and
// fonts from this origin only (site/scripts/assemble.mjs writes it).
//
// Fonts keep font-display "optional", as the hosted docs do: the 82 px hero
// title would shift the page when a swapped font arrives (docs: CLS 0.21 with
// swap), and a reader on a slow first visit sees the fallback font instead.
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

export default defineConfig({
  site: "https://m7gtw.com",
  trailingSlash: "always",
  build: { format: "directory", inlineStylesheets: "never", assets: "_site" },
  vite: {
    build: { assetsInlineLimit: (file) => (/\.(woff2?|ttf|otf|svg)$/.test(file) ? false : undefined) },
    css: { postcss: { plugins: [fontDisplayOptional] } },
    // The page imports the console's m7 engine (web/src/m7) and the
    // analytics client (site/analytics) from the repository.
    server: { fs: { allow: ["../.."] } },
  },
});
