import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

async function open(page, { enabled = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  Object.assign(config.features, {
    adaptive_routing: enabled,
    latency_routing: false,
    weighted_routing: false,
    destination_limits: false,
  });
  config.models[0].capabilities = ["chat"];
  config.models[0].targets = [
    { provider: "openai", model: "first" },
    { provider: "openai", model: "second" },
  ];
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
    if (path === "/routing-status")
      data = {
        scope: "process",
        process_instance_id: "synthetic-adaptive",
        observed_at: "2026-11-14T00:00:00Z",
        aliases: [],
        destinations: [],
        totals: {
          in_flight: 0,
          queued: 0,
          overflow: 0,
          timeouts: 0,
          canceled: 0,
        },
        adaptive_routing: true,
        adaptive: [
          {
            alias: "chat-default",
            history: 50,
            failure_threshold: 3,
            cooldown: "30s",
            decisions: 12,
            targets: [
              {
                index: 0,
                provider_id: "openai",
                model_id: "first",
                outcomes: 6,
                failures: 3,
                failure_share: 0.5,
                consecutive_failures: 3,
                cooling_until: "2026-11-14T00:00:30Z",
                keys_exhausted: false,
                in_flight: 0,
                header_latency_ms: null,
                selected: 2,
                recovery_trial_until: null,
              },
              {
                index: 1,
                provider_id: "openai",
                model_id: "second",
                outcomes: 9,
                failures: 0,
                failure_share: 0,
                consecutive_failures: 0,
                cooling_until: null,
                keys_exhausted: true,
                in_flight: 1,
                header_latency_ms: 42.4,
                selected: 10,
                recovery_trial_until: null,
              },
            ],
            recent_decisions: [
              {
                at: "2026-11-14T00:00:01Z",
                target: 1,
                reason: "best_health",
                eligible: 2,
                cooling: 1,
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
  test(`adaptive routing editor and observations at ${width}px`, async ({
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
    const region = page.getByRole("region", {
      name: "Adaptive routing observations",
    });
    await expect(region).toContainText("cooling until 2026-11-14T00:00:30Z");
    await expect(region).toContainText("every key cooling");
    await expect(region).toContainText("42 ms");
    await expect(region).toContainText("best health");
    await navigate(page, "Model catalog");
    await editModel(page);
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Routing and health",
    );
    const group = page.getByRole("group", { name: "Adaptive routing policy" });
    await group.getByLabel("Configure adaptive routing policy").check();
    await group.getByLabel("Outcomes kept per target").fill("120");
    await group.getByLabel("Consecutive failures before cooldown").fill("4");
    await group.getByLabel("Cooldown duration", { exact: true }).fill("90s");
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
    expect(write.body.model.adaptive_routing).toEqual({
      history: 120,
      failure_threshold: 4,
      cooldown: "90s",
    });
    // An out-of-range cooldown is refused before any write.
    const writes = calls.filter((c) => c.method === "PUT").length;
    await group.getByLabel("Cooldown duration", { exact: true }).fill("11m");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "cooldown from 1s to 10m",
    );
    expect(calls.filter((c) => c.method === "PUT").length).toBe(writes);
    expect(errors).toEqual([]);
  });

test("adaptive flag off hides the editor section and observations", async ({
  page,
}) => {
  const calls = await open(page, { enabled: false });
  await navigate(page, "Model catalog");
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Routing and health",
  );
  await expect(
    page.getByRole("group", { name: "Adaptive routing policy" }),
  ).toHaveCount(0);
  expect(calls.some((c) => c.path === "/routing-status")).toBe(false);
});
