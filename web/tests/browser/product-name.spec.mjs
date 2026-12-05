import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { routeFixtures, settle } from "./layout-probe.mjs";
import { mkdirSync } from "node:fs";
import { join } from "node:path";

// The product is called m7gtw. With no branding set by the operator,
// the page title, the sign-in screen and the navigation rail say so, in both
// themes, on a desktop and on a phone. PRODUCT_NAME_SHOTS=<directory> also
// saves a picture of each state, for a person to look at.
const shots = process.env.PRODUCT_NAME_SHOTS;
// The old name, written in pieces so this file passes the check it serves.
const oldName = new RegExp(["AI", "Gateway"].join("\\s+"), "i");

const seedTheme = (page, value) =>
  page.addInitScript((value) => {
    window.localStorage.setItem("starlight-theme", value);
  }, value);

async function picture(page, name) {
  if (!shots) return;
  mkdirSync(shots, { recursive: true });
  await page.screenshot({ path: join(shots, `${name}.png`) });
}

for (const theme of ["light", "dark"]) {
  for (const width of [1440, 390]) {
    test(`sign-in says m7gtw (${theme}, ${width} px)`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await seedTheme(page, theme);
      await routeFixtures(page, fixtures, { login: true });
      await page.goto("/ui/");
      await expect(page.locator(".login-card h1")).toBeVisible();
      await expect(page).toHaveTitle("m7gtw Console");
      await expect(page.locator(".login-brand-name span")).toHaveText("m7gtw");
      await expect(page.locator(".login-caption")).toContainText("m7gtw");
      await expect(page.locator("body")).not.toContainText(oldName);
      await settle(page);
      await picture(page, `login-${theme}-${width}`);
    });

    test(`the console says m7gtw (${theme}, ${width} px)`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      await seedTheme(page, theme);
      await routeFixtures(page, fixtures);
      await page.goto("/ui/");
      await expect(page).toHaveTitle("m7gtw Console");
      // On a phone the rail is a drawer: open it to see the name.
      if (width < 768)
        await page.getByRole("button", { name: "Open navigation" }).click();
      await expect(page.locator(".sidebar .brand strong")).toBeVisible();
      await expect(page.locator(".sidebar .brand strong")).toHaveText("m7gtw");
      await expect(page.locator("body")).not.toContainText(oldName);
      await settle(page);
      await picture(page, `console-${theme}-${width}`);
    });
  }
}
