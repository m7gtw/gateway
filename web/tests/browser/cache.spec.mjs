import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

async function mockCache(
  page,
  { disabled = false, viewer = false, unavailable = false, ping = null } = {},
) {
  const config = structuredClone(fixtures.config);
  if (config.infrastructure)
    config.infrastructure = {
      ...config.infrastructure,
      parameter_catalog: structuredClone(catalog),
    };
  config.features.exact_cache = !disabled;
  config.models[0].capabilities = ["embeddings", "moderations"];
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  }
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      method: req.method(),
      headers: req.headers(),
      body: req.postDataJSON(),
    });
    if (ping && req.method() === "POST" && path === "/cache/ping") {
      await route.fulfill({
        status: ping.status === "healthy" ? 200 : 503,
        json: ping,
      });
      return;
    }
    if (req.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic cache writes are blocked" } },
      });
      return;
    }
    if (path === "/cache") {
      await route.fulfill(
        unavailable
          ? {
              status: 503,
              json: { error: { message: "Synthetic unavailable" } },
            }
          : {
              json: {
                scope: "process",
                process_instance_id: "synthetic-cache-process",
                observed_at: "2026-10-23T22:00:00Z",
                entries: 2,
                accounted_bytes: 1200,
                max_bytes: 33554432,
                max_entries: 256,
                max_response_bytes: 65536,
                counters: {
                  hits: 7,
                  misses: 3,
                  stores: 2,
                  evictions: 1,
                  expired: 0,
                  purges: 0,
                  resets: 1,
                },
                policies: [
                  { alias: "research-embedding", enabled: true, ttl_ms: 30000 },
                ],
              },
            },
      );
      return;
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/keys"
                ? { data: fixtures.keys }
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : path === "/users"
                    ? { data: fixtures.users }
                    : path === "/routing-status"
                      ? {
                          scope: "process",
                          process_instance_id: "synthetic-routing",
                          aliases: [],
                          destinations: [],
                          totals: { in_flight: 0, queued: 0 },
                        }
                      : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return requests;
}
async function navigate(page, label) {
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await open.isVisible()) await open.click();
  await page.getByRole("button", { name: label, exact: true }).click();
}
for (const width of [1440, 390]) {
  test(`exact cache policy and status are usable at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const requests = await mockCache(page);
    await navigate(page, "Providers");
    // Cache and resilience are tabs of Providers.
    if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
      await page.getByRole("tab", { name: "Cache", exact: true }).click();
    const panel = page.getByRole("region", {
      name: "Exact response cache",
      exact: true,
    });
    await expect(panel.getByText(/2\/256 entries/)).toBeVisible();
    await expect(
      panel.getByText("research-embedding", { exact: true }),
    ).toBeVisible();
    const button = panel.getByRole("button", {
      name: "Purge cache",
      exact: true,
    });
    expect(
      await button.evaluate((e) => getComputedStyle(e).borderRadius),
    ).not.toBe("0px");
    await button.click();
    await panel
      .getByRole("button", { name: "Confirm cache purge", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Synthetic cache writes are blocked",
    );
    const purge = requests.find(
      (r) => r.path === "/cache" && r.method === "DELETE",
    );
    expect(purge.headers["x-csrf-token"]).toBe("synthetic-csrf");
    await navigate(page, "Model catalog");
    await editModel(page);
    await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Caching");
    const fields = page.getByRole("group", {
      name: "Exact response cache policy",
      exact: true,
    });
    await fields
      .getByLabel("Configure exact cache policy", { exact: true })
      .check();
    await fields.getByLabel("Cache TTL", { exact: true }).fill("45s");
    await expect(
      fields.getByLabel("Enable cache for this alias", { exact: true }),
    ).toBeChecked();
    expect(
      await formDialog(page, /^(Create model|Edit .+)$/).evaluate(
        (e) => e.scrollWidth <= e.clientWidth + 1,
      ),
    ).toBe(true);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(
      page.getByText("Synthetic cache writes are blocked", { exact: true }),
    ).toBeVisible();
    const write = requests.find(
      (r) => r.method === "PUT" && r.path.startsWith("/models/"),
    );
    expect(write.body.model.cache).toEqual({ enabled: true, ttl: "45s" });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
}
test("disabled exact cache hides status and never fetches memory observations", async ({
  page,
}) => {
  const requests = await mockCache(page, { disabled: true });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
    await page.getByRole("tab", { name: "Cache", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Exact response cache", exact: true }),
  ).toHaveCount(0);
  expect(requests.some((r) => r.path === "/cache")).toBe(false);
});
test("viewer can inspect cache status but cannot purge", async ({ page }) => {
  await mockCache(page, { viewer: true });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
    await page.getByRole("tab", { name: "Cache", exact: true }).click();
  const panel = page.getByRole("region", {
    name: "Exact response cache",
    exact: true,
  });
  await expect(panel.getByText(/2\/256 entries/)).toBeVisible();
  await expect(
    panel.getByRole("button", { name: "Purge cache", exact: true }),
  ).toHaveCount(0);
});
test("cache status unavailable is explicit and does not invent empty memory", async ({
  page,
}) => {
  await mockCache(page, { unavailable: true });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
    await page.getByRole("tab", { name: "Cache", exact: true }).click();
  const panel = page.getByRole("region", {
    name: "Exact response cache",
    exact: true,
  });
  await expect(panel.getByRole("alert")).toContainText("Synthetic unavailable");
  await expect(panel.getByText(/0\/256/)).toHaveCount(0);
});

// The health check lists each step; a 503 still shows its report.
for (const [status, checks] of [
  [
    "healthy",
    [
      { name: "ping", ok: true, latency_ms: 1 },
      { name: "generation", ok: true, latency_ms: 2 },
      { name: "write", ok: true, latency_ms: 1 },
      { name: "read", ok: true, latency_ms: 1 },
      { name: "compare_and_swap", ok: true, latency_ms: 3 },
    ],
  ],
  ["unhealthy", [{ name: "ping", ok: false, latency_ms: 50 }]],
])
  test(`cache ping shows a ${status} report step by step`, async ({ page }) => {
    const requests = await mockCache(page, {
      ping: {
        status,
        backend: "redis",
        checks,
        checked_at: "2026-10-27T04:00:00Z",
      },
    });
    await navigate(page, "Providers");
    if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
      await page.getByRole("tab", { name: "Cache", exact: true }).click();
    const panel = page.locator('[aria-label="Cache health check"]');
    await panel.getByRole("button", { name: "Ping cache" }).click();
    await expect(panel.getByRole("status")).toHaveText(
      `${status === "healthy" ? "Healthy" : "Unhealthy"} · redis`,
    );
    await expect(panel.locator(".cache-ping-steps li")).toHaveCount(
      checks.length,
    );
    await expect(panel.locator(".cache-ping-steps li").first()).toContainText(
      `${checks[0].ok ? "✓" : "✗"} Ping`,
    );
    const call = requests.find((r) => r.path === "/cache/ping");
    expect(call.method).toBe("POST");
    expect(call.headers["x-csrf-token"]).toBe("synthetic-csrf");
  });

test("V7 exact cache creation uses an explicit draft TTL and selected-backend copy", async ({
  page,
}) => {
  const calls = await mockCache(page);
  await navigate(page, "Model catalog");
  await editModel(page);
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Caching");
  const fields = page.getByRole("group", {
    name: "Exact response cache policy",
    exact: true,
  });
  await fields
    .getByLabel("Configure exact cache policy", { exact: true })
    .check();
  await expect(fields.getByLabel("Cache TTL", { exact: true })).toHaveValue(
    "30s",
  );
  await expect(fields).toContainText("selected memory or remote backend");
  await fields.getByLabel("Cache TTL", { exact: true }).fill("");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  expect(calls.some((r) => r.method === "PUT")).toBe(false);
});
