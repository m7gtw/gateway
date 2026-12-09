// Checks the deploy directory site/dist/ without a network, for the
// pages outside /docs (docs-site/scripts/check-hosted.mjs checks /docs):
//   - links: every local href/src of every landing page, and of llms.txt,
//     resolves to a file of the deploy directory (the docs included);
//   - SEO and GEO: one <h1>, a meta description, a canonical URL equal to
//     the page's own address, Open Graph, JSON-LD that parses (FAQPage on the
//     home page), a Markdown twin, the page in the root sitemap;
//   - English only: every page is <html lang="en"> with
//     no hreflang alternates and no language switch, nothing is built under
//     /pt-br/, and _redirects sends every pt-BR address that was ever
//     deployed to its English page;
//   - security: nothing loaded from another origin by the HTML, no <style>,
//     every inline script allowed by hash in the landing CSP, which admits no
//     other origin than Turnstile's; /_m7/ and /api/ free; Functions routed
//     for /api/* only;
//   - budgets (requirement 11): the first view's JavaScript, every module the
//     page can import counted, under 100 KB, and CSS under 50 KB, compressed;
//   - the blog: every built blog page gets the checks above, posts and
//     the index have their Markdown twin and structured data, a draft's slug
//     appears nowhere in the build, images are sized, lazy, WebP or SVG and
//     at most 200 KB, and the feeds list exactly the published posts.
import { readFileSync, readdirSync, statSync, existsSync } from "node:fs";
import { join, dirname, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { createHash } from "node:crypto";
import { brotliCompressSync, gzipSync } from "node:zlib";
import { scriptElements } from "../../docs-site/scripts/html-scripts.mjs";
// The blog renderer's own SVG rule, so a diagram is held to one check.
const { svgProblems } = await import("../landing/src/blog/render.ts");

// --gate: the fast gate's variant. It has no hosted docs build, so it checks
// the landing build alone (site/landing/dist), resolves /docs/ links in the
// gateway's docs build (docs-site/dist, the same pages under the same base),
// and leaves the site-wide files (_headers, _routes.json, sitemaps, llms) to
// the full check that scripts/build-site.sh runs.
const gate = process.argv.includes("--gate");
const here = dirname(fileURLToPath(import.meta.url));
const root = gate ? join(here, "..", "landing", "dist") : join(here, "..", "dist");
const docsRoot = join(here, "..", "..", "docs-site", "dist");
const ORIGIN = "https://m7gtw.com";
const problems = [];
const fail = (m) => problems.push(m);
const fileOf = (path) => {
  const inDocs = gate && path.startsWith("/docs/");
  const p = inDocs ? join(docsRoot, normalize(decodeURIComponent(path.slice(5)))) : join(root, normalize(decodeURIComponent(path)));
  return statSync(p, { throwIfNoEntry: false })?.isDirectory() ? join(p, "index.html") : p;
};
const exists = (path) => existsSync(fileOf(path));

const pages = ["/", "/terms/", "/privacy/"];
const twins = { "/": "/index.md", "/terms/": "/terms.md", "/privacy/": "/privacy.md" };
if (existsSync(join(root, "pt-br"))) fail("/pt-br/ is built; the site is in English only and /pt-br/ only redirects");

// The blog's built pages.
const blogPages = [];
const walkBlog = (dir, base) => {
  for (const name of existsSync(dir) ? readdirSync(dir) : []) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) walkBlog(p, `${base}${name}/`);
    else if (name === "index.html") blogPages.push(base);
  }
};
walkBlog(join(root, "blog"), "/blog/");
blogPages.sort();
if (!blogPages.includes("/blog/")) fail("the blog index /blog/ is missing");
const isPost = (address) => /^\/blog\/(?!category\/|tag\/|page\/|author\/)[a-z0-9-]+\/$/.test(address);

const headers = gate ? "" : readFileSync(join(root, "_headers"), "utf8");
const landingCsp = [...headers.matchAll(/^\/\n {2}! Content-Security-Policy\n {2}Content-Security-Policy: (.*)$/gm)].map((m) => m[1])[0] || "";
if (!landingCsp && !gate) fail("_headers has no landing CSP for /");
const allowed = new Set(landingCsp.match(/'sha256-[^']+'/g) || []);
for (const required of ["default-src 'none'", "frame-ancestors 'none'", "connect-src 'self'", "object-src 'none'", "base-uri 'none'"]) {
  if (!gate && !landingCsp.includes(required)) fail(`landing CSP lacks ${required}`);
}
if (/'unsafe-eval'|script-src[^;]*'unsafe-inline'/.test(landingCsp)) fail("landing CSP allows inline or eval script");
const origins = new Set((landingCsp.match(/https?:\/\/[^\s;]+/g) || []));
for (const o of origins) if (o !== "https://challenges.cloudflare.com") fail(`landing CSP admits ${o}`);
if (!gate) {
  for (const route of ["/", "/terms/", "/privacy/", "/blog/*"]) {
    if (!headers.includes(`\n${route}\n  ! Content-Security-Policy\n`)) fail(`_headers does not give ${route} the landing CSP`);
  }
  const routes = JSON.parse(readFileSync(join(root, "_routes.json"), "utf8"));
  if (JSON.stringify(routes.include) !== JSON.stringify(["/api/*"])) fail("_routes.json must run Functions for /api/* only");
  const redirects = readFileSync(join(root, "_redirects"), "utf8");
  if (/^\/ /m.test(redirects)) fail("_redirects redirects /");
  // Every pt-BR address that was ever deployed lands on its English page.
  for (const rule of ["/pt-br / 301", "/pt-br/ / 301", "/pt-br/blog/reindexar-so-o-que-mudou/ /blog/reindexing-only-what-changed/ 301", "/pt-br/* /:splat 301"]) {
    if (!redirects.split("\n").includes(rule)) fail(`_redirects lacks "${rule}"`);
  }
}
if (existsSync(join(root, "_m7")) || existsSync(join(root, "api"))) fail("/_m7/ and /api/ must stay free");

const sitemap = gate ? "" : readFileSync(join(root, "sitemap-pages.xml"), "utf8");
const broken = new Map();
for (const address of [...pages, ...blogPages]) {
  const blog = blogPages.includes(address);
  const file = fileOf(address);
  if (!existsSync(file)) {
    fail(`${address} is missing`);
    continue;
  }
  const html = readFileSync(file, "utf8");
  if (!/<html lang="en"/.test(html)) fail(`${address}: <html lang> is not en`);
  if (/hreflang=/.test(html) || html.includes('class="c-seg c-langs"') || /data-m7-lang-switch/.test(html)) fail(`${address}: a language alternate or switch on an English-only site`);
  if (/href="\/pt-br\//.test(html)) fail(`${address}: links to /pt-br/`);
  const h1 = (html.match(/<h1[\s>]/g) || []).length;
  if (h1 !== 1) fail(`${address}: ${h1} <h1> elements`);
  if (!/<meta name="description" content="[^"]{50,}/.test(html)) fail(`${address}: no meta description`);
  const canonical = html.match(/<link rel="canonical" href="([^"]+)"/)?.[1];
  if (canonical !== `${ORIGIN}${address}`) fail(`${address}: canonical ${canonical}`);
  if (blog) {
    const noindex = /<meta name="robots" content="noindex/.test(html);
    if (!gate && !noindex && !sitemap.includes(`<loc>${ORIGIN}${address}</loc>`)) fail(`${address}: not in sitemap-pages.xml`);
    if (!gate && noindex && sitemap.includes(`<loc>${ORIGIN}${address}</loc>`)) fail(`${address}: a noindex page is in sitemap-pages.xml`);
    const twin = html.match(/<link rel="alternate" type="text\/markdown" href="([^"]+)"/)?.[1];
    if ((isPost(address) || address === "/blog/") && (!twin || !exists(twin))) fail(`${address}: no Markdown twin`);
    const ld = [...html.matchAll(/<script type="application\/ld\+json">([\s\S]*?)<\/script>/g)].flatMap((m) => JSON.parse(m[1])["@graph"] || []);
    const want = isPost(address) ? "BlogPosting" : "Blog";
    if (!ld.some((n) => n["@type"] === want)) fail(`${address}: no ${want} structured data`);
    if (isPost(address) && !html.includes('property="og:type" content="article"')) fail(`${address}: og:type is not article`);
    for (const [tag] of html.matchAll(/<img\b[^>]*>/g)) {
      const src = tag.match(/\ssrc="([^"]+)"/)?.[1] || "";
      if (!/\swidth="[1-9]\d*"/.test(tag) || !/\sheight="[1-9]\d*"/.test(tag) || !/\sloading="lazy"/.test(tag)) fail(`${address}: image ${src} without width, height or lazy loading`);
      if (!/\.(webp|avif|svg)$/.test(src)) fail(`${address}: image ${src} is not WebP, AVIF or SVG`);
      else if (exists(src) && statSync(fileOf(src)).size > 200 * 1024) fail(`${address}: image ${src} is over 200 KB`);
    }
    // Self-hosted video only: nothing loads before play, sized, a WebP poster.
    for (const [tag] of html.matchAll(/<video\b[^>]*>/g)) {
      if (!/\spreload="none"/.test(tag) || /\sautoplay\b/.test(tag)) fail(`${address}: a video must have preload="none" and no autoplay`);
      if (!/\swidth="[1-9]\d*"/.test(tag) || !/\sheight="[1-9]\d*"/.test(tag)) fail(`${address}: a video without width and height`);
      const poster = tag.match(/\sposter="([^"]+)"/)?.[1] || "";
      if (!/\.webp$/.test(poster) || !exists(poster) || statSync(fileOf(poster)).size > 200 * 1024) fail(`${address}: video poster ${poster || "(none)"} is not a WebP of at most 200 KB`);
    }
    if (/<iframe\b/.test(html)) fail(`${address}: an iframe on a blog page (video is self-hosted)`);
  }
  for (const p of ["og:title", "og:description", "og:url", "og:image", "og:locale"]) if (!html.includes(`property="${p}"`)) fail(`${address}: no ${p}`);
  if (!blog && (!html.includes(`href="${twins[address]}"`) || !exists(twins[address]))) fail(`${address}: no Markdown twin ${twins[address]}`);
  if (!blog && !gate && !sitemap.includes(`<loc>${ORIGIN}${address}</loc>`)) fail(`${address}: not in sitemap-pages.xml`);
  if (/<style[\s>]/.test(html)) fail(`${address}: <style> element`);
  for (const [tag] of html.matchAll(/<(?:script|link|img|iframe|source|video|audio|track)\b[^>]*\b(?:src|href|srcset)="(?:https?:)?\/\/[^"]*"[^>]*>/g)) {
    if (!/rel="(?:canonical|alternate)"/.test(tag) && !/property="og:/.test(tag)) fail(`${address}: loads from another origin: ${tag.slice(0, 120)}`);
  }
  let faq = false;
  for (const { attrs, body } of scriptElements(html)) {
    if (/\ssrc=/.test(attrs) || !body) continue;
    if (/type="application\/ld\+json"/.test(attrs)) {
      try {
        const data = JSON.parse(body);
        if (data["@context"] !== "https://schema.org") fail(`${address}: JSON-LD without schema.org`);
        faq ||= (data["@graph"] || []).some((n) => n["@type"] === "FAQPage" && n.mainEntity?.length);
      } catch {
        fail(`${address}: JSON-LD does not parse`);
      }
      continue;
    }
    const hash = `'sha256-${createHash("sha256").update(body).digest("base64")}'`;
    if (!gate && !allowed.has(hash)) fail(`${address}: inline script ${hash} is not in the landing CSP`);
  }
  if (address === "/" && !faq) fail(`${address}: no FAQPage structured data`);
  for (const [, ref] of html.matchAll(/(?:href|src)="([^"?#]*)/g)) {
    if (!ref || /^(https?:|mailto:|data:)/.test(ref)) continue;
    // Written by assemble.mjs, which the gate does not run.
    if (gate && ["/llms.txt", "/llms-full.txt", "/robots.txt", "/sitemap.xml"].includes(ref)) continue;
    if (!exists(ref.startsWith("/") ? ref : join(address, ref))) broken.set(ref, address);
  }
}
for (const name of gate ? [] : ["llms.txt"]) {
  for (const [, ref] of readFileSync(join(root, name), "utf8").matchAll(/\]\((?:https:\/\/m7gtw\.com)?(\/[^)]*)\)/g)) {
    if (!exists(ref.split("#")[0])) broken.set(ref, name);
  }
}
for (const [ref, from] of broken) fail(`broken link ${ref} (in ${from})`);

// Every SVG the blog ships is a sanitised diagram.
const svgs = [];
const walkSvg = (dir) => {
  for (const name of existsSync(dir) ? readdirSync(dir) : []) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) walkSvg(p);
    else if (name.endsWith(".svg")) svgs.push(p);
  }
};
walkSvg(join(root, "blog"));
for (const file of svgs) for (const p of svgProblems(readFileSync(file, "utf8"))) fail(`${file.slice(root.length)} ${p}`);

// Drafts never ship: a post whose front matter says draft: true has
// no page, no twin, and no line in a feed, the sitemap or llms.txt.
const sources = join(here, "..", "landing", "src", "content", "blog");
const published = { en: [] };
for (const folder of ["en"]) {
  for (const name of existsSync(join(sources, folder)) ? readdirSync(join(sources, folder)) : []) {
    if (!name.endsWith(".md")) continue;
    const slug = name.slice(0, -3);
    const front = readFileSync(join(sources, folder, name), "utf8").match(/^---\n([\s\S]*?)\n---/)?.[1] ?? "";
    const base = "/blog/";
    if (/^draft:\s*(?:true|True|TRUE)\s*(?:#.*)?$/m.test(front)) {
      const leaks = [`${base}${slug}/index.html`, `${base}${slug}.md`].filter((f) => exists(f));
      const texts = [`${base}rss.xml`, "/blog/atom.xml", ...(gate ? [] : ["/sitemap-pages.xml", "/llms.txt", "/llms-full.txt"])].filter((f) => exists(f)).filter((f) => readFileSync(fileOf(f), "utf8").includes(`${base}${slug}`));
      for (const l of [...leaks, ...texts]) fail(`draft ${folder}/${slug} ships in ${l}`);
    } else published[folder].push(slug);
  }
}
for (const [feed, folder] of [["/blog/rss.xml", "en"], ["/blog/atom.xml", "en"], ["/blog/releases/rss.xml", null]]) {
  if (!exists(feed)) {
    fail(`${feed} is missing`);
    continue;
  }
  const xml = readFileSync(fileOf(feed), "utf8");
  if (!xml.startsWith('<?xml version="1.0" encoding="UTF-8"?>')) fail(`${feed}: no XML declaration`);
  if (/&(?!amp;|lt;|gt;|quot;|apos;|#\d+;)/.test(xml)) fail(`${feed}: an unescaped "&"`);
  const items = (xml.match(feed.endsWith("atom.xml") ? /<entry>/g : /<item>/g) || []).length;
  if (folder && items !== published[folder].length) fail(`${feed}: ${items} entries for ${published[folder].length} published posts`);
}
if (!gate) {
  const robots = readFileSync(join(root, "robots.txt"), "utf8");
  if (!robots.includes(`Sitemap: ${ORIGIN}/sitemap.xml`) || !robots.includes("Disallow: /api/")) fail("robots.txt lacks the root sitemap or /api/");
}

// Budgets: everything the page can load, dynamic imports included.
const size = (b) => ({ br: brotliCompressSync(b).length, gzip: gzipSync(b, { level: 9 }).length });
const add = (a, b) => ({ br: a.br + b.br, gzip: a.gzip + b.gzip });
const kb = (n) => `${(n / 1024).toFixed(1)} KB`;
const firstPost = blogPages.find(isPost);
for (const address of ["/", "/blog/", ...(firstPost ? [firstPost] : [])]) {
  const html = readFileSync(fileOf(address), "utf8");
  const seen = new Set();
  const mod = (src) => {
    if (seen.has(src)) return { br: 0, gzip: 0 };
    seen.add(src);
    const code = readFileSync(fileOf(src));
    const deps = [...code.toString("utf8").matchAll(/(?:import|from)\s*\(?\s*["'`](\.{1,2}\/[^"'`]+)["'`]/g)].map(([, d]) => new URL(d, `http://x${src}`).pathname);
    return deps.reduce((acc, d) => add(acc, mod(d)), size(code));
  };
  let js = { br: 0, gzip: 0 };
  for (const [, src] of html.matchAll(/<script\b[^>]*\ssrc="([^"]+)"/g)) js = add(js, mod(src));
  for (const { attrs, body } of scriptElements(html)) if (body && !/src=|ld\+json/.test(attrs)) js = add(js, size(Buffer.from(body)));
  let css = { br: 0, gzip: 0 };
  for (const [, href] of html.matchAll(/<link rel="stylesheet" href="([^"]+)"/g)) css = add(css, size(readFileSync(fileOf(href))));
  const htmlSize = size(Buffer.from(html));
  console.log(`${address}: HTML ${kb(htmlSize.br)} br, JS ${kb(js.br)} br / ${kb(js.gzip)} gzip (all modules), CSS ${kb(css.br)} br / ${kb(css.gzip)} gzip`);
  if (js.gzip > 100 * 1024) fail(`${address}: ${kb(js.gzip)} of JavaScript; the budget is 100 KB`);
  if (css.gzip > 50 * 1024) fail(`${address}: ${kb(css.gzip)} of CSS; the budget is 50 KB`);
}

for (const p of problems) console.error(`check-site: ${p}`);
console.log(`check-site: ${pages.length + blogPages.length} pages (${blogPages.length} of the blog), ${broken.size} broken links, ${problems.length} problems`);
process.exit(problems.length ? 1 : 0);
