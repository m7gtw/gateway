// Turns the hosted build (dist-hosted/docs, DOCS_SITE_TARGET=hosted) into the
// Cloudflare Pages deploy directory dist-hosted/ for https://m7gtw.com:
//   /docs/...      the site
//   /_redirects    no rule today; the root is the landing page, which
//                  site/scripts/assemble.mjs adds next to /docs
//   /_headers      the security and cache headers of every response
//   /robots.txt    search and AI crawlers admitted by name, the sitemap
//   /llms.txt, /llms-full.txt   the llmstxt.org files at the root too
//   /404.html      what Pages answers for an unknown address outside /docs/
// Nothing is written under /_m7/: that path belongs to the analytics Worker
// route m7gtw.com/_m7/*, and the build stops if anything lands there.
import { readFileSync, writeFileSync, readdirSync, statSync, rmSync, copyFileSync, existsSync } from "node:fs";
import { join, dirname } from "node:path";
import { createHash } from "node:crypto";
import { fileURLToPath } from "node:url";
import { SITE_ORIGIN } from "./target.mjs";

const root = join(dirname(dirname(fileURLToPath(import.meta.url))), "dist-hosted");
const docs = join(root, "docs");
if (!existsSync(join(docs, "index.html"))) throw new Error("hosted-finish: dist-hosted/docs is not a hosted build; run DOCS_SITE_TARGET=hosted astro build first");

const htmlFiles = [];
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) walk(path);
    else if (name.endsWith(".html")) htmlFiles.push(path);
  }
};
walk(docs);

// Executable inline scripts, by hash. A data block (JSON-LD) does not run and
// needs no source; anything that does run without a hash is refused.
export const inlineScripts = (html) =>
  [...html.matchAll(/<script(\s[^>]*)?>([\s\S]*?)<\/script>/g)]
    .filter(([, attrs = ""]) => !/\ssrc=/.test(attrs) && !/type="application\/(ld\+)?json"/.test(attrs))
    .map(([, , body]) => body)
    .filter(Boolean);
const hashes = new Set();
for (const file of htmlFiles) {
  const html = readFileSync(file, "utf8");
  if (/<style[\s>]/.test(html)) throw new Error(`hosted-finish: ${file} has a <style> element; the hosted policy allows stylesheets from files only`);
  for (const body of inlineScripts(html)) hashes.add(`'sha256-${createHash("sha256").update(body).digest("base64")}'`);
}

// Strict policy. Scripts: this origin, the inline
// scripts by hash (Starlight's theme and sidebar, the theme picker), and
// WebAssembly for Pagefind's search index. Styles: files of this origin; the
// style attributes Starlight and Expressive Code write need
// 'unsafe-inline' for attributes only (style-src-attr), and style-src keeps
// it only as the fallback of a browser without CSP 3 element/attribute
// directives. connect-src 'self' covers the analytics path /_m7/.
const csp = [
  "default-src 'none'",
  `script-src 'self' 'wasm-unsafe-eval' ${[...hashes].sort().join(" ")}`,
  "script-src-attr 'none'",
  "style-src 'self' 'unsafe-inline'",
  "style-src-elem 'self'",
  "style-src-attr 'unsafe-inline'",
  "img-src 'self' data:",
  "font-src 'self'",
  "connect-src 'self'",
  "manifest-src 'self'",
  "base-uri 'none'",
  "form-action 'none'",
  "frame-ancestors 'none'",
  "object-src 'none'",
].join("; ");

// Cloudflare Pages joins the values of a header set by two matching rules,
// so a rule that replaces the default cache first detaches it ("! Name").
// HTML and every unhashed file are revalidated on each visit (a deploy
// replaces the whole site at once, and Pages keeps no old hashed assets, so a
// cached page must never outlive its stylesheets); hashed files are immutable.
const revalidate = "public, max-age=0, must-revalidate";
const immutable = "public, max-age=31536000, immutable";
const headers = `# Cloudflare Pages headers for https://m7gtw.com, written by
# docs-site/scripts/hosted-finish.mjs; do not edit the copy in dist-hosted/.
/*
  Content-Security-Policy: ${csp}
  Strict-Transport-Security: max-age=31536000
  X-Content-Type-Options: nosniff
  Referrer-Policy: strict-origin-when-cross-origin
  Permissions-Policy: accelerometer=(), autoplay=(), camera=(), display-capture=(), encrypted-media=(), fullscreen=(self), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), xr-spatial-tracking=(), browsing-topics=()
  Cross-Origin-Opener-Policy: same-origin
  Cross-Origin-Resource-Policy: same-origin
  X-Frame-Options: DENY
  Cache-Control: ${revalidate}
/docs/_astro/*
  ! Cache-Control
  Cache-Control: ${immutable}
/docs/pagefind/fragment/*
  ! Cache-Control
  Cache-Control: ${immutable}
/docs/pagefind/index/*
  ! Cache-Control
  Cache-Control: ${immutable}
/*.txt
  Content-Type: text/plain; charset=utf-8
/*.md
  Content-Type: text/markdown; charset=utf-8
/docs/openapi.yaml
  Content-Type: application/yaml; charset=utf-8
/docs/downloads/*
  Content-Type: application/zip
  Content-Disposition: attachment
`;
for (const line of headers.split("\n")) {
  if (line.length > 2000) throw new Error(`hosted-finish: a _headers line has ${line.length} characters; Pages allows 2000`);
}

// The root is the landing page (site/landing), joined to this build by
// site/scripts/assemble.mjs; no redirect is needed any more.
const redirects = `# Cloudflare Pages redirects for https://m7gtw.com.
# None today: / is the landing page and /docs/ the documentation.
`;

// Crawlers named one by one so a reader of this file sees who is invited;
// the wildcard group admits everyone else on the same terms.
const crawlers = [
  // Search engines
  "Googlebot",
  "Bingbot",
  "DuckDuckBot",
  "Applebot",
  "YandexBot",
  "Baiduspider",
  // AI search, assistants and training
  "OAI-SearchBot",
  "ChatGPT-User",
  "GPTBot",
  "Claude-SearchBot",
  "Claude-User",
  "ClaudeBot",
  "PerplexityBot",
  "Perplexity-User",
  "Google-Extended",
  "Applebot-Extended",
  "Amazonbot",
  "meta-externalagent",
  "MistralAI-User",
  "DuckAssistBot",
  "cohere-ai",
  "CCBot",
];
const robots = [
  "# https://m7gtw.com/robots.txt. The documentation is public and meant",
  "# to be read, quoted and indexed by search engines and AI assistants alike.",
  "# /_m7/ is the analytics endpoint, not content.",
  "",
  ...crawlers.map((name) => `User-agent: ${name}`),
  "User-agent: *",
  "Allow: /",
  "Disallow: /_m7/",
  "",
  `Sitemap: ${SITE_ORIGIN}/docs/sitemap-index.xml`,
  "",
].join("\n");

rmSync(join(docs, "_headers"), { force: true });
rmSync(join(docs, "_redirects"), { force: true });
writeFileSync(join(root, "_headers"), headers);
writeFileSync(join(root, "_redirects"), redirects);
writeFileSync(join(root, "robots.txt"), robots);
for (const name of ["llms.txt", "llms-full.txt", "404.html"]) copyFileSync(join(docs, name), join(root, name));
// A Pages project without a top-level 404.html is treated as a single-page
// app and answers every unknown address with /index.html and status 200.
if (!existsSync(join(root, "404.html"))) throw new Error("hosted-finish: no 404.html at the root");
if (existsSync(join(root, "_m7")) || existsSync(join(root, "index.html"))) throw new Error("hosted-finish: /_m7/ and / must stay free");
console.log(`hosted-finish: ${htmlFiles.length} pages, ${hashes.size} inline script hashes, deploy directory ${root}`);
