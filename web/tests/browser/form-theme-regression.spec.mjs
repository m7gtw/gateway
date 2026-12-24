import { formDialog } from "./form-dialog.mjs";
import { test, expect, endsOnPlantedDefect } from "./audited.mjs";
import { dropBaseFieldRule } from "./layout-probe.mjs";
import { fixtures } from "./fixtures.mjs";

// Theme is measured on the actual renderer, including native date/select
// controls. Removing only component form rules is the inverse regression check.
async function controlsTheme(page, scope) {
  return page
    .locator(`${scope} input:not([type="checkbox"]), ${scope} select`)
    .evaluateAll((elements) => {
      const rgb = (color) => (color.match(/[\d.]+/g) || []).map(Number);
      const luminance = (color) => {
        const channels = rgb(color)
          .slice(0, 3)
          .map((value) => {
            const channel = value / 255;
            return channel <= 0.04045
              ? channel / 12.92
              : ((channel + 0.055) / 1.055) ** 2.4;
          });
        return (
          channels[0] * 0.2126 + channels[1] * 0.7152 + channels[2] * 0.0722
        );
      };
      return elements.map((element) => {
        const style = getComputedStyle(element);
        const background = luminance(style.backgroundColor);
        const foreground = luminance(style.color);
        const rgba = rgb(style.backgroundColor);
        const contrast =
          (Math.max(background, foreground) + 0.05) /
          (Math.min(background, foreground) + 0.05);
        return {
          label: element.getAttribute("aria-label"),
          type: element.type,
          disabled: element.disabled,
          themed:
            style.colorScheme.includes("dark") &&
            rgba.length >= 3 &&
            (rgba.length < 4 || rgba[3] >= 0.95) &&
            background < 0.12 &&
            contrast >= 4.5 &&
            parseFloat(style.borderRadius) >= 7 &&
            style.borderTopStyle === "solid" &&
            parseFloat(style.paddingLeft) >= 10 &&
            // Compact on desktop (34px); 38px touch target on mobile.
            element.getBoundingClientRect().height >=
              (window.innerWidth > 768 ? 34 : 38),
        };
      });
    });
}
// Removes the page's own field rules and returns how many there were, then
// the base rule every field starts from: without both a field is the
// browser's own.
async function removeControlRules(page, scope) {
  const removed = await page.evaluate((prefix) => {
    let deleted = 0;
    function visit(sheet) {
      for (let i = sheet.cssRules.length - 1; i >= 0; i--) {
        const rule = sheet.cssRules[i];
        if (
          rule.selectorText?.includes(prefix) &&
          /\b(input|select)\b/.test(rule.selectorText)
        ) {
          sheet.deleteRule(i);
          deleted++;
        } else if (rule.cssRules) visit(rule);
      }
    }
    for (const sheet of document.styleSheets) visit(sheet);
    return deleted;
  }, scope);
  await dropBaseFieldRule(page);
  return removed;
}
async function navigate(page, name) {
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await open.isVisible()) await open.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
  if (await open.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
}
async function mock(page) {
  const config = structuredClone(fixtures.config);
  config.features.durable_usage = true;
  config.features.plan_entitlements = true;
  config.features.entitlement_management = true;
  config.permissions.push("entitlements:manage");
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic theme review never writes" } },
      });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-theme-review" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/teams"
              ? { data: fixtures.teams }
              : path === "/durable-usage"
                ? {
                    from: url.searchParams.get("from"),
                    to: url.searchParams.get("to"),
                    coverage: {
                      events: 0,
                      pending: 0,
                      completed: 0,
                      indeterminate: 0,
                    },
                    items: [],
                    has_more: false,
                    next_offset: 0,
                  }
                : path === "/entitlements"
                  ? {
                      base_fingerprint: "a".repeat(64),
                      rights: ["mcp_execution", "exact_cache"],
                      plans: [
                        {
                          id: "review-plan",
                          name: "Synthetic plan",
                          rights: ["exact_cache"],
                          disabled: false,
                          source: "yaml",
                          version: 0,
                        },
                      ],
                      team_bindings: [
                        {
                          team_id: fixtures.teams[0].id,
                          plan_id: "review-plan",
                          disabled: false,
                          source: "yaml",
                          version: 0,
                        },
                      ],
                    }
                  : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
}

for (const width of [1440, 390]) {
  test(`Durability text, date and select controls retain the product theme at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    await mock(page);
    await navigate(page, "Logs");
    await page
      .getByRole("tab", { name: "Delivery receipts", exact: true })
      .click();
    await page
      .getByLabel("Receipt time range", { exact: true })
      .selectOption("custom");
    await expect(
      page.getByLabel("Receipt from", { exact: true }),
    ).toBeVisible();
    const before = await controlsTheme(page, ".durability-filter-grid");
    expect(before.some((item) => item.type === "datetime-local")).toBe(true);
    expect(before.some((item) => item.type === "select-one")).toBe(true);
    expect(before.filter((item) => !item.themed)).toEqual([]);
    await endsOnPlantedDefect(page);
    expect(
      await removeControlRules(page, ".durability-filter-grid"),
    ).toBeGreaterThan(0);
    expect(
      (await controlsTheme(page, ".durability-filter-grid")).some(
        (item) => !item.themed,
      ),
    ).toBe(true);
  });
  test(`Entitlement enabled and disabled form controls retain the product theme at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    await mock(page);
    await navigate(page, "Plans & entitlements");
    await page
      .locator('tr:has(strong[title="review-plan"])')
      .getByRole("button", { name: /^Manage / })
      .click();
    await page
      .getByRole("button", { name: "Edit plan review-plan", exact: true })
      .click();
    await formDialog(page, "Edit plan")
      .getByRole("button", { name: "Close", exact: true })
      .click();
    await page
      .locator("summary")
      .filter({ hasText: "Team assignments" })
      .click();
    await page
      .getByRole("button", {
        name: `Manage ${fixtures.teams[0].name}`,
        exact: true,
      })
      .click();
    await page
      .getByRole("button", {
        name: "Edit team plan " + fixtures.teams[0].id,
        exact: true,
      })
      .click();
    await expect(formDialog(page, "Assign team plan")).toBeVisible();
    const before = await controlsTheme(page, ".entitlement-editor");
    expect(before.some((item) => item.disabled)).toBe(true);
    expect(before.some((item) => item.type === "select-one")).toBe(true);
    expect(before.filter((item) => !item.themed)).toEqual([]);
    await endsOnPlantedDefect(page);
    expect(
      await removeControlRules(page, ".entitlement-editor"),
    ).toBeGreaterThan(0);
    expect(
      (await controlsTheme(page, ".entitlement-editor")).some(
        (item) => !item.themed,
      ),
    ).toBe(true);
  });
}
