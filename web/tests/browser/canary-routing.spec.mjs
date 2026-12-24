import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

function routingStatus() {
  return {
    scope: "process",
    process_instance_id: "synthetic-canary",
    observed_at: "2026-11-17T00:00:00Z",
    aliases: [],
    destinations: [],
    totals: { in_flight: 0, queued: 0, overflow: 0, timeouts: 0, canceled: 0 },
    canary_routing: true,
    canary: [
      {
        alias: "chat-default",
        enabled: true,
        target: 1,
        percent: 20,
        effective_percent: 0,
        sticky: "key",
        stable_requests: 400,
        stable_failures: 2,
        canary_requests: 40,
        canary_failures: 30,
        window_outcomes: 40,
        window_failures: 30,
        window_latency_ms: 812.4,
        auto_rollback: true,
        rolled_back: true,
        rolled_back_at: "2026-11-17T00:00:00Z",
        rollback_reason: "error_rate",
        rollback_stored: "stored",
        shadow: {
          target: 2,
          enabled: true,
          percent: 100,
          max_concurrency: 4,
          in_flight: 1,
          sent: 50,
          completed: 47,
          failed: 2,
          dropped: 3,
        },
      },
    ],
  };
}

const versions = [
  {
    alias: "chat-default",
    version: 3,
    source: "auto_rollback",
    actor: "system:canary_auto_rollback",
    request_id: "",
    control_version: 9,
    created_at: "2026-11-17T00:02:00Z",
    model: {
      id: "chat-default",
      targets: [{}, {}, {}],
      canary: { target: 1, percent: 0 },
    },
  },
  {
    alias: "chat-default",
    version: 2,
    source: "save",
    actor: "admin",
    request_id: "r2",
    control_version: 8,
    created_at: "2026-11-17T00:01:00Z",
    model: {
      id: "chat-default",
      targets: [{}, {}, {}],
      canary: { target: 1, percent: 20 },
    },
  },
  {
    alias: "chat-default",
    version: 1,
    source: "baseline",
    actor: "",
    request_id: "",
    control_version: 7,
    created_at: "2026-11-17T00:00:00Z",
    model: { id: "chat-default", targets: [{}, {}, {}] },
  },
];

async function open(page, { enabled = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  Object.assign(config.features, {
    canary_routing: enabled,
    canary_shadow: enabled,
    canary_auto_rollback: enabled,
    routing_versions: enabled,
    admin_model_editor: true,
    routing_affinity: false,
    adaptive_routing: false,
    latency_routing: false,
    weighted_routing: false,
    destination_limits: false,
  });
  config.models[0].capabilities = ["chat"];
  config.models[0].targets = [
    { provider: "openai", model: "stable" },
    { provider: "openai", model: "canary" },
    { provider: "openai", model: "shadow" },
  ];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: req.method(), body: req.postDataJSON() });
    if (req.method() === "POST" && path.endsWith("/rollback"))
      return route.fulfill({
        json: { version: config.version + 1, model: config.models[0] },
      });
    if (req.method() !== "GET")
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    let data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [] };
    if (path === "/routing-status") data = routingStatus();
    if (path.endsWith("/routing-versions"))
      data = { items: versions, retained: 50 };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { calls, config };
}

async function navigate(page, label) {
  const button = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await button.isVisible()) await button.click();
  await page.getByRole("button", { name: label, exact: true }).click();
  await expect
    .poll(() =>
      page
        .locator(".sidebar")
        .evaluate(
          (el) => innerWidth > 768 || el.getBoundingClientRect().right <= 1,
        ),
    )
    .toBe(true);
}

for (const width of [1440, 390])
  test(`canary editor, versions and status at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { calls, config } = await open(page);
    await navigate(page, "Providers");
    if (
      await page.getByRole("tab", { name: "Resilience", exact: true }).count()
    )
      await page.getByRole("tab", { name: "Resilience", exact: true }).click();
    const status = page.getByRole("region", { name: "Canary routing" });
    await expect(status).toContainText("chat-default · target #1 · 0% of 20%");
    await expect(status).toContainText(
      "Rolled back: error rate over its threshold · saved as a routing version",
    );
    await expect(status).toContainText("50 sent · 47 answered");
    await expect
      .poll(() =>
        page.evaluate(
          () =>
            document.documentElement.scrollWidth <=
            document.documentElement.clientWidth + 1,
        ),
      )
      .toBe(true);
    await navigate(page, "Model catalog");
    await editModel(page);
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Routing and health",
    );
    const group = page.getByRole("group", { name: "Canary routing policy" });
    await group.getByLabel("Configure a canary").check();
    await group.getByLabel("Canary target").selectOption("1");
    await group.getByLabel("Canary share (%)").fill("10");
    await group.getByLabel("Sticky by").selectOption("session");
    await group
      .getByRole("textbox", { name: "Session header" })
      .fill("X-Conversation-Id");
    await group.getByLabel("Copy requests to a shadow target").check();
    await group
      .getByRole("combobox", { name: /^Shadow target/ })
      .selectOption("2");
    await group.getByLabel("Shadow copies in flight").fill("2");
    await group.getByLabel("Roll back automatically").check();
    await group.getByLabel("Maximum error rate").fill("0.2");
    await group.getByLabel("Window", { exact: true }).fill("10m");
    await expect
      .poll(() =>
        formDialog(page, /^(Create model|Edit .+)$/).evaluate(
          (e) => e.scrollWidth <= e.clientWidth + 1,
        ),
      )
      .toBe(true);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    const write = calls.find((c) => c.method === "PUT");
    expect(write.body.model.canary).toEqual({
      target: 1,
      percent: 10,
      sticky: "session",
      header: "X-Conversation-Id",
      shadow: { target: 2, max_concurrency: 2 },
      auto_rollback: { max_error_rate: 0.2, window: "10m" },
    });
    // The same target as canary and shadow is refused before a write.
    const writes = calls.filter((c) => c.method === "PUT").length;
    await group
      .getByRole("combobox", { name: /^Shadow target/ })
      .selectOption("1");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "shadow target other than the canary",
    );
    expect(calls.filter((c) => c.method === "PUT").length).toBe(writes);
    // Versions: newest first, the current one without a button.
    await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
    const panel = page.getByRole("region", { name: "Routing versions" });
    await expect(panel).toContainText(
      "v3 · Automatic canary rollback · current",
    );
    await expect(panel).toContainText("canary #1 at 20%");
    await expect(
      panel.getByRole("button", { name: "Roll back to v3" }),
    ).toHaveCount(0);
    await panel.getByRole("button", { name: "Roll back to v2" }).click();
    await expect
      .poll(() => calls.find((c) => c.path.endsWith("/rollback")))
      .toBeTruthy();
    const rollback = calls.find((c) => c.path.endsWith("/rollback"));
    expect(rollback.path).toBe(
      "/models/chat-default/routing-versions/2/rollback",
    );
    expect(rollback.body).toEqual({ version: config.version });
    await expect(
      page.getByText("rolled back to routing version 2"),
    ).toBeVisible();
    expect(errors).toEqual([]);
  });

test("canary flags off hide the editor section, versions and status", async ({
  page,
}) => {
  const { calls } = await open(page, { enabled: false });
  await navigate(page, "Model catalog");
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Routing and health",
  );
  await expect(
    page.getByRole("group", { name: "Canary routing policy" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Routing versions" }),
  ).toHaveCount(0);
  expect(calls.some((c) => c.path.endsWith("/routing-versions"))).toBe(false);
});
