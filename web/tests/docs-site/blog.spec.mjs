import { test, expect } from "../browser/audited.mjs";
import { auditLayout } from "../browser/layout-probe.mjs";
import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { publishedPosts, taxonomyNumber, withTag } from "./blog-content.mjs";

// The m7gtw blog as Cloudflare Pages serves it (site/dist/, built by
// scripts/build-site.sh): the index's cards open their posts, the filter
// works with and without scripts, the pages fit 320, 390 and 1440 px in both
// themes, nothing moves under reduced motion, the feeds are XML of their own
// types, every post has its Markdown twin, the CSP holds, and the blog is in
// English only: no language switch, and the old pt-BR addresses redirect.

const POST = "/blog/reindexing-only-what-changed/";
const FLAGS_POST = "/blog/every-feature-flag-on-one-page/";
const pages = [
  "/blog/",
  POST,
  FLAGS_POST,
  "/blog/tag/testing/",
  "/blog/author/team/",
  "/blog/category/release/",
];

function watch(page) {
  const problems = [];
  page.on("console", (m) => {
    if (/Content Security Policy|Refused to/i.test(m.text()))
      problems.push(m.text());
  });
  page.on("pageerror", (e) => problems.push(e.message));
  return problems;
}

const noHorizontalScroll = (page) =>
  page.evaluate(
    () =>
      document.documentElement.scrollWidth <=
      document.documentElement.clientWidth,
  );

for (const theme of ["light", "dark"])
  for (const width of [1440, 390, 320])
    test(`blog pages render whole in the ${theme} theme at ${width}px`, async ({
      page,
    }) => {
      const problems = watch(page);
      await page.setViewportSize({ width, height: 900 });
      await page.addInitScript(
        (value) => window.localStorage.setItem("starlight-theme", value),
        theme,
      );
      for (const path of pages) {
        const response = await page.goto(path);
        expect(response.status(), path).toBe(200);
        await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
        await expect(page.locator("html")).toHaveAttribute("lang", "en");
        await expect(page.locator("h1")).toHaveCount(1);
        expect(await noHorizontalScroll(page), `${path} at ${width}px`).toBe(
          true,
        );
        expect(await auditLayout(page), `${path} ${theme} ${width}px`).toEqual(
          [],
        );
      }
      expect(problems).toEqual([]);
    });

test("a card opens its post, and the whole card is the link", async ({
  page,
}) => {
  await page.goto("/blog/");
  const cards = page.locator("a.b-card");
  // The first page holds a full page of cards, or every post when fewer
  // are published.
  const posts = publishedPosts();
  await expect(cards).toHaveCount(
    Math.min(posts.length, taxonomyNumber("PAGE_SIZE")),
  );
  // Newest first: the dates on the cards never go up, and the first card
  // is of the newest post.
  const dates = await page
    .locator(".b-card-meta time")
    .evaluateAll((els) => els.map((e) => e.getAttribute("datetime")));
  expect([...dates].sort().reverse()).toEqual(dates);
  const newest = posts
    .map((p) => p.date)
    .sort()
    .at(-1);
  expect(dates[0].slice(0, 10)).toBe(newest);
  // A click on the summary, not the title, still opens the post.
  const card = cards.first();
  const title = (await card.locator(".b-card-t").textContent()).trim();
  const href = await card.getAttribute("href");
  const post = posts.find((p) => p.path === href);
  expect(post, href).toBeTruthy();
  expect(post.title).toBe(title);
  await card.locator(".b-card-d").click();
  await expect(page).toHaveURL(href);
  await expect(page.locator("h1")).toHaveText(title);
});

test("the filter select opens the category and tag pages", async ({ page }) => {
  const problems = watch(page);
  await page.goto("/blog/");
  await expect(page.locator(".b-fpanel")).toBeHidden();
  const select = page.locator("select[data-m7-filter]");
  await expect(select).toBeVisible();
  await select.selectOption("/blog/tag/testing/");
  await expect(page).toHaveURL("/blog/tag/testing/");
  await expect(page.locator("h1")).toHaveText("Tag: Testing");
  await expect(page.locator("select[data-m7-filter]")).toHaveValue(
    "/blog/tag/testing/",
  );
  // Every published post tagged testing, and only those.
  const tagged = withTag("testing");
  expect(tagged.length).toBeGreaterThan(0);
  const tags = await page.locator(".b-card-tags").allTextContents();
  expect(tags.length).toBe(tagged.length);
  for (const t of tags) expect(t).toContain("Testing");
  expect(
    (
      await page
        .locator("a.b-card")
        .evaluateAll((as) => as.map((a) => a.getAttribute("href")))
    ).sort(),
  ).toEqual(tagged.map((p) => p.path).sort());
  // A filtered list repeats the index: kept out of search results.
  await expect(page.locator('meta[name="robots"]')).toHaveAttribute(
    "content",
    "noindex, follow",
  );
  await page
    .locator("select[data-m7-filter]")
    .selectOption("/blog/category/article/");
  await expect(page).toHaveURL("/blog/category/article/");
  await page.locator("select[data-m7-filter]").selectOption("/blog/");
  await expect(page).toHaveURL("/blog/");
  expect(problems).toEqual([]);
});

test("without scripts the filter is a panel of links that works", async ({
  browser,
}, info) => {
  const context = await browser.newContext({
    javaScriptEnabled: false,
    baseURL: info.project.use.baseURL,
    viewport: { width: 390, height: 844 },
  });
  const page = await context.newPage();
  await page.goto("/blog/");
  await expect(page.locator("select[data-m7-filter]")).toBeHidden();
  const panel = page.locator("details.b-fpanel");
  await expect(panel).toBeVisible();
  await panel.locator("summary").click();
  await panel.getByRole("link", { name: /^Cloudflare/ }).click();
  await expect(page).toHaveURL("/blog/tag/cloudflare/");
  await expect(page.locator("a.b-card")).toHaveCount(
    withTag("cloudflare").length,
  );
  // The post reads whole without scripts: no Copy button, the code is there.
  await page.goto(POST);
  await expect(page.locator(".b-copy").first()).toBeHidden();
  await expect(page.locator(".b-pre").first()).toContainText(
    "CREATE TABLE kb_section",
  );
  expect(await noHorizontalScroll(page)).toBe(true);
  await context.close();
});

test("a post: meta, contents, a working Copy button, docs links, previous and next", async ({
  browser,
  browserName,
}, info) => {
  test.skip(
    browserName !== "chromium",
    "clipboard permissions are a Chromium feature",
  );
  const context = await browser.newContext({
    baseURL: info.project.use.baseURL,
    viewport: { width: 1440, height: 900 },
    permissions: ["clipboard-read", "clipboard-write"],
  });
  const page = await context.newPage();
  await page.goto(POST);
  await expect(page.locator(".b-crumb a")).toHaveText(["Blog", "Article"]);
  await expect(page.locator(".b-meta")).toContainText("2026-11-28");
  await expect(page.locator(".b-meta")).toContainText("min read");
  await expect(page.locator("aside.b-toc")).toBeVisible();
  await expect(page.locator("details.b-toc-m")).toBeHidden();
  await expect(page.locator("aside.b-reproduce")).toContainText("Reproduce it");
  const copy = page.locator(".b-copy").first();
  await expect(copy).toBeVisible();
  await copy.click();
  await expect(copy).toHaveText("Copied");
  expect(await page.evaluate(() => navigator.clipboard.readText())).toContain(
    "CREATE TABLE kb_section",
  );
  await expect(page.locator(".b-pn a")).toHaveCount(1);
  await expect(page.locator(".b-alt a").first()).toHaveAttribute(
    "href",
    "/blog/reindexing-only-what-changed.md",
  );
  // A post with "Read in the docs": each link resolves on this site.
  await page.goto(FLAGS_POST);
  const docs = await page
    .locator(".b-docs a")
    .evaluateAll((as) => as.map((a) => a.getAttribute("href")));
  expect(docs.length).toBeGreaterThan(0);
  for (const href of docs)
    expect((await page.request.get(href.split("#")[0])).status(), href).toBe(
      200,
    );
  // On a phone, the contents fold above the article.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(POST);
  await expect(page.locator("aside.b-toc")).toBeHidden();
  await page.locator("details.b-toc-m summary").click();
  await page.locator("details.b-toc-m a").first().click();
  await expect(page).toHaveURL(/#where-the-index-lives$/);
  await context.close();
});

test("English only: no language switch, no alternates, no Portuguese pages", async ({
  page,
}) => {
  for (const path of ["/blog/", POST, FLAGS_POST]) {
    await page.goto(path);
    await expect(page.locator(".c-langs, [data-m7-lang-switch]")).toHaveCount(
      0,
    );
    await expect(page.locator("link[hreflang]")).toHaveCount(0);
    await expect(page.locator('a[href^="/pt-br/"]')).toHaveCount(0);
  }
});

test("under reduced motion nothing on the blog animates", async ({
  browser,
}, info) => {
  const context = await browser.newContext({
    baseURL: info.project.use.baseURL,
    reducedMotion: "reduce",
    viewport: { width: 1440, height: 900 },
  });
  const page = await context.newPage();
  for (const path of ["/blog/", POST]) {
    await page.goto(path);
    await page.locator("a.b-card, .b-prose").first().hover();
    await page.waitForTimeout(400);
    const running = await page.evaluate(() =>
      document
        .getAnimations()
        .filter((a) => a.playState === "running")
        .map((a) => a.animationName || a.transitionProperty || "animation"),
    );
    expect(running, path).toEqual([]);
  }
  await context.close();
});

test("the feeds are well-formed XML of their own types", async ({
  page,
  request,
}) => {
  await page.goto("/blog/");
  for (const [path, type, item, min] of [
    ["/blog/rss.xml", "application/rss+xml", "item", 3],
    ["/blog/atom.xml", "application/atom+xml", "entry", 3],
    ["/blog/releases/rss.xml", "application/rss+xml", "item", 0],
  ]) {
    const response = await request.get(path);
    expect(response.status(), path).toBe(200);
    expect(response.headers()["content-type"], path).toBe(
      `${type}; charset=utf-8`,
    );
    const text = await response.text();
    const parsed = await page.evaluate(
      ([xml, tag]) => {
        const doc = new DOMParser().parseFromString(xml, "application/xml");
        return {
          error: doc.querySelector("parsererror")?.textContent ?? "",
          items: doc.getElementsByTagName(tag).length,
          links: [...doc.getElementsByTagName(tag)].map(
            (n) =>
              n.querySelector("link")?.getAttribute("href") ??
              n.querySelector("link")?.textContent,
          ),
        };
      },
      [text, item],
    );
    expect(parsed.error, path).toBe("");
    expect(parsed.items, path).toBeGreaterThanOrEqual(min);
    for (const link of parsed.links)
      expect((await request.get(new URL(link).pathname)).status(), link).toBe(
        200,
      );
  }
  // Every blog page names its feeds in the head.
  await expect(
    page.locator('link[rel="alternate"][type="application/rss+xml"]').first(),
  ).toHaveAttribute("href", "/blog/rss.xml");
});

test("each post and index has its Markdown twin", async ({ page, request }) => {
  for (const path of ["/blog/", POST, FLAGS_POST]) {
    await page.goto(path);
    const twin = await page
      .locator('link[rel="alternate"][type="text/markdown"]')
      .getAttribute("href");
    const response = await request.get(twin);
    expect(response.status(), twin).toBe(200);
    expect(response.headers()["content-type"], twin).toBe(
      "text/markdown; charset=utf-8",
    );
    const text = await response.text();
    expect(text.split("\n")[0], twin).toMatch(/^# /);
    if (path !== "/blog/")
      expect(text, twin).toContain(await page.locator("h1").textContent());
  }
});

test("the CSP holds: the landing policy, and every inline script by its hash", async ({
  request,
}) => {
  for (const path of ["/blog/", POST, "/blog/tag/testing/"]) {
    const response = await request.get(path);
    const csp = response.headers()["content-security-policy"];
    expect(csp, path).toContain("default-src 'none'");
    expect(csp, path).not.toMatch(/script-src[^;]*'unsafe-inline'/);
    const html = await response.text();
    const inline = [...html.matchAll(/<script(\s[^>]*)?>([\s\S]*?)<\/script>/g)]
      .filter(
        ([, attrs = ""]) =>
          !/\ssrc=/.test(attrs) && !/application\/(ld\+)?json/.test(attrs),
      )
      .map(([, , body]) => body);
    for (const body of inline) {
      const digest = createHash("sha256").update(body).digest("base64");
      expect(csp, `${path}: inline script without its hash`).toContain(
        `'sha256-${digest}'`,
      );
    }
    expect(html, path).not.toMatch(/<style[\s>]/);
  }
});

test("no link on the blog shows a path as its text", async ({ page }) => {
  for (const path of pages) {
    await page.goto(path);
    const bad = await page.$$eval("a[href]", (links) =>
      links
        .filter((a) => a.getClientRects().length > 0)
        .map((a) => a.textContent.trim())
        .filter((text) => /^(\/|https?:\/\/)|\/docs\//.test(text)),
    );
    expect(bad, path).toEqual([]);
  }
});

// ---- The components.

test("tabs: buttons switch panels with aria-selected and arrow keys", async ({
  page,
}) => {
  await page.goto(FLAGS_POST);
  const tabs = page.locator(".b-tabs").first();
  const buttons = tabs.getByRole("tab");
  await expect(buttons).toHaveCount(2);
  await expect(buttons.nth(0)).toHaveAttribute("aria-selected", "true");
  // Role queries skip hidden elements; the panels are counted by class.
  const panels = tabs.locator(".b-tab");
  await expect(panels.nth(0)).toBeVisible();
  await expect(panels.nth(1)).toBeHidden();
  await expect(tabs.locator(".b-tab-label").first()).toBeHidden();
  await buttons.nth(1).click();
  await expect(buttons.nth(1)).toHaveAttribute("aria-selected", "true");
  await expect(buttons.nth(0)).toHaveAttribute("aria-selected", "false");
  await expect(panels.nth(1)).toBeVisible();
  await expect(panels.nth(0)).toBeHidden();
  await buttons.nth(1).press("ArrowLeft");
  await expect(buttons.nth(0)).toBeFocused();
  await expect(buttons.nth(0)).toHaveAttribute("aria-selected", "true");
  await expect(panels.nth(0)).toBeVisible();
});

test("tabs without scripts: every panel shows under its label", async ({
  browser,
}, info) => {
  const context = await browser.newContext({
    javaScriptEnabled: false,
    baseURL: info.project.use.baseURL,
  });
  const page = await context.newPage();
  await page.goto(FLAGS_POST);
  const tabs = page.locator(".b-tabs").first();
  await expect(tabs.locator(".b-tablist")).toBeHidden();
  await expect(tabs.locator(".b-tab")).toHaveCount(2);
  for (const i of [0, 1]) {
    await expect(tabs.locator(".b-tab").nth(i)).toBeVisible();
    await expect(tabs.locator(".b-tab-label").nth(i)).toBeVisible();
  }
  await expect(tabs.locator(".b-tab-label")).toHaveText([
    "The docs check",
    "The startup check",
  ]);
  await context.close();
});

test("a diagram: the committed SVG, sized, with its alt text, linked full size", async ({
  page,
  request,
}) => {
  await page.goto(POST);
  const img = page.locator(".b-diagram img");
  await expect(img).toHaveCount(1);
  await expect(img).toHaveAttribute("alt", /kb_meta/);
  await expect(img).toHaveAttribute("loading", "lazy");
  await img.scrollIntoViewIfNeeded();
  await expect
    .poll(() => img.evaluate((i) => i.complete && i.naturalWidth))
    .toBeGreaterThan(0);
  const src = await img.getAttribute("src");
  await expect(page.locator(".b-diagram a")).toHaveAttribute("href", src);
  const response = await request.get(src);
  expect(response.headers()["content-type"]).toMatch(/^image\/svg\+xml/);
  const svg = await response.text();
  expect(svg).not.toMatch(/<script|foreignObject|\son[a-z]+=/i);
});

test("a link card shows its target's title and opens it", async ({ page }) => {
  await page.goto(FLAGS_POST);
  const card = page.locator("a.b-lcard").first();
  await expect(card).toHaveAttribute("href", "/docs/reference/variables/");
  await expect(card.locator(".b-lcard-t")).toHaveText("All variables");
  await expect(card.locator(".b-lcard-d")).not.toBeEmpty();
  await card.click();
  await expect(page).toHaveURL("/docs/reference/variables/");
  await expect(page.locator("h1")).toHaveText("All variables");
});

test("the author page: linked from the post, with the bio and the author's posts", async ({
  page,
}) => {
  await page.goto(POST);
  await page.locator(".b-meta a.b-author").click();
  await expect(page).toHaveURL("/blog/author/team/");
  await expect(page.locator("h1")).toHaveText("Author: the m7gtw team");
  await expect(page.locator(".b-lead").first()).toContainText(
    "The people who build m7gtw",
  );
  await expect(page.locator('meta[name="robots"]')).toHaveAttribute(
    "content",
    "noindex, follow",
  );
  expect(await page.locator("a.b-card").count()).toBeGreaterThanOrEqual(3);
});

test("related posts: shared tags only, never the post itself; none when unrelated", async ({
  page,
}) => {
  // The expected posts come from the posts' own tags: those sharing a tag
  // with the post (between releases, the category), the most shared tags
  // first, at most RELATED_MAX of them.
  const posts = publishedPosts();
  const max = taxonomyNumber("RELATED_MAX");
  const relatable = (post) => {
    const shared = (other) =>
      other.tags.filter((t) => post.tags.includes(t)).length;
    return new Map(
      posts
        .filter((other) => other.path !== post.path)
        .filter(
          (other) =>
            shared(other) > 0 ||
            (post.category === "release" && other.category === "release"),
        )
        .map((other) => [other.path, shared(other)]),
    );
  };
  // An unrelated post, when the content has one, shows no section at all.
  const unrelated = posts.find((p) => relatable(p).size === 0);
  const checked = [POST, FLAGS_POST].map((path) =>
    posts.find((p) => p.path === path),
  );
  if (unrelated) checked.push(unrelated);
  for (const post of checked) {
    expect(post).toBeTruthy();
    const eligible = relatable(post);
    await page.goto(post.path);
    if (eligible.size === 0) {
      await expect(page.locator(".b-related"), post.path).toHaveCount(0);
      continue;
    }
    const related = page.locator(".b-related a");
    await expect(related, post.path).toHaveCount(Math.min(max, eligible.size));
    const shown = await related.evaluateAll((as) =>
      as.map((a) => a.getAttribute("href")),
    );
    for (const href of shown) {
      expect(href, post.path).not.toBe(post.path);
      expect(eligible.has(href), `${post.path} -> ${href}`).toBe(true);
    }
    const counts = shown.map((href) => eligible.get(href));
    expect(
      [...counts].sort((a, b) => b - a),
      post.path,
    ).toEqual(counts);
    const left = [...eligible]
      .filter(([href]) => !shown.includes(href))
      .map(([, n]) => n);
    if (left.length)
      expect(Math.min(...counts), post.path).toBeGreaterThanOrEqual(
        Math.max(...left),
      );
  }
});

test("the release category always exists, and the docs Quickstart links to it", async ({
  page,
}) => {
  const response = await page.goto("/blog/category/release/");
  expect(response.status()).toBe(200);
  await expect(page.locator("h1")).toHaveText("Category: Release");
  await page.goto("/docs/start/quickstart/");
  await expect(
    page.locator('a[href="https://m7gtw.com/blog/category/release/"]'),
  ).toHaveCount(1);
});

// A self-hosted video loads nothing until played. No real post has a video
// (none was recorded), so the renderer's output for the fixture post
// (site/landing/test/fixtures/) is placed in a real post page, with the
// fixture's files served for this test only.
test("a video loads nothing until it is played, and nothing from another origin", async ({
  page,
  browserName,
}) => {
  test.skip(
    browserName !== "chromium",
    "one engine is enough for the network check",
  );
  const landing = fileURLToPath(
    new URL("../../../site/landing/", import.meta.url),
  );
  const html = execFileSync(
    process.execPath,
    [
      "--input-type=module",
      "-e",
      `import { renderPost } from "./src/blog/render.ts"; const r = await renderPost('::video[A short fixture clip]{src="/blog/fixture/demo.webm" poster="/blog/fixture/poster.webp" width="320" height="180"}', { lang: "en", slug: "fixture", publicDir: "test/fixtures/public" }); process.stdout.write(r.html);`,
    ],
    { cwd: landing, encoding: "utf8" },
  );
  const files = `${landing}test/fixtures/public`;
  const requests = [];
  page.on("request", (r) => requests.push(new URL(r.url())));
  await page.route("**/blog/fixture/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    const type = path.endsWith(".webm") ? "video/webm" : "image/webp";
    return route.fulfill({
      status: 200,
      contentType: type,
      body: readFileSync(`${files}${path}`),
    });
  });
  await page.goto(POST);
  await page
    .locator(".b-prose")
    .evaluate(
      (prose, markup) => prose.insertAdjacentHTML("afterbegin", markup),
      html,
    );
  const video = page.locator(".b-video video");
  await expect(video).toHaveAttribute("preload", "none");
  await page.waitForTimeout(800);
  expect(requests.filter((u) => u.pathname.endsWith(".webm"))).toEqual([]);
  const box = await video.boundingBox();
  expect(Math.abs(box.width / box.height - 320 / 180)).toBeLessThan(0.02);
  await video.evaluate((v) => v.play().catch(() => {}));
  await expect
    .poll(() =>
      requests.some((u) => u.pathname.endsWith("/blog/fixture/demo.webm")),
    )
    .toBe(true);
  expect(
    requests.filter(
      (u) =>
        u.origin !== new URL(page.url()).origin &&
        u.protocol.startsWith("http"),
    ),
  ).toEqual([]);
});
