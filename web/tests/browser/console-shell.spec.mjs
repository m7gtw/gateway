import { test, expect } from "./audited.mjs";
import { fixtures, navigateRail } from "./fixtures.mjs";
import { busy } from "./layout-audit-fixtures.mjs";
import { eachTab, everything, routeFixtures } from "./layout-probe.mjs";

// The console's desktop frame. From 851 px up the console is an app shell
// the size of the window: the document never scrolls, the rail and the
// content column are both as tall as the window, the top bar stays at the top
// of the content column and only the page's scroll area under the bar
// scrolls. Before, the document scrolled beside a rail that was sticky and
// one window tall: the page as a whole (Artifacts / Settings, 1728 px) ran
// some 700 px past it. Then the whole column scrolled under a sticky glass
// bar, and a scrolled page's text showed through the bar and in the gap
// above it. Below 851 px nothing changed: the rail is a drawer and the
// document scrolls.

// A step that cannot be taken fails at once, not at the end of the walk.
test.use({ actionTimeout: 10_000 });

const theme = (page, choice) =>
  page.addInitScript(
    (value) => window.localStorage.setItem("starlight-theme", value),
    choice,
  );

// Runs in the page: what is wrong with the frame, as a list. A page longer
// than its scroll area is also measured scrolled to its end, where a long
// page used to leave the rail behind and to run under the top bar.
async function frame() {
  const out = [];
  const near = (a, b) => Math.abs(a - b) <= 1;
  const root = document.scrollingElement;
  const rail = document.querySelector(".app-shell > .sidebar");
  const column = document.querySelector(".app-shell > .main");
  const bar = column.querySelector(".topbar");
  const content = column.querySelector(".content");
  // What scrolls the page: the nearest box around it that scrolls, whichever
  // that is, so the walk measures the frame and not one structure of it.
  let scroller = content.parentElement;
  while (
    scroller !== column.parentElement &&
    !["auto", "scroll"].includes(getComputedStyle(scroller).overflowY)
  )
    scroller = scroller.parentElement;
  // A box of the page drawn behind the top bar or in the gap above it: its
  // part left after every box around it that clips, against the band from
  // the top of the window to the bottom of the bar, across the column. A
  // layer fixed to the window (a drawer, a menu) may cover the bar.
  const underBar = () => {
    const band = column.getBoundingClientRect();
    const limit = bar.getBoundingClientRect().bottom;
    const found = [];
    for (const el of content.querySelectorAll("*")) {
      if (!el.getClientRects().length) continue;
      if (getComputedStyle(el).visibility !== "visible") continue;
      const r = el.getBoundingClientRect();
      let { left, right, top, bottom } = r;
      let fixed = false;
      for (let a = el; a && a !== column.parentElement; a = a.parentElement) {
        const s = getComputedStyle(a);
        if (s.position === "fixed") fixed = true;
        if (
          a === el ||
          (s.overflowX === "visible" && s.overflowY === "visible")
        )
          continue;
        const c = a.getBoundingClientRect();
        left = Math.max(left, c.left + a.clientLeft);
        top = Math.max(top, c.top + a.clientTop);
        right = Math.min(right, c.left + a.clientLeft + a.clientWidth);
        bottom = Math.min(bottom, c.top + a.clientTop + a.clientHeight);
      }
      if (fixed || right - left < 1 || bottom - top < 1) continue;
      if (top < limit - 0.5 && right > band.left && left < band.right)
        found.push(
          `${el.tagName.toLowerCase()}.${(el.getAttribute("class") || "").split(" ")[0]} “${(el.textContent || "").trim().slice(0, 30)}” at ${Math.round(top)}`,
        );
    }
    return found;
  };
  const measure = (where) => {
    if (root.scrollHeight !== window.innerHeight)
      out.push(
        `${where}: the document is ${root.scrollHeight}px tall in a ${window.innerHeight}px window`,
      );
    if (window.scrollY !== 0)
      out.push(`${where}: the document scrolled to ${window.scrollY}`);
    // The rail's card and the gap around it are the frame's height, and so
    // is the content column.
    const style = getComputedStyle(rail);
    const card = rail.getBoundingClientRect();
    const railHeight =
      card.height +
      parseFloat(style.marginTop) +
      parseFloat(style.marginBottom);
    const columnBox = column.getBoundingClientRect();
    if (!near(railHeight, columnBox.height))
      out.push(
        `${where}: the rail is ${railHeight}px tall, the content column ${columnBox.height}px`,
      );
    if (!near(columnBox.height, window.innerHeight))
      out.push(
        `${where}: the content column is ${columnBox.height}px tall in a ${window.innerHeight}px window`,
      );
    if (
      !near(card.top, parseFloat(style.marginTop)) ||
      !near(card.bottom, window.innerHeight - parseFloat(style.marginBottom))
    )
      out.push(
        `${where}: the rail spans ${card.top} to ${card.bottom} of a ${window.innerHeight}px window`,
      );
    // The top bar stays at the top of the content column.
    const barTop = bar.getBoundingClientRect().top;
    if (barTop < 0 || barTop > 32)
      out.push(`${where}: the top bar is at ${barTop}`);
  };
  measure("at the top");
  const long =
    scroller !== column.parentElement &&
    scroller.scrollHeight - scroller.clientHeight > 1;
  if (long) {
    scroller.scrollTop = scroller.scrollHeight;
    await new Promise((r) =>
      requestAnimationFrame(() => requestAnimationFrame(r)),
    );
    if (scroller.scrollTop <= 0)
      out.push("the page holds more than it shows and does not scroll");
    measure("at the end");
    // At most three, so one page does not drown the report.
    for (const found of underBar().slice(0, 3))
      out.push(`scrolled, under the top bar: ${found}`);
    scroller.scrollTop = 0;
  }
  // A page taller than the window shows its end only by scrolling: one that
  // neither the document nor the column scrolls to is cut off.
  const end = content.getBoundingClientRect().bottom;
  if (!long && end > window.innerHeight + 1)
    out.push(`the content ends at ${end} and nothing scrolls to it`);
  return { out, long };
}

for (const choice of ["dark", "light"])
  test(`on desktop every rail page and tab keeps the frame in the window, ${choice}`, async ({
    page,
  }) => {
    test.setTimeout(600_000);
    await page.setViewportSize({ width: 1440, height: 1000 });
    await theme(page, choice);
    await routeFixtures(page, fixtures, { config: everything(fixtures) });
    await page.goto("/ui/");
    await expect(page.locator(".content h1").first()).toBeVisible();
    await expect(page.locator("html")).toHaveAttribute("data-theme", choice);
    const rail = page.locator(".sidebar nav");
    const labels = await rail
      .locator(".nav-item:not([aria-haspopup])")
      .evaluateAll((items) => items.map((item) => item.textContent.trim()));
    expect(labels.length).toBeGreaterThan(25);
    const findings = {};
    let longScreens = 0;
    const check = async (name) => {
      const { out, long } = await page.evaluate(frame);
      if (long) longScreens++;
      if (out.length) findings[name] = out;
    };
    const drawn = () => page.waitForLoadState("networkidle");
    for (const label of labels) {
      await navigateRail(page, label);
      await drawn();
      await check(label);
      await eachTab(page, (trail) => check(`${label} / ${trail}`), drawn);
    }
    await rail.getByRole("button", { name: "And more…", exact: true }).click();
    const hidden = page.getByRole("dialog", { name: "And more…" });
    await expect(hidden).toBeVisible();
    await check("And more…");
    await page.keyboard.press("Escape");
    await expect(hidden).toBeHidden();
    expect(findings).toEqual({});
    // The walk met pages longer than the window, so "scrolls inside the
    // column" was measured and not merely allowed.
    expect(longScreens).toBeGreaterThan(5);
    await page.unrouteAll({ behavior: "ignoreErrors" });
  });

test("on desktop a long page scrolls inside the content column, from the keyboard too", async ({
  page,
}) => {
  // Leave room for two complete steps in the denser key list.
  await page.setViewportSize({ width: 1440, height: 820 });
  await page.emulateMedia({ reducedMotion: "reduce" });
  const data = busy();
  await routeFixtures(page, data);
  await page.goto("/ui/#/keys");
  const rows = page.locator(".identity-list .identity-row");
  await expect(rows).toHaveCount(data.keys.length);
  const column = page.locator(".main > .page-scroll");
  const top = () => column.evaluate((el) => el.scrollTop);
  const end = () => column.evaluate((el) => el.scrollHeight - el.clientHeight);
  expect(await end()).toBeGreaterThan(1000);
  expect((await page.evaluate(frame)).out).toEqual([]);

  // Nothing is focused after a load: the keys a reader scrolls a page with
  // move the column, and nothing else. Each lands at once: no animation was
  // added, with or without reduced motion.
  expect(await page.evaluate(() => document.activeElement.tagName)).toBe(
    "BODY",
  );
  await page.keyboard.press("PageDown");
  const paged = await top();
  expect(paged).toBeGreaterThan(500);
  expect(await end()).toBeGreaterThanOrEqual(paged * 2);
  await page.keyboard.press("Space");
  expect(await top()).toBeGreaterThan(paged);
  await page.keyboard.press("Shift+Space");
  expect(await top()).toBe(paged);
  await page.keyboard.press("PageUp");
  expect(await top()).toBe(0);
  await page.keyboard.press("ArrowDown");
  expect(await top()).toBeGreaterThan(0);
  await page.keyboard.press("End");
  expect(await top()).toBe(await end());
  await page.keyboard.press("Home");
  expect(await top()).toBe(0);
  expect(await page.evaluate(() => window.scrollY)).toBe(0);

  // Focus inside the column scrolls it by the browser's own rules, and a
  // focused control is brought into view.
  const last = rows.last().getByRole("button", { name: /^Manage / });
  await last.focus();
  await expect(last).toBeInViewport();
  expect(await top()).toBeGreaterThan(0);
  await page.keyboard.press("Home");
  await expect.poll(top).toBe(0);
  await page.keyboard.press("PageDown");
  await expect.poll(top).toBeGreaterThan(500);
  // The browser animates its own key scroll: it has to end before the
  // next steps, or its last frames land after them.
  await expect
    .poll(() =>
      column.evaluate(
        (el) =>
          new Promise((r) => {
            const at = el.scrollTop;
            setTimeout(() => r(el.scrollTop === at), 200);
          }),
      ),
    )
    .toBe(true);

  // From a control of the rail outside its menu, the page keys still move
  // the page. Inside the menu, which is taller than the rail here and
  // scrolls, they are the menu's.
  await page
    .locator(".sidebar")
    .getByRole("button", { name: "Sign out" })
    .focus();
  await page.keyboard.press("End");
  expect(await top()).toBe(await end());
  await page.keyboard.press("Home");
  expect(await top()).toBe(0);
  const menu = page.locator(".sidebar nav");
  await menu.getByRole("button", { name: "Virtual keys", exact: true }).focus();
  await page.keyboard.press("End");
  // Once the menu has reached its end, a second End is not chained on to
  // the page.
  await expect
    .poll(() =>
      menu.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop),
    )
    .toBeLessThan(1);
  await page.keyboard.press("End");
  await page.waitForTimeout(300);
  expect(await top()).toBe(0);
  await menu.evaluate((el) => (el.scrollTop = 0));

  // A text field keeps Home, End and Space for its text.
  await page.keyboard.press("End");
  const search = page.locator(".content input").first();
  await search.focus();
  const before = await top();
  await search.pressSequentially("a b");
  await page.keyboard.press("Home");
  expect(await top()).toBe(before);
  await expect(search).toHaveValue("a b");
  await search.fill("");

  // A layer over the page keeps the keys: the page behind does not move.
  await column.evaluate((el) => (el.scrollTop = 0));
  await page.goto("/ui/#/logs");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Request logs",
  );
  await page.locator("tbody tr").first().click();
  await expect(page.locator(".drawer")).toBeVisible();
  await page.evaluate(() => document.activeElement?.blur());
  const behind = await top();
  await page.keyboard.press("End");
  await page.keyboard.press("PageDown");
  // Long enough for a browser's animated key scroll to show.
  await page.waitForTimeout(400);
  expect(await top()).toBe(behind);
  await page.keyboard.press("Escape");
  await expect(page.locator(".drawer")).toBeHidden();

  // Another page of the rail starts at its top.
  await column.evaluate((el) => (el.scrollTop = el.scrollHeight));
  expect(await top()).toBeGreaterThan(0);
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await expect(rows).toHaveCount(data.keys.length);
  expect(await top()).toBe(0);
});

test("on desktop a rail taller than the window scrolls inside its card", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 600 });
  await routeFixtures(page, fixtures, { config: everything(fixtures) });
  await page.goto("/ui/");
  await expect(page.locator(".content h1").first()).toBeVisible();
  expect((await page.evaluate(frame)).out).toEqual([]);
  const nav = page.locator(".sidebar nav");
  expect(
    await nav.evaluate((el) => el.scrollHeight - el.clientHeight),
  ).toBeGreaterThan(40);
  // The edge above the rail's footer fades instead of cutting a label.
  expect(await nav.evaluate((el) => getComputedStyle(el).maskImage)).toContain(
    "linear-gradient",
  );
  const lastEntry = nav.locator(".nav-item").last();
  await lastEntry.focus();
  await expect(lastEntry).toBeInViewport();
  expect(await nav.evaluate((el) => el.scrollTop)).toBeGreaterThan(0);
  expect(await page.evaluate(() => window.scrollY)).toBe(0);
});

for (const choice of ["dark", "light"])
  test(`on a phone the document scrolls and the rail is a drawer, ${choice}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await theme(page, choice);
    const data = busy();
    await routeFixtures(page, data);
    await page.goto("/ui/#/keys");
    await expect(page.locator(".identity-list .identity-row")).toHaveCount(
      data.keys.length,
    );
    const found = await page.evaluate(async () => {
      const root = document.scrollingElement;
      const column = document.querySelector(".main > .page-scroll");
      window.scrollTo({ top: root.scrollHeight, behavior: "instant" });
      await new Promise((r) =>
        requestAnimationFrame(() => requestAnimationFrame(r)),
      );
      const out = {
        documentTaller: root.scrollHeight > window.innerHeight + 1000,
        documentScrolled: window.scrollY > 1000,
        columnOverflow: getComputedStyle(column).overflowY,
        columnScrolled: column.scrollTop,
        columnWhole: column.scrollHeight === column.clientHeight,
        rail: getComputedStyle(document.querySelector(".sidebar")).position,
        barTop: document.querySelector(".topbar").getBoundingClientRect().top,
      };
      window.scrollTo({ top: 0, behavior: "instant" });
      return out;
    });
    expect(found).toEqual({
      documentTaller: true,
      documentScrolled: true,
      columnOverflow: "visible",
      columnScrolled: 0,
      columnWhole: true,
      rail: "fixed",
      barTop: 12,
    });
    // The browser animates the page keys. Reaching the last pixel can be
    // observed before the scroll finishes, so wait for scrollend at each edge.
    await pressDocumentScrollKey(page, "End");
    await pressDocumentScrollKey(page, "Home");
    const rail = page.locator(".sidebar");
    await expect(rail).not.toBeInViewport();
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(rail).toHaveClass(/open/);
    await expect(rail).toBeInViewport();
    // The backdrop fills the window under the open drawer, so its middle is
    // the drawer's: a reader taps the strip the drawer leaves uncovered.
    await page
      .getByRole("button", { name: "Close navigation" })
      .click({ position: { x: 380, y: 422 } });
    await expect(rail).not.toHaveClass(/open/);
  });

async function pressDocumentScrollKey(page, key) {
  const scroll = await page.evaluateHandle((key) => {
    const state = { finished: false };
    function onScrollEnd() {
      const root = document.scrollingElement;
      state.finished =
        key === "Home"
          ? window.scrollY === 0
          : window.scrollY >= root.scrollHeight - window.innerHeight - 1;
      if (state.finished)
        document.removeEventListener("scrollend", onScrollEnd);
    }
    document.addEventListener("scrollend", onScrollEnd);
    return state;
  }, key);
  try {
    await page.keyboard.press(key);
    await expect
      .poll(() => scroll.evaluate((state) => state.finished), {
        message: `${key} should finish scrolling the document to its edge`,
      })
      .toBe(true);
  } finally {
    await scroll.dispose();
  }
}
