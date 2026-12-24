import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const row = (over) => ({
  id: "mcx_0123456789abcdef01234567",
  request_id: "req-audit-1",
  surface: "rest",
  operation: "tools/call",
  server_id: "weather",
  server_kind: "boot",
  tool_name: "forecast",
  key_id: "key-1",
  team_id: "platform",
  credential_source: "boot",
  idempotent: true,
  arguments_bytes: 18,
  result_bytes: 120,
  state: "succeeded",
  sent: true,
  http_status: 200,
  started_at: "2026-11-14T12:00:00Z",
  duration_ms: 42,
  ...over,
});

async function open(
  page,
  { width = 1440, enabled = true, permitted = true } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.mcp_registry = true;
  config.features.mcp_execution = true;
  config.features.mcp_execution_audit = enabled;
  config.mcp_execution = {
    ...fixtures.mcpExecution,
    audit: { retention_days: 45, require_record: false },
  };
  config.mcp_servers = [];
  config.permissions = permitted
    ? [...(config.permissions || []), "mcp_audit:read"]
    : (config.permissions || []).filter((p) => p !== "mcp_audit:read");
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const u = new URL(route.request().url());
    const path = u.pathname.replace("/api/v1/admin", "");
    if (path === "/mcp/executions") {
      requests.push(Object.fromEntries(u.searchParams));
      const second = u.searchParams.get("cursor") === "next-1";
      await route.fulfill({
        json: second
          ? {
              data: [
                row({
                  id: "mcx_0123456789abcdef0123456a",
                  state: "uncertain",
                  http_status: 504,
                  error_code: "mcp_upstream_timeout",
                  result_bytes: undefined,
                }),
              ],
              retention_days: 30,
            }
          : { data: [row({})], retention_days: 30, next_cursor: "next-1" },
      });
      return;
    }
    await route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page.getByRole("button", { name: "MCP registry", exact: true }).click();
  return requests;
}

for (const width of [1440, 390])
  test(`MCP execution trail filters, pages and marks uncertain calls at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const requests = await open(page, { width });
    await page
      .locator("details.feature-group > summary")
      .filter({ hasText: /^Execution audit$/ })
      .click();
    const panel = page.getByRole("region", { name: "MCP execution trail" });
    await panel.getByLabel("Server ID").fill("weather");
    await panel.getByLabel("State").selectOption("succeeded");
    await panel.getByRole("button", { name: "Load executions" }).click();
    const table = panel.getByRole("table", { name: "MCP executions" });
    await expect(table).toContainText("weather / forecast");
    await expect(table).toContainText("req-audit-1");
    await expect(panel).toContainText("Kept 45 days");
    await expect(panel).toContainText(
      "A call is sent even when its record cannot be written",
    );
    await panel.getByRole("button", { name: "Load more" }).click();
    await expect(table).toContainText("uncertain");
    await expect(table).toContainText("mcp_upstream_timeout");
    expect(requests[0]).toEqual({
      limit: "50",
      server_id: "weather",
      state: "succeeded",
    });
    expect(requests[1].cursor).toBe("next-1");
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("MCP execution trail is hidden with the flag off or without the permission", async ({
  page,
}) => {
  await open(page, { enabled: false });
  await expect(
    page.getByRole("region", {
      name: "MCP execution trail",
      includeHidden: true,
    }),
  ).toHaveCount(0);
  await open(page, { permitted: false });
  await expect(
    page.getByRole("region", {
      name: "MCP execution trail",
      includeHidden: true,
    }),
  ).toHaveCount(0);
});
