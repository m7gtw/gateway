import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { routeFixtures } from "./layout-probe.mjs";

// The console has a dark and a light theme and a switch with three
// choices: follow the system, light, or dark. The choice is stored under the
// documentation site's key, so /docs on the same origin keeps the same theme.
// A visitor who never chose gets light; dark and System are choices.

const background = (page) =>
  page.evaluate(() => getComputedStyle(document.body).backgroundColor);
const dark = "rgb(5, 10, 18)";
const light = "rgb(227, 236, 241)";
const stored = (page) =>
  page.evaluate(() => window.localStorage.getItem("starlight-theme"));

// The suite's stored state pins dark; these tests set their own, once per
// tab, so a reload keeps what the test chose. No value is a fresh visitor.
const seed = (page, value) =>
  page.addInitScript((value) => {
    if (window.sessionStorage.getItem("theme-test-seeded")) return;
    window.sessionStorage.setItem("theme-test-seeded", "1");
    if (value === undefined) window.localStorage.removeItem("starlight-theme");
    else window.localStorage.setItem("starlight-theme", value);
  }, value);

async function open(page, { stored } = {}) {
  await seed(page, stored);
  await routeFixtures(page, fixtures);
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toHaveText("Usage");
}

for (const width of [1440, 390]) {
  test(`a fresh visitor gets light, whatever the system says, at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme: "dark" });
    await open(page);
    await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
    await expect(page.locator("html")).toHaveAttribute(
      "data-theme-choice",
      "light",
    );
    expect(await background(page)).toBe(light);
    await expect(page.locator('meta[name="theme-color"]')).toHaveAttribute(
      "content",
      "#e3ecf1",
    );
    await expect(
      page.getByRole("button", { name: "Theme: Light" }),
    ).toBeVisible();
    // Opening the console is not a choice: nothing is stored.
    expect(await stored(page)).toBeNull();
    // The system changing does not move a visitor who did not pick System.
    await page.emulateMedia({ colorScheme: "light" });
    await page.emulateMedia({ colorScheme: "dark" });
    await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
    expect(await background(page)).toBe(light);
  });

  test(`dark and System still work when chosen, at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme: "dark" });
    await open(page);
    const choose = async (from, to) => {
      await page.getByRole("button", { name: `Theme: ${from}` }).click();
      await page.getByRole("menuitemradio", { name: to }).click();
    };
    await choose("Light", "Dark");
    await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
    expect(await background(page)).toBe(dark);
    expect(await stored(page)).toBe("dark");
    await page.reload();
    await expect(page.locator(".content h1")).toHaveText("Usage");
    await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
    // System follows the system, live, and survives a reload too.
    await choose("Dark", "System");
    expect(await stored(page)).toBe("auto");
    await expect(page.locator("html")).toHaveAttribute(
      "data-theme-choice",
      "system",
    );
    await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
    await page.emulateMedia({ colorScheme: "light" });
    await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
    expect(await background(page)).toBe(light);
    await page.emulateMedia({ colorScheme: "dark" });
    await page.reload();
    await expect(page.locator(".content h1")).toHaveText("Usage");
    await expect(
      page.getByRole("button", { name: "Theme: System" }),
    ).toBeVisible();
    await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
    expect(await background(page)).toBe(dark);
  });
}

test("a stored choice wins over the default; the site's old empty value is not a choice", async ({
  page,
}) => {
  await page.emulateMedia({ colorScheme: "light" });
  await open(page, { stored: "dark" });
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await expect(page.getByRole("button", { name: "Theme: Dark" })).toBeVisible();
  // Until the documentation site wrote "" on every visit, chosen or not.
  await page.emulateMedia({ colorScheme: "dark" });
  await page.evaluate(() => window.localStorage.setItem("starlight-theme", ""));
  await page.reload();
  await expect(page.locator(".content h1")).toHaveText("Usage");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await expect(
    page.getByRole("button", { name: "Theme: Light" }),
  ).toBeVisible();
});

test.describe("before any script runs", () => {
  test.use({ javaScriptEnabled: false, colorScheme: "dark" });
  test("the page itself comes up light", async ({ page }) => {
    await page.goto("/ui/");
    await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
    await expect(page.locator('meta[name="theme-color"]')).toHaveAttribute(
      "content",
      "#e3ecf1",
    );
    // Read by the browser, not by a script in the page.
    await expect(page.locator("body")).toHaveCSS("background-color", light);
  });
});

test("the switch offers three choices, stores the one taken and keeps it across a reload", async ({
  page,
}) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await open(page, { stored: "auto" });
  const toggle = page.getByRole("button", { name: "Theme: System" });
  await toggle.click();
  const menu = page.getByRole("menu", { name: "Theme" });
  await expect(menu.getByRole("menuitemradio")).toHaveText([
    "System",
    "Light",
    "Dark",
  ]);
  await expect(
    menu.getByRole("menuitemradio", { name: "System" }),
  ).toHaveAttribute("aria-checked", "true");
  await menu.getByRole("menuitemradio", { name: "Light" }).click();
  await expect(menu).toBeHidden();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  expect(await background(page)).toBe(light);
  expect(await stored(page)).toBe("light");
  // A stored choice wins over the system, and survives a reload.
  await page.reload();
  await expect(page.locator(".content h1")).toHaveText("Usage");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await page.getByRole("button", { name: "Theme: Light" }).click();
  await page.getByRole("menuitemradio", { name: "Dark" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(await background(page)).toBe(dark);
});

test("the theme menu works from the keyboard and Escape returns focus", async ({
  page,
}) => {
  await open(page, { stored: "dark" });
  const toggle = page.getByRole("button", { name: "Theme: Dark" });
  await toggle.focus();
  await page.keyboard.press("Enter");
  const menu = page.getByRole("menu", { name: "Theme" });
  // The checked choice takes focus; arrows walk the three and wrap.
  await expect(menu.getByRole("menuitemradio", { name: "Dark" })).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(
    menu.getByRole("menuitemradio", { name: "System" }),
  ).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(
    menu.getByRole("menuitemradio", { name: "Light" }),
  ).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(menu).toBeHidden();
  await expect(toggle).toBeFocused();
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  // Nothing was chosen.
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  // A click outside closes it too.
  await toggle.click();
  await expect(menu).toBeVisible();
  await page.locator(".content h1").click();
  await expect(menu).toBeHidden();
});

test("the login offers the same switch before any session", async ({
  page,
}) => {
  // A fresh visitor on a dark system: the sign-in screen comes up light.
  await page.emulateMedia({ colorScheme: "dark" });
  await seed(page);
  await routeFixtures(page, fixtures, { login: true });
  await page.goto("/ui/");
  await expect(page.locator(".login-card h1")).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  expect(await background(page)).toBe(light);
  await page.getByRole("button", { name: "Theme: Light" }).click();
  await page.getByRole("menuitemradio", { name: "Dark" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(await background(page)).toBe(dark);
  await page.getByRole("button", { name: "Theme: Dark" }).click();
  await page.getByRole("menuitemradio", { name: "Light" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  expect(await background(page)).toBe(light);
});

test("the rail stays dark glass in the light theme and the three families are embedded", async ({
  page,
}) => {
  await open(page, { stored: "light" });
  const rail = await page.locator(".sidebar").evaluate((el) => {
    const s = getComputedStyle(el);
    const item = getComputedStyle(el.querySelector(".nav-item:not(.active)"));
    return { bg: s.backgroundColor, item: item.color };
  });
  expect(rail.bg).toBe("rgba(5, 13, 20, 0.88)");
  expect(rail.item).toBe("rgb(167, 182, 193)");
  // A field in the light theme: the opaque surface under the 3:1 border.
  const show = page.getByRole("button", { name: "Show filters", exact: true });
  if (await show.count()) await show.click();
  const field = await page
    .getByLabel("Principal", { exact: true })
    .evaluate((el) => {
      const s = getComputedStyle(el);
      return { bg: s.backgroundColor, border: s.borderTopColor, text: s.color };
    });
  expect(field).toEqual({
    bg: "rgb(255, 255, 255)",
    border: "rgb(108, 131, 141)",
    text: "rgb(8, 23, 30)",
  });
  const fonts = await page.evaluate(async () => {
    await document.fonts.load('12px "JetBrains Mono Variable"');
    await document.fonts.ready;
    return [...document.fonts]
      .filter((face) => face.status === "loaded")
      .map((face) => face.family.replaceAll('"', ""));
  });
  expect(fonts).toEqual(
    expect.arrayContaining([
      "Manrope Variable",
      "Space Grotesk Variable",
      "JetBrains Mono Variable",
    ]),
  );
  // Nothing external: every face is a data URI inside the bundle.
  const external = await page.evaluate(() =>
    performance
      .getEntriesByType("resource")
      .map((entry) => entry.name)
      .filter((name) => !name.startsWith(window.location.origin)),
  );
  expect(external).toEqual([]);
});
