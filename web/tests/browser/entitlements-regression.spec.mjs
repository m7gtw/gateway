import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

for (const stale of ["catalog", "error"])
  test(`entitlement refresh ignores late initial ${stale}`, async ({
    page,
  }) => {
    const config = structuredClone(fixtures.config);
    config.admin_role = "admin";
    config.features.plan_entitlements = true;
    config.features.entitlement_management = true;
    config.permissions.push("entitlements:manage");
    let catalogRequests = 0;
    let releaseOld, oldHandled;
    const oldGate = new Promise((resolve) => {
      releaseOld = resolve;
    });
    const handled = new Promise((resolve) => {
      oldHandled = resolve;
    });
    const catalog = (name, version) => ({
      base_fingerprint: "a".repeat(64),
      rights: ["mcp_execution", "exact_cache"],
      plans: [
        {
          id: "review-plan",
          name,
          rights: ["exact_cache"],
          disabled: false,
          source: "console",
          version,
        },
      ],
      team_bindings: [],
    });
    await page.route("**/api/v1/admin/**", async (route) => {
      const request = route.request();
      const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
      if (request.method() !== "GET")
        return route.fulfill({
          status: 405,
          json: { error: { message: "Review fixtures block writes" } },
        });
      if (path === "/entitlements") {
        if (++catalogRequests === 1) {
          await oldGate;
          try {
            await route.fulfill(
              stale === "error"
                ? {
                    status: 503,
                    json: { error: { message: "Older stale error" } },
                  }
                : { json: catalog("Older stale plan", 0) },
            );
          } finally {
            oldHandled();
          }
          return;
        }
        return route.fulfill({ json: catalog("Current refreshed plan", 1) });
      }
      return route.fulfill({
        json:
          path === "/session"
            ? { csrf_token: "synthetic-review" }
            : path === "/config"
              ? config
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/analytics"
                  ? fixtures.report
                  : { items: [] },
      });
    });
    await page.goto("/ui/");
    const nav = page.getByRole("button", {
      name: "Open navigation",
      exact: true,
    });
    await page.locator(".app-shell").waitFor();
    if (await nav.isVisible()) await nav.click();
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Plans & entitlements", exact: true })
      .click();
    await expect(
      page.getByText("Loading entitlement catalog…", { exact: true }),
    ).toBeVisible();
    await page
      .locator("summary")
      .filter({ hasText: "Feature catalog and refresh" })
      .click();
    await page
      .getByRole("button", { name: "Refresh entitlements", exact: true })
      .click();
    await expect(
      page.getByText("Current refreshed plan", { exact: true }),
    ).toBeVisible();
    releaseOld();
    await handled;
    await page.evaluate(
      () =>
        new Promise((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(resolve)),
        ),
    );
    await expect(
      page.getByText("Older stale plan", { exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByText("Older stale error", { exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByText("Current refreshed plan", { exact: true }),
    ).toBeVisible();
  });
