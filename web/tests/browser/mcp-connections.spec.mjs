import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

async function mock(page, hash = "", { staticCredentials = false } = {}) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.mcp_user_oauth = true;
  config.features.mcp_user_static_credentials = staticCredentials;
  let stored = false;
  config.admin_user_id = "usr_" + "c".repeat(32);
  config.permissions = [...(config.permissions || []), "mcp_oauth:self"];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postData() });
      if (path.endsWith("/user-credential")) {
        stored = req.method() === "PUT";
        return route.fulfill({ status: 204, body: "" });
      }
      if (path.endsWith("/oauth/connect"))
        return route.fulfill({
          json: {
            authorize_url: "https://idp.example.test/authorize?client_id=gw",
          },
        });
      return route.fulfill({ json: { revoked_at_provider: true } });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/mcp/user-credentials")
      data = {
        data: [
          {
            server_id: "billing",
            mode: "required",
            stored,
            ...(stored ? { updated_at: "2026-10-25T12:00:00Z" } : {}),
          },
          { server_id: "wiki", mode: "preferred", stored: false },
        ],
      };
    else if (path === "/mcp/oauth/connections")
      data = {
        data: [
          { server_id: "docs", status: "not_connected" },
          {
            server_id: "tickets",
            status: "active",
            expires_at: "2026-10-26T12:00:00Z",
            updated_at: "2026-10-25T12:00:00Z",
          },
        ],
      };
    return route.fulfill({ json: data });
  });
  await page.route("https://idp.example.test/**", (route) =>
    route.fulfill({
      contentType: "text/html",
      body: "<h1>Provider consent</h1>",
    }),
  );
  await page.goto("/ui/" + hash);
  return { writes };
}

test("the mcp_auth_required link opens connections and Connect goes to the provider", async ({
  page,
}) => {
  const { writes } = await mock(page, "#mcp-connect=docs");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "MCP connections",
  );
  await expect(page.getByRole("status")).toContainText(
    "Connect your account on docs",
  );
  // The fragment is consumed so a reload does not repeat it; the URL now
  // names the page instead.
  expect(new URL(page.url()).hash).toBe("#/mcp_connections");
  await expect(
    page.getByRole("button", { name: "Disconnect docs" }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Manage docs", exact: true }).click();
  await page.getByRole("button", { name: "Connect docs", exact: true }).click();
  await expect(page.locator("h1")).toHaveText("Provider consent");
  expect(writes.map(({ method, path }) => ({ method, path }))).toEqual([
    { method: "POST", path: "/mcp/servers/docs/oauth/connect" },
  ]);
});

test("callback result is shown and disconnect revokes", async ({ page }) => {
  const { writes } = await mock(page, "#mcp-oauth=connected");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "MCP connections",
  );
  await expect(page.getByRole("status")).toContainText("Account connected");
  page.once("dialog", (d) => d.accept());
  await page
    .getByRole("button", { name: "Manage tickets", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Disconnect tickets", exact: true })
    .click();
  await expect(page.getByRole("status")).toContainText(
    "the provider revoked the grant",
  );
  expect(writes.map(({ method, path }) => ({ method, path }))).toEqual([
    { method: "DELETE", path: "/mcp/servers/tickets/oauth" },
  ]);
});

test("a connect link opened in an already loaded console navigates too", async ({
  page,
}) => {
  await mock(page);
  await page.locator(".app-shell").waitFor();
  await page.evaluate(() => {
    window.location.hash = "#mcp-connect=docs";
  });
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "MCP connections",
  );
  await expect(page.getByRole("status")).toContainText(
    "Connect your account on docs",
  );
});

for (const width of [1440, 390])
  test(`own static credentials are write-only at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { writes } = await mock(page, "#mcp-connect=billing", {
      staticCredentials: true,
    });
    await openFold(page, "Personal credentials");
    const panel = page.getByRole("region", { name: "My MCP credentials" });
    await expect(panel).toBeVisible();
    await expect(panel).toContainText("Required: calls without it are refused");
    await expect(panel).toContainText("Preferred over the team credential");
    const field = panel.getByLabel("Credential for billing", { exact: true });
    await field.fill("my-own-billing-key-0001");
    await panel.getByRole("button", { name: "Save" }).first().click();
    await expect(panel.getByRole("status")).toContainText(
      "Credential saved for billing.",
    );
    await expect(field).toHaveValue("");
    await expect(panel).toContainText("Saved");
    await expect(panel).not.toContainText("my-own-billing-key-0001");
    const put = writes.find((w) => w.method === "PUT");
    expect(put.path).toBe("/mcp/servers/billing/user-credential");
    expect(JSON.parse(put.body)).toEqual({
      credential: "my-own-billing-key-0001",
    });
    page.once("dialog", (d) => d.accept());
    await panel
      .getByRole("button", { name: "Delete credential for billing" })
      .click();
    await expect(panel.getByRole("status")).toContainText(
      "Credential deleted for billing.",
    );
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("static credentials stay hidden and unread when the flag is off", async ({
  page,
}) => {
  const requests = [];
  page.on("request", (r) => requests.push(new URL(r.url()).pathname));
  await mock(page, "#mcp-connect=docs");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "MCP connections",
  );
  await expect(
    page.getByRole("region", { name: "My MCP credentials" }),
  ).toHaveCount(0);
  expect(requests.some((p) => p.endsWith("/mcp/user-credentials"))).toBe(false);
});
