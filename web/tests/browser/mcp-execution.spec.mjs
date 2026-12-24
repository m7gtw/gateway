import { fillKeyPrincipal } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
const fakeKey = "synthetic-mcp-gateway-key-for-browser";
async function openMCP(page, width = 1440, role = "admin") {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.mcp_execution = true;
  config.features.mcp_registry = true;
  config.admin_role = role;
  config.mcp_servers = [
    {
      id: "knowledge",
      name: "Knowledge",
      url: "https://mcp.example.invalid/stream",
      transport: "streamable_http",
      scopes: [],
      disabled: false,
    },
  ];
  await page.addInitScript(() => {
    window.__mcpWrites = [];
    const original = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) {
      window.__mcpWrites.push([key, value]);
      return original.call(this, key, value);
    };
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (route.request().method() !== "GET")
      return route.fulfill({
        status: 405,
        json: {
          error: {
            message: "Synthetic fixture blocks administrative mutation",
          },
        },
      });
    await route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/keys"
                ? { data: fixtures.keys }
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
  if (await nav.isVisible())
    await expect(nav).toHaveAttribute("aria-expanded", "false");
  const tools = page.getByRole("region", {
    name: "MCP tool execution",
    includeHidden: true,
  });
  await expect(tools).toBeHidden();
  await page.getByText("Tool execution", { exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "MCP tools", exact: true }),
  ).toBeVisible();
}
for (const width of [1440, 390])
  test(`MCP explicit list and consented single call, escaped output and bounded layout ${width}px`, async ({
    page,
  }) => {
    const requests = [];
    await page.route("**/v1/mcp/servers/**", async (route) => {
      requests.push({
        method: route.request().method(),
        body: route.request().postDataJSON(),
        headers: route.request().headers(),
      });
      await route.fulfill({
        json:
          route.request().method() === "GET"
            ? {
                protocol_version: "2025-11-25",
                data: [
                  {
                    name: "lookup",
                    description: "<script>window.__mcpInjected=true</script>",
                    inputSchema: {
                      type: "object",
                      required: ["city"],
                      properties: { city: { type: "string" } },
                    },
                  },
                ],
              }
            : {
                protocol_version: "2025-11-25",
                result: {
                  content: [
                    {
                      type: "text",
                      text: '<img src="https://attacker.invalid/pixel" onerror="window.__mcpInjected=true">',
                    },
                  ],
                },
              },
        headers: { "X-Request-Id": "synthetic-mcp-request" },
      });
    });
    await openMCP(page, width);
    await page
      .getByLabel("MCP server", { exact: true })
      .selectOption("knowledge");
    await page
      .getByLabel("MCP gateway inference key", { exact: true })
      .fill(fakeKey);
    expect(requests).toHaveLength(0);
    await page.getByRole("button", { name: "List authorized tools" }).click();
    await expect(
      page.getByLabel("Authorized tool", { exact: true }),
    ).toBeVisible();
    expect(requests).toHaveLength(1);
    const execute = page.getByRole("button", { name: "Execute tool once" });
    await expect(execute).toBeDisabled();
    await page
      .getByLabel("Tool arguments (JSON)", { exact: true })
      .fill('{"city":"SP"}');
    await page.getByLabel(/I reviewed the tool and arguments/).check();
    await execute.click();
    await expect(
      page.getByRole("heading", { name: "Tool result", exact: true }),
    ).toBeVisible();
    expect(requests).toHaveLength(2);
    expect(requests[1].body).toEqual({
      name: "lookup",
      arguments: { city: "SP" },
    });
    expect(requests[1].headers.authorization).toBe(`Bearer ${fakeKey}`);
    await expect(execute).toBeDisabled();
    expect(await page.evaluate(() => window.__mcpInjected)).toBeUndefined();
    expect(
      await page.locator(".mcp-execution img, .mcp-execution script").count(),
    ).toBe(0);
    expect(
      await page.evaluate(() =>
        window.__mcpWrites.some((entry) =>
          entry.includes("synthetic-mcp-gateway-key-for-browser"),
        ),
      ),
    ).toBe(false);
    await scrollPageTop(page);
    if (width < 700)
      await expect
        .poll(() =>
          page
            .locator(".sidebar")
            .evaluate((el) => el.getBoundingClientRect().right),
        )
        .toBeLessThanOrEqual(1);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: test.info().outputPath(`gateway-mcp-${width}.png`),
      fullPage: true,
    });
    await page
      .getByRole("button", { name: "Clear session", exact: true })
      .click();
    await expect(
      page.getByLabel("MCP gateway inference key", { exact: true }),
    ).toHaveValue("");
    await expect(
      page.getByRole("heading", { name: "Tool result", exact: true }),
    ).toHaveCount(0);
  });
test("MCP cancellation makes no second call and discards late tool result", async ({
  page,
}) => {
  let calls = 0;
  let release;
  const waiting = new Promise((resolve) => {
    release = resolve;
  });
  await page.route("**/v1/mcp/servers/**", async (route) => {
    if (route.request().method() === "GET")
      return route.fulfill({
        json: {
          protocol_version: "2025-11-25",
          data: [{ name: "lookup", inputSchema: { type: "object" } }],
        },
      });
    calls++;
    await waiting;
    await route
      .fulfill({
        json: {
          protocol_version: "2025-11-25",
          result: { content: [{ type: "text", text: "late-private-result" }] },
        },
      })
      .catch(() => {});
  });
  await openMCP(page);
  await page
    .getByLabel("MCP server", { exact: true })
    .selectOption("knowledge");
  await page
    .getByLabel("MCP gateway inference key", { exact: true })
    .fill(fakeKey);
  await page.getByRole("button", { name: "List authorized tools" }).click();
  await page.getByLabel(/I reviewed the tool and arguments/).check();
  await page.getByRole("button", { name: "Execute tool once" }).click();
  await expect.poll(() => calls).toBe(1);
  await page.getByRole("button", { name: "Cancel MCP operation" }).click();
  release();
  await expect(
    page
      .getByRole("region", { name: "MCP tool execution" })
      .getByRole("status"),
  ).toContainText("cancelled");
  await expect(
    page.getByText("late-private-result", { exact: false }),
  ).toHaveCount(0);
  expect(calls).toBe(1);
});
test("MCP key scopes require discovery and never appear for team administrator", async ({
  page,
}) => {
  await openMCP(page);
  await page.getByRole("button", { name: "Virtual keys", exact: true }).click();
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await openFold(page.locator(".identity-form"), "Access");
  const form = page.locator(".identity-form");
  const read = form.getByLabel("MCP registry read", { exact: true });
  const execute = form.getByLabel(/MCP tool execution/);
  await expect(execute).toBeDisabled();
  await read.check();
  await expect(execute).toBeEnabled();
  await execute.check();
  await read.uncheck();
  await expect(execute).not.toBeChecked();
  await expect(execute).toBeDisabled();
  await read.check();
  await execute.check();
  let created;
  await page.route("**/api/v1/admin/keys", async (route) => {
    if (route.request().method() === "POST") {
      created = route.request().postDataJSON();
      return route.fulfill({
        status: 201,
        json: {
          key: { id: "synthetic-created-key" },
          secret: "synthetic-secret-not-real",
        },
      });
    }
    return route.fulfill({ json: { data: fixtures.keys } });
  });
  await form
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("MCP fixture");
  await fillKeyPrincipal(form, "Fixture owner");
  await form.getByLabel("Team").selectOption(fixtures.teams[0].id);
  await form.getByRole("button", { name: "Create key", exact: true }).click();
  await expect.poll(() => created?.scopes).toContain("mcp:execute");
  expect(created.scopes).toContain("mcp:read");
  await page.reload();
  // Change only the synthetic role before a new load. Backend isolation is tested separately.
  await page.unroute("**/api/v1/admin/**");
  await page.unroute("**/api/v1/admin/keys");
  await openMCP(page, 1440, "team_admin");
  await page.getByRole("button", { name: "Virtual keys", exact: true }).click();
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await openFold(page.locator(".identity-form"), "Access");
  await expect(
    page.getByLabel("MCP registry read", { exact: true }),
  ).toHaveCount(0);
  await expect(page.getByLabel(/MCP tool execution/)).toHaveCount(0);
});
