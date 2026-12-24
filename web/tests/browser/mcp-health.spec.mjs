import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function openRegistry(
  page,
  {
    width = 1440,
    role = "admin",
    flag = true,
    byok = false,
    scheduled = false,
    history = false,
    userOAuth = false,
    identity = undefined,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  if (role === "viewer")
    config.permissions = config.permissions.filter((p) => p !== "mcp:manage");
  config.features.mcp_registry = true;
  config.features.mcp_execution = true;
  config.features.mcp_health_checks = flag;
  config.features.mcp_team_credentials = byok;
  config.features.mcp_scheduled_health = scheduled;
  config.features.mcp_boot_discovery_history = history;
  config.features.mcp_user_oauth = userOAuth;
  let schedule = {
    server_id: "knowledge",
    managed: false,
    enabled: true,
    enabled_source: "yaml",
    checking: false,
    next_due_at: "2026-10-25T10:05:00Z",
    result: {
      server_id: "knowledge",
      reachable: true,
      tool_count: 5,
      granted_tools: 1,
      missing_tools: [],
      added_tools: ["export_all"],
      latency_ms: 80,
      checked_at: "2026-10-25T10:00:00Z",
      stale: false,
      source: "scheduled",
      protocol_version: "2026-07-28",
    },
  };
  const settings = {
    default_enabled: false,
    interval_seconds: 300,
    jitter_seconds: 30,
    timeout_seconds: 10,
    max_per_tick: 8,
  };
  config.features.mcp_openapi_tools = true;
  config.mcp_execution = {
    ...fixtures.mcpExecution,
    protocol_version: "auto",
    openapi: {
      max_spec_bytes: 1048576,
      max_operations: 200,
      max_response_bytes: 262144,
      request_timeout_seconds: 15,
    },
    scheduled_health: settings,
    ...(identity ? { client_identity: identity } : {}),
    servers: [
      {
        id: "knowledge",
        auth: "per_user_static",
        protocol_version: "2026-07-28",
        allow_user_credential: true,
        scheduled_health: false,
      },
    ],
  };
  config.mcp_servers = [
    { ...fixtures.config.mcp_servers[0], execution_trusted: true },
    {
      id: "untrusted",
      name: "Registry only",
      transport: "streamable_http",
      url: "https://mcp.example.test/registry-only",
      scopes: [],
      disabled: false,
      source: "console",
      declared: false,
      execution_trusted: false,
    },
  ];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    calls.push({
      method: request.method(),
      path,
      csrf: request.headers()["x-csrf-token"],
      body: request.postData(),
    });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "c" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/mcp/boot-servers/knowledge/snapshots")
      return route.fulfill({
        json: {
          trust: "boot",
          limit_per_server: 200,
          data: [
            {
              id: 9,
              captured_at: "2026-10-25T10:00:00Z",
              source: "scheduled",
              parent_id: 7,
              endpoint_url: "https://mcp.example.test/knowledge",
              protocol_version: "2026-07-28",
              tools: 3,
              unsupported: 1,
            },
            {
              id: 7,
              captured_at: "2026-10-24T10:00:00Z",
              source: "test",
              endpoint_url: "https://mcp.example.test/knowledge",
              tools: 3,
              unsupported: 0,
            },
          ],
        },
      });
    if (path === "/mcp/boot-servers/knowledge/snapshots/diff")
      return route.fulfill({
        json: {
          from: 7,
          to: 9,
          unchanged: 2,
          changes: [{ name: "lookup", change: "schema_changed" }],
          missing_grants: ["retired"],
        },
      });
    if (path === "/mcp/scheduled-health")
      return route.fulfill({
        json: { items: [schedule], scheduled_health: settings },
      });
    if (path === "/mcp/servers/knowledge/scheduled-health") {
      const enabled = JSON.parse(request.postData()).enabled;
      schedule = {
        ...schedule,
        enabled: enabled === null ? true : enabled,
        enabled_source: enabled === null ? "yaml" : "console",
      };
      return route.fulfill({
        json: { items: [schedule], scheduled_health: settings },
      });
    }
    if (path === "/mcp/health")
      return route.fulfill({
        json: {
          stale_after_seconds: 300,
          items: [
            {
              server_id: "knowledge",
              reachable: true,
              tool_count: 4,
              granted_tools: 1,
              missing_tools: ["retired"],
              changed_tools: ["lookup"],
              latency_ms: 120,
              checked_at: "2026-10-25T09:00:00Z",
              stale: true,
            },
          ],
        },
      });
    if (path === "/mcp/servers/knowledge/health" && request.method() === "POST")
      return route.fulfill({
        json: {
          server_id: "knowledge",
          reachable: false,
          tool_count: 0,
          granted_tools: 0,
          missing_tools: [],
          latency_ms: 10003,
          checked_at: "2026-10-25T10:00:00Z",
          error_class: "timeout",
          stale: false,
        },
      });
    if (path === "/mcp/servers/knowledge/credentials")
      return route.fulfill({
        json: {
          items: [
            {
              server_id: "knowledge",
              team_id: "team_old",
              updated_at: "2026-10-25T09:00:00Z",
            },
          ],
          boot_credential: true,
        },
      });
    if (path.startsWith("/mcp/servers/knowledge/credentials/"))
      return route.fulfill({ status: 204 });
    if (path === "/teams")
      return route.fulfill({ json: { data: fixtures.teams } });
    if (path === "/price-book")
      return route.fulfill({
        json: { version: 1, source: "yaml", prices: [] },
      });
    return route.fulfill({ json: { data: [], items: [] } });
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
  await expect(page.locator(".content h1")).toHaveText("MCP registry");
  return calls;
}

const serverRow = (page, name) =>
  page.locator(".mcp-server-row").filter({
    has: page.getByText(name, { exact: true }),
  });

async function openServerDetails(page) {
  await page
    .getByRole("button", { name: "Manage knowledge", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Server details", exact: true })
    .click();
  return serverRow(page, "Knowledge base").locator(".mcp-server-details");
}

async function openExecutionConfiguration(page) {
  await page
    .locator("details.feature-group > summary")
    .filter({ hasText: /^Execution settings$/ })
    .click();
}

test("cached result shows without contacting a server; check is explicit", async ({
  page,
}) => {
  const calls = await openRegistry(page);
  const knowledge = serverRow(page, "Knowledge base");
  await expect(knowledge.locator(".mcp-health-badge")).toHaveText(
    "4 tools · 120 ms · 1 granted missing · tools changed · stale",
  );
  await expect(knowledge.locator(".mcp-drift")).toHaveText(
    "schema changed: lookup",
  );
  await expect(knowledge.locator(".mcp-health-badge")).toHaveClass(/warn/);
  // Registry-only servers never offer a check.
  await expect(
    serverRow(page, "Registry only").locator(".mcp-health"),
  ).toHaveCount(0);
  expect(calls.filter((c) => c.method === "POST")).toHaveLength(0);
  await knowledge
    .getByRole("button", { name: "Manage knowledge", exact: true })
    .click();
  await page.getByRole("button", { name: "Check health", exact: true }).click();
  await expect(knowledge.locator(".mcp-health-badge")).toHaveText("Timed out");
  await expect(knowledge.locator(".mcp-health-badge")).toHaveClass(/bad/);
  const posts = calls.filter((c) => c.method === "POST");
  expect(posts).toEqual([
    {
      method: "POST",
      path: "/mcp/servers/knowledge/health",
      csrf: "c",
      body: null,
    },
  ]);
});

test("viewer sees results but cannot run checks", async ({ page }) => {
  await openRegistry(page, { role: "viewer" });
  const knowledge = serverRow(page, "Knowledge base");
  await expect(knowledge.locator(".mcp-health-badge")).toBeVisible();
  await expect(
    knowledge.getByRole("button", { name: "Manage knowledge", exact: true }),
  ).toHaveCount(0);
});

test("flag off hides health and never reads results", async ({ page }) => {
  const calls = await openRegistry(page, { flag: false });
  await expect(page.locator(".mcp-health")).toHaveCount(0);
  expect(calls.some((c) => c.path === "/mcp/health")).toBe(false);
});

test("health fits the server row at mobile width", async ({ page }) => {
  await openRegistry(page, { width: 390 });
  const knowledge = serverRow(page, "Knowledge base");
  const row = await knowledge.locator(".mcp-health").boundingBox();
  const box = await knowledge.boundingBox();
  expect(row.x).toBeGreaterThanOrEqual(box.x);
  expect(row.x + row.width).toBeLessThanOrEqual(box.x + box.width);
  await expect
    .poll(async () => {
      const side = await page.locator(".sidebar").boundingBox();
      return side ? side.x + side.width : 0;
    })
    .toBeLessThanOrEqual(0);
  await knowledge.scrollIntoViewIfNeeded();
  await page.screenshot({
    path: "test-results/screenshots/mcp-health-390.png",
  });
});

test("team credentials are write-only and sent exactly", async ({ page }) => {
  const calls = await openRegistry(page, { byok: true });
  const card = await openServerDetails(page);
  await card.getByText(/Team credentials/).click();
  await expect(card).toContainText("team_old");
  await card.getByLabel("Credential team").selectOption(fixtures.teams[0].id);
  await card.getByLabel("Team credential").fill("team-own-credential-abcdef");
  await card.getByRole("button", { name: "Save", exact: true }).click();
  await expect(card.getByRole("status")).toHaveText("Credential saved");
  const put = calls.find((c) => c.method === "PUT");
  expect(put.path).toBe(
    `/mcp/servers/knowledge/credentials/${fixtures.teams[0].id}`,
  );
  expect(JSON.parse(put.body)).toEqual({
    credential: "team-own-credential-abcdef",
  });
  await expect(card.getByLabel("Team credential")).toHaveValue("");
  // Registry-only servers never offer credentials.
  const manage = serverRow(page, "Registry only").getByRole("button", {
    name: "Manage untrusted",
    exact: true,
  });
  await manage.click();
  const menu = page.getByRole("group", {
    name: "Manage untrusted",
    exact: true,
  });
  await expect(
    menu.getByRole("button", { name: "Server details" }),
  ).toHaveCount(0);
  await page.keyboard.press("Escape");
});

for (const width of [1440, 390])
  test(`scheduled checks show the newer result and a per-server choice at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const calls = await openRegistry(page, { width, scheduled: true });
    const knowledge = serverRow(page, "Knowledge base");
    // The scheduled result is newer than the cached manual one.
    await expect(knowledge.locator(".mcp-health-badge")).toHaveText(
      "5 tools · 80 ms · tools changed · MCP 2026-07-28",
    );
    await expect(knowledge.locator(".mcp-drift")).toHaveText(
      "added: export_all",
    );
    await openExecutionConfiguration(page);
    const boot = page.getByRole("region", {
      name: "MCP execution boot settings",
    });
    await expect(boot).toContainText("Upstream protocol policy auto");
    await expect(boot.getByLabel("OpenAPI source limits")).toContainText(
      "up to 1048576 bytes and 200 operations",
    );
    await expect(boot.getByLabel("Scheduled check settings")).toContainText(
      "every 300 s with up to 30 s of jitter",
    );
    await expect(
      boot.getByRole("table", { name: "MCP boot servers" }),
    ).toContainText("per_user_static");
    const details = await openServerDetails(page);
    const line = details.getByLabel("Scheduled health checks");
    await expect(line).toContainText("Scheduled every 300 s (YAML) · next");
    await details.getByLabel("Scheduled checks").selectOption("off");
    await expect(line).toContainText("Scheduled checks off (console)");
    const put = calls.find((c) => c.method === "PUT");
    expect(put.path).toBe("/mcp/servers/knowledge/scheduled-health");
    expect(put.csrf).toBe("c");
    expect(JSON.parse(put.body)).toEqual({ enabled: false });
    // Reading the schedule never asked for a check.
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(0);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("viewer sees the schedule but cannot change it; flag off reads nothing", async ({
  page,
}) => {
  await openRegistry(page, { role: "viewer", scheduled: true });
  const details = await openServerDetails(page);
  await expect(details.getByLabel("Scheduled health checks")).toBeVisible();
  await expect(details.getByLabel("Scheduled checks")).toHaveCount(0);
  const calls = await openRegistry(page, { scheduled: false });
  await expect(page.getByLabel("Scheduled health checks")).toHaveCount(0);
  expect(calls.some((c) => c.path === "/mcp/scheduled-health")).toBe(false);
});

for (const width of [1440, 390])
  test(`boot discovery history is read-only and loaded on demand at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const calls = await openRegistry(page, { width, history: true });
    const knowledge = await openServerDetails(page);
    expect(calls.some((c) => c.path.includes("/boot-servers/"))).toBe(false);
    await knowledge.getByText("Discovery history").click();
    await expect(knowledge.getByLabel("Latest changes")).toHaveText(
      "Snapshot 9 against 7: lookup schema changed · granted but not offered: retired",
    );
    await expect(knowledge.getByLabel("Snapshots").locator("li")).toHaveCount(
      2,
    );
    await expect(knowledge.getByLabel("Snapshots")).toContainText(
      "scheduled check · 3 tools (+1 unsupported) · MCP 2026-07-28",
    );
    await expect(knowledge).toContainText("Read-only");
    await expect(
      knowledge.locator(".mcp-boot-history").getByRole("button"),
    ).toHaveCount(0);
    expect(calls.filter((c) => c.method !== "GET")).toHaveLength(0);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

for (const width of [1440, 390])
  test(`execution settings show the OAuth client identity and its metadata document at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    // Off: the identity is not shown, it only matters to per-user OAuth.
    await openRegistry(page, { width });
    await openExecutionConfiguration(page);
    const boot = page.getByRole("region", {
      name: "MCP execution boot settings",
    });
    await expect(boot).toContainText("Upstream protocol policy");
    await expect(boot.getByLabel("OAuth client identity")).toHaveCount(0);
    await openRegistry(page, {
      width,
      userOAuth: true,
      identity: {
        name: "Acme AI",
        name_source: "branding",
        uri: "https://gateway.example.test",
        uri_source: "gateway_origin",
        logo_uri: "https://cdn.example.test/logo.png",
        logo_uri_source: "yaml",
        metadata_document: true,
        metadata_document_url:
          "https://gateway.example.test/mcp/oauth/client-metadata.json",
      },
    });
    await openExecutionConfiguration(page);
    const identity = boot.getByLabel("OAuth client identity");
    await expect(identity).toContainText(
      "Authorization servers see this gateway as Acme AI (console branding, site https://gateway.example.test (this gateway's origin), logo https://cdn.example.test/logo.png)",
    );
    await expect(identity).toContainText("Client ID Metadata Document on");
    await expect(
      identity.getByRole("link", {
        name: "https://gateway.example.test/mcp/oauth/client-metadata.json",
      }),
    ).toHaveAttribute(
      "href",
      "https://gateway.example.test/mcp/oauth/client-metadata.json",
    );
    // Without an https redirect the document cannot be used, and says why.
    await openRegistry(page, {
      width,
      userOAuth: true,
      identity: {
        name: "m7gtw",
        name_source: "default",
        uri: "http://localhost:8080",
        uri_source: "gateway_origin",
        logo_uri_source: "none",
        metadata_document: false,
      },
    });
    await openExecutionConfiguration(page);
    await expect(identity).toContainText(
      "Client ID Metadata Document off (it needs an https mcp_execution.oauth_redirect_url)",
    );
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });
