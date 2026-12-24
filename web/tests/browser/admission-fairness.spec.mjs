import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

function routingStatus() {
  return {
    scope: "process",
    process_instance_id: "synthetic-fairness",
    observed_at: "2026-11-17T00:00:00Z",
    aliases: [],
    destinations: [
      {
        destination_id: "b".repeat(64),
        provider_id: "openai",
        model_id: "first",
        observed: true,
        retired: false,
        max_concurrency: 4,
        queue_capacity: 8,
        queue_timeout_ms: 1000,
        in_flight: 4,
        queued: 3,
        counters: {
          admitted: 30,
          overflow: 2,
          displaced: 5,
          timeouts: 0,
          canceled: 0,
          removed: 0,
        },
        fairness_by: "team",
        tenants: [
          {
            tenant: "team-noisy",
            weight: 1,
            queued: 2,
            admitted: 20,
            overflow: 2,
            displaced: 5,
            timeouts: 0,
            wait_max_ms: 900,
          },
          {
            tenant: "team-quiet",
            weight: 3,
            queued: 1,
            admitted: 10,
            overflow: 0,
            displaced: 0,
            timeouts: 0,
            wait_max_ms: 40,
          },
        ],
      },
    ],
    totals: { in_flight: 4, queued: 3, overflow: 2, timeouts: 0, canceled: 0 },
  };
}

async function open(page, { enabled = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  Object.assign(config.features, {
    destination_limits: true,
    admission_fairness: enabled,
    weighted_routing: false,
    adaptive_routing: false,
    latency_routing: false,
    routing_affinity: false,
  });
  config.models[0].capabilities = ["chat"];
  config.models[0].targets = [{ provider: "openai", model: "first" }];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: req.method(), body: req.postDataJSON() });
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
  test(`admission fairness editor and tenant rows at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const calls = await open(page);
    await navigate(page, "Providers");
    if (
      await page.getByRole("tab", { name: "Resilience", exact: true }).count()
    )
      await page.getByRole("tab", { name: "Resilience", exact: true }).click();
    await expect(page.getByText("Fair by team:")).toContainText(
      "team-quiet ×3 10 admitted, 1 waiting, 0 overflow, 0 displaced",
    );
    await expect(page.getByText("5 displaced").first()).toBeVisible();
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
    await page.getByLabel("Configure destination admission").first().check();
    const fair = page.getByLabel("Tenant fairness").first();
    await fair.getByLabel("Share the queue fairly across tenants").check();
    await fair.getByRole("combobox").selectOption("organization");
    await fair
      .getByLabel("Weights (one tenant=weight per line)")
      .fill("org-gold=3\norg-silver=2");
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
    expect(write.body.model.targets[0].admission.fairness).toEqual({
      by: "organization",
      weights: { "org-gold": 3, "org-silver": 2 },
    });
    // An out-of-range weight is refused before any write.
    const writes = calls.filter((c) => c.method === "PUT").length;
    await fair
      .getByLabel("Weights (one tenant=weight per line)")
      .fill("org-gold=300");
    await expect(fair.getByRole("alert")).toContainText("weight of 1–100");
    expect(calls.filter((c) => c.method === "PUT").length).toBe(writes);
    expect(errors).toEqual([]);
  });

test("fairness flag off hides the editor fields", async ({ page }) => {
  await open(page, { enabled: false });
  await navigate(page, "Model catalog");
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Routing and health",
  );
  await page.getByLabel("Configure destination admission").first().check();
  await expect(page.getByLabel("Tenant fairness")).toHaveCount(0);
});
