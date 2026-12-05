import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };

const refs = {
  ca_file_env: ["OWN_CA"],
  client_cert_file_env: [],
  client_key_file_env: [],
  proxy_url_env: ["GLOBAL_PROXY"],
};
const status = {
  observed_at: "2026-11-14T12:00:00Z",
  proxy_pools: [
    {
      id: "egress-eu",
      strategy: "failover",
      max_in_flight: 256,
      max_connections_per_member: 64,
      failure_threshold: 3,
      cooldown_seconds: 30,
      providers: ["network"],
      members: [
        {
          id: "eu-1",
          authenticated: true,
          scheme: "http",
          ejected: true,
          consecutive_failures: 3,
          successes: 4,
          connection_failures: 3,
          ejected_until: "2026-11-14T12:00:30Z",
        },
        {
          id: "eu-2",
          authenticated: false,
          scheme: "https",
          ejected: false,
          consecutive_failures: 0,
          successes: 9,
          connection_failures: 0,
        },
      ],
    },
  ],
};

async function open(page, { width = 1440, poolsFlag = true } = {}) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    parameter_catalog: structuredClone(parameterCatalog),
  };
  Object.assign(config.features, {
    provider_network: true,
    proxy_pools: poolsFlag,
    provider_presets: false,
    provider_management: true,
    provider_catalog: true,
  });
  config.admin_role = "admin";
  config.provider_network_access = {
    write: true,
    global_references: {
      ca_file_env: [],
      client_cert_file_env: [],
      client_key_file_env: [],
      proxy_url_env: ["GLOBAL_PROXY"],
    },
    proxy_pools: ["egress-eu", "egress-us"],
  };
  config.providers = [
    {
      id: "network",
      protocol: "openai",
      base_url: "https://api.example.invalid/v1",
      source: "console",
      auth_type: "bearer",
      credential_configured: true,
      network_policy: {
        configured: true,
        source: "console",
        inherits_global: false,
        ca_configured: true,
        mtls_configured: false,
        proxy_configured: true,
        no_proxy_rules: 0,
        operational_enabled: true,
      },
      network: { ca_file_env: "OWN_CA", proxy_pool: "egress-eu" },
      network_references: refs,
      network_proxy_pools: ["egress-eu", "egress-us"],
    },
  ];
  const writes = [],
    reads = [],
    errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      path = new URL(r.url()).pathname.replace("/api/v1/admin", "");
    reads.push(path);
    if (r.method() !== "GET") {
      writes.push({ path, body: r.postDataJSON() });
      return route.fulfill({ json: { version: config.version + 1 } });
    }
    return route.fulfill({
      json:
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/proxy-pools"
              ? status
              : path === "/analytics"
                ? fixtures.report
                : { data: [], items: [] },
    });
  });
  await page.goto("/ui/#/providers");
  await page.locator(".app-shell").waitFor();
  return { writes, reads, errors };
}

for (const width of [1440, 390])
  test(`proxy pool selection and status at ${width}px`, async ({ page }) => {
    const state = await open(page, { width });
    const panel = page.getByRole("region", { name: "Proxy pools" });
    await expect(panel).toContainText("egress-eu");
    await expect(panel).toContainText("Ejected until 2026-11-14T12:00:30Z");
    await expect(panel).toContainText("authenticated");
    await expect(panel).toContainText(
      "Ejects a member after 3 consecutive connection failures for 30 s · 64 connections per member",
    );
    // No proxy URL or host reaches the console.
    await expect(panel).not.toContainText("example");
    const card = page.locator(".catalog-card").filter({
      has: page.getByRole("heading", { name: "network", exact: true }),
    });
    await card.getByRole("button", { name: "Edit", exact: true }).click();
    const form = page.locator("form.identity-form");
    const group = form.getByRole("group", {
      name: "Provider network",
      exact: true,
    });
    const pool = group.getByRole("combobox", {
      name: "Required proxy pool",
      exact: true,
    });
    await expect(pool).toHaveValue("egress-eu");
    await expect(
      group.getByRole("combobox", {
        name: "Egress proxy reference",
        exact: true,
      }),
    ).toBeDisabled();
    await expect(group).toContainText("never sent directly");
    await pool.selectOption("egress-us");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await form
      .getByRole("button", { name: "Save provider", exact: true })
      .click();
    await expect.poll(() => state.writes.length).toBe(1);
    expect(state.writes[0].body.provider.network).toEqual({
      ca_file_env: "OWN_CA",
      proxy_pool: "egress-us",
    });
    // Clearing the pool brings back the single-proxy choice.
    await card.getByRole("button", { name: "Edit", exact: true }).click();
    await pool.selectOption("");
    await expect(
      group.getByRole("combobox", {
        name: "Egress proxy reference",
        exact: true,
      }),
    ).toBeEnabled();
    expect(state.errors).toEqual([]);
  });

test("pool-required profile warns while proxy_pools is off and hides status", async ({
  page,
}) => {
  const state = await open(page, { poolsFlag: false });
  await expect(page.getByRole("region", { name: "Proxy pools" })).toHaveCount(
    0,
  );
  expect(state.reads).not.toContain("/proxy-pools");
  const card = page.locator(".catalog-card").filter({
    has: page.getByRole("heading", { name: "network", exact: true }),
  });
  await card.getByRole("button", { name: "Edit", exact: true }).click();
  await expect(page.locator("form.identity-form")).toContainText(
    "The proxy_pools flag is disabled",
  );
});
