import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Found validating fine-tuning on the real gateway: without team_management,
// /teams is 404 and the Batches page hid every batch behind "Feature is
// disabled". Team names are optional; batches are not.
test("batches stay listed when team names are unavailable", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.batches = true;
  config.permissions.push("batches:read");
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/batches") {
      await route.fulfill({
        json: {
          data: [
            {
              id: "batch_synthetic",
              team_id: fixtures.teams[0].id,
              key_id: "key_production_0123456789abcdef",
              endpoint: "/v1/chat/completions",
              models: ["chat-default"],
              status: "completed",
              total: 3,
              completed: 3,
              failed: 0,
              created_at: "2026-10-23T15:00:00Z",
            },
          ],
        },
      });
      return;
    }
    if (path === "/teams") {
      await route.fulfill({
        status: 404,
        json: {
          error: { code: "feature_disabled", message: "Feature is disabled" },
        },
      });
      return;
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/keys"
              ? { data: fixtures.keys }
              : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await page.getByRole("button", { name: "Batches", exact: true }).click();
  await expect(page.getByText("batch_synthetic")).toBeVisible();
  await expect(page.getByText("3/3")).toBeVisible();
  await expect(page.getByText("Feature is disabled")).toHaveCount(0);
});
