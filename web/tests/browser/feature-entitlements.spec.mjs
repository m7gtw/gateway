import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, revealHelp } from "./fixtures.mjs";
const metadata = (id, group, scope = "tenant", enterprise = false) => ({
  id,
  group,
  scope,
  description: `Synthetic ${id} capability`,
  enforcement: scope === "tenant" ? "route" : "operator_control",
  enterprise,
  license_available: false,
});
const initial = () => ({
  base_fingerprint: "a".repeat(64),
  rights: ["exact_cache", "semantic_cache", "chat_completions", "auto_routing"],
  team_bindings: [],
  plans: [
    {
      id: "starter",
      name: "Starter",
      rights: ["exact_cache", "semantic_cache"],
      disabled: false,
      source: "console",
      version: 3,
    },
  ],
  feature_catalog: [
    metadata("exact_cache", "Cache"),
    metadata("semantic_cache", "Cache", "tenant", true),
    metadata("chat_completions", "Inference"),
    metadata("auto_routing", "Routing", "tenant", true),
    metadata("guardrails", "Security", "operator"),
    metadata("budget_limits", "Governance", "operator"),
  ],
});
async function setup(
  page,
  {
    enabled = true,
    malformed = false,
    role = "admin",
    conflict = false,
    mutationGate,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.admin_user_id = "synthetic-feature-admin";
  config.features.plan_entitlements = true;
  config.features.entitlement_management = true;
  config.features.feature_plan_entitlements = enabled;
  if (role === "admin") config.permissions.push("entitlements:manage");
  else config.permissions = ["session:read", "config:read", "analytics:read"];
  let catalog = initial();
  if (malformed) catalog.feature_catalog[0].scope = "unknown";
  const writes = [],
    reads = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = JSON.parse(req.postData() || "null");
      writes.push({ path, body });
      if (path !== "/entitlements/plans")
        return route.fulfill({ status: 405, json: {} });
      if (mutationGate) {
        mutationGate.enter();
        await mutationGate.wait;
      }
      if (conflict)
        return route.fulfill({
          status: 409,
          json: {
            error: { message: "Plan changed; review the original version" },
          },
        });
      catalog.plans = [
        { ...body.plan, version: body.version + 1, source: "console" },
      ];
      return route.fulfill({ status: 204 });
    }
    reads.push(path);
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/entitlements"
                ? catalog
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : { items: [] },
    });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  const menu = page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Plans & entitlements", exact: true });
  if (role === "admin") {
    await menu.click();
    if (await nav.isVisible()) {
      await expect(nav).toHaveAttribute("aria-expanded", "false");
      await expect
        .poll(() =>
          page
            .locator(".sidebar")
            .evaluate((el) => el.getBoundingClientRect().right),
        )
        .toBeLessThanOrEqual(0);
    }
  }
  return { writes, reads, menu };
}
for (const width of [1440, 390])
  test(`feature applicability and license-limited rights at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const state = await setup(page);
    await page
      .locator("summary")
      .filter({ hasText: "Feature catalog and refresh" })
      .click();
    const panel = page.getByRole("region", {
      name: "Feature applicability catalog",
    });
    await expect(
      panel.getByRole("heading", { name: "Feature applicability" }),
    ).toBeVisible();
    await panel
      .getByRole("combobox", { name: "Feature applicability", exact: true })
      .selectOption("operator");
    await expect(panel.locator("code")).toHaveText([
      "guardrails",
      "budget_limits",
    ]);
    await expect(panel.getByRole("checkbox")).toHaveCount(0);
    await panel
      .getByLabel("Search features", { exact: true })
      .fill("guardrail");
    await expect(panel.locator("code")).toHaveText(["guardrails"]);
    await page
      .locator('tr:has(strong[title="starter"])')
      .getByRole("button", { name: /^Manage / })
      .click();
    await page
      .getByRole("button", { name: "Edit plan starter", exact: true })
      .click();
    const editor = formDialog(page, /^(New|Edit) plan$/);
    await expect(
      editor.getByLabel("auto_routing", { exact: true }),
    ).toBeDisabled();
    await expect(editor.locator(".entitlement-right-option").first()).toHaveCSS(
      "display",
      "flex",
    );

    await expect(
      editor.getByLabel("semantic_cache", { exact: true }),
    ).toBeEnabled();
    await editor.getByLabel("semantic_cache", { exact: true }).uncheck();
    await editor.getByLabel("chat_completions", { exact: true }).check();
    await editor.getByLabel("Search plan rights", { exact: true }).fill("chat");
    await expect(editor.getByRole("checkbox")).toHaveCount(1); // the status fold stays closed
    await editor.getByLabel("Search plan rights", { exact: true }).clear();
    await expect
      .poll(() =>
        page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
      )
      .toBe(true);
    await page.screenshot({
      path: `test-results/feature-entitlements-${width}.png`,
      fullPage: true,
    });
    await editor
      .getByRole("button", { name: "Save plan", exact: true })
      .click();
    await expect(editor).toHaveCount(0);
    expect(state.writes).toEqual([
      {
        path: "/entitlements/plans",
        body: {
          plan: {
            id: "starter",
            name: "Starter",
            rights: ["exact_cache", "chat_completions"],
            disabled: false,
          },
          version: 3,
          base_fingerprint: "a".repeat(64),
        },
      },
    ]);
  });
test("feature flag off keeps the legacy profile visible and reports extra rights dormant", async ({
  page,
}) => {
  await setup(page, { enabled: false });
  await page.locator(".page-heading .help-tip-button").click();
  await expect(
    page.getByText(
      "Enable tenant feature enforcement to activate additional rights.",
      { exact: false },
    ),
  ).toBeVisible();
  await page
    .locator('tr:has(strong[title="starter"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page.getByRole("button", { name: "Edit plan starter" }).click();
  await expect(
    formDialog(page, /^(New|Edit) plan$/).getByLabel("exact_cache", {
      exact: true,
    }),
  ).toBeEnabled();
});
test("malformed applicability metadata fails closed rather than showing a plan editor", async ({
  page,
}) => {
  await setup(page, { malformed: true });
  await expect(page.getByRole("alert")).toContainText(
    "Invalid entitlement catalog",
  );
  await expect(
    page.getByRole("button", { name: "Create plan", exact: true }),
  ).toHaveCount(0);
});
test("new feature grant conflict retains reviewed version and selected rights", async ({
  page,
}) => {
  const state = await setup(page, { conflict: true });
  await page
    .locator('tr:has(strong[title="starter"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page.getByRole("button", { name: "Edit plan starter" }).click();
  const editor = formDialog(page, /^(New|Edit) plan$/);
  await editor.getByLabel("chat_completions", { exact: true }).check();
  await editor.getByRole("button", { name: "Save plan", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("Plan changed");
  await expect(
    editor.getByLabel("chat_completions", { exact: true }),
  ).toBeChecked();
  await expect(editor).toContainText("Reviewing version 3");
  expect(state.writes[0].body.version).toBe(3);
});
test("viewer cannot access plan feature controls or request the private catalog", async ({
  page,
}) => {
  const state = await setup(page, { role: "viewer" });
  await expect(state.menu).toHaveCount(0);
  expect(state.reads).not.toContain("/entitlements");
});

test("feature ceiling context change invalidates a held mutation reply", async ({
  page,
}) => {
  let enter, release;
  const entered = new Promise((resolve) => {
      enter = resolve;
    }),
    held = new Promise((resolve) => {
      release = resolve;
    });
  await setup(page, { conflict: true, mutationGate: { enter, wait: held } });
  await page
    .locator('tr:has(strong[title="starter"])')
    .getByRole("button", { name: /^Manage / })
    .click();
  await page.getByRole("button", { name: "Edit plan starter" }).click();
  const editor = formDialog(page, /^(New|Edit) plan$/);
  await editor.getByRole("button", { name: "Save plan", exact: true }).click();
  await entered;
  try {
    await page.evaluate(() => {
      const node = document.querySelector(".content");
      let fiber =
        node[Object.keys(node).find((key) => key.startsWith("__reactFiber$"))];
      while (fiber) {
        let hook = fiber.memoizedState;
        while (hook && typeof hook === "object") {
          const config = hook.memoizedState;
          if (
            config?.features?.entitlement_management &&
            hook.queue?.dispatch
          ) {
            hook.queue.dispatch({
              ...config,
              features: {
                ...config.features,
                feature_plan_entitlements: false,
              },
            });
            return;
          }
          hook = hook.next;
        }
        fiber = fiber.return;
      }
      throw Error("Synthetic feature context not found");
    });
    await expect(editor).toHaveCount(0);
    release();
    await expect(
      await revealHelp(
        page,
        "Enable tenant feature enforcement to activate additional rights.",
      ),
    ).toBeVisible();
    await expect(page.getByRole("alert")).toHaveCount(0);
  } finally {
    release();
  }
});
