import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Findings from the theme validation (WCAG AA contrast and focus) become rules.
async function mock(page) {
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? fixtures.config
          : path === "/analytics"
            ? fixtures.report
            : path === "/logs"
              ? { items: [fixtures.event], has_more: false, next_offset: 0 }
              : { data: [], items: [] };
    await route.fulfill({ json });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toHaveText("Usage");
}

const luminance = (rgb) =>
  rgb
    .slice(0, 3)
    .map((v) => v / 255)
    .map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4))
    .reduce((sum, c, i) => sum + c * [0.2126, 0.7152, 0.0722][i], 0);
const ratio = (a, b) => {
  const [x, y] = [luminance(a), luminance(b)].sort((m, n) => n - m);
  return (x + 0.05) / (y + 0.05);
};
const channels = (color) => (color.match(/[\d.]+/g) || []).map(Number);
// Runs in the page. Fields and table heads are translucent or bare over the
// panel, so the ground is what the layers behind the text add up to.
const colorsOn = (el, pseudo) => {
  const parse = (color) => (color.match(/[\d.]+/g) || []).map(Number);
  const layers = [];
  for (let node = el; node; node = node.parentElement) {
    const [r, g, b, a = 1] = parse(getComputedStyle(node).backgroundColor);
    if (a > 0) layers.push([r, g, b, a]);
    if (a === 1) break;
  }
  const bg = layers
    .reverse()
    .reduce(
      (below, [r, g, b, a]) => [
        a * r + (1 - a) * below[0],
        a * g + (1 - a) * below[1],
        a * b + (1 - a) * below[2],
      ],
      [0, 0, 0],
    );
  return { color: getComputedStyle(el, pseudo || undefined).color, bg };
};

test("closed mobile menu leaves the keyboard order", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mock(page);
  for (let i = 0; i < 25; i++) {
    await page.keyboard.press("Tab");
    const offscreen = await page.evaluate(() => {
      const el = document.activeElement;
      return el ? el.getBoundingClientRect().right <= 0 : false;
    });
    expect(offscreen).toBe(false);
  }
  await page.getByRole("button", { name: "Open navigation" }).click();
  await expect(
    page.locator(".sidebar nav").getByRole("button", { name: "Logs" }),
  ).toBeVisible();
});

test("placeholders, table headers and fonts meet the theme contract", async ({
  page,
}) => {
  await mock(page);
  const show = page.getByRole("button", { name: "Show filters", exact: true });
  if (await show.count()) await show.click();
  const placeholder = await page
    .getByLabel("Principal", { exact: true })
    .evaluate(colorsOn, "::placeholder");
  expect(
    ratio(channels(placeholder.color), placeholder.bg),
  ).toBeGreaterThanOrEqual(4.5);
  const header = await page.locator("th").first().evaluate(colorsOn, null);
  expect(ratio(channels(header.color), header.bg)).toBeGreaterThanOrEqual(4.5);
  const fonts = await page.evaluate(async () => {
    await document.fonts.ready;
    return [...document.fonts]
      .filter((f) => f.status === "loaded")
      .map((f) => f.family.replaceAll('"', ""));
  });
  expect(fonts).toEqual(
    expect.arrayContaining([
      "Manrope Variable",
      "Space Grotesk Variable",
      "JetBrains Mono Variable",
    ]),
  );
});

// The header mark is m7, live and non-interactive: it breathes, its
// eyes follow the pointer and blink; whoever asks for reduced motion sees
// only the blinks. The favicon is the static m7 in the brand tokens.
const eyeX = async (eye) =>
  Number(/translate\(([-\d.]+)/.exec(await eye.getAttribute("transform"))[1]);

test("m7 in the header is live, follows the pointer and cannot be pulled", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await mock(page);
  const bot = page.locator(".sidebar .brand-icon.bot svg.m7-live");
  await expect(bot).toHaveAttribute("data-m7", "");
  // Beside the product name it is decorative, like a custom logo (alt="").
  await expect(bot).toHaveAttribute("aria-hidden", "true");
  await expect(bot).toHaveAttribute("data-m7-motion", "full");
  const eye = bot.locator('[data-m7-eye="left"]');
  const box = await bot.boundingBox();
  // Pointer far to the left, then far to the right: the eye follows.
  await page.mouse.move(box.x - 10, box.y + 600);
  await page.waitForTimeout(500);
  const left = await eyeX(eye);
  await page.mouse.move(box.x + 1000, box.y + box.height / 2);
  await expect.poll(() => eyeX(eye)).toBeGreaterThan(left + 1);
  // The body breathes: its outline changes on its own.
  const body = bot.locator("[data-m7-body]");
  const d0 = await body.getAttribute("d");
  await expect.poll(() => body.getAttribute("d")).not.toBe(d0);
  // Non-interactive: no grab cursor, and a drag across it leaves it in place.
  expect(await body.evaluate((el) => getComputedStyle(el).cursor)).not.toBe(
    "grab",
  );
  // The engine moves the outline inside the SVG, so the body's own box is
  // what a pull would move.
  const centre = () =>
    body.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return { x: r.x + r.width / 2, y: r.y + r.height / 2 };
    });
  const before = await centre();
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.move(box.x + 300, box.y + 300, { steps: 8 });
  await page.waitForTimeout(200);
  const held = await centre();
  await page.mouse.up();
  // Breathing moves it a fraction of a pixel; a pull would move it tens.
  expect(Math.abs(held.x - before.x)).toBeLessThan(2);
  expect(Math.abs(held.y - before.y)).toBeLessThan(2);
  const favicon = await page
    .locator('link[rel="icon"]')
    .last()
    .getAttribute("href");
  const svg = decodeURIComponent(favicon.replace("data:image/svg+xml,", ""));
  for (const color of ["#8aeef8", "#29bfd4", "#3f6fe8", "#07222a"])
    expect(svg).toContain(color);
  expect(svg).toContain('aria-label="m7"');
});

test("m7 only blinks under prefers-reduced-motion", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.setViewportSize({ width: 1280, height: 800 });
  await mock(page);
  const bot = page.locator(".sidebar .brand-icon.bot svg.m7-live");
  await expect(bot).toHaveAttribute("data-m7-motion", "reduced");
  const body = bot.locator("[data-m7-body]");
  const eye = bot.locator('[data-m7-eye="left"]');
  const d0 = await body.getAttribute("d");
  const x0 = await eyeX(eye);
  await page.mouse.move(1000, 400);
  await page.mouse.move(10, 790);
  await page.waitForTimeout(800);
  expect(await body.getAttribute("d")).toBe(d0);
  expect(await eyeX(eye)).toBe(x0);
  await expect
    .poll(
      async () =>
        Number(
          /scale\([-\d.]+ ([-\d.]+)\)/.exec(
            await eye.getAttribute("transform"),
          )[1],
        ),
      { timeout: 12000, intervals: [20] },
    )
    .toBeLessThan(0.6);
});
