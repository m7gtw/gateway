import { test, expect, auditNow } from "../browser/audited.mjs";

// The landing on phones (as seen on an iPhone 14 Pro):
// the page must never pan sideways, every section keeps its side gutters,
// it stays about nine screens long, blocks appear as they scroll in (and all
// at once under reduced motion), the steps fold, and the big m7 rests off
// screen. playwright.docs.config.mjs runs this file in WebKit on iPhone
// profiles and in Chromium on an emulated phone, where a real touch drag can
// be sent. Neither engine reproduces iOS Safari's own pan of a page whose
// content sticks out, or its zoom into a small field: those are guarded by
// what causes them (nothing past the right edge outside the background layer
// and scroll containers, a layout viewport that is the screen, fields of at
// least 16 px). WebKit in Playwright has no touch drag; there the drag is the
// scroll it would cause.

// Runs in the page: what sticks out past the right edge, and the narrowest
// side gutter of the page's text and cards. Only the decorative background
// layer and scroll containers (a table, a code block) may hold content wider
// than the screen; the page's own clip does not count, so an element that
// relies on it (the big m7 once sat 4 px out) is caught.
function geometry() {
  const vw = document.documentElement.clientWidth;
  const clips = (el) => {
    const s = getComputedStyle(el);
    return el.classList.contains("c-aur") || /auto|scroll/.test(s.overflowX);
  };
  const out = [];
  for (const el of document.querySelectorAll("body *")) {
    const r = el.getBoundingClientRect();
    if (!r.width || !r.height) continue;
    let right = r.right;
    let fixed = false;
    for (let p = el; p && p !== document.body; p = p.parentElement) {
      if (getComputedStyle(p).position === "fixed") fixed = true;
      if (p !== el && clips(p))
        right = Math.min(right, p.getBoundingClientRect().right);
    }
    if (!fixed && right > vw + 0.5)
      out.push(
        `${el.tagName.toLowerCase()}.${String(
          el.className?.baseVal ?? el.className,
        )
          .trim()
          .replace(/\s+/g, ".")} +${Math.round(right - vw)}px`,
      );
  }
  let gutter = Infinity;
  let where = "";
  for (const el of document.querySelectorAll(
    "main h1, main h2, main h3, main p, main .c-js, main .c-pan, main .c-frame, main .c-stat, footer a",
  )) {
    if (el.closest("[hidden], .c-scroll, .c-code")) continue;
    const r = el.getBoundingClientRect();
    if (!r.width) continue;
    const side = Math.min(r.left, vw - r.right);
    if (side < gutter) {
      gutter = side;
      where = `${el.tagName.toLowerCase()}.${el.className}`;
    }
  }
  const fields = [
    ...document.querySelectorAll(
      "input:not([type=checkbox]):not([tabindex='-1']), textarea",
    ),
  ]
    .filter((e) => !e.closest("[aria-hidden='true']"))
    .map((e) => parseFloat(getComputedStyle(e).fontSize));
  return {
    vw,
    innerWidth,
    visual: window.visualViewport ? Math.round(visualViewport.width) : vw,
    scrollWidth: document.documentElement.scrollWidth,
    height: document.documentElement.scrollHeight,
    out,
    gutter: Math.round(gutter),
    where,
    smallestField: Math.min(...fields),
  };
}

// A phone for the Chromium run, where the WebKit device profiles do not apply.
const phone = {
  viewport: { width: 393, height: 852 },
  isMobile: true,
  hasTouch: true,
  deviceScaleFactor: 3,
};

async function open(page, path, theme) {
  await page.addInitScript(
    (value) => localStorage.setItem("starlight-theme", value),
    theme,
  );
  const response = await page.goto(path);
  expect(response.status(), path).toBe(200);
  await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
}

/** A sideways drag: a real touch in Chromium, the scroll it would cause in WebKit. */
async function dragSideways(page, browserName) {
  await page.evaluate(() => window.scrollTo(0, 2000));
  if (browserName === "chromium") {
    const cdp = await page.context().newCDPSession(page);
    const send = (type, touchPoints) =>
      cdp.send("Input.dispatchTouchEvent", { type, touchPoints });
    await send("touchStart", [{ x: 330, y: 420 }]);
    for (let x = 310; x >= 40; x -= 30)
      await send("touchMove", [{ x, y: 424 }]);
    await send("touchEnd", []);
    for (let x = 60; x <= 340; x += 30) {
      if (x === 60) await send("touchStart", [{ x, y: 500 }]);
      else await send("touchMove", [{ x, y: 498 }]);
    }
    await send("touchEnd", []);
  }
  await page.evaluate(() => window.scrollBy(300, 0));
  await page.waitForTimeout(300);
  return page.evaluate(() => ({
    x: window.scrollX,
    offset: window.visualViewport ? visualViewport.offsetLeft : 0,
  }));
}

for (const theme of ["light", "dark"])
  test(`no sideways pan, side gutters kept, about nine screens, ${theme} theme`, async ({
    browser,
    browserName,
    page,
    viewport,
  }, info) => {
    let p = page;
    if (browserName === "chromium") {
      const context = await browser.newContext({
        ...phone,
        baseURL: info.project.use.baseURL,
      });
      p = await context.newPage();
    }
    for (const path of ["/"]) {
      await open(p, path, theme);
      const g = await p.evaluate(geometry);
      info.annotations.push({
        type: "height",
        description: `${path} ${theme} ${g.vw}px wide: ${g.height}px, ${(g.height / 844).toFixed(1)} screens of 844px`,
      });
      expect(g.out, `${path}: nothing past the right edge`).toEqual([]);
      expect(g.scrollWidth, path).toBe(g.vw);
      expect(g.innerWidth, `${path}: the layout viewport is the screen`).toBe(
        g.vw,
      );
      expect(g.visual, path).toBe(g.vw);
      expect(
        g.gutter,
        `${path}: side gutter at ${g.where}`,
      ).toBeGreaterThanOrEqual(12);
      // iOS zooms into a field under 16 px on focus, and the zoomed page pans.
      expect(g.smallestField, path).toBeGreaterThanOrEqual(16);
      // About nine screens of an iPhone 14 (844 px); it was 16 before.
      expect(g.height, path).toBeLessThanOrEqual(9.6 * 844);
      expect(await dragSideways(p, browserName), path).toEqual({
        x: 0,
        offset: 0,
      });
    }
    if (p !== page) {
      await auditNow(p);
      await p.context().close();
    }
  });

test("blocks appear as they scroll in, and all at once under reduced motion", async ({
  browser,
  browserName,
  page,
}, info) => {
  let p = page;
  const make = async (options) => {
    if (browserName !== "chromium") {
      const {
        viewport,
        userAgent,
        deviceScaleFactor,
        isMobile,
        hasTouch,
        baseURL,
      } = info.project.use;
      return browser.newContext({
        viewport,
        userAgent,
        deviceScaleFactor,
        isMobile,
        hasTouch,
        baseURL,
        ...options,
      });
    }
    return browser.newContext({
      ...phone,
      baseURL: info.project.use.baseURL,
      ...options,
    });
  };
  const moving = await make({});
  p = await moving.newPage();
  await p.goto("/");
  await expect(p.locator("html")).toHaveClass(/c-rv-on/);
  const card = p.locator("#docs .c-dc").first();
  expect(await card.evaluate((el) => getComputedStyle(el).opacity)).toBe("0");
  await card.scrollIntoViewIfNeeded();
  await expect
    .poll(() => card.evaluate((el) => getComputedStyle(el).opacity))
    .toBe("1");
  // Every block the CSS may hide is shown once the visitor has scrolled past it.
  for (let y = 0; y < 12000; y += 400) {
    await p.evaluate((v) => window.scrollTo(0, v), y);
    await p.waitForTimeout(60);
  }
  await expect
    .poll(() =>
      p.evaluate(
        () =>
          [
            ...document.querySelectorAll(".c-stat,.c-js,.c-step,.c-dc,.c-ed"),
          ].filter(
            (el) =>
              el.getClientRects().length &&
              getComputedStyle(el).opacity !== "1",
          ).length,
      ),
    )
    .toBe(0);
  await moving.close();

  const still = await make({ reducedMotion: "reduce" });
  p = await still.newPage();
  await p.goto("/");
  await expect(p.locator("html")).not.toHaveClass(/c-rv/);
  const opacities = await p.evaluate(() =>
    [...document.querySelectorAll(".c-stat,.c-js,.c-step,.c-dc,.c-ed")].map(
      (el) => getComputedStyle(el).opacity,
    ),
  );
  expect(new Set(opacities)).toEqual(new Set(["1"]));
  await auditNow(p);
  await still.close();

  // Motion paused by the visitor, stored from an earlier visit: no hiding.
  const paused = await make({});
  await paused.addInitScript(() => localStorage.setItem("m7-motion", "off"));
  p = await paused.newPage();
  await p.goto("/");
  await expect(p.locator("html")).not.toHaveClass(/c-rv/);
  expect(
    await p
      .locator("#docs .c-dc")
      .first()
      .evaluate((el) => getComputedStyle(el).opacity),
  ).toBe("1");
  await paused.close();

  // Motion paused from the footer, where the control lives since the owner
  // moved it out of the header (2026-11-30): the reveal is switched off, so
  // whatever was still hidden shows at once, and the choice is stored. A
  // pointer click would first scroll to the footer, and that scroll alone
  // reveals every block with its 200 ms fade (the footer closes the reveal
  // list), so the click is dispatched with the page still at the top, where
  // the docs cards are still hidden: what is checked is the pause itself.
  const toggled = await make({});
  p = await toggled.newPage();
  await p.goto("/");
  await expect(p.locator("html")).toHaveClass(/c-rv-on/);
  const hidden = p.locator("#docs .c-dc").first();
  expect(await hidden.evaluate((el) => getComputedStyle(el).opacity)).toBe("0");
  const pause = p.locator(".c-foot [data-m7-motion]");
  await expect(pause).toHaveAttribute("aria-pressed", "false");
  await pause.dispatchEvent("click");
  await expect(pause).toHaveAttribute("aria-pressed", "true");
  await expect(p.locator("html")).not.toHaveClass(/c-rv/);
  expect(await p.evaluate(() => localStorage.getItem("m7-motion"))).toBe("off");
  expect(
    await p
      .locator("#docs .c-dc")
      .first()
      .evaluate((el) => getComputedStyle(el).opacity),
  ).toBe("1");
  await toggled.close();
});

test("the steps fold on a phone and open on a tap; the big m7 rests off screen", async ({
  browser,
  browserName,
  page,
}, info) => {
  let p = page;
  let context;
  if (browserName === "chromium") {
    context = await browser.newContext({
      ...phone,
      baseURL: info.project.use.baseURL,
    });
    p = await context.newPage();
  }
  await p.goto("/");
  // The journey shows only its step titles on a phone, with nothing to open
  // and no chevron; one button leads to every feature.
  const step = p.locator("#features .c-js").nth(2);
  await expect(step.locator(".bd")).toBeHidden();
  await expect(step.getByRole("button")).toHaveCount(0);
  expect(
    await step
      .locator(".hd")
      .evaluate((el) => getComputedStyle(el, "::after").content),
  ).toBe("none");
  await step.locator(".hd").scrollIntoViewIfNeeded();
  await step.locator(".hd").tap();
  await expect(step.locator(".bd")).toBeHidden();
  await expect(p.locator('#features a[href="/docs/features/"]')).toBeVisible();
  // The quickstart keeps its first step open.
  await expect(
    p.locator("#quickstart .c-step").first().locator(".c-frame"),
  ).toBeVisible();
  await expect(
    p.locator("#quickstart .c-step").nth(1).locator(".c-frame"),
  ).toBeHidden();
  // The FAQ opens closed on a phone.
  await expect(p.locator(".c-faq details[open]")).toHaveCount(0);

  // On a touch screen the big m7 is the composited mark, not the engine
  // (which rewrites an SVG outline every frame); it moves while on screen
  // and stops once scrolled away.
  await p.evaluate(() => window.scrollTo(0, 0));
  const play = (sel) =>
    p.locator(sel).evaluate((el) => el.style.getPropertyValue("--m7-play"));
  await expect(p.locator(".c-m7t")).toBeVisible();
  await expect.poll(() => play(".c-botbig")).toBe("running");
  await p.waitForTimeout(2500);
  await expect(p.locator('[data-m7-live="hero"] [data-m7-body]')).toHaveCount(
    0,
  );
  await p.evaluate(() =>
    window.scrollTo(0, document.documentElement.scrollHeight),
  );
  await expect.poll(() => play(".c-botbig")).toBe("paused");
  // The static marks float only on screen: the footer's runs at the
  // bottom, the header's always (it is sticky).
  await expect.poll(() => play(".c-foot-brand svg")).toBe("running");
  await p.evaluate(() => window.scrollTo(0, 0));
  await expect.poll(() => play(".c-foot-brand svg")).toBe("paused");
  await expect.poll(() => play(".c-brand svg")).toBe("running");
  if (context) {
    await auditNow(p);
    await context.close();
  }
});

// On the iPhone profiles too: a route of the diagram once wrapped at the
// narrower phone card and moved the idle page by 2 px.
test("an idle page keeps its height on a phone", async ({
  browser,
  browserName,
  page,
}, info) => {
  let p = page;
  let context;
  if (browserName === "chromium") {
    context = await browser.newContext({
      ...phone,
      baseURL: info.project.use.baseURL,
    });
    p = await context.newPage();
  }
  await p.goto("/");
  const heights = new Set();
  for (let i = 0; i < 14; i++) {
    heights.add(await p.evaluate(() => document.documentElement.scrollHeight));
    await p.waitForTimeout(500);
  }
  expect([...heights]).toHaveLength(1);
  if (context) {
    await auditNow(p);
    await context.close();
  }
});

// Touch screens (on an iPhone 14 Pro the big m7 blinked choppy
// and slow, scrolling was not fluid, blocks took a while to appear). The
// emulators lack iOS's GPU cost, so the guard is what made it jank there:
// anything painted every frame. At rest only composited motion may run
// (transform and opacity of whole boxes), and on Chromium a CDP trace of
// two idle seconds counts the paints.
const COMPOSITED = new Set([
  "transform",
  "opacity",
  "translate",
  "rotate",
  "scale",
]);
function runningMotion() {
  return document
    .getAnimations()
    .filter((a) => a.playState === "running")
    .map((a) => {
      const props = new Set();
      for (const f of a.effect?.getKeyframes?.() || [])
        for (const k of Object.keys(f))
          if (!["offset", "easing", "composite", "computedOffset"].includes(k))
            props.add(k.replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`));
      if (a.transitionProperty) props.add(a.transitionProperty);
      const t = a.effect?.target;
      return {
        what: `${a.animationName || a.transitionProperty || "script"} on ${t?.tagName?.toLowerCase()}.${String(t?.className?.baseVal ?? t?.className).trim()}${a.effect?.pseudoElement || ""}`,
        props: [...props],
      };
    });
}

async function touchPage(browser, browserName, info, options = {}) {
  if (browserName === "chromium")
    return browser.newContext({
      ...phone,
      baseURL: info.project.use.baseURL,
      ...options,
    });
  const {
    viewport,
    userAgent,
    deviceScaleFactor,
    isMobile,
    hasTouch,
    baseURL,
  } = info.project.use;
  return browser.newContext({
    viewport,
    userAgent,
    deviceScaleFactor,
    isMobile,
    hasTouch,
    baseURL,
    ...options,
  });
}

test("on a touch screen nothing repaints at rest; the big m7 moves by transform only", async ({
  browser,
  browserName,
}, info) => {
  const context = await touchPage(browser, browserName, info);
  const p = await context.newPage();
  await p.goto("/");
  expect(
    await p.evaluate(
      () => matchMedia("(hover: none) and (pointer: coarse)").matches,
    ),
  ).toBe(true);
  // Past the load event and the idle callback that once mounted the engine.
  await p.waitForTimeout(2500);
  const motion = await p.evaluate(runningMotion);
  const painting = motion.filter((m) =>
    m.props.some((x) => !COMPOSITED.has(x)),
  );
  expect(painting, "only transform and opacity animate").toEqual([]);
  // The big m7 floats, glances and blinks, all of it transforms of its layers.
  const hero = motion.filter((m) => /c-m7t/.test(m.what));
  expect(hero.map((m) => m.what.split(" ")[0]).sort()).toEqual([
    "c-tbl",
    "c-tfl",
    "c-tgl",
  ]);
  for (const m of hero) expect(m.props).toEqual(["transform"]);
  expect(
    await p.locator('[data-m7-live="hero"] [data-m7-body]').count(),
    "no engine redrawing an SVG outline",
  ).toBe(0);
  // The request path's pulses are boxes the compositor moves: running, and
  // animating transform and opacity only (checked above with the rest).
  const pulses = motion.filter((m) => /c-rp-p/.test(m.what));
  expect(pulses.length, "the phone's stack runs its five pulses").toBe(5);
  for (const m of pulses)
    expect(m.props.sort()).toEqual(["opacity", "transform"]);

  if (browserName === "chromium") {
    const cdp = await context.newCDPSession(p);
    const trace = async () => {
      const events = [];
      const collect = (e) => events.push(...e.value);
      cdp.on("Tracing.dataCollected", collect);
      await cdp.send("Tracing.start", {
        traceConfig: { includedCategories: ["devtools.timeline"] },
        transferMode: "ReportEvents",
      });
      await p.waitForTimeout(2000);
      const done = new Promise((r) => cdp.once("Tracing.tracingComplete", r));
      await cdp.send("Tracing.end");
      await done;
      cdp.off("Tracing.dataCollected", collect);
      const named = (name) =>
        events
          .filter((e) => e.name === name && e.ph !== "E")
          .map((e) => e.args?.data?.nodeName || "?");
      return { paints: named("Paint"), styles: named("UpdateLayoutTree") };
    };
    // Past the hero, where the request path's pulses pause: not one paint.
    await p.locator(".c-kframe").scrollIntoViewIfNeeded();
    await p.waitForTimeout(600);
    expect((await trace()).paints, "paints at rest past the hero").toEqual([]);
    // At the top the request path's pulses run on the compositor; anything
    // drawn or animated on the main thread every frame would be about 120
    // here.
    await p.evaluate(() => window.scrollTo(0, 0));
    await p.waitForTimeout(600);
    const top = await trace();
    expect(top.paints.length, "paints at rest at the top").toBeLessThanOrEqual(
      4,
    );
    expect(
      top.styles.length,
      "restyles at rest at the top",
    ).toBeLessThanOrEqual(10);
  }
  await context.close();
});

test("blocks are shown before they reach the middle of the screen", async ({
  browser,
  browserName,
}, info) => {
  const context = await touchPage(browser, browserName, info);
  const p = await context.newPage();
  // The page reveals blocks only when its script runs within 2.4 s of the
  // navigation; later, it shows every block at once (site.ts), which is
  // right on a slow phone but is not what this test checks. A cold headless
  // WebKit on a busy runner took longer than that on the first load of a
  // shard (daily run, 2026-12-12 to 12-14), so the page is loaded again,
  // warm, at most twice more, until the reveal takes over.
  for (let load = 0; load < 3; load++) {
    await p.goto("/");
    await p.waitForLoadState("load");
    const on = await p.evaluate(() =>
      document.documentElement.classList.contains("c-rv-on"),
    );
    if (on) break;
  }
  await expect(p.locator("html")).toHaveClass(/c-rv-on/);
  for (const sel of [
    "#docs .c-dc",
    "#editions .c-ed",
    "#quickstart .c-step",
    "#features .c-js",
  ]) {
    const el = p.locator(sel).first();
    // Its top three quarters down the screen: still in the lower half.
    await el.evaluate((node) => {
      const top = node.getBoundingClientRect().top + window.scrollY;
      window.scrollTo(0, top - window.innerHeight * 0.75);
    });
    // Counted in rendered frames, not in milliseconds: the observer reports
    // in the frame after the scroll and the fade lasts 200 ms after a
    // stagger of at most 35 ms, a few frames on any machine. Headless WebKit
    // on a busy runner draws this page in software, and its first frames
    // after a cold start took 0.6 to 2.1 s each, then about 200 ms (two CPUs,
    // 2026-12-12): a wall-clock bound measured the machine, not the page,
    // and failed the first test of a shard whenever it ran on a fresh
    // browser. The block stays where it was scrolled, in the lower half, so
    // being shown within these frames is being shown before the middle.
    // Headless WebKit can also stop a transition just short of its end
    // (0.9988 and 0.9796 seen), so "shown" is 0.95 or more.
    const opacity = await el.evaluate(async (node) => {
      const frame = () => new Promise((done) => requestAnimationFrame(done));
      let value = 0;
      for (let frames = 0; frames < 40; frames++) {
        value = Number(getComputedStyle(node).opacity);
        if (value >= 0.95) break;
        await frame();
      }
      return value;
    });
    expect(opacity, sel).toBeGreaterThanOrEqual(0.95);
  }
  await context.close();
});
