import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const snapshot = {
  backend: "postgres",
  policies: [
    {
      alias: "chat-default",
      enabled: true,
      ttl_ms: 3600000,
      mode: "semantic",
      embedding_model: "research-embedding",
      threshold: 0.92,
      scope: "key",
      entries: 12,
    },
  ],
};

// The chat cache on the Redis cache backend keeps no inventory.
const redisSnapshot = {
  ...snapshot,
  backend: "redis",
  entries_known: false,
  policies: [{ ...snapshot.policies[0], entries: -1 }],
};

async function mockSemanticCache(page, { viewer = false, redis = false } = {}) {
  const config = structuredClone(fixtures.config);
  if (config.infrastructure)
    config.infrastructure = {
      ...config.infrastructure,
      parameter_catalog: structuredClone(catalog),
    };
  config.features.semantic_cache = true;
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
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      search: url.search,
      method: req.method(),
      headers: req.headers(),
      body: req.postDataJSON(),
    });
    if (path === "/semantic-cache") {
      await route.fulfill({
        json: redis
          ? req.method() === "DELETE"
            ? { ...redisSnapshot, purged: -1, inactive_purge: "failed" }
            : redisSnapshot
          : req.method() === "DELETE"
            ? {
                ...snapshot,
                purged: 12,
                policies: [{ ...snapshot.policies[0], entries: 0 }],
              }
            : snapshot,
      });
      return;
    }
    if (req.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic writes are blocked" } },
      });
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
  test(`chat cache policy and status are usable at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const requests = await mockSemanticCache(page);
    await navigate(page, "Providers");
    // Cache and resilience are tabs of Providers.
    if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
      await page.getByRole("tab", { name: "Cache", exact: true }).click();
    const panel = page.getByRole("region", {
      name: "Chat answer cache",
      exact: true,
    });
    await expect(panel.getByText(/shared by every replica/)).toBeVisible();
    await expect(panel.getByText(/12 live entries/)).toBeVisible();
    await expect(
      panel.getByText(/by meaning with research-embedding ≥ 0.92/),
    ).toBeVisible();
    await panel
      .getByRole("button", {
        name: "Purge chat cache of chat-default",
        exact: true,
      })
      .click();
    await expect(panel.getByText(/12 entries purged/)).toBeVisible();
    const purge = requests.find(
      (r) => r.path === "/semantic-cache" && r.method === "DELETE",
    );
    expect(purge.search).toBe("?model=chat-default");
    expect(purge.headers["x-csrf-token"]).toBe("synthetic-csrf");

    await navigate(page, "Model catalog");
    await page
      .getByRole("button", { name: "Edit routing", exact: true })
      .first()
      .click();
    const fields = page.getByRole("group", {
      name: "Chat answer cache policy",
      exact: true,
    });
    await fields
      .getByLabel("Configure chat answer cache", { exact: true })
      .check();
    await fields.getByLabel("Chat cache TTL", { exact: true }).fill("2h");
    await fields
      .getByLabel("Cache embedding model", { exact: true })
      .selectOption("research-embedding");
    const threshold = fields.getByLabel("Similarity threshold", {
      exact: true,
    });
    await expect(threshold).toHaveValue("0.95");
    await threshold.fill("0.92");
    await fields
      .getByLabel("Cache scope", { exact: true })
      .selectOption("team");
    expect(
      await page
        .locator(".editor")
        .evaluate((e) => e.scrollWidth <= e.clientWidth + 1),
    ).toBe(true);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(
      page.getByText("Synthetic writes are blocked", { exact: true }),
    ).toBeVisible();
    const write = requests.find(
      (r) => r.method === "PUT" && r.path.startsWith("/models/"),
    );
    expect(write.body.model.semantic_cache).toEqual({
      enabled: true,
      ttl: "2h",
      embedding_model: "research-embedding",
      threshold: 0.92,
      scope: "team",
    });
    // Back to exact only drops the threshold, which the API would refuse.
    await fields
      .getByLabel("Cache embedding model", { exact: true })
      .selectOption("");
    await expect(
      fields.getByLabel("Similarity threshold", { exact: true }),
    ).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
}

test("viewer sees chat cache status without purge", async ({ page }) => {
  await mockSemanticCache(page, { viewer: true });
  await navigate(page, "Providers");
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
    await page.getByRole("tab", { name: "Cache", exact: true }).click();
  const panel = page.getByRole("region", {
    name: "Chat answer cache",
    exact: true,
  });
  await expect(panel.getByText(/12 live entries/)).toBeVisible();
  await expect(
    panel.getByRole("button", { name: /Purge chat cache/ }),
  ).toHaveCount(0);
});

for (const n of [0, 8000, 8001])
  test(`V7 continuous threshold and raw max input ${n}`, async ({ page }) => {
    const calls = await mockSemanticCache(page);
    await navigate(page, "Model catalog");
    await page
      .getByRole("button", { name: "Edit routing", exact: true })
      .first()
      .click();
    const fields = page.getByRole("group", {
      name: "Chat answer cache policy",
      exact: true,
    });
    await fields
      .getByLabel("Configure chat answer cache", { exact: true })
      .check();
    await fields
      .getByLabel("Cache embedding model", { exact: true })
      .selectOption("research-embedding");
    const threshold = fields.getByLabel("Similarity threshold", {
      exact: true,
    });
    await expect(threshold).toHaveAttribute("step", "any");
    await threshold.fill("0.955");
    const max = fields.getByLabel("Maximum embedding input characters", {
      exact: true,
    });
    await max.fill(String(n));
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    if (n === 8001) {
      expect(calls.some((r) => r.method === "PUT")).toBe(false);
      await expect(max).toHaveValue("8001");
    } else {
      await expect(
        page.getByText("Synthetic writes are blocked", { exact: true }),
      ).toBeVisible();
      const write = calls.find((r) => r.method === "PUT");
      expect(write.body.model.semantic_cache.threshold).toBe(0.955);
      expect(write.body.model.semantic_cache.max_input_chars).toBe(n);
    }
  });

test("chat cache on Redis shows unknown counts and a generation purge", async ({
  page,
}) => {
  await mockSemanticCache(page, { redis: true });
  await navigate(page, "Providers");
  if (await page.getByRole("tab", { name: "Cache", exact: true }).count())
    await page.getByRole("tab", { name: "Cache", exact: true }).click();
  const panel = page.getByRole("region", {
    name: "Chat answer cache",
    exact: true,
  });
  await expect(panel.getByText(/Redis cache backend/)).toBeVisible();
  await expect(panel.getByText(/entry counts unknown/)).toBeVisible();
  await expect(panel.getByText(/live entries/)).toHaveCount(0);
  await panel
    .getByRole("button", {
      name: "Purge chat cache of chat-default",
      exact: true,
    })
    .click();
  await expect(panel.getByText(/old entries are no longer read/)).toBeVisible();
  await expect(panel.getByRole("alert")).toContainText(
    "other chat cache backend could not be purged",
  );
  await expect(panel.getByText(/-1/)).toHaveCount(0);
});

test("the chat cache policy saves sharing past the team", async ({ page }) => {
  const requests = await mockSemanticCache(page);
  await navigate(page, "Model catalog");
  await page
    .getByRole("button", { name: "Edit routing", exact: true })
    .first()
    .click();
  const fields = page.getByRole("group", {
    name: "Chat answer cache policy",
    exact: true,
  });
  await fields
    .getByLabel("Configure chat answer cache", { exact: true })
    .check();
  await fields.getByLabel("Chat cache TTL", { exact: true }).fill("2h");
  await expect(fields).toContainText(
    "Sharing past the team needs chat_cache_cross_tenant",
  );
  await fields
    .getByLabel("Cache sharing past the team", { exact: true })
    .selectOption("organization");
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  }
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect(
    page.getByText("Synthetic writes are blocked", { exact: true }),
  ).toBeVisible();
  const write = requests.find(
    (r) => r.method === "PUT" && r.path.startsWith("/models/"),
  );
  expect(write.body.model.semantic_cache.share).toBe("organization");
  await fields
    .getByLabel("Cache sharing past the team", { exact: true })
    .selectOption("");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  const writes = requests.filter(
    (r) => r.method === "PUT" && r.path.startsWith("/models/"),
  );
  await expect
    .poll(() => requests.filter((r) => r.method === "PUT").length)
    .toBe(2);
  expect(
    "share" in
      requests.filter((r) => r.method === "PUT")[1].body.model.semantic_cache,
  ).toBe(false);
  void writes;
});
