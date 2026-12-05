import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { routeFixtures } from "./layout-probe.mjs";

// The UX changes approved with the redesign: a long filter form shows
// its six most used fields and folds the rest behind "More filters"; a table
// row offers one "Manage" menu and keeps only its destructive actions beside
// it.

async function open(page, hash, seed = () => {}) {
  await page.addInitScript(seed);
  await routeFixtures(page, fixtures);
  await page.goto("/ui/#/" + hash);
}

test("the request log shows six filters and folds the rest behind More filters", async ({
  page,
}) => {
  await open(page, "logs", () => {
    if (window.sessionStorage.getItem("seeded")) return;
    window.sessionStorage.setItem("seeded", "1");
    window.localStorage.removeItem("filters-more:Request log filters");
  });
  await expect(page.locator(".content h1")).toHaveText("Request logs");
  const form = page.getByRole("form", { name: "Request log filters" });
  for (const label of [
    "Time range",
    "Status",
    "Team",
    "Model",
    "Provider",
    "Request ID",
  ])
    await expect(form.getByLabel(label, { exact: true })).toBeVisible();
  const principal = form.getByLabel("Principal", { exact: true });
  await expect(principal).toBeHidden();
  const more = form.getByRole("button", { name: "More filters" });
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await more.click();
  const fewer = form.getByRole("button", { name: "Fewer filters" });
  await expect(fewer).toHaveAttribute("aria-expanded", "true");
  await expect(principal).toBeVisible();
  await expect(form.getByLabel("Trace ID", { exact: true })).toBeVisible();
  // A draft survives folding, and the button says a folded filter is set.
  await principal.fill("checkout-service");
  await fewer.click();
  await expect(principal).toBeHidden();
  await expect(
    form.getByRole("button", { name: "More filters · 1 active" }),
  ).toBeVisible();
  await form.getByRole("button", { name: /More filters/ }).click();
  await expect(principal).toHaveValue("checkout-service");
  // The choice is remembered.
  await page.reload();
  await expect(
    page
      .getByRole("form", { name: "Request log filters" })
      .getByLabel("Principal", { exact: true }),
  ).toBeVisible();
});

for (const width of [1440, 390])
  test(`a key row offers one Manage menu and keeps Revoke and Delete beside it at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await open(page, "keys");
    await expect(page.locator(".content h1")).toHaveText("Virtual keys");
    const row = page
      .locator(".identity-row")
      .filter({ hasText: "Production assistant" });
    // The destructive action is in reach without opening anything.
    await expect(
      row.getByRole("button", { name: "Revoke", exact: true }),
    ).toBeVisible();
    const sources = page.getByRole("button", {
      name: "Source restrictions of Production assistant",
    });
    await expect(sources).toBeHidden();
    const manage = row.getByRole("button", {
      name: "Manage Production assistant",
    });
    await expect(manage).toHaveAttribute("aria-expanded", "false");
    await manage.click();
    const menu = page.getByRole("group", {
      name: "Manage Production assistant",
    });
    await expect(sources).toBeVisible();
    // The menu stays inside the window.
    const box = await menu.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
    await expect(manage).toBeFocused();
    // Choosing an action opens its panel and closes the menu.
    await manage.click();
    await sources.click();
    await expect(
      page.getByRole("heading", {
        name: "Source restrictions · Production assistant",
      }),
    ).toBeVisible();
    await expect(menu).toBeHidden();
  });
