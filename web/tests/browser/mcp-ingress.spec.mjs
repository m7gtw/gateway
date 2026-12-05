import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function open(
  page,
  { width = 1440, enabled = true, composed = false, protocol } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.mcp_registry = true;
  config.features.mcp_execution = true;
  config.features.mcp_ingress = enabled;
  config.features.mcp_composition = composed;
  config.mcp_execution = {
    ...fixtures.mcpExecution,
    ingress: {
      session_ttl_seconds: 900,
      max_sessions_per_key: 4,
      session_retention_days: 7,
      public_url: "https://gateway.example.com",
      protocol_versions: ["2025-11-25", "2026-07-28"],
    },
    composition: {
      servers: ["weather", "tickets"],
      discovery_timeout_seconds: 5,
      page_size: 100,
    },
  };
  if (protocol) config.mcp_protocol = protocol;
  config.mcp_servers = [
    {
      id: "weather",
      name: "Weather",
      description: "",
      url: "https://weather.example.com/mcp",
      transport: "streamable_http",
      scopes: [],
      disabled: false,
      source: "yaml",
      declared: true,
      execution_trusted: true,
    },
    {
      id: "docs",
      name: "Docs",
      description: "",
      url: "https://docs.example.com/mcp",
      transport: "streamable_http",
      scopes: [],
      disabled: false,
      source: "yaml",
      declared: true,
      execution_trusted: false,
    },
  ];
  const requests = [];
  page.on("request", (r) => {
    if (r.url().includes("/mcp") && !r.url().includes("/api/v1/admin/"))
      requests.push(r.url());
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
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
  test(`MCP ingress shows trusted endpoints and a key-free client configuration at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const requests = await open(page, { width, composed: true });
    const panel = page.getByRole("region", { name: "MCP ingress" });
    await expect(panel).toContainText("expire after 900 s idle");
    await expect(panel).toContainText("https://gateway.example.com/v1/mcp");
    await expect(panel).toContainText("Composes weather, tickets");
    await expect(panel).toContainText("slower than 5 s");
    const select = panel.getByLabel("Endpoint");
    await expect(select.locator("option")).toHaveCount(2);
    await select.selectOption("weather");
    const snippet = panel.getByLabel("MCP client configuration");
    await expect(snippet).toContainText(
      "https://gateway.example.com/v1/mcp/servers/weather/mcp",
    );
    await expect(snippet).toContainText(
      "<gateway key with mcp:read and mcp:execute>",
    );
    await expect(panel).not.toContainText("docs.example.com");
    expect(requests).toEqual([]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("MCP ingress is hidden when the flag is off, and lists servers only without composition", async ({
  page,
}) => {
  await open(page, { enabled: false });
  await expect(page.getByRole("region", { name: "MCP ingress" })).toHaveCount(
    0,
  );
  await open(page);
  const select = page
    .getByRole("region", { name: "MCP ingress" })
    .getByLabel("Endpoint");
  await expect(select.locator("option")).toHaveCount(1);
});

for (const width of [1440, 390])
  test(`MCP ingress names the served protocol revisions at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await open(page, {
      width,
      protocol: {
        enabled: true,
        ingress_versions: ["2026-07-28", "2025-11-25"],
        upstream_default: "auto",
        upstream_servers: { weather: "auto" },
      },
    });
    const panel = page.getByRole("region", { name: "MCP ingress" });
    await expect(panel).toContainText(
      "Any MCP client speaking protocol 2026-07-28 or 2025-11-25",
    );
    await expect(panel).toContainText("2026-07-28 requests are stateless");
    await expect(panel.getByLabel("MCP protocol revisions")).toContainText(
      "Ingress revisions: 2026-07-28, 2025-11-25 · upstream policy: auto",
    );
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });
