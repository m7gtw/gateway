import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

function routingStatus(mode = "shared") {
  return {
    scope: "process",
    process_instance_id: "synthetic-affinity",
    observed_at: "2026-11-17T00:00:00Z",
    aliases: [],
    destinations: [
      {
        destination_id: "a".repeat(64),
        provider_id: "openai",
        model_id: "first",
        observed: true,
        retired: false,
        max_concurrency: 8,
        queue_capacity: 0,
        queue_timeout_ms: 1000,
        in_flight: 2,
        remote_in_flight: 5,
        queued: 0,
        counters: {
          admitted: 9,
          overflow: 1,
          timeouts: 0,
          canceled: 0,
          removed: 0,
        },
      },
    ],
    totals: { in_flight: 2, queued: 0, overflow: 1, timeouts: 0, canceled: 0 },
    shared_routing_state: true,
    shared_state: {
      enabled: true,
      mode,
      ...(mode === "shared" ? {} : { reason: "store_timeout" }),
      replicas: mode === "shared" ? 2 : 0,
      last_sync_at: "2026-11-17T00:00:00Z",
      last_failure_at: mode === "shared" ? null : "2026-11-17T00:00:01Z",
      consecutive_failures: mode === "shared" ? 0 : 3,
      pending_pins: 4,
      sync_interval_ms: 1000,
      timeout_ms: 500,
      replica_ttl_ms: 10000,
      syncs: 120,
      failures: mode === "shared" ? 0 : 3,
      pins_written: 40,
      pins_read: 38,
      pins_dropped: 0,
    },
    routing_affinity: true,
    affinity: [
      {
        alias: "chat-default",
        mode: "session",
        header: "X-Gateway-Session-Id",
        ttl_seconds: 3600,
        max_entries: 10000,
        entries: 42,
        hits: 310,
        misses: 57,
        moves: 3,
        evictions: 0,
        expired: 12,
      },
    ],
  };
}

async function open(page, { enabled = true, status = routingStatus } = {}) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  Object.assign(config.features, {
    routing_affinity: enabled,
    shared_routing_state: enabled,
    adaptive_routing: false,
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
    if (path === "/routing-status") data = status();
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

async function openRouting(page) {
  await navigate(page, "Providers");
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
}

for (const width of [1440, 390])
  test(`routing affinity editor and pins at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const calls = await open(page);
    await openRouting(page);
    const region = page.getByRole("region", { name: "Routing affinity pins" });
    await expect(region).toContainText(
      "by session header X-Gateway-Session-Id",
    );
    await expect(region).toContainText("42/10000 pins");
    await expect(region).toContainText("lifetime 1h");
    await expect(region).toContainText("3 moved");
    const shared = page.getByRole("region", { name: "Shared routing state" });
    await expect(shared).toContainText("Shared · 2 other replicas");
    await expect(shared).toContainText("Sync every 1000ms");
    await expect(page.getByText("(+5 on other replicas)")).toBeVisible();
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
    const group = page.getByRole("group", { name: "Routing affinity policy" });
    await group.getByLabel("Configure routing affinity").check();
    await group
      .getByRole("textbox", { name: "Session header" })
      .fill("X-Conversation-Id");
    await group.getByLabel("Pin lifetime after last use").fill("30m");
    await group.getByLabel("Pins per replica").fill("5000");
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
    expect(write.body.model.affinity).toEqual({
      mode: "session",
      header: "X-Conversation-Id",
      ttl: "30m",
      max_entries: 5000,
    });
    // Key mode drops the header; a credential header is refused first.
    const writes = calls.filter((c) => c.method === "PUT").length;
    await group
      .getByRole("textbox", { name: "Session header" })
      .fill("Authorization");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "not a credential or connection header",
    );
    await group.getByLabel("Pin lifetime after last use").fill("25h");
    await group.getByRole("combobox").selectOption("key");
    await expect(
      group.getByRole("textbox", { name: "Session header" }),
    ).toHaveCount(0);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText("1m to 24h");
    expect(calls.filter((c) => c.method === "PUT").length).toBe(writes);
    await group.getByLabel("Pin lifetime after last use").fill("");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect
      .poll(() => calls.filter((c) => c.method === "PUT").length)
      .toBe(writes + 1);
    expect(
      calls.filter((c) => c.method === "PUT").at(-1).body.model.affinity,
    ).toEqual({
      mode: "key",
      max_entries: 5000,
    });
    expect(errors).toEqual([]);
  });

test("affinity flag off hides the editor section and pins", async ({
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
    page.getByRole("group", { name: "Routing affinity policy" }),
  ).toHaveCount(0);
  expect(calls.some((c) => c.path === "/routing-status")).toBe(false);
});

test("shared routing state shows the local fallback and its reason", async ({
  page,
}) => {
  await open(page, { status: () => routingStatus("local_fallback") });
  await openRouting(page);
  const shared = page.getByRole("region", { name: "Shared routing state" });
  await expect(shared).toContainText(
    "Local fallback · the store answered too slowly",
  );
  await expect(shared).toContainText("3 in a row");
});
