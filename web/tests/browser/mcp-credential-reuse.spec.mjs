import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function mock(page, { width = 1440, enabled = true } = {}) {
  await page.setViewportSize({ width, height: 900 });
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.mcp_user_oauth = true;
  config.features.mcp_credential_reuse = enabled;
  config.admin_user_id = "usr_" + "c".repeat(32);
  config.permissions = [...(config.permissions || []), "mcp_oauth:self"];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path });
      return route.fulfill({
        status: req.method() === "DELETE" ? 204 : 200,
        json: {},
      });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/mcp/oauth/connections")
      data = {
        data: [
          {
            server_id: "docs",
            status: "active",
            expires_at: "2026-11-16T12:00:00Z",
            updated_at: "2026-11-15T12:00:00Z",
          },
        ],
      };
    else if (path === "/mcp/oauth/reuse")
      data = {
        data: [
          {
            server_id: "search",
            endpoint: "https://search.example.com/mcp",
            source_server_id: "docs",
            audience: "https://api.example.com",
            scopes: ["tools"],
            source_connected: true,
            current: false,
          },
          {
            server_id: "wiki",
            source_server_id: "docs",
            audience: "https://api.example.com",
            scopes: ["tools", "read"],
            source_connected: true,
            current: false,
            consent: {
              created_at: "2026-11-14T12:00:00Z",
              issuer: "https://idp.example.com",
            },
          },
        ],
      };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/mcp_connections");
  await page.locator(".app-shell").waitFor();
  return writes;
}

for (const width of [1440, 390])
  test(`credential reuse allows and revokes one binding at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const writes = await mock(page, { width });
    await page.getByText("Credential reuse", { exact: true }).click();
    const panel = page.getByRole("region", { name: "Reuse MCP connections" });
    await expect(panel).toContainText("your docs connection");
    await expect(panel).toContainText(
      "sends to https://search.example.com/mcp",
    );
    await expect(panel).toContainText("Declaration changed; allow again");
    await panel
      .getByRole("button", { name: "Allow search to use docs" })
      .click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0]).toEqual({
      method: "POST",
      path: "/mcp/servers/search/oauth/reuse",
    });
    await panel.getByRole("button", { name: "Revoke wiki" }).click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1]).toEqual({
      method: "DELETE",
      path: "/mcp/servers/wiki/oauth/reuse",
    });
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("credential reuse is hidden with the flag off", async ({ page }) => {
  await mock(page, { enabled: false });
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "MCP connections",
  );
  await expect(
    page.getByRole("region", { name: "Reuse MCP connections" }),
  ).toHaveCount(0);
});
