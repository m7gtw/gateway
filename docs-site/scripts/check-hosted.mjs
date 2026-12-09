// Checks the Cloudflare Pages deploy directory dist-hosted/ without a
// network: what check-links.mjs checks for the gateway build, plus
// what only the public site must hold.
//   - links: every local href/src of every page, and every link of llms.txt,
//     resolves to a file of the deploy directory; links into the API
//     reference also resolve to a heading of the target page;
//   - SEO: one <h1>, a meta description, a canonical URL on
//     https://m7gtw.com/docs/ equal to the page's own address, Open Graph,
//     valid JSON-LD; the sitemap lists canonical pages only, and not the 404;
//   - security: no script, stylesheet or font from another origin; every
//     executable inline script is allowed by its hash in _headers; no <style>;
//     nothing under /_m7/; the _headers limits of Pages;
//   - budgets: the first view of the home page and of the Quickstart, under
//     100 KB of JavaScript and 50 KB of CSS compressed.
import { readFileSync, readdirSync, statSync, existsSync } from "node:fs";
import { join, dirname, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { createHash } from "node:crypto";
import { brotliCompressSync, gzipSync } from "node:zlib";
import { SITE_ORIGIN } from "./target.mjs";

const root = join(dirname(dirname(fileURLToPath(import.meta.url))), "dist-hosted");
const problems = [];
const fail = (message) => problems.push(message);
const exists = (p) => existsSync(p) && (statSync(p).isFile() || existsSync(join(p, "index.html")));
const fileOf = (path) => {
  const p = join(root, normalize(decodeURIComponent(path)));
  return statSync(p, { throwIfNoEntry: false })?.isDirectory() ? join(p, "index.html") : p;
};

const pages = [];
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) walk(path);
    else if (name.endsWith(".html")) pages.push(path);
  }
};
walk(root);
if (existsSync(join(root, "_m7"))) fail("/_m7/ must stay free for the analytics Worker");
if (existsSync(join(root, "index.html"))) fail("/ must stay free: it is the landing page, added by site/scripts/assemble.mjs");

const headers = readFileSync(join(root, "_headers"), "utf8");
const rules = headers.split("\n").filter((l) => l && !/^\s|^#/.test(l)).length;
if (rules > 100) fail(`_headers has ${rules} rules; Pages allows 100`);
for (const line of headers.split("\n")) if (line.length > 2000) fail(`_headers line of ${line.length} characters; Pages allows 2000`);
const csp = headers.match(/Content-Security-Policy: (.*)/)?.[1] || "";
const allowed = new Set(csp.match(/'sha256-[^']+'/g) || []);
for (const required of ["frame-ancestors 'none'", "default-src 'none'", "connect-src 'self'"]) {
  if (!csp.includes(required)) fail(`CSP lacks ${required}`);
}
if (/script-src[^;]*'unsafe-inline'/.test(csp) || /'unsafe-eval'/.test(csp)) fail("CSP allows inline or eval script");
if (/^\/ /m.test(readFileSync(join(root, "_redirects"), "utf8"))) fail("_redirects must not redirect /: it is the landing page");

const ids = new Map();
const idsOf = (file) => {
  if (!ids.has(file)) ids.set(file, new Set([...readFileSync(file, "utf8").matchAll(/\sid="([^"]+)"/g)].map((m) => m[1])));
  return ids.get(file);
};

const brokenLinks = new Map();
for (const page of pages) {
  const html = readFileSync(page, "utf8");
  const rel = page.slice(root.length);
  const isNotFound = rel.endsWith("/404.html");
  const address = rel.replace(/index\.html$/, "");
  for (const [, ref] of html.matchAll(/(?:href|src)="([^"?]*)/g)) {
    if (!ref || /^(https?:|mailto:|data:)/.test(ref)) continue;
    const [path, hash] = ref.split("#");
    if (!path) continue;
    const target = path.startsWith("/") ? fileOf(path) : normalize(join(dirname(page), decodeURIComponent(path)));
    if (!exists(target)) brokenLinks.set(ref, rel);
    else if (hash && path.startsWith("/docs/api/") && !idsOf(fileOf(path)).has(decodeURIComponent(hash))) brokenLinks.set(ref, rel);
  }
  // Nothing at run time from another origin: scripts, stylesheets, fonts,
  // images, frames.
  for (const [tag] of html.matchAll(/<(?:script|link|img|iframe|source|video|audio)\b[^>]*\b(?:src|href|srcset)="(?:https?:)?\/\/[^"]*"[^>]*>/g)) {
    // The canonical address is a name, not a resource the page loads.
    if (!/rel="canonical"/.test(tag)) fail(`${rel}: loads from another origin: ${tag.slice(0, 120)}`);
  }
  if (/<style[\s>]/.test(html)) fail(`${rel}: has a <style> element`);
  for (const [, attrs = "", body] of html.matchAll(/<script(\s[^>]*)?>([\s\S]*?)<\/script>/g)) {
    if (/\ssrc=/.test(attrs) || !body) continue;
    if (/type="application\/ld\+json"/.test(attrs)) {
      try {
        const data = JSON.parse(body);
        if (data["@context"] !== "https://schema.org") fail(`${rel}: JSON-LD without the schema.org context`);
      } catch {
        fail(`${rel}: JSON-LD does not parse`);
      }
      continue;
    }
    const hash = `'sha256-${createHash("sha256").update(body).digest("base64")}'`;
    if (!allowed.has(hash)) fail(`${rel}: inline script ${hash} is not in the CSP`);
  }
  const h1 = (html.match(/<h1[\s>]/g) || []).length;
  if (h1 !== 1) fail(`${rel}: ${h1} <h1> elements`);
  if (!/<meta name="description" content="[^"]+/.test(html)) fail(`${rel}: no meta description`);
  if (!/<html[^>]* lang="en"/.test(html)) fail(`${rel}: no lang on <html>`);
  if (isNotFound) {
    if (!/<meta name="robots" content="noindex"/.test(html)) fail(`${rel}: the 404 page is not noindex`);
    continue;
  }
  const canonical = html.match(/<link rel="canonical" href="([^"]+)"/)?.[1];
  if (canonical !== `${SITE_ORIGIN}${address}`) fail(`${rel}: canonical ${canonical} is not ${SITE_ORIGIN}${address}`);
  for (const property of ["og:title", "og:description", "og:url", "og:image"]) {
    if (!html.includes(`property="${property}"`)) fail(`${rel}: no ${property}`);
  }
  if (!html.includes('type="application/ld+json"')) fail(`${rel}: no structured data`);
}

// The social card and the structured-data logo are addressed absolutely, so
// the link walk above does not see them.
for (const path of ["/docs/og.png", "/docs/logo.png", "/docs/sitemap-index.xml", "/llms.txt", "/llms-full.txt", "/404.html"]) {
  if (!exists(fileOf(path))) fail(`${path} is missing`);
}

// Stylesheets load nothing from another origin either (fonts, images, imports).
for (const name of readdirSync(join(root, "docs", "_astro")).filter((n) => n.endsWith(".css"))) {
  const css = readFileSync(join(root, "docs", "_astro", name), "utf8");
  if (/@import|url\(\s*["']?(?:https?:)?\/\//.test(css)) fail(`_astro/${name}: imports or loads from another origin`);
}

// llms.txt is read by tools, not browsers: its links must resolve too.
for (const name of ["llms.txt", "docs/llms.txt"]) {
  for (const [, ref] of readFileSync(join(root, name), "utf8").matchAll(/\]\((\/[^)]+)\)/g)) {
    if (!exists(fileOf(ref))) brokenLinks.set(ref, name);
  }
}
for (const [ref, page] of brokenLinks) fail(`broken link ${ref} (in ${page})`);

// The sitemap lists every page once, at its canonical address.
const index = readFileSync(join(root, "docs", "sitemap-index.xml"), "utf8");
const locs = [];
for (const [, sitemap] of index.matchAll(/<loc>([^<]+)<\/loc>/g)) {
  const file = join(root, new URL(sitemap).pathname);
  for (const [, loc] of readFileSync(file, "utf8").matchAll(/<loc>([^<]+)<\/loc>/g)) locs.push(loc);
}
const expected = pages.filter((p) => !p.endsWith("/404.html")).map((p) => `${SITE_ORIGIN}${p.slice(root.length).replace(/index\.html$/, "")}`);
const missing = expected.filter((u) => !locs.includes(u));
const extra = locs.filter((u) => !expected.includes(u));
if (missing.length) fail(`sitemap misses ${missing.length} pages, e.g. ${missing[0]}`);
if (extra.length) fail(`sitemap lists ${extra.length} addresses that are not pages, e.g. ${extra[0]}`);

const robots = readFileSync(join(root, "robots.txt"), "utf8");
for (const agent of ["Googlebot", "Bingbot", "GPTBot", "ClaudeBot", "PerplexityBot"]) {
  if (!robots.includes(`User-agent: ${agent}`)) fail(`robots.txt does not name ${agent}`);
}
if (!robots.includes(`Sitemap: ${SITE_ORIGIN}/docs/sitemap-index.xml`)) fail("robots.txt does not point at the sitemap");
if (/^Disallow: \/\s*$/m.test(robots)) fail("robots.txt disallows the whole site");

// First view budgets: the scripts and stylesheets the
// page asks for before any interaction, compressed as the edge serves them
// (Brotli; gzip is reported next to it as the worse case).
const budget = (address) => {
  const html = readFileSync(fileOf(address), "utf8");
  const size = (buffer) => ({ br: brotliCompressSync(buffer).length, gzip: gzipSync(buffer, { level: 9 }).length });
  const sum = (list) => list.reduce((a, b) => ({ br: a.br + b.br, gzip: a.gzip + b.gzip }), { br: 0, gzip: 0 });
  // A module's imports load with it, the dynamic ones too: Starlight's
  // search imports Pagefind's UI as soon as the page is idle, not on the
  // first search, so it counts as part of the first view.
  const seen = new Set();
  const modules = (src) => {
    if (seen.has(src)) return [];
    seen.add(src);
    const code = readFileSync(fileOf(src));
    const deps = [...code.toString("utf8").matchAll(/(?:^|[;}\s])(?:import|export)\s*(?:[\w*{}\s,$]+?\s*from\s*|\(\s*)?["'`](\.{1,2}\/[^"'`]+)["'`]/g)].map(([, d]) => new URL(d, `http://x${src}`).pathname);
    return [size(code), ...deps.flatMap(modules)];
  };
  const js = [
    ...[...html.matchAll(/<script\b[^>]*\ssrc="([^"]+)"/g)].flatMap(([, src]) => modules(src)),
    ...[...html.matchAll(/<script(\s[^>]*)?>([\s\S]*?)<\/script>/g)].filter(([, a = "", b]) => b && !/src=|ld\+json/.test(a)).map(([, , b]) => size(Buffer.from(b))),
  ];
  const css = [...html.matchAll(/<link rel="stylesheet" href="([^"]+)"(?![^>]*media="print")/g)].map(([, href]) => size(readFileSync(fileOf(href))));
  return { js: sum(js), css: sum(css) };
};
const kb = (n) => `${(n / 1024).toFixed(1)} KB`;
for (const address of ["/docs/", "/docs/start/quickstart/"]) {
  const { js, css } = budget(address);
  console.log(`${address}: JS ${kb(js.br)} br / ${kb(js.gzip)} gzip, CSS ${kb(css.br)} br / ${kb(css.gzip)} gzip`);
  if (js.gzip > 100 * 1024) fail(`${address}: ${kb(js.gzip)} of JavaScript on the first view; the budget is 100 KB`);
  if (css.gzip > 50 * 1024) fail(`${address}: ${kb(css.gzip)} of CSS on the first view; the budget is 50 KB`);
}

for (const p of problems) console.error(`check-hosted: ${p}`);
console.log(`check-hosted: ${pages.length} pages, ${brokenLinks.size} broken links, ${problems.length} problems`);
process.exit(problems.length ? 1 : 0);
