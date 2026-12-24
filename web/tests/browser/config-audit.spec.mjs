import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import {
  featureRow,
  fixtures,
  openSettingsGroup,
  editModel,
  openFold,
  openFlagGroup,
} from "./fixtures.mjs";

// Console parity for parameters the API already accepted (auto routing),
// the discounts and margins editor, and the default-on flags.

async function open(page, { config: patch = {}, routes = {} } = {}) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  Object.assign(config, patch);
  config.permissions = [
    ...new Set([
      ...(config.permissions || []),
      "prices:read",
      "prices:manage",
      "models:manage",
    ]),
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (routes[path]) return routes[path](route, req);
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      return route.fulfill({ json: { version: config.version + 1 } });
    }
    let data = { items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/catalog/models") data = fixtures.catalog;
    else if (path === "/price-book")
      data = { version: config.version, source: "yaml", prices: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  return { writes, config };
}

async function go(page, name) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
}

test("auto routing edits prompt length, route descriptions, boundaries and keyword rules", async ({
  page,
}) => {
  const auto = {
    id: "auto",
    capabilities: ["chat"],
    source: "console",
    declared: false,
    targets: [],
    auto_route: {
      embedding_model: "research-embedding",
      default: "chat-default",
      routes: [{ name: "code", target: "chat-default", utterances: ["x"] }],
    },
  };
  const smart = {
    id: "smart",
    capabilities: ["chat"],
    source: "console",
    declared: false,
    targets: [],
    auto_route: {
      strategy: "complexity",
      default: "chat-default",
      tiers: { simple: "chat-default" },
    },
  };
  const { writes } = await open(page, {
    config: { models: [...fixtures.config.models, auto, smart] },
  });
  await go(page, "Model catalog");
  const edit = async (id) => {
    await editModel(page, id);
    return page.getByRole("group", { name: "Auto routing" });
  };
  let fields = await edit("auto");
  await fields.getByLabel(/Prompt characters used/).fill("4000");
  await fields.getByLabel(/Description/).fill("Programming questions");
  await page.getByRole("button", { name: /Save/ }).first().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.model.auto_route.max_input_chars).toBe(4000);
  expect(writes[0].body.model.auto_route.routes[0].description).toBe(
    "Programming questions",
  );
  await expect(fields).toHaveCount(0);
  fields = await edit("smart");
  await fields.getByLabel("Medium to complex").fill("0.4");
  await fields.getByRole("button", { name: "+ Add keyword rule" }).click();
  await fields.getByLabel(/Keywords/).fill("kubernetes\nterraform");
  await fields.getByLabel("Tier of keyword rule 1").selectOption("reasoning");
  await page.getByRole("button", { name: /Save/ }).first().click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body.model.auto_route.boundaries).toEqual({
    simple_medium: 0.15,
    medium_complex: 0.4,
    complex_reasoning: 0.6,
  });
  expect(writes[1].body.model.auto_route.keyword_rules).toEqual([
    { keywords: ["kubernetes", "terraform"], tier: "reasoning" },
  ]);
});

test("discounts and margins are edited, saved with the version and reverted", async ({
  page,
}) => {
  let snapshot = {
    version: 7,
    source: "yaml",
    override_ignored: "",
    editable: true,
    cost_adjustments: { discounts: { global: 0.05 }, margins: {} },
    base: { discounts: { global: 0.05 }, margins: {} },
  };
  const writes = [];
  const features = { ...fixtures.config.features, cost_adjustments: true };
  await open(page, {
    config: { features },
    routes: {
      "/cost-adjustments": async (route, req) => {
        if (req.method() === "GET") return route.fulfill({ json: snapshot });
        writes.push({ method: req.method(), body: req.postDataJSON() });
        if (req.method() === "PUT")
          snapshot = {
            ...snapshot,
            version: 8,
            source: "console",
            cost_adjustments: req.postDataJSON().cost_adjustments,
          };
        else snapshot = { ...snapshot, version: 9, source: "yaml" };
        return route.fulfill({ status: 204, body: "" });
      },
    },
  });
  await go(page, "Settings & sources");
  await openSettingsGroup(page, "Cost attribution");
  const panel = page.getByRole("region", { name: "Discounts and margins" });
  await expect(panel).toContainText("YAML");
  await expect(panel).toContainText("Every provider (global)");
  await panel.getByRole("button", { name: "Edit", exact: true }).click();
  await panel.getByLabel("Discount % of row 1").fill("10");
  await panel.getByRole("button", { name: "Add row" }).click();
  await panel.getByLabel("Margin % of row 2").fill("20");
  await panel.getByLabel("Fixed fee of row 2").fill("0.01");
  await panel.getByRole("button", { name: "Save adjustments" }).click();
  await expect.poll(() => writes.length).toBe(1);
  const provider = fixtures.config.providers[0].id;
  expect(writes[0]).toEqual({
    method: "PUT",
    body: {
      version: 7,
      cost_adjustments: {
        discounts: { global: 0.1 },
        margins: { [provider]: { percent: 0.2, fixed_usd: 0.01 } },
      },
    },
  });
  await expect(panel).toContainText("Console override");
  await panel.getByRole("button", { name: "Revert to YAML" }).click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1]).toEqual({ method: "DELETE", body: { version: 8 } });
});

test("an exemption (a provider row of 0) survives editing another row; duplicates are refused", async ({
  page,
}) => {
  const provider = fixtures.config.providers[0].id;
  const snapshot = {
    version: 3,
    source: "console",
    override_ignored: "",
    editable: true,
    cost_adjustments: {
      discounts: { global: 0.1, [provider]: 0 },
      margins: { global: { percent: 0.2 }, [provider]: {} },
    },
    base: { discounts: {}, margins: {} },
  };
  const writes = [];
  await open(page, {
    config: {
      features: { ...fixtures.config.features, cost_adjustments: true },
    },
    routes: {
      "/cost-adjustments": async (route, req) => {
        if (req.method() === "GET") return route.fulfill({ json: snapshot });
        writes.push(req.postDataJSON());
        return route.fulfill({ status: 204, body: "" });
      },
    },
  });
  await go(page, "Settings & sources");
  await openSettingsGroup(page, "Cost attribution");
  const panel = page.getByRole("region", { name: "Discounts and margins" });
  await panel.getByRole("button", { name: "Edit", exact: true }).click();
  await panel.getByLabel("Margin % of row 1").fill("25");
  await panel.getByRole("button", { name: "Add row" }).click();
  await panel.getByLabel("Provider of row 3").selectOption("global");
  await panel.getByRole("button", { name: "Save adjustments" }).click();
  await expect(panel).toContainText(
    "Each configured provider can have one row only.",
  );
  expect(writes).toHaveLength(0);
  await panel.getByRole("button", { name: "Remove" }).last().click();
  await panel.getByRole("button", { name: "Save adjustments" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].cost_adjustments).toEqual({
    discounts: { global: 0.1, [provider]: 0 },
    margins: { global: { percent: 0.25 }, [provider]: { percent: 0 } },
  });
});

test("one-per-line boxes keep a typed newline", async ({ page }) => {
  const smart = {
    id: "smart",
    capabilities: ["chat"],
    source: "console",
    declared: false,
    targets: [],
    auto_route: {
      strategy: "complexity",
      default: "chat-default",
      tiers: { simple: "chat-default" },
      keyword_rules: [{ keywords: ["kubernetes"], tier: "complex" }],
    },
  };
  const { writes } = await open(page, {
    config: { models: [...fixtures.config.models, smart] },
  });
  await go(page, "Model catalog");
  await editModel(page, "smart");
  const box = page
    .getByRole("group", { name: "Auto routing" })
    .getByLabel(/Keywords/);
  await box.click();
  await page.keyboard.press("End");
  await page.keyboard.press("Enter");
  await page.keyboard.type("helm");
  await expect(box).toHaveValue("kubernetes\nhelm");
  await page.getByRole("button", { name: /Save/ }).first().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.model.auto_route.keyword_rules).toEqual([
    { keywords: ["kubernetes", "helm"], tier: "complex" },
  ]);
});

test("a new strategy starts with empty boxes", async ({ page }) => {
  await open(page);
  await go(page, "Model catalog");
  await page.getByRole("button", { name: "Add model", exact: true }).click();
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Auto routing");
  const fields = page.getByRole("group", { name: "Auto routing" });
  await fields
    .getByLabel("Route by prompt meaning instead of fixed targets")
    .check();
  await fields.getByLabel(/Example prompts/).fill("old example");
  await fields.getByLabel("Strategy").selectOption("complexity");
  await fields.getByLabel("Strategy").selectOption("semantic");
  await expect(fields.getByLabel(/Example prompts/)).toHaveValue("");
});

test("default-on flags turned off hide their controls; the catalog labels defaults and boot flags", async ({
  page,
}) => {
  const features = {
    ...fixtures.config.features,
    emergency_stop: false,
    model_test: false,
    provider_presets: false,
    docs_site: false,
  };
  const catalog = [
    ...fixtures.config.feature_catalog.filter(
      (f) => f.id !== "otlp_logs" && f.id !== "docs_site",
    ),
    {
      id: "docs_site",
      group: "Developer",
      description: "Documentation site",
      enabled: false,
      base_enabled: true,
      source: "default",
      runtime_mutable: true,
    },
    {
      id: "otlp_logs",
      group: "Observability",
      description: "OTLP logs",
      enabled: true,
      base_enabled: true,
      source: "yaml",
      runtime_mutable: false,
    },
  ];
  await open(page, {
    config: { features, feature_catalog: catalog },
    routes: {
      "/panic": (route) =>
        route.fulfill({
          json: { engaged: false, reason: "", actor: "", at: "" },
        }),
    },
  });
  // Off, the stop cannot be engaged (an engaged one stays visible).
  await expect(page.getByRole("button", { name: /panic/i })).toHaveCount(0);
  await go(page, "Model catalog");
  await expect(page.getByRole("button", { name: /^Test/ })).toHaveCount(0);
  await go(page, "Providers");
  await expect(page.getByRole("tab", { name: "Integrations" })).toHaveCount(0);
  await go(page, "Settings & sources");
  await openFlagGroup(page, "Developer");
  await openFlagGroup(page, "Observability");
  const docsFlag = page.locator(".setting-row", { hasText: "docs site" });
  await expect(docsFlag).toContainText("Default (not in the YAML)");
  const bootFlag = page.locator(".setting-row", { hasText: "otlp logs" });
  await expect(bootFlag).toContainText("applies after a restart");
  await go(page, "API reference");
  await expect(
    page.getByRole("link", { name: "API reference (Swagger)", exact: true }),
  ).toHaveCount(0);
});

for (const status of [401, 403, 404, 409, 422])
  test(`cost edit ${status} clears only denied drafts`, async ({ page }) => {
    const snapshot = {
      version: 7,
      source: "console",
      cost_adjustments: { discounts: { global: 0.1 }, margins: {} },
      base: { discounts: {}, margins: {} },
      override_ignored: "",
      editable: true,
    };
    await open(page, {
      config: {
        features: { ...fixtures.config.features, cost_adjustments: true },
      },
      routes: {
        "/cost-adjustments": (route, req) =>
          req.method() === "GET"
            ? route.fulfill({ json: snapshot })
            : route.fulfill({
                status,
                json: { error: { message: "Controlled adjustment response" } },
              }),
      },
    });
    await go(page, "Settings & sources");
    await openSettingsGroup(page, "Cost attribution");
    const panel = page.getByRole("region", { name: "Discounts and margins" });
    await panel.getByRole("button", { name: "Edit", exact: true }).click();
    await panel.getByLabel("Discount % of row 1").fill("12.345678901234567");
    await panel.getByRole("button", { name: "Save adjustments" }).click();
    if ([401, 403, 404].includes(status)) {
      await expect(panel).toContainText("access unavailable");
      await expect(panel.getByLabel("Discount % of row 1")).toHaveCount(0);
      await expect(
        panel.getByRole("button", { name: "Reload adjustment access" }),
      ).toBeVisible();
    } else {
      await expect(panel).toContainText("Controlled adjustment response");
      await expect(panel.getByLabel("Discount % of row 1")).toHaveValue(
        "12.345678901234567",
      );
    }
  });

test("observed configuration denial invalidates a pending adjustment save", async ({
  page,
}) => {
  let held,
    denied = false,
    reads = 0;
  const snapshot = {
    version: 7,
    source: "console",
    cost_adjustments: { discounts: { global: 0.1 }, margins: {} },
    base: { discounts: {}, margins: {} },
    override_ignored: "",
    editable: true,
  };
  const config = {
    ...structuredClone(fixtures.config),
    features: { ...fixtures.config.features, cost_adjustments: true },
  };
  await open(page, {
    config,
    routes: {
      "/config": (route) =>
        route.fulfill({
          status: denied ? 403 : 200,
          json: denied ? { error: { message: "Access withdrawn" } } : config,
        }),
      "/cost-adjustments": async (route, req) => {
        if (req.method() === "GET") {
          reads++;
          return route.fulfill({ json: snapshot });
        }
        held = route;
      },
      "/features/skill_registry": (route) => {
        denied = true;
        return route.fulfill({ status: 204, body: "" });
      },
    },
  });
  await go(page, "Settings & sources");
  await openSettingsGroup(page, "Cost attribution");
  const panel = page.getByRole("region", { name: "Discounts and margins" });
  await panel.getByRole("button", { name: "Edit", exact: true }).click();
  await panel.getByLabel("Discount % of row 1").fill("12");
  await panel.getByRole("button", { name: "Save adjustments" }).click();
  await expect.poll(() => Boolean(held)).toBe(true);
  await (
    await featureRow(page, "skill registry")
  )
    .getByRole("button", { name: "Disable", exact: true })
    .click();
  await expect(panel).toHaveCount(0);
  const response = page.waitForResponse(
    (r) =>
      r.url().endsWith("/cost-adjustments") && r.request().method() === "PUT",
  );
  await held.fulfill({ status: 204, body: "" });
  await response;
  await expect(panel).toHaveCount(0);
  expect(reads).toBe(1);
});

for (const width of [1440, 390])
  test(`cost editor rendered and contained at ${width}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const snapshot = {
      version: 7,
      source: "yaml",
      cost_adjustments: { discounts: { global: 0.1 }, margins: {} },
      base: { discounts: {}, margins: {} },
      override_ignored: "",
      editable: true,
    };
    await open(page, {
      config: {
        features: { ...fixtures.config.features, cost_adjustments: true },
      },
      routes: {
        "/cost-adjustments": (route) => route.fulfill({ json: snapshot }),
      },
    });
    await go(page, "Settings & sources");
    await openSettingsGroup(page, "Cost attribution");
    const panel = page.getByRole("region", { name: "Discounts and margins" });
    await panel.getByRole("button", { name: "Edit", exact: true }).click();
    await panel.getByRole("button", { name: "Add row" }).click();
    await expect(panel.getByLabel("Discount % of row 1")).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(
      await panel
        .locator(".table-scroll")
        .evaluate((el) => el.scrollWidth <= el.clientWidth),
    ).toBe(true);
    expect(
      await panel.evaluate((el) => {
        const p = el.getBoundingClientRect();
        return [...el.querySelectorAll("input,select,td")].every((x) => {
          const r = x.getBoundingClientRect();
          return r.left >= p.left + 20 && r.right <= p.right - 20;
        });
      }),
    ).toBe(true);
    await panel.screenshot({
      path: `test-results/evidence/audit-author/cost-editor-${width}.png`,
    });
  });

test("partial stale cost override warning does not claim YAML replaced valid entries", async ({
  page,
}) => {
  const snapshot = {
    version: 7,
    source: "console",
    cost_adjustments: { discounts: { global: 0.1 }, margins: {} },
    base: { discounts: {}, margins: {} },
    override_ignored: "entries for removed providers are left out",
    editable: true,
  };
  await open(page, {
    config: {
      features: { ...fixtures.config.features, cost_adjustments: true },
    },
    routes: {
      "/cost-adjustments": (route) => route.fulfill({ json: snapshot }),
    },
  });
  await go(page, "Settings & sources");
  await openSettingsGroup(page, "Cost attribution");
  const panel = page.getByRole("region", { name: "Discounts and margins" });
  await expect(panel).toContainText("Console override");
  await expect(panel.getByRole("alert")).toContainText(
    "Saved override needs attention",
  );
  await expect(panel.getByRole("alert")).not.toContainText("the YAML does");
  await expect(panel).toContainText("10");
});
