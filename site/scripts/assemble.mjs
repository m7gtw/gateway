// Joins the hosted docs (docs-site/dist-hosted) and the landing pages
// (site/landing/dist) into the one Cloudflare Pages deploy directory
// site/dist/ for https://m7gtw.com, and writes what belongs to the whole
// site:
//   /_headers     the docs' rules, plus the landing pages' own CSP (it also
//                 admits Cloudflare Turnstile, loaded on demand) and cache
//   /_redirects   the docs' file (the old "/ to /docs/" redirect is gone),
//                 plus every pt-BR address that was ever deployed sent to
//                 its English page (the site is in English only)
//   /_routes.json Functions run for /api/* only; every other path is static
//   /robots.txt   the docs' crawler list, the root sitemap, /api/ disallowed
//   /sitemap.xml  a sitemap index: the landing pages and the docs' sitemaps
//   /sitemap-pages.xml  the landing pages and the blog, read from
//                 each built page's head
//   /llms.txt, /llms-full.txt   the landing pages and the blog first, then
//                 the docs'
//   /.well-known/security.txt   where to report a vulnerability (RFC 9116)
// Nothing is written under /_m7/ (the analytics Worker route) or /api/ (the
// Functions); the build stops if anything lands there.
import { readFileSync, writeFileSync, readdirSync, statSync, rmSync, cpSync, existsSync, mkdirSync } from "node:fs";
import { join, dirname } from "node:path";
import { createHash } from "node:crypto";
import { fileURLToPath } from "node:url";

const repo = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const docs = join(repo, "docs-site", "dist-hosted");
const landing = join(repo, "site", "landing", "dist");
const out = join(repo, "site", "dist");
const ORIGIN = "https://m7gtw.com";

for (const [dir, what] of [[docs, "the hosted docs (scripts/build-hosted-docs.sh)"], [landing, "the landing pages (npm --prefix site/landing run build)"]]) {
  if (!existsSync(join(dir, dir === docs ? "docs/index.html" : "index.html"))) throw new Error(`assemble: ${dir} is missing; build ${what} first`);
}
rmSync(out, { recursive: true, force: true });
cpSync(docs, out, { recursive: true });
for (const name of readdirSync(landing)) {
  if (name.startsWith(".")) continue;
  if (existsSync(join(out, name))) throw new Error(`assemble: ${name} exists in both the docs and the landing build`);
  cpSync(join(landing, name), join(out, name), { recursive: true });
}

const html = [];
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) walk(p);
    else if (name.endsWith(".html")) html.push(p);
  }
};
walk(landing);

// Executable inline scripts of the landing pages, allowed by hash only.
const inlineScripts = (text) =>
  [...text.matchAll(/<script(\s[^>]*)?>([\s\S]*?)<\/script>/g)]
    .filter(([, attrs = ""]) => !/\ssrc=/.test(attrs) && !/type="application\/(ld\+)?json"/.test(attrs))
    .map(([, , body]) => body)
    .filter(Boolean);
const hashes = new Set();
for (const file of html) {
  const text = readFileSync(file, "utf8");
  if (/<style[\s>]/.test(text)) throw new Error(`assemble: ${file} has a <style> element`);
  for (const body of inlineScripts(text)) hashes.add(`'sha256-${createHash("sha256").update(body).digest("base64")}'`);
}

// The landing pages' policy. As the docs' policy, plus
// Cloudflare Turnstile: its script and its frame, loaded only when a visitor
// starts using m7 ai or the contact form. connect-src 'self' covers /api/
// and the analytics path /_m7/; form-action 'self' the two forms,
// which post to /api/ only when their script cannot run.
export const TURNSTILE = "https://challenges.cloudflare.com";
const csp = [
  "default-src 'none'",
  `script-src 'self' ${[...hashes].sort().join(" ")} ${TURNSTILE}`,
  "script-src-attr 'none'",
  "style-src 'self' 'unsafe-inline'",
  "style-src-elem 'self'",
  "style-src-attr 'unsafe-inline'",
  "img-src 'self' data:",
  "font-src 'self'",
  "media-src 'self'",
  "connect-src 'self'",
  `frame-src ${TURNSTILE}`,
  "manifest-src 'self'",
  "base-uri 'none'",
  "form-action 'self'",
  "frame-ancestors 'none'",
  "object-src 'none'",
].join("; ");

const immutable = "public, max-age=31536000, immutable";
const landingRoutes = ["/", "/terms/", "/privacy/", "/blog/*"];
// The blog's feeds: their own media types, so feed readers and
// browsers recognize them (Pages would send application/xml).
const feeds = [
  ["/blog/rss.xml", "application/rss+xml"],
  ["/blog/releases/rss.xml", "application/rss+xml"],
  ["/blog/atom.xml", "application/atom+xml"],
];
for (const [path] of feeds) if (!existsSync(join(landing, path))) throw new Error(`assemble: the blog feed ${path} is missing`);
const docsHeaders = readFileSync(join(docs, "_headers"), "utf8").replace(/^# .*\n# .*\n/, "");
const headers = `# Cloudflare Pages headers for https://m7gtw.com, written by
# site/scripts/assemble.mjs; do not edit the copy in site/dist/.
${docsHeaders.trimEnd()}
${landingRoutes.map((r) => `${r}\n  ! Content-Security-Policy\n  Content-Security-Policy: ${csp}`).join("\n")}
/_site/*
  ! Cache-Control
  Cache-Control: ${immutable}
${feeds.map(([path, type]) => `${path}\n  Content-Type: ${type}; charset=utf-8`).join("\n")}
https://:project.pages.dev/*
  X-Robots-Tag: noindex
https://:version.:project.pages.dev/*
  X-Robots-Tag: noindex
`;
for (const line of headers.split("\n")) {
  if (line.length > 2000) throw new Error(`assemble: a _headers line has ${line.length} characters; Pages allows 2000`);
}
writeFileSync(join(out, "_headers"), headers);

// /.well-known/security.txt (RFC 9116): where to report a vulnerability. The
// expiry is a fixed date so the build stays reproducible; the build stops a
// month before it, so it is renewed before it lapses.
const SECURITY_TXT_EXPIRES = "2027-11-28T00:00:00.000Z";
if (Date.parse(SECURITY_TXT_EXPIRES) - Date.now() < 30 * 86400 * 1000) throw new Error("assemble: security.txt expires within 30 days; move SECURITY_TXT_EXPIRES a year ahead");
mkdirSync(join(out, ".well-known"), { recursive: true });
writeFileSync(
  join(out, ".well-known", "security.txt"),
  [
    "Contact: mailto:contact@m7gtw.com",
    `Expires: ${SECURITY_TXT_EXPIRES}`,
    `Policy: ${ORIGIN}/docs/security/vulnerability-disclosure/`,
    "Preferred-Languages: en",
    `Canonical: ${ORIGIN}/.well-known/security.txt`,
    "",
  ].join("\n"),
);

const redirects = readFileSync(join(docs, "_redirects"), "utf8");
if (/^\/ \/docs\//m.test(redirects)) throw new Error("assemble: the docs build still redirects / to /docs/");
// The flag list was published for a few hours at /docs/reference/feature-flags/
// before it was renamed "variables" (2026-11-28).
const movedDocs = ["/docs/reference/feature-flags/ /docs/reference/variables/ 301", "/docs/reference/feature-flags.md /docs/reference/variables.md 301"];
// The site is in English only (the blog, the docs, the landing and the
// legal pages). Every pt-BR address that was ever
// deployed goes to its English page: the landing, the legal pages and
// their twins, the Portuguese blog (its index, feed, filter pages and the one
// published post, whose slug differs) and that post's own drawing. Specific
// rules first: Pages applies the first that matches, and a splat counts
// against the dynamic-redirect limit (100), a fixed rule does not.
const ptBr = [
  "/pt-br/blog/reindexar-so-o-que-mudou/ /blog/reindexing-only-what-changed/ 301",
  "/pt-br/blog/reindexar-so-o-que-mudou /blog/reindexing-only-what-changed/ 301",
  "/pt-br/blog/reindexar-so-o-que-mudou.md /blog/reindexing-only-what-changed.md 301",
  "/blog/reindexing-only-what-changed/deploy-flow.pt-br.svg /blog/reindexing-only-what-changed/deploy-flow.svg 301",
  "/pt-br / 301",
  "/pt-br/ / 301",
  "/pt-br/* /:splat 301",
];
writeFileSync(join(out, "_redirects"), `${redirects.replace("# None today: / is the landing page and /docs/ the documentation.", "# / is the landing page and /docs/ the documentation; only moved pages redirect.").trimEnd()}\n${[...movedDocs, ...ptBr].join("\n")}\n`.replace(/^\n/, ""));
writeFileSync(join(out, "_routes.json"), `${JSON.stringify({ version: 1, include: ["/api/*"], exclude: [] }, null, 2)}\n`);

// The landing pages.
const pages = ["", "terms/", "privacy/"];
const urls = pages.map((p) => `<url><loc>${ORIGIN}/${p}</loc></url>`);
// The blog's pages, from what each built page says about itself: its
// canonical address and its last change. The filtered lists ("noindex")
// stay out.
const blogPages = html
  .filter((f) => /\/blog\//.test(f.slice(landing.length)))
  .map((f) => readFileSync(f, "utf8"))
  .filter((text) => !/<meta name="robots" content="noindex/.test(text))
  .map((text) => ({
    loc: text.match(/<link rel="canonical" href="([^"]+)"/)?.[1],
    modified: text.match(/<meta property="article:modified_time" content="([^"]+)"/)?.[1],
  }))
  .sort((a, b) => a.loc.localeCompare(b.loc));
if (!blogPages.some((p) => p.loc === `${ORIGIN}/blog/`)) throw new Error("assemble: the blog index is missing from the landing build");
for (const p of blogPages) {
  if (!p.loc?.startsWith(`${ORIGIN}/`)) throw new Error(`assemble: a blog page has no canonical address`);
  urls.push(`<url><loc>${p.loc}</loc>${p.modified ? `<lastmod>${p.modified}</lastmod>` : ""}</url>`);
}
writeFileSync(
  join(out, "sitemap-pages.xml"),
  `<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n${urls.join("\n")}\n</urlset>\n`,
);
const docsMaps = [...readFileSync(join(docs, "docs", "sitemap-index.xml"), "utf8").matchAll(/<loc>([^<]+)<\/loc>/g)].map((m) => m[1]);
writeFileSync(
  join(out, "sitemap.xml"),
  `<?xml version="1.0" encoding="UTF-8"?>\n<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n${[`${ORIGIN}/sitemap-pages.xml`, ...docsMaps].map((l) => `<sitemap><loc>${l}</loc></sitemap>`).join("\n")}\n</sitemapindex>\n`,
);

const robots = readFileSync(join(docs, "robots.txt"), "utf8")
  .replace("Disallow: /_m7/", "Disallow: /_m7/\nDisallow: /api/")
  .replace(/^Sitemap: .*$/m, `Sitemap: ${ORIGIN}/sitemap.xml`);
if (!robots.includes(`Sitemap: ${ORIGIN}/sitemap.xml`) || !robots.includes("Disallow: /api/")) throw new Error("assemble: robots.txt was not rewritten");
writeFileSync(join(out, "robots.txt"), robots);

// llms.txt (llmstxt.org): the site's own pages, the blog's posts, then the
// docs' index.
const blogTwins = readdirSync(join(landing, "blog"))
  .filter((name) => name.endsWith(".md") && name !== "index.md")
  .map((name) => {
    const text = readFileSync(join(landing, "blog", name), "utf8");
    return { path: `/blog/${name}`, text, title: text.match(/^# (.+)$/m)?.[1] ?? name, description: text.match(/^> (.+)$/m)?.[1] ?? "", date: text.match(/^- [^:]+: (\d{4}-\d{2}-\d{2})$/m)?.[1] ?? "" };
  })
  .sort((a, b) => b.date.localeCompare(a.date) || a.path.localeCompare(b.path));
const docsLlms = readFileSync(join(docs, "llms.txt"), "utf8");
const docsBody = docsLlms.replace(/^# .*\n+(> .*\n+)?/, "");
const llms = `# m7gtw

> m7gtw is a self-hosted AI gateway in Go: one OpenAI-compatible API for every provider, with routing, budgets, guardrails, costed traces and evaluations, run on your own infrastructure. The documentation is at ${ORIGIN}/docs/; every page has a Markdown twin.

## Site

- [m7gtw home](${ORIGIN}/index.md): what the gateway does, the benchmark against other gateways, the quickstart, editions and FAQ
- [Terms of Service](${ORIGIN}/terms.md): terms of the website, the docs, m7 ai and the contact form
- [Privacy](${ORIGIN}/privacy.md): what the site collects (analytics, the contact form, m7 ai)
- [Contact](mailto:contact@m7gtw.com): contact@m7gtw.com

## Blog

- [m7gtw blog](${ORIGIN}/blog/index.md): every post, newest first, with its summary
${blogTwins.map((t) => `- [${t.title}](${ORIGIN}${t.path}): ${t.description}`).join("\n")}

${docsBody.trim()}
`;
writeFileSync(join(out, "llms.txt"), llms);
const full = [
  readFileSync(join(landing, "index.md"), "utf8"),
  ...blogTwins.map((t) => t.text),
  readFileSync(join(docs, "llms-full.txt"), "utf8"),
].join("\n\n---\n\n");
writeFileSync(join(out, "llms-full.txt"), full);

if (existsSync(join(out, "_m7")) || existsSync(join(out, "api"))) throw new Error("assemble: /_m7/ and /api/ must stay free");
console.log(`assemble: ${html.length} landing pages (${blogPages.length} blog pages in the sitemap, ${blogTwins.length} posts in llms.txt), ${hashes.size} inline script hashes, deploy directory ${out}`);
