import { test, expect } from "../browser/audited.mjs";
import { auditLayout, probeLayout } from "../browser/layout-probe.mjs";

// The m7gtw.com landing and legal pages as Cloudflare Pages serves
// them (playwright.docs.config.mjs, site/dist/). m7 ai and the form need the
// /api/ Functions and Turnstile, which this static server does not run; their
// handlers are tested in site/test/ and against the real D1 and model by
// site/scripts/m7ai-run.mjs.

function watch(page) {
  const problems = [];
  page.on("console", (message) => {
    if (/Content Security Policy|Refused to/i.test(message.text()))
      problems.push(message.text());
  });
  page.on("pageerror", (error) => problems.push(error.message));
  return problems;
}

const pages = ["/", "/terms/", "/privacy/"];

for (const theme of ["light", "dark"])
  for (const width of [1440, 1024, 820, 390])
    test(`landing pages render whole in the ${theme} theme at ${width}px`, async ({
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
        // English only: no language switch or alternates.
        await expect(
          page.locator(".c-langs, [data-m7-lang-switch]"),
        ).toHaveCount(0);
        await expect(page.locator("link[hreflang]")).toHaveCount(0);
        await expect(page.locator("h1")).toHaveCount(1);
        expect(
          await page.evaluate(
            () =>
              document.documentElement.scrollWidth <=
              document.documentElement.clientWidth,
          ),
          path,
        ).toBe(true);
        expect(await auditLayout(page), `${path} ${theme} ${width}px`).toEqual(
          [],
        );
      }
      expect(problems).toEqual([]);
    });

// English only: every pt-BR address that was ever
// deployed answers 301 to its English page (site/scripts/assemble.mjs).
test("the old pt-BR addresses redirect to the English pages", async ({
  request,
}) => {
  for (const [from, to] of [
    ["/pt-br/", "/"],
    ["/pt-br/terms/", "/terms/"],
    ["/pt-br/privacy.md", "/privacy.md"],
    ["/pt-br/blog/", "/blog/"],
    ["/pt-br/blog/rss.xml", "/blog/rss.xml"],
    [
      "/pt-br/blog/reindexar-so-o-que-mudou/",
      "/blog/reindexing-only-what-changed/",
    ],
  ]) {
    const response = await request.get(from, { maxRedirects: 0 });
    expect(response.status(), from).toBe(301);
    expect(
      new URL(response.headers().location, "http://x").pathname,
      from,
    ).toBe(to);
    expect((await request.get(to)).status(), to).toBe(200);
  }
});

test("the theme toggle shares the docs site's stored choice", async ({
  page,
}) => {
  // Both open light when nothing is stored.
  await page.goto("/");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await page.goto("/docs/");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await page.goto("/");
  await page
    .getByRole("button", { name: "Switch between dark and light theme" })
    .click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(
    await page.evaluate(() => localStorage.getItem("starlight-theme")),
  ).toBe("dark");
  await page.goto("/docs/");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
});

test("the console tabs and the benchmark link", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("tab", { name: "Costs by team" }).click();
  await expect(page.locator("#k-pan-1")).toBeVisible();
  await expect(page.locator("#k-pan-0")).toBeHidden();
  // m7gtw's own figures appear once, in the hero's stats card, which is the
  // nav's #performance target; the comparison with other gateways lives in
  // the docs.
  await expect(page.locator("#performance .c-stat")).toHaveCount(4);
  await expect(page.locator("main section#performance")).toHaveCount(0);
  await expect(
    page.getByRole("link", {
      name: "See the full benchmark against other gateways",
    }),
  ).toHaveAttribute("href", "/docs/benchmarks/reproduction/");
});

// The editions block: a secondary button under the two
// cards leads to the editions page, which answers; the Community card says
// what 0.0.1 made true (open source under Apache 2.0), and the note keeps
// only what is still unpublished, the prices.
test("the editions block links the comparison and states the licences", async ({
  page,
  request,
}) => {
  await page.goto("/");
  const editions = page.locator("#editions");
  const compare = editions.getByRole("link", {
    name: "Compare the editions →",
  });
  await expect(compare).toHaveAttribute("href", "/docs/operate/editions/");
  await expect(compare).toHaveClass(/\bc-lb\b/);
  // Below both cards.
  const cards = await editions
    .locator(".c-ed")
    .evaluateAll((els) => els.map((el) => el.getBoundingClientRect().bottom));
  expect(cards).toHaveLength(2);
  expect((await compare.boundingBox()).y).toBeGreaterThan(Math.max(...cards));
  expect((await request.get("/docs/operate/editions/")).status()).toBe(200);
  await expect(editions.locator(".c-ed").first()).toContainText(
    "Open source under the Apache License 2.0.",
  );
  await expect(editions.locator(".c-ed").nth(1)).toContainText(
    "Try it free for 14 days; production use needs a subscription.",
  );
  await expect(editions.locator(".c-note")).toHaveText(
    "Prices are set per order and are not published. Write to us for a quote.",
  );
  for (const stale of [
    "opens with the first public release",
    "not published yet",
    "when the repository opens",
  ])
    await expect(page.locator("main")).not.toContainText(stale);
});

test("the phone menu and the m7 ai panel open and close", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  await page.getByRole("button", { name: "Menu" }).click();
  await expect(page.locator("#c-menu")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.locator("#c-menu")).toBeHidden();
  // Turnstile is not loaded from another origin in this test.
  await page.route("https://challenges.cloudflare.com/**", (route) =>
    route.abort(),
  );
  await page.getByRole("button", { name: "m7 ai", exact: true }).click();
  await expect(page.locator("#m7ai-panel")).toBeVisible();
  // The page behind dims while the panel is open and does not scroll under
  // it on a phone.
  await expect(page.locator("[data-m7ai-scrim]")).toBeVisible();
  expect(
    await page.evaluate(() => getComputedStyle(document.body).overflow),
  ).toBe("hidden");
  await page.getByRole("button", { name: "Close" }).click();
  await expect(page.locator("#m7ai-panel")).toBeHidden();
  await expect(page.locator("[data-m7ai-scrim]")).toBeHidden();
  // A tap outside the panel closes it too.
  await page.getByRole("button", { name: "m7 ai", exact: true }).click();
  await expect(page.locator("#m7ai-panel")).toBeVisible();
  await page.mouse.click(195, 40);
  await expect(page.locator("#m7ai-panel")).toBeHidden();
  // One way in: no inline chat or extra button on the page.
  await expect(page.locator("[data-m7ai-inline], [data-m7ai-now]")).toHaveCount(
    0,
  );
});

// Nothing on the page changes height while the visitor does nothing: the
// old diagram's status line once wrapped every few seconds and moved the
// whole page on a phone; the request path's pulses run
// here and must not move it either.
test("an idle phone page keeps its height", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  const heights = new Set();
  for (let i = 0; i < 16; i++) {
    heights.add(
      await page.evaluate(() => document.documentElement.scrollHeight),
    );
    await page.waitForTimeout(500);
  }
  expect([...heights]).toHaveLength(1);
});

// Seen on an iPhone 14 Pro (2026-11-28). Each routing target of the console demo
// sits on one line, from the iPhone SE to the largest phone; its trigger and
// count are the detail line under it.
test("each routing target fits on one line on a phone", async ({ page }) => {
  for (const width of [320, 393, 440]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto("/");
    await page.getByRole("tab", { name: "Routing" }).click();
    const lines = await page.locator(".c-routes .hi").evaluateAll((spans) =>
      spans.map((s) => ({
        text: s.textContent,
        boxes: s.getClientRects().length,
        height: s.getBoundingClientRect().height,
        line: parseFloat(getComputedStyle(s).lineHeight),
      })),
    );
    // One target per route of the demo, however many routes it shows.
    const routes = await page.locator(".c-routes > div").count();
    expect(routes).toBeGreaterThan(0);
    expect(lines).toHaveLength(routes);
    for (const l of lines) {
      expect(l.boxes, `${width}px: ${l.text}`).toBe(1);
      expect(l.height, `${width}px: ${l.text}`).toBeLessThan(l.line * 1.5);
    }
  }
});

// No code line wraps or overflows its block at 393 px (the owner's phone);
// narrower phones scroll inside the block, never the page.
test("the landing code blocks fit a 393 px phone without wrapping", async ({
  page,
}) => {
  await page.setViewportSize({ width: 393, height: 852 });
  for (const path of ["/"]) {
    await page.goto(path);
    await page.evaluate(() => {
      document
        .querySelectorAll("[role=tabpanel][hidden]")
        .forEach((panel) => (panel.hidden = false));
      document
        .querySelectorAll("#quickstart .c-step")
        .forEach((step) => step.classList.add("open"));
    });
    const blocks = await page.locator(".c-code").evaluateAll((codes) =>
      codes.map((c) => ({
        id: c.id || c.parentElement.id,
        space: getComputedStyle(c).whiteSpace,
        over: c.scrollWidth - c.clientWidth,
      })),
    );
    expect(blocks.length).toBeGreaterThanOrEqual(5);
    for (const b of blocks) {
      expect(b.space, `${path} ${b.id}`).toBe("pre");
      expect(b.over, `${path} ${b.id}`).toBeLessThanOrEqual(0);
    }
  }
});

// Every dark screen (the console frame, the code frames) has one slab
// background, in both themes, on a phone and on a desktop, and the request
// path's m7gtw card draws that slab's gradient in both of its layouts.
const rgb = (hex) =>
  `rgb(${[1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16)).join(", ")})`;
for (const theme of ["light", "dark"])
  test(`dark screens share one slab background, ${theme} theme`, async ({
    page,
  }) => {
    await page.addInitScript(
      (value) => window.localStorage.setItem("starlight-theme", value),
      theme,
    );
    for (const width of [393, 1440]) {
      await page.setViewportSize({ width, height: 900 });
      await page.goto("/");
      const looks = await page.evaluate(() => ({
        frames: [...document.querySelectorAll(".c-frame.c-k")].map(
          (el) => getComputedStyle(el).backgroundImage,
        ),
        slabs: [
          ...document.querySelectorAll(
            '[data-m7-request-path] linearGradient[id$="-s"]',
          ),
        ].map((g) =>
          [...g.querySelectorAll("stop")].map((s) =>
            s.getAttribute("stop-color"),
          ),
        ),
      }));
      expect(looks.frames.length).toBeGreaterThanOrEqual(4);
      expect(looks.frames[0]).toMatch(/linear-gradient/);
      for (const f of looks.frames)
        expect(f, `${width}px`).toBe(looks.frames[0]);
      expect(looks.slabs).toHaveLength(2);
      for (const stops of looks.slabs) {
        expect(stops).toHaveLength(4);
        for (const hex of stops) expect(looks.frames[0]).toContain(rgb(hex));
      }
    }
  });

// The hero's request path (landing follow-up): the README's diagram in
// place of the old gateway card. One accessible name for the drawing; the
// three-column layout from 761 px and the stack on phones, each drawn whole
// inside the screen with no text under 8.5 px.
test("the request path is one named image that reads at every width", async ({
  page,
}) => {
  const diagram = page.getByRole("img", { name: /^Request path:/ });
  for (const [width, layout] of [
    [1440, "wide"],
    [1024, "wide"],
    [820, "wide"],
    [761, "wide"],
    [760, "tall"],
    [390, "tall"],
    [360, "tall"],
    [320, "tall"],
  ]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto("/");
    await expect(diagram).toHaveCount(1);
    const name = await diagram.getAttribute("aria-label");
    for (const part of [
      "your apps and agents",
      "m7gtw",
      "AI models, MCP, agents, IDEs, bots and more",
      "observability over OpenTelemetry",
    ])
      expect(name).toContain(part);
    const look = await diagram.evaluate((el) => {
      const shown = [...el.querySelectorAll(".c-rp-l")].filter(
        (l) => l.getClientRects().length > 0,
      );
      const box = el.getBoundingClientRect();
      const sizes = shown.flatMap((l) =>
        [...l.querySelectorAll("text")].map((t) => {
          const k = t.getScreenCTM().a;
          return parseFloat(getComputedStyle(t).fontSize) * k;
        }),
      );
      return {
        shown: shown.map((l) => l.className.replace("c-rp-l c-rp-", "")),
        left: box.left,
        right: box.right,
        smallest: Math.min(...sizes),
        texts: sizes.length,
        hiddenSvg: [...el.querySelectorAll("svg")].every(
          (s) =>
            s.getAttribute("aria-hidden") === "true" ||
            s.closest("svg[aria-hidden='true']"),
        ),
      };
    });
    expect(look.shown, `${width}px`).toEqual([layout]);
    expect(look.left, `${width}px`).toBeGreaterThanOrEqual(0);
    expect(look.right, `${width}px`).toBeLessThanOrEqual(width);
    expect(look.texts, `${width}px`).toBeGreaterThanOrEqual(20);
    expect(look.smallest, `${width}px`).toBeGreaterThanOrEqual(8.5);
    expect(look.hiddenSvg, `${width}px: the drawing is one image`).toBe(true);
  }
});

// The light and dark variants follow the site's theme: the stored choice,
// the toggle, and the system's scheme when the choice is "auto".
test("the request path follows the site's theme", async ({ browser }, info) => {
  const fill = (page) =>
    page
      .locator("[data-m7-request-path] .c-rp-wide .fr")
      .evaluate((el) => getComputedStyle(el).fill);
  const light = rgb("#e3ecf1");
  const dark = rgb("#050a12");
  for (const [scheme, stored, want] of [
    ["dark", null, light],
    ["light", "auto", light],
    ["dark", "auto", dark],
    ["light", "dark", dark],
  ]) {
    const context = await browser.newContext({
      baseURL: info.project.use.baseURL,
      viewport: { width: 1440, height: 900 },
      colorScheme: scheme,
    });
    const page = await context.newPage();
    if (stored)
      await page.addInitScript(
        (value) => localStorage.setItem("starlight-theme", value),
        stored,
      );
    await page.goto("/");
    expect(await fill(page), `${scheme} system, ${stored} stored`).toBe(want);
    await context.close();
  }
  const context = await browser.newContext({
    baseURL: info.project.use.baseURL,
    viewport: { width: 1440, height: 900 },
  });
  const page = await context.newPage();
  await page.goto("/");
  expect(await fill(page)).toBe(light);
  await page
    .getByRole("button", { name: "Switch between dark and light theme" })
    .click();
  expect(await fill(page)).toBe(dark);
  await context.close();
});

// Its pulses are the only motion it has: boxes moved by transform and
// opacity, one per pulse of the README (2 on the entry, 6 out on a wide
// screen); they stop with the footer's pause control and come back with its
// play, pause out of sight, and never start under reduced motion or with a
// stored pause.
const pulseRuns = (page) =>
  page.evaluate(() =>
    document
      .getAnimations()
      .filter((a) => a.effect?.target?.classList?.contains("c-rp-p"))
      .map((a) => ({
        state: a.playState,
        props: [
          ...new Set(
            a.effect
              .getKeyframes()
              .flatMap((f) => Object.keys(f))
              .filter(
                (k) =>
                  !["offset", "easing", "composite", "computedOffset"].includes(
                    k,
                  ),
              ),
          ),
        ].sort(),
      })),
  );
test("the request path's pulses obey the pause control and stop out of sight", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  await expect
    .poll(
      async () =>
        (await pulseRuns(page)).filter((r) => r.state === "running").length,
    )
    .toBe(8);
  for (const r of await pulseRuns(page))
    expect(r.props).toEqual(["opacity", "transform"]);
  const control = page.locator(".c-foot [data-m7-motion]");
  await control.dispatchEvent("click");
  await expect(control).toHaveAttribute("aria-pressed", "true");
  expect(await pulseRuns(page)).toEqual([]);
  expect(
    await page
      .locator(".c-rp-p")
      .first()
      .evaluate((el) => getComputedStyle(el).display),
  ).toBe("none");
  await control.dispatchEvent("click");
  await expect(control).toHaveAttribute("aria-pressed", "false");
  await expect
    .poll(
      async () =>
        (await pulseRuns(page)).filter((r) => r.state === "running").length,
    )
    .toBe(8);
  // Out of sight: paused, not running.
  await page.locator("#editions").scrollIntoViewIfNeeded();
  await expect
    .poll(
      async () =>
        (await pulseRuns(page)).filter((r) => r.state === "running").length,
    )
    .toBe(0);
  // The phone's stack: 2 on the entry, 3 out.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  await expect
    .poll(
      async () =>
        (await pulseRuns(page)).filter((r) => r.state === "running").length,
    )
    .toBe(5);
});

test("the request path stands still under reduced motion or a stored pause", async ({
  browser,
}, info) => {
  for (const [label, options, init] of [
    ["reduced motion", { reducedMotion: "reduce" }, null],
    ["stored pause", {}, () => localStorage.setItem("m7-motion", "off")],
  ]) {
    const context = await browser.newContext({
      baseURL: info.project.use.baseURL,
      viewport: { width: 1440, height: 900 },
      ...options,
    });
    const page = await context.newPage();
    if (init) await page.addInitScript(init);
    await page.goto("/");
    await page.waitForLoadState("load");
    await page.waitForTimeout(2500);
    expect(await pulseRuns(page), label).toEqual([]);
    const shown = await page
      .locator(".c-rp-p")
      .evaluateAll(
        (els) =>
          els.filter((el) => getComputedStyle(el).display !== "none").length,
      );
    expect(shown, label).toBe(0);
    await context.close();
  }
});

// AGENTS.md, public site: a link sits on words ("See …" / "Veja …"), never
// on a URL path or an address (from an iPhone).
test("no link on the landing pages shows a path as its text", async ({
  page,
}) => {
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

// The FAQ's m7 button is accent text on an accent tint: it holds 4.5:1 at
// rest and under the pointer, in both themes. Primary text there measured
// 4.47:1 at rest and 3.84:1 on hover in the light theme; the audit only
// sees the resting state, so the hover is checked here.
for (const theme of ["light", "dark"])
  test(`the FAQ's m7 button keeps its contrast on hover, ${theme} theme`, async ({
    page,
  }) => {
    await page.addInitScript(
      (value) => window.localStorage.setItem("starlight-theme", value),
      theme,
    );
    await page.goto("/");
    const button = page.locator("button.c-faq-m7b");
    await button.scrollIntoViewIfNeeded();
    for (const state of ["rest", "hover"]) {
      if (state === "hover") {
        await button.hover();
        expect(await button.evaluate((b) => b.matches(":hover"))).toBe(true);
      }
      // The probe itself, without auditLayout's style refresh, which drops
      // the hover state until the pointer moves again.
      const { contrast } = await page.evaluate(probeLayout, { deep: true });
      expect(
        contrast.filter((f) => f.startsWith("button.c-faq-m7b")),
        `${theme} ${state}`,
      ).toEqual([]);
    }
  });
