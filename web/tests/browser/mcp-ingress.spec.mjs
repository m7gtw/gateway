import { test, expect } from "./audited.mjs";
import { controlHeight, fixtures, openFold } from "./fixtures.mjs";

async function open(
  page,
  {
    width = 1440,
    enabled = true,
    composed = false,
    protocol,
    apps,
    appsFlag = Boolean(apps),
    calls = { writes: [] },
    management,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.mcp_registry = true;
  config.features.mcp_execution = true;
  config.features.mcp_ingress = enabled;
  config.features.mcp_composition = composed;
  config.features.mcp_apps = appsFlag;
  config.features.management_mcp = Boolean(management);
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
    ...(apps ? { apps } : {}),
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
    if (management && path.startsWith("/management-mcp/")) {
      const method = route.request().method();
      if (method !== "GET") {
        const body = method === "POST" ? null : route.request().postDataJSON();
        management.writes.push({ method, path, body });
        return method === "POST"
          ? route.fulfill({
              json: {
                proposal: { id: "askp_" + "1".repeat(32), state: "executed" },
              },
            })
          : route.fulfill({ status: 204, body: "" });
      }
      if (path === "/management-mcp/proposals")
        return route.fulfill({ json: { data: management.proposals ?? [] } });
      const policy = {
        tools: ["read", "propose"],
        writes: "off",
        max_result_bytes: 65536,
        calls_per_minute: 60,
        proposal_ttl_seconds: 900,
      };
      return route.fulfill({
        json: {
          version: 5,
          management_mcp: policy,
          override: null,
          yaml: policy,
          sources: {
            tools: "default",
            writes: "default",
            max_result_bytes: "default",
            calls_per_minute: "yaml",
            proposal_ttl_seconds: "default",
          },
          tools: [
            { name: "whoami", group: "read", offered: true },
            { name: "propose_revoke_key", group: "propose", offered: false },
          ],
          server_id: "m7gtw",
          endpoint: "https://gateway.example.com/v1/mcp/servers/m7gtw/mcp",
          restart_required: false,
          applies_to: "next_request",
        },
      });
    }
    if (path === "/mcp/apps/settings") {
      const method = route.request().method();
      if (method !== "GET") {
        const body = route.request().postDataJSON();
        calls.writes.push({ method, body });
        // A test's answer to a write: a problem, or 204 by default.
        const answer = calls.answer?.(method, body);
        return answer
          ? route.fulfill(answer)
          : route.fulfill({ status: 204, body: "" });
      }
      calls.reads = (calls.reads ?? 0) + 1;
      const policy = config.mcp_execution.apps ?? {
        max_resource_bytes: 1048576,
        allowed_domains: [],
        permissions: "strip",
        composed_app_only_tools: "refuse",
      };
      return route.fulfill({
        json: {
          version: 3,
          apps: policy,
          override: null,
          yaml: policy,
          sources: {
            max_resource_bytes: "yaml",
            allowed_domains: "default",
            permissions: "default",
            composed_app_only_tools: "default",
          },
          restart_required: false,
          applies_to: "next_request",
          // A test's settings for this read, over the defaults above.
          ...calls.settings?.(calls.reads),
        },
      });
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
  test(`MCP ingress shows trusted endpoints and a key-free client configuration at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const requests = await open(page, {
      width,
      composed: true,
      apps: {
        max_resource_bytes: 1048576,
        allowed_domains: [
          "https://api.example.com",
          "https://*.cdn.example.com",
        ],
        permissions: "strip",
        composed_app_only_tools: "refuse",
      },
    });
    await page
      .locator("details.feature-group > summary")
      .filter({ hasText: /^Connect an MCP client$/ })
      .click();
    const panel = page.getByRole("region", { name: "MCP ingress" });
    await expect(panel.getByLabel("MCP Apps policy")).toContainText(
      "max_resource_bytes 1048576, allowed_domains https://api.example.com, https://*.cdn.example.com, permissions strip, composed_app_only_tools refuse",
    );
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

test("the MCP Apps policy line shows only with mcp_apps on", async ({
  page,
}) => {
  // The gateway always serves mcp_execution.apps; the flag decides.
  await open(page, {
    apps: {
      max_resource_bytes: 1048576,
      allowed_domains: [],
      permissions: "strip",
      composed_app_only_tools: "refuse",
    },
    appsFlag: false,
  });
  await page
    .locator("details.feature-group > summary")
    .filter({ hasText: /^Connect an MCP client$/ })
    .click();
  const panel = page.getByRole("region", { name: "MCP ingress" });
  await expect(panel).toContainText("expire after 900 s idle");
  await expect(panel.getByLabel("MCP Apps policy")).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`an operator edits the MCP Apps content policy at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const calls = { writes: [] };
    await open(page, {
      width,
      calls,
      apps: {
        max_resource_bytes: 1048576,
        allowed_domains: [],
        permissions: "strip",
        composed_app_only_tools: "refuse",
      },
    });
    await page
      .locator("details.feature-group > summary")
      .filter({ hasText: /^Apps policy$/ })
      .click();
    const form = page.getByRole("form", { name: "MCP Apps content policy" });
    await expect(form).toContainText("YAML mcp_execution.apps block");
    await expect(form).toContainText("(yaml)");
    await form.getByLabel("Largest document (bytes)").fill("4096");
    await form
      .getByLabel("Allowed domains, one origin per line")
      .fill("https://api.example.com\n\nhttps://*.cdn.example.com ");
    await form.getByLabel("Browser permissions").selectOption("pass");
    await form.getByRole("button", { name: "Save policy" }).click();
    await expect(form.getByRole("status")).toHaveText(
      "Saved; applies from the next request.",
    );
    expect(calls.writes).toEqual([
      {
        method: "PUT",
        body: {
          version: 3,
          apps: {
            max_resource_bytes: 4096,
            allowed_domains: [
              "https://api.example.com",
              "https://*.cdn.example.com",
            ],
            permissions: "pass",
            composed_app_only_tools: "refuse",
          },
        },
      },
    ]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

const appsPolicy = {
  max_resource_bytes: 1048576,
  allowed_domains: [],
  permissions: "strip",
  composed_app_only_tools: "refuse",
};

// Settings a console override changed: the Revert button shows.
const overridden = (version = 3) => ({
  version,
  apps: { ...appsPolicy, max_resource_bytes: 2048 },
  override: { ...appsPolicy, max_resource_bytes: 2048 },
  sources: {
    max_resource_bytes: "console",
    allowed_domains: "console",
    permissions: "console",
    composed_app_only_tools: "console",
  },
});

for (const width of [1440, 390])
  test(`every control of the MCP Apps content policy is a tap target at ${width}px`, async ({
    page,
  }) => {
    await open(page, {
      width,
      apps: appsPolicy,
      calls: { writes: [], settings: () => overridden() },
    });
    await page
      .locator("details.feature-group > summary")
      .filter({ hasText: /^Apps policy$/ })
      .click();
    const form = page.getByRole("form", { name: "MCP Apps content policy" });
    await expect(
      form.getByRole("button", { name: "Revert to YAML" }),
    ).toBeVisible();
    const controls = form.locator("input, select, textarea, button");
    await expect(controls).toHaveCount(6);
    for (const control of await controls.all()) {
      const box = await control.boundingBox();
      expect(
        box.height,
        await control.evaluate((el) => el.outerHTML.slice(0, 60)),
      ).toBeGreaterThanOrEqual(await controlHeight(page));
    }
  });

test("Revert returns the MCP Apps content policy to the YAML block", async ({
  page,
}) => {
  const calls = {
    writes: [],
    // The override is gone once the revert is saved.
    settings: (read) => (read === 1 ? overridden() : { version: 4 }),
  };
  await open(page, { apps: appsPolicy, calls });
  await page
    .locator("details.feature-group > summary")
    .filter({ hasText: /^Apps policy$/ })
    .click();
  const form = page.getByRole("form", { name: "MCP Apps content policy" });
  await expect(form).toContainText("console override");
  await expect(form.getByLabel("Largest document (bytes)")).toHaveValue("2048");
  await form.getByRole("button", { name: "Revert to YAML" }).click();
  await expect(form.getByRole("status")).toHaveText(
    "Reverted to the YAML mcp_execution.apps block.",
  );
  expect(calls.writes).toEqual([{ method: "DELETE", body: { version: 3 } }]);
  await expect(form).toContainText("YAML mcp_execution.apps block");
  await expect(form.getByLabel("Largest document (bytes)")).toHaveValue(
    "1048576",
  );
  await expect(
    form.getByRole("button", { name: "Revert to YAML" }),
  ).toHaveCount(0);
});

test("a refused MCP Apps content policy shows the validation message and keeps the edit", async ({
  page,
}) => {
  const message =
    "Invalid MCP Apps settings: mcp_execution.apps.allowed_domains entries must be https origins";
  const calls = {
    writes: [],
    answer: () => ({
      status: 400,
      json: { error: { code: "invalid_mcp_apps_settings", message } },
    }),
  };
  await open(page, { apps: appsPolicy, calls });
  await page
    .locator("details.feature-group > summary")
    .filter({ hasText: /^Apps policy$/ })
    .click();
  const form = page.getByRole("form", { name: "MCP Apps content policy" });
  const domains = form.getByLabel("Allowed domains, one origin per line");
  await domains.fill("ftp://files.example.com");
  await form.getByRole("button", { name: "Save policy" }).click();
  await expect(form.getByRole("status")).toHaveText(message);
  await expect(domains).toHaveValue("ftp://files.example.com");
  expect(calls.writes).toHaveLength(1);
  expect(calls.reads).toBe(1);
});

test("a stale MCP Apps content policy is reloaded, never saved over a newer one", async ({
  page,
}) => {
  const calls = {
    writes: [],
    // Someone else saved version 4 while this form showed version 3.
    settings: (read) => (read === 1 ? {} : overridden(4)),
    answer: (method, body) =>
      body.version === 3
        ? {
            status: 409,
            json: {
              error: {
                code: "version_conflict",
                message: "Configuration changed; reload before saving",
              },
            },
          }
        : undefined,
  };
  await open(page, { apps: appsPolicy, calls });
  await page
    .locator("details.feature-group > summary")
    .filter({ hasText: /^Apps policy$/ })
    .click();
  const form = page.getByRole("form", { name: "MCP Apps content policy" });
  const size = form.getByLabel("Largest document (bytes)");
  await size.fill("4096");
  await form.getByRole("button", { name: "Save policy" }).click();
  await expect(form.getByRole("status")).toHaveText(
    "The policy was changed elsewhere; the current settings are loaded. Review them and save again.",
  );
  await expect(size).toHaveValue("2048");
  await expect(form).toContainText("console override");
  await form.getByRole("button", { name: "Save policy" }).click();
  await expect(form.getByRole("status")).toHaveText(
    "Saved; applies from the next request.",
  );
  expect(calls.writes.map((w) => w.body.version)).toEqual([3, 4]);
  expect(calls.writes[1].body.apps.max_resource_bytes).toBe(2048);
});

test("MCP ingress is hidden when the flag is off, and lists servers only without composition", async ({
  page,
}) => {
  await open(page, { enabled: false });
  await expect(
    page.getByRole("region", { name: "MCP ingress", includeHidden: true }),
  ).toHaveCount(0);
  await open(page);
  await page
    .locator("details.feature-group > summary")
    .filter({ hasText: /^Connect an MCP client$/ })
    .click();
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
      apps: {
        max_resource_bytes: 2097152,
        allowed_domains: [],
        permissions: "pass",
        composed_app_only_tools: "allow",
      },
    });
    await page
      .locator("details.feature-group > summary")
      .filter({ hasText: /^Connect an MCP client$/ })
      .click();
    const panel = page.getByRole("region", { name: "MCP ingress" });
    await expect(panel).toContainText(
      "Any MCP client speaking protocol 2026-07-28 or 2025-11-25",
    );
    await expect(panel).toContainText("2026-07-28 requests are stateless");
    await expect(panel.getByLabel("MCP protocol revisions")).toContainText(
      "Ingress revisions: 2026-07-28, 2025-11-25 · upstream policy: auto",
    );
    await expect(panel.getByLabel("MCP Apps policy")).toContainText(
      "max_resource_bytes 2097152, allowed_domains none, permissions pass, composed_app_only_tools allow",
    );
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

for (const width of [1440, 390])
  test(`management MCP: the operator sets writes to propose and the user confirms a proposal at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const management = {
      writes: [],
      proposals: [
        {
          id: "askp_" + "1".repeat(32),
          action: "key_revoke",
          method: "POST",
          path: "/api/admin/keys/vk_000000000000000000000001/revoke",
          card: {
            title: "Revoke key ci",
            target: "key vk_000000000000000000000001 of team platform",
            destructive: true,
            changes: [{ field: "state", before: "active", after: "revoked" }],
          },
          state: "pending",
          expires_at: new Date(Date.now() + 600000).toISOString(),
        },
      ],
    };
    await open(page, { width, management });
    const strip = await openFold(page, "Changes your agents proposed");
    await expect(strip).toContainText("Revoke key ci");
    await openFold(page, "Management MCP");
    const form = page.getByRole("form", { name: "Management MCP" });
    await expect(form).toContainText(
      "https://gateway.example.com/v1/mcp/servers/m7gtw/mcp",
    );
    await expect(form).toContainText("(yaml)");
    await form.getByLabel("Writes").selectOption("propose");
    await form.getByRole("button", { name: "Save" }).click();
    await expect(form.getByRole("status")).toContainText("Saved");
    const put = management.writes.find((w) => w.method === "PUT");
    expect(put.body).toEqual({
      version: 5,
      management_mcp: {
        tools: ["read", "propose"],
        writes: "propose",
        max_result_bytes: 65536,
        calls_per_minute: 60,
        proposal_ttl_seconds: 900,
      },
    });
    await strip.getByRole("button", { name: "Confirm change" }).click();
    await expect(strip).toContainText("Key revoked.");
    expect(management.writes.map((w) => w.method + " " + w.path)).toContain(
      "POST /management-mcp/proposals/askp_" + "1".repeat(32) + "/confirm",
    );
    expect(errors).toEqual([]);
  });

test("management MCP: nothing shows with the flag off", async ({ page }) => {
  await open(page);
  await expect(
    page.getByRole("form", { name: "Management MCP", includeHidden: true }),
  ).toHaveCount(0);
  await expect(
    page.locator('details[aria-label="Pending agent changes"]'),
  ).toHaveCount(0);
});
