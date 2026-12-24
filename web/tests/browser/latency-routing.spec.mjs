import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { controlHeight, fixtures, editModel, openFold } from "./fixtures.mjs";
async function open(
  page,
  { enabled = true, existing = false, viewer = false, invalid = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  config.features.latency_routing = enabled;
  config.features.weighted_routing = false;
  config.features.destination_limits = false;
  // The routing panel also opens for routing_strategies alone.
  config.features.routing_strategies = false;
  config.models[0].capabilities = ["chat", "embeddings"];
  config.models[0].targets = [
    { provider: "openai", model: "first" },
    { provider: "openai", model: "second" },
  ];
  if (existing)
    config.models[0].latency_routing = { max_age: "30s", probe_every: 5 };
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  }
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({
      path,
      method: req.method(),
      body: req.postDataJSON(),
      csrf: req.headers()["x-csrf-token"],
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
    if (path === "/routing-status")
      data = {
        scope: "process",
        process_instance_id: "synthetic-latency",
        observed_at: "2026-10-24T00:00:00Z",
        aliases: [],
        destinations: [],
        totals: {
          in_flight: 0,
          queued: 0,
          overflow: 0,
          timeouts: 0,
          canceled: 0,
        },
        latency: [
          {
            alias: "chat-default",
            capability: "chat",
            max_age: "30s",
            probe_every: 5,
            selections: 8,
            targets: [
              {
                index: 0,
                provider_id: "openai",
                model_id: "first",
                known: true,
                header_latency_ms: 25,
                observed_at: "2026-10-24T00:00:00Z",
                samples: 4,
                selected: 7,
              },
              {
                index: 1,
                provider_id: "openai",
                model_id: "second",
                known: false,
                header_latency_ms: invalid ? 0 : null,
                observed_at: null,
                samples: 1,
                selected: 1,
              },
            ],
          },
        ],
      };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return calls;
}
async function navigate(page, label) {
  const button = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await button.isVisible()) await button.click();
  await page.getByRole("button", { name: label, exact: true }).click();
  if ((page.viewportSize()?.width || 1440) <= 768)
    await expect(button).toHaveAttribute("aria-expanded", "false");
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
  test(`latency fields and unknown scores at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const calls = await open(page);
    await navigate(page, "Providers");
    // Cache and resilience are tabs of Providers.
    if (
      await page.getByRole("tab", { name: "Resilience", exact: true }).count()
    )
      await page.getByRole("tab", { name: "Resilience", exact: true }).click();
    const region = page.getByRole("region", {
      name: "Passive latency observations",
    });
    await expect(region).toContainText("25.0 ms header score");
    await expect(region).toContainText("Unknown or expired header score");
    await expect(region).toContainText("excludes gateway queues");
    await navigate(page, "Model catalog");
    await editModel(page);
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Routing and health",
    );
    const group = page.getByRole("group", { name: "Latency routing policy" });
    await group.getByLabel("Configure latency routing policy").check();
    await group.getByLabel("Maximum sample age").fill("45s");
    await group.getByLabel("Probe every N selections").fill("12");
    const input = group.getByLabel("Maximum sample age");
    const minimum = await controlHeight(page);
    const themed = () =>
      input.evaluate((e, minimum) => {
        const s = getComputedStyle(e);
        const n = s.backgroundColor.match(/\d+/g)?.map(Number) || [];
        return (
          n.length >= 3 &&
          Math.max(...n.slice(0, 3)) < 90 &&
          parseFloat(s.height) >= minimum &&
          parseFloat(s.borderRadius) >= 7
        );
      }, minimum);
    expect(await themed()).toBe(true);
    await input.evaluate((e) => {
      e.style.backgroundColor = "white";
      e.style.borderRadius = "0";
    });
    expect(await themed()).toBe(false);
    await input.evaluate((e) => e.removeAttribute("style"));
    expect(await themed()).toBe(true);
    await expect
      .poll(() =>
        formDialog(page, /^(Create model|Edit .+)$/).evaluate(
          (e) => e.scrollWidth <= e.clientWidth + 1,
        ),
      )
      .toBe(true);
    await page.screenshot({
      path: `test-results/latency-routing-${width}.png`,
      fullPage: false,
    });
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    const write = calls.find((c) => c.method === "PUT");
    expect(write.body.model.latency_routing).toEqual({
      max_age: "45s",
      probe_every: 12,
    });
    expect(write.csrf).toBe("synthetic-csrf");
    await expect(group.getByLabel("Maximum sample age")).toHaveValue("45s");
  });
test("latency flag off preserves removable latent policy and suppresses status fetch", async ({
  page,
}) => {
  const calls = await open(page, { enabled: false, existing: true });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Routing & destination capacity" }),
  ).toHaveCount(0);
  expect(calls.some((c) => c.path === "/routing-status")).toBe(false);
  await navigate(page, "Model catalog");
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Routing and health",
  );
  const group = page.getByRole("group", { name: "Latency routing policy" });
  await expect(group).toContainText("stored policy is inactive");
  await group.getByLabel("Configure latency routing policy").uncheck();
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect(page.locator(".form-error")).toBeVisible();
  expect(
    calls.find((c) => c.method === "PUT").body.model.latency_routing,
  ).toBeUndefined();
});
test("viewer cannot mutate latency policy and malformed unknown score fails explicitly", async ({
  page,
}) => {
  await open(page, { viewer: true, existing: true, invalid: true });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  await expect(
    page
      .getByRole("region", { name: "Routing & destination capacity" })
      .getByRole("alert"),
  ).toContainText("Invalid process status response");
  await expect(
    page.getByRole("region", { name: "Passive latency observations" }),
  ).toHaveCount(0);
  await navigate(page, "Model catalog");
  await expect(
    page.getByRole("button", { name: "Edit routing", exact: true }),
  ).toHaveCount(0);
});

test("V6 latency draft uses explicit creation presets and rejects missing age", async ({
  page,
}) => {
  const calls = await open(page);
  await navigate(page, "Model catalog");
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Routing and health",
  );
  const group = page.getByRole("group", { name: "Latency routing policy" });
  await group.getByLabel("Configure latency routing policy").check();
  await expect(group.getByLabel("Maximum sample age")).toHaveValue("1m");
  await expect(group.getByLabel("Probe every N selections")).toHaveValue("10");
  await group.getByLabel("Maximum sample age").fill("");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  expect(calls.some((c) => c.method !== "GET")).toBe(false);
  await expect(group.getByLabel("Maximum sample age")).toHaveValue("");
});
