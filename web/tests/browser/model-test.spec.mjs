import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Test on each configured model card, with the result in place.
async function mock(page, { permissions } = {}) {
  const posts = [];
  const config = structuredClone(fixtures.config);
  if (permissions) config.permissions = permissions;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() === "POST" && path.endsWith("/test")) {
      posts.push({ path, csrf: req.headers()["x-csrf-token"] });
      return route.fulfill({
        json: path.includes("research-embedding")
          ? {
              ok: false,
              status: 401,
              latency_ms: 90,
              provider: "openai",
              error_code: "upstream_401",
              error: "Incorrect API key provided: [redacted].",
              request_id: "mt2",
            }
          : {
              ok: true,
              status: 200,
              latency_ms: 812,
              provider: "openai",
              upstream_model: "gpt-4o-mini-2024-07-18",
              request_id: "mt1",
            },
      });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/pricing") data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  return posts;
}

for (const width of [1440, 390])
  test(`each model card tests its connection at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const posts = await mock(page);
    await page.getByRole("button", { name: "Test chat-default" }).click();
    const ok = page
      .locator(".model-card", { hasText: "chat-default" })
      .locator(".model-test");
    await expect(ok).toHaveText(
      "Connected · 812 ms · openai · gpt-4o-mini-2024-07-18",
    );
    await page.getByRole("button", { name: "Test research-embedding" }).click();
    await expect(
      page
        .locator(".model-card", { hasText: "research-embedding" })
        .locator(".model-test.bad"),
    ).toContainText("Failed · 401 upstream_401");
    expect(posts).toEqual([
      { path: "/models/chat-default/test", csrf: "synthetic-csrf" },
      { path: "/models/research-embedding/test", csrf: "synthetic-csrf" },
    ]);
    // A disabled model is not offered.
    await expect(
      page.getByRole("button", { name: "Test disabled-chat" }),
    ).toHaveCount(0);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth > window.innerWidth + 1,
    );
    expect(overflow).toBe(false);
  });

test("read-only roles are not offered the test", async ({ page }) => {
  await mock(page, {
    permissions: ["models:read", "session:read", "config:read"],
  });
  await expect(page.getByRole("button", { name: /^Test / })).toHaveCount(0);
});
