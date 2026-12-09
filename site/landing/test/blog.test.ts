// The blog's build-time rules: the strict front matter, drafts that
// never ship, English only, the renderer's refusals, the feeds and the
// new-post scaffold. Run by the fast gate after
// the landing's dependencies are installed (npm --prefix site/landing test).
import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, writeFileSync, readFileSync, readdirSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { postSchema, type PostData } from "../src/blog/schema.ts";
import { buildPosts, changelogVersions, countWords, facets, listing, neighbours, publishable, related, type PostSource } from "../src/blog/select.ts";
import { renderPost, imageSize, svgProblems } from "../src/blog/render.ts";
import { docsTarget } from "../src/blog/links.ts";
import { AUTHORS, authorsSchema } from "../src/blog/authors.ts";
import { rss, atom } from "../src/blog/feeds.ts";
import { postTwin } from "../src/blog/twin.ts";
import { scaffold } from "../scripts/new-post.mjs";

const valid = {
  title: "A valid post title",
  description: "A description long enough to be a real sentence about what the post shows.",
  date: "2026-11-28",
  author: "team",
  tags: ["docs"],
};
const data = (extra: Record<string, unknown> = {}): PostData => postSchema.parse({ ...valid, ...extra });
const source = (id: string, extra: Record<string, unknown> = {}, body = "Some words here."): PostSource => ({ id, data: data(extra), body });
const ctx = { slug: "t", publicDir: tmpdir() };

test("the front matter is strict: an unknown key, a bad tag or a short description fails", () => {
  assert.equal(data().category, "article");
  assert.equal(data().draft, false);
  for (const bad of [{ summary: "typo of description" }, { translationKey: "a-post" }, { tags: ["not-a-tag"] }, { description: "too short" }, { author: "someone" }, { tags: [] }, { date: "yesterday" }]) {
    assert.equal(postSchema.safeParse({ ...valid, ...bad }).success, false, JSON.stringify(bad));
  }
});

test("a release names a version and only a release does", () => {
  assert.equal(postSchema.safeParse({ ...valid, category: "release" }).success, false);
  assert.equal(postSchema.safeParse({ ...valid, version: "1.2.3" }).success, false);
  assert.equal(postSchema.safeParse({ ...valid, category: "release", version: "1.2.3" }).success, true);
  assert.equal(postSchema.safeParse({ ...valid, updated: "2026-11-01" }).success, false, "updated before date");
});

test("a draft never ships: only astro dev asks for drafts", () => {
  const sources = [source("en/published-post"), source("en/draft-post", { draft: true })];
  assert.deepEqual(
    publishable(sources, { drafts: false }).map((s) => s.id),
    ["en/published-post"],
  );
  assert.equal(publishable(sources, { drafts: true }).length, 2);
});

test("the index lists every post newest first, with its neighbours", () => {
  const posts = buildPosts(
    [source("en/older-post", { date: "2026-11-01" }), source("en/newer-post", { date: "2026-11-20" })],
    new Set(),
  );
  const older = posts.find((p) => p.slug === "older-post")!;
  assert.equal(older.path, "/blog/older-post/");
  assert.equal(older.twin, "/blog/older-post.md");
  const list = listing(posts);
  assert.deepEqual(
    list.map((l) => l.post.slug),
    ["newer-post", "older-post"],
  );
  const { previous, next } = neighbours(list, older);
  assert.equal(previous, undefined);
  assert.equal(next?.post.slug, "newer-post");
});

test("the blog refuses what it cannot publish correctly", () => {
  const cases: [PostSource[], RegExp][] = [
    [[source("pt-br/um-post")], /src\/content\/blog\/en/],
    [[source("en/category")], /route name/],
    [[source("en/Upper-Case")], /lower-case/],
    [[source("fr/un-post")], /src\/content\/blog\/en/],
    [[source("en/a-release", { category: "release", version: "9.9.9" })], /CHANGELOG/],
  ];
  for (const [sources, message] of cases) assert.throws(() => buildPosts(sources, new Set()), message);
  assert.doesNotThrow(() => buildPosts([source("en/a-release", { category: "release", version: "1.2.3" })], changelogVersions("## [Unreleased]\n\n## [1.2.3] - 2026-11-28\n")));
});

test("reading time counts prose, not code", () => {
  assert.equal(countWords("One two three.\n\n```sh\nmany words in a code block\n```\n\n:::note\nfour\n:::"), 4);
});

test("the renderer refuses raw HTML, unknown directives, an h1, bad links and images", async () => {
  for (const [md, message] of [
    ["<b>bold</b>", /raw HTML/],
    [":::warning\ntext\n:::", /not a blog directive/],
    ["# Title", /h1/],
    ["[/docs/x/](/docs/x/)", /is an address/],
    ["[x](javascript:alert(1))", /use a path of this site/],
    ["[x](http://example.com/)", /use a path of this site/],
    ["![alt](/blog/x.png)", /\.webp or \.svg/],
    ["```cobol\nx\n```", /not one of/],
    ["[x](//evil.example/)", /use a path of this site/],
    ["[x](JAVASCRIPT:alert(1))", /use a path of this site/],
    ["![a](/blog/../../x.svg)", /\.webp or \.svg/],
  ] as const) {
    await assert.rejects(() => renderPost(md, ctx), message, md);
  }
});

test("the renderer builds callouts, code with a Copy button, ids and the table of contents", async () => {
  const md = "Starts at 10:30.\n\n## First\n\n:::reproduce\nRun it:\n\n```sh\nnpm test\n```\n:::\n\n:::note[Why]\nBecause.\n:::\n\n### Second\n\n## First\n\n<!-- a comment -->\n";
  const { html, headings } = await renderPost(md, ctx);
  assert.match(html, /Starts at 10:30\./);
  assert.match(html, /<aside class="b-call b-reproduce" aria-label="Reproduce it">/);
  assert.match(html, /<aside class="b-call b-note" aria-label="Why">/);
  assert.match(html, /<button type="button" class="b-copy" data-copy="code-1"[^>]* hidden>Copy<\/button>/);
  assert.match(html, /<pre class="b-pre" id="code-1" tabindex="0">/);
  assert.doesNotMatch(html, /comment/);
  assert.deepEqual(
    headings.map((h) => h.id),
    ["first", "second", "first-1"],
  );
  // Ids the page uses, and tab ids, never collide with a heading.
  const ids = await renderPost("## Tabs 1 1\n\n## B related h\n\n::::tabs\n:::tab[A]\n## Inside a tab\n:::\n:::tab[B]\ny\n:::\n::::\n", ctx);
  const all = [...ids.html.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1]);
  assert.equal(new Set(all).size, all.length, all.join(" "));
  assert.ok(!all.includes("b-related-h"));
  // A heading inside a tab panel stays out of the table of contents.
  assert.ok(!ids.headings.some((h) => h.text === "Inside a tab"));
  // A heading named like a code block's id never shares it.
  const clash = await renderPost("## Code 1\n\n```sh\nls\n```\n", ctx);
  assert.match(clash.html, /<h2 id="code-1">/);
  assert.match(clash.html, /id="code-1-1"/);
  assert.match(clash.html, /data-copy="code-1-1"/);
});

test("image sizes come from the file: SVG and WebP", () => {
  const dir = mkdtempSync(join(tmpdir(), "blog-img-"));
  writeFileSync(join(dir, "a.svg"), '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 360"></svg>');
  assert.deepEqual(imageSize(join(dir, "a.svg")), { width: 640, height: 360 });
  // A VP8X header: canvas 800 x 450 (stored minus one, 24-bit little endian).
  const webp = Buffer.alloc(30);
  webp.write("RIFF", 0, "ascii");
  webp.write("WEBP", 8, "ascii");
  webp.write("VP8X", 12, "ascii");
  webp.writeUIntLE(799, 24, 3);
  webp.writeUIntLE(449, 27, 3);
  writeFileSync(join(dir, "a.webp"), webp);
  assert.deepEqual(imageSize(join(dir, "a.webp")), { width: 800, height: 450 });
});

test("the feeds escape their text and list the posts given", () => {
  const posts = buildPosts([source("en/a-post", { title: "Fish & chips <now>" })], new Set());
  const feed = { title: "T & co", description: "D", home: "/blog/", self: "/blog/rss.xml", posts };
  const r = rss(feed);
  assert.match(r, /<title>Fish &amp; chips &lt;now&gt;<\/title>/);
  assert.doesNotMatch(r, /&(?!amp;|lt;|gt;|quot;|apos;)/);
  assert.equal((r.match(/<item>/g) || []).length, 1);
  const a = atom({ ...feed, self: "/blog/atom.xml" });
  assert.equal((a.match(/<entry>/g) || []).length, 1);
  assert.match(atom({ ...feed, posts: [] }), /<updated>2026-11-28T00:00:00.000Z<\/updated>/);
});

test("the Markdown twin keeps the text and makes site links absolute", () => {
  const [post] = buildPosts([source("en/a-post", {}, "See [the docs](/docs/x/).")], new Set());
  const twin = postTwin(post);
  assert.match(twin, /^# A valid post title\n\n> A description/);
  assert.match(twin, /\[the docs\]\(https:\/\/m7gtw\.com\/docs\/x\/\)/);
});

test("new-post scaffolds a draft the schema accepts", () => {
  const post = scaffold({ title: "Routing by cost, measured", date: "2026-12-01" });
  assert.equal(post.path, join("en", "routing-by-cost-measured.md"));
  const front = post.text.match(/^---\n([\s\S]*?)\n---/)![1];
  const fields: Record<string, unknown> = {};
  for (const line of front.split("\n")) {
    const [, key, value] = line.match(/^(\w+): (.*)$/)!;
    fields[key] = value.startsWith("[") ? value.slice(1, -1).split(",").map((v) => v.trim()) : value.startsWith('"') ? JSON.parse(value) : value === "true" ? true : value;
  }
  const parsed = postSchema.parse(fields);
  assert.equal(parsed.draft, true);
  // The scaffold builds as a draft, and refuses to publish unwritten.
  assert.doesNotThrow(() => buildPosts([{ id: post.path.replace(/\.md$/, ""), data: parsed, body: post.text }], new Set()));
  assert.throws(() => buildPosts([{ id: post.path.replace(/\.md$/, ""), data: { ...parsed, draft: false }, body: post.text }], new Set()), /placeholder/);
  assert.equal("translationKey" in parsed, false);
});

// ---- The components: one fixture post uses each once.
const FIXTURES = join(process.cwd(), "test", "fixtures");
const fixtureCtx = {
  slug: "fixture",
  publicDir: join(FIXTURES, "public"),
  resolveLink: (path: string) => (path.startsWith("/docs/") ? docsTarget(path) : path === "/blog/reindexing-only-what-changed/" ? { kind: "blog" as const, title: "Reindexing only what changed", description: "A post." } : undefined),
};

test("the fixture post renders every component", async () => {
  const { html } = await renderPost(readFileSync(join(FIXTURES, "all-components.md"), "utf8"), fixtureCtx);
  // Tabs: a tablist of buttons, the first selected, and panels with their labels for the no-script view.
  assert.match(html, /<div class="b-tabs" data-tabs><div class="b-tablist" role="tablist" aria-label="Tabs">/);
  assert.match(html, /<button type="button" role="tab" id="tabs-1-1" aria-controls="tabs-1-1-panel" aria-selected="true" tabindex="0" class="on">First<\/button>/);
  assert.match(html, /<button type="button" role="tab" id="tabs-1-2" aria-controls="tabs-1-2-panel" aria-selected="false" tabindex="-1">Second<\/button>/);
  assert.match(html, /<div class="b-tab" id="tabs-1-2-panel" role="tabpanel" aria-labelledby="tabs-1-2" tabindex="0"><p class="b-tab-label">Second<\/p>/);
  assert.doesNotMatch(html, /\shidden[\s>]+(?:<p class="b-tab-label)/, "no panel ships hidden: without scripts all show");
  // Video: self-hosted, nothing loads until played.
  assert.match(html, /<video controls preload="none" playsinline poster="\/blog\/fixture\/poster.webp" width="320" height="180" aria-label="A short fixture clip"><source src="\/blog\/fixture\/demo.webm" type="video\/webm"><\/video>/);
  assert.doesNotMatch(html, /autoplay|<iframe/);
  // Diagram: an image of the committed SVG, sized, lazy, with its alt text, linked full size.
  assert.match(html, /<a href="\/blog\/fixture\/diagram.svg" class="b-diagram-a" title="Open the diagram full size"><img src="\/blog\/fixture\/diagram.svg" alt="Input flows to output" width="400" height="120" loading="lazy" decoding="async"><\/a><figcaption>A fixture diagram.<\/figcaption>/);
  // Link cards: the title and summary read from the target.
  assert.match(html, /<a class="b-lcard" href="\/docs\/reference\/variables\/"><span class="b-lcard-k c-m">Docs<\/span><span class="b-lcard-t">All variables<\/span><span class="b-lcard-d">Every feature flag of m7gtw/);
  assert.match(html, /<a class="b-lcard" href="\/blog\/reindexing-only-what-changed\/"><span class="b-lcard-k c-m">Blog<\/span><span class="b-lcard-t">Reindexing only what changed<\/span>/);
});

test("the components refuse what would break the page", async () => {
  for (const [md, message] of [
    [":::tab[Alone]\nx\n:::", /only allowed inside/],
    ["::::tabs\n:::tab[One]\nx\n:::\n::::", /two or more/],
    ["::::tabs\n:::tab\nx\n:::\n:::tab[Two]\ny\n:::\n::::", /needs a label/],
    ['::video{src="/blog/fixture/demo.webm" poster="/blog/fixture/poster.webp" width="320" height="180"}', /no caption/],
    ['::video[Clip]{src="/blog/fixture/demo.webm" poster="/blog/fixture/poster.webp"}', /width and height/],
    ['::video[Clip]{src="https://video.example/x.mp4" poster="/blog/fixture/poster.webp" width="1" height="1"}', /under site\/landing\/public\/blog/],
    ['::video[Clip]{src="/blog/fixture/demo.webm" poster="/blog/fixture/poster.webp" width="320" height="180" autoplay="true"}', /unknown attribute "autoplay"/],
    ['::diagram{src="/blog/fixture/diagram.svg"}', /no alt text/],
    ['::diagram[X]{src="/blog/fixture/missing.svg"}', /does not exist/],
    ['::link{href="/docs/no/such-page/"}', /no such docs page/],
    ['::link{href="https://example.com/"}', /docs page or a blog post of this site/],
    ['::link{href="/docs/../../README/"}', /docs page or a blog post of this site/],
    ["::embed{src=x}", /not a blog directive/],
  ] as const) {
    await assert.rejects(() => renderPost(md, fixtureCtx), message, md);
  }
  const dir = mkdtempSync(join(tmpdir(), "blog-svg-"));
  const bad = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><script>alert(1)</script></svg>';
  writeFileSync(join(dir, "bad.svg"), bad);
  const ctx2 = { ...fixtureCtx, publicDir: dir };
  const { mkdirSync } = await import("node:fs");
  mkdirSync(join(dir, "blog"));
  writeFileSync(join(dir, "blog", "bad.svg"), bad);
  await assert.rejects(() => renderPost('::diagram[X]{src="/blog/bad.svg"}', ctx2), /has a <script>/);
});

test("an SVG diagram is published only when sanitised", () => {
  const wrap = (inner: string) => `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">${inner}</svg>`;
  assert.deepEqual(svgProblems(wrap('<path d="M0 0" marker-end="url(#a)"/><use href="#a"/>')), []);
  for (const [svg, problem] of [
    [wrap("<script>x</script>"), /script/],
    [wrap("<foreignObject><div/></foreignObject>"), /foreignObject/],
    [wrap('<rect onload="x()"/>'), /event handler/],
    [wrap('<a href="https://evil.example/">x</a>'), /<a> element/],
    [wrap('<path href="https://evil.example/"/>'), /outside the file/],
    [wrap('<s:script xmlns:s="http://www.w3.org/2000/svg">alert(1)</s:script>'), /prefixed element/],
    [wrap('<g><set attributeName="href" to="&#106;avascript:alert(1)"/></g>'), /numeric character reference|<set> element/],
    [wrap('<animate attributeName="href" values="javascript:alert(1)"/>'), /<animate> element|javascript/],
    [wrap('<use href=https://evil.example/x.svg#a />'), /outside the file/],
    ['<svg/onload="alert(1)" xmlns="http://www.w3.org/2000/svg"></svg>', /event handler/],
    [wrap('<rect style="fill:u\\72l(https://evil.example/x)"/>'), /style attribute/],
    [wrap('<use xlink:href="other.svg#a"/>'), /outside the file/],
    [wrap('<rect style="fill:url(https://evil.example/x)"/>'), /outside the file/],
    [wrap('<image href="x.png"/>'), /<image> element/],
    [wrap("<style>@\\69mport 'x.css';</style>"), /<style> element/],
    ['<!DOCTYPE svg [<!ENTITY x SYSTEM "file:///etc/passwd">]>' + wrap(""), /DOCTYPE/],
    ["<html><svg/></html>", /does not start with <svg>/],
  ] as const) {
    assert.match(svgProblems(svg).join("; "), problem, svg);
  }
  // Internal references and the attributes our diagrams use pass.
  assert.deepEqual(svgProblems(readFileSync(join(process.cwd(), "public", "blog", "reindexing-only-what-changed", "deploy-flow.svg"), "utf8")), []);
  // Text that merely says "data:" is fine.
  assert.deepEqual(svgProblems(wrap("<text>input data: rows</text>")), []);
});

// The start check let a comment run past its own "-->" into the next one, so
// a file of n comments without an <svg> took 2^n steps (28 comments: over a
// second; 60 would never finish); comments are now skipped one by one.
test("the SVG start check is linear in leading comments", () => {
  assert.deepEqual(svgProblems('<?xml version="1.0"?>\n<!-- a -->\n<!-- b -- c -->\n<svg viewBox="0 0 1 1"></svg>'), []);
  assert.match(svgProblems("<!---->".repeat(60) + "<g/>").join("; "), /does not start with <svg>/);
  assert.match(svgProblems("<!-- never closed <svg/>").join("; "), /does not start with <svg>/);
  assert.match(svgProblems("<!--><svg/>").join("; "), /does not start with <svg>/);
});

test("every committed blog SVG is sanitised and sized", () => {
  const files: string[] = [];
  const walk = (dir: string) => {
    for (const name of readdirSync(dir)) {
      const p = join(dir, name);
      if (statSync(p).isDirectory()) walk(p);
      else if (name.endsWith(".svg")) files.push(p);
    }
  };
  walk(join(process.cwd(), "public", "blog"));
  walk(join(FIXTURES, "public", "blog"));
  assert.ok(files.length >= 2, "the committed diagram and the fixture's are found");
  for (const f of files) {
    assert.deepEqual(svgProblems(readFileSync(f, "utf8")), [], f);
    assert.ok(imageSize(f), `${f} has a viewBox or a size`);
    assert.ok(statSync(f).size <= 200 * 1024, `${f} is over 200 KB`);
  }
});

test("related posts: shared tags first, at most 3, never itself, none when unrelated", () => {
  const posts = buildPosts(
    [
      source("en/base-post", { date: "2026-11-10", tags: ["docs", "deploy"] }),
      source("en/two-shared", { date: "2026-11-01", tags: ["docs", "deploy"] }),
      source("en/one-newer", { date: "2026-11-20", tags: ["docs"] }),
      source("en/one-older", { date: "2026-11-02", tags: ["deploy"] }),
      source("en/one-oldest", { date: "2026-10-01", tags: ["deploy"] }),
      source("en/unrelated", { date: "2026-11-25", tags: ["frontend"] }),
    ],
    new Set(),
  );
  const en = listing(posts);
  const base = posts.find((p) => p.slug === "base-post")!;
  assert.deepEqual(
    related(en, base, 3).map((l) => l.post.slug),
    ["two-shared", "one-newer", "one-older"],
  );
  const unrelated = posts.find((p) => p.slug === "unrelated")!;
  assert.deepEqual(related(en, unrelated, 3), []);
});

test("authors: one strict data file; every category has a page, an empty one too", () => {
  assert.equal(AUTHORS.team.name, "the m7gtw team");
  assert.equal(authorsSchema.safeParse({ team: { ...AUTHORS.team, avatar: "x.png" } }).success, false);
  assert.equal(authorsSchema.safeParse({ team: { ...AUTHORS.team, url: "https://example.com/" } }).success, false);
  assert.equal(authorsSchema.safeParse({ team: { name: { en: "x" }, bio: AUTHORS.team.bio } }).success, false, "one language: name is a string");
  assert.deepEqual(
    facets([]).categories,
    [
      ["article", 0],
      ["release", 0],
    ],
  );
});

test("the twin writes components as plain Markdown", () => {
  const [post] = buildPosts([source("en/a-post", {}, '::link{href="https://m7gtw.com/docs/reference/variables/"}\n\n::diagram[Alt]{src="/blog/a/x.svg"}\n')], new Set());
  const twin = postTwin(post, (p) => (p === "/docs/reference/variables/" ? { kind: "docs", title: "All variables", description: "Every flag." } : undefined));
  assert.match(twin, /^\[All variables\]\(https:\/\/m7gtw\.com\/docs\/reference\/variables\/\): Every flag\.$/m);
  assert.match(twin, /^!\[Alt\]\(https:\/\/m7gtw\.com\/blog\/a\/x\.svg\)$/m);
  // A directive shown inside a code block stays as written.
  const [code] = buildPosts([source("en/b-post", {}, '```md\n::link{href="/docs/x/"}\n```\n')], new Set());
  assert.match(postTwin(code), /^::link\{href="\/docs\/x\/"\}$/m);
});
