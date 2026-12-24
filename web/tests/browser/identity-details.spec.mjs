import { openManage } from "./row-menu.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
const specs = [
  {
    resource: "keys",
    menu: "Virtual keys",
    id: "key_synthetic",
    label: "Research key with a deliberately long display name",
    view: "View key",
    source: "console",
  },
  {
    resource: "teams",
    menu: "Teams",
    id: "team_synthetic",
    label: "Research platform and shared inference services",
    view: "View team",
    source: "console",
  },
  {
    resource: "users",
    menu: "Console users",
    id: "usr_synthetic",
    label: "Synthetic console user with a long display name",
    view: "View user",
  },
];
function entity(spec) {
  return spec.resource === "keys"
    ? {
        id: spec.id,
        alias: spec.label,
        principal: "synthetic-service-principal",
        team: "team_synthetic",
        kind: "service_account",
        source: "console",
        allowed_models: ["chat-default"],
        scopes: ["route:chat"],
        status: "active",
      }
    : spec.resource === "teams"
      ? {
          id: spec.id,
          name: spec.label,
          source: "console",
          version: 1,
          status: "active",
        }
      : {
          id: spec.id,
          name: spec.label,
          role: "viewer",
          team_ids: [],
          version: 1,
          created_at: "2026-10-24T10:00:00Z",
        };
}
function detail(spec) {
  const value = {
    kind: spec.resource,
    id: spec.id,
    from: "2026-10-24T00:00:00Z",
    to: "2026-10-24T01:00:00Z",
    policy: {
      state: spec.resource === "users" ? "console_role" : "configured",
      enforced: true,
      source: "console",
      allowed_models: ["chat-default"],
      scopes: ["route:chat"],
      console_permissions:
        spec.resource === "users" ? ["analytics:read", "logs:read"] : [],
      note: "Configured declarations only. Live authorization still applies.",
    },
    usage: {
      state: spec.resource === "users" ? "unavailable" : "available",
      recent_state: spec.resource === "users" ? "unavailable" : "available",
      note:
        spec.resource === "users"
          ? "Console users have no implicit ownership of inference keys."
          : "Persisted metadata only; missing usage is not proof of no traffic.",
      recent: [],
      has_more: false,
    },
    audit: {
      state: "available",
      items: [
        {
          at: "2026-10-24T00:30:00Z",
          source: "identity",
          action: "key.create",
          target_id: spec.id,
          actor: "usr_synthetic_admin",
          request_id: "synthetic-request-id-012345678901234567890123456789",
        },
      ],
      has_more: false,
      note: "Committed changes targeting this identity only.",
    },
    limits: {
      state: spec.resource === "users" ? "unavailable" : "available",
      rpm_state: "disabled",
      quotas_state: "disabled",
      note: "Direct policies only; not provider invoices.",
    },
    operational_gates: { chat: true, responses: false },
  };
  value[
    spec.resource === "keys"
      ? "key"
      : spec.resource === "teams"
        ? "team"
        : "user"
  ] = entity(spec);
  if (spec.resource !== "users") {
    value.usage.summary = {
      requests: 27,
      success: 26,
      errors: 1,
      average_latency_ms: 219.75,
      p95_latency_ms: 525,
      input_tokens: 8000,
      output_tokens: 1700,
      token_reports: 25,
      calls: 27,
    };
    value.usage.recent = [
      {
        at: value.from,
        request_id: "synthetic-request-id-012345678901234567890123456789",
        trace_id: "01234567890123456789012345678901",
        principal: "synthetic",
        key_id: "key_synthetic",
        team: "team_synthetic",
        operation: "chat",
        model: "chat-default",
        provider: "synthetic-provider",
        status: 200,
        duration_ms: 220,
      },
    ];
  }
  return value;
}
const bucket = (requests, tokens, saved_usd, unpriced_requests = 0) => ({
  requests,
  tokens,
  saved_usd,
  unpriced_requests,
});
const savingsReport = {
  key_id: "key_synthetic",
  total_saved_usd: 12.5,
  gateway_cache: bucket(40, 120000, 2.5),
  prompt_caching: bucket(300, 900000, 0, 300),
  auto_router: bucket(25, 50000, 10),
  days: [
    {
      day: "2026-10-23",
      gateway_cache: bucket(10, 1, 0.5),
      prompt_caching: bucket(0, 0, 0),
      auto_router: bucket(5, 1, 4.5),
    },
    {
      day: "2026-10-24",
      gateway_cache: bucket(30, 1, 2),
      prompt_caching: bucket(300, 1, 0, 300),
      auto_router: bucket(20, 1, 5.5),
    },
  ],
  note: "Estimates at the current automatic price of each model.",
};
const cacheBucket = (turns, hits) => ({
  turns,
  hits,
  hit_rate: turns ? hits / turns : 0,
});
const routerReport = {
  key_id: "key_synthetic",
  truncated: false,
  note: "Baseline is the most expensive model the key could use.",
  routers: [
    {
      auto_route: "smart-router",
      turns: 25,
      sessions: 5,
      avg_turns_per_session: 5,
      avg_session_seconds: 120,
      avg_tokens_per_session: 10000,
      actual_usd: 2,
      baseline_usd: 12,
      saved_usd: 10,
      saved_usd_per_session: 2,
      priced_turns: 25,
      targets: [
        { model: "chat-default", turns: 20 },
        { model: "chat-premium", turns: 5 },
      ],
      cache_measured_turns: 20,
      cache_hit_rate: 0.5,
      same_model: cacheBucket(12, 9),
      first_visit: cacheBucket(6, 0),
      return_to_model: cacheBucket(2, 1),
    },
  ],
};
async function setup(page, spec, { enabled = true, handler } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  config.features.identity_details = enabled;
  if (spec.noAnalytics) config.features.usage_analytics = false;
  let detailRequests = 0;
  const params = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (route.request().method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic fixture forbids writes" } },
      });
    if (path === `/${spec.resource}/${spec.id}/detail`) {
      detailRequests++;
      params.push(url.searchParams);
      if (handler) return handler(route, detailRequests);
      return route.fulfill({ json: detail(spec) });
    }
    if (path === `/keys/${spec.id}/savings`) {
      params.push(url.searchParams);
      return route.fulfill({ json: savingsReport });
    }
    if (path === `/keys/${spec.id}/auto-route-usage`) {
      params.push(url.searchParams);
      return route.fulfill({ json: routerReport });
    }
    if (path.endsWith("/page")) {
      const resource = path.split("/")[1];
      return route.fulfill({
        json: {
          items: resource === spec.resource ? [entity(spec)] : [],
          total: resource === spec.resource ? 1 : 0,
          limit: Number(url.searchParams.get("limit") || 25),
          offset: Number(url.searchParams.get("offset") || 0),
          truncated: false,
        },
      });
    }
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/keys"
              ? { data: fixtures.keys }
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/users"
                  ? { data: [] }
                  : { data: [], items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  if ((page.viewportSize()?.width || 1440) < 800)
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: spec.menu, exact: true })
    .click();
  if ((page.viewportSize()?.width || 1440) < 800) {
    await expect(
      page.getByRole("button", { name: "Open navigation", exact: true }),
    ).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(async () =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
  }
  return { params, requests: () => detailRequests };
}
async function openReport(page, spec) {
  if (spec.resource === "keys") {
    await openManage(page, spec.label);
    await page
      .getByRole("group", { name: `Manage ${spec.label}`, exact: true })
      .getByRole("button", { name: "Open", exact: true })
      .click();
    await page.getByRole("button", { name: "Reports", exact: true }).click();
  } else {
    await page
      .getByRole("button", { name: `${spec.view} ${spec.label}`, exact: true })
      .click();
  }
}
async function open(page, spec) {
  await openReport(page, spec);
  await expect(
    page.getByRole("heading", { name: spec.label, exact: true }),
  ).toBeVisible();
}
for (const spec of specs)
  for (const width of [1440, 390])
    test(`${spec.resource} detail renders authorized sections and remains readable at ${width}px`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 1000 });
      const state = await setup(page, spec);
      await open(page, spec);
      await expect(
        page.getByRole("heading", { name: "Configured access", exact: true }),
      ).toBeVisible();
      await expect(
        page.getByRole("heading", {
          name: "Administrative history",
          exact: true,
        }),
      ).toBeVisible();
      if (spec.resource === "users") {
        await expect(
          page.getByText(
            "Console users have no implicit ownership of inference keys.",
            { exact: true },
          ),
        ).toBeVisible();
        await expect(
          page.getByText("Persisted requests", { exact: true }),
        ).toHaveCount(0);
      } else {
        await expect(
          page.getByText("Persisted requests", { exact: true }),
        ).toBeVisible();
        await expect(
          page
            .getByText("synthetic-request-id-012345678901234567890123456789", {
              exact: true,
            })
            .first(),
        ).toBeVisible();
      }
      const overflow = await page.evaluate(
        () => document.documentElement.scrollWidth > window.innerWidth + 1,
      );
      expect(overflow).toBe(false);
      const select = page.getByRole("combobox", {
        name: "Entity activity window",
      });
      expect(
        await select.evaluate((el) => getComputedStyle(el).borderRadius),
      ).not.toBe("0px");
      await select.selectOption("168");
      await expect.poll(() => state.requests()).toBe(2);
      expect(
        Date.parse(state.params[1].get("to")) -
          Date.parse(state.params[1].get("from")),
      ).toBe(7 * 86400000);
      await page.screenshot({
        path: test.info().outputPath(`${spec.resource}-${width}.png`),
        fullPage: true,
      });
      await page
        .getByRole("button", { name: `Back to ${spec.menu}`, exact: true })
        .click();
      await expect(
        page.getByRole("heading", { name: spec.menu, exact: true }),
      ).toBeVisible();
    });
test("details preserve applied inventory query and sorting on back", async ({
  page,
}) => {
  const spec = specs[0];
  await setup(page, spec);
  const search = page.getByRole("searchbox", { name: "Search Virtual keys" });
  await search.fill("Research");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await page
    .getByRole("combobox", { name: "Virtual keys sort by" })
    .selectOption("name");
  await page
    .getByRole("combobox", { name: "Virtual keys order" })
    .selectOption("asc");
  await open(page, spec);
  await page
    .getByRole("button", { name: "Back to Virtual keys", exact: true })
    .click();
  await expect(search).toHaveValue("Research");
  await expect(
    page.getByRole("combobox", { name: "Virtual keys sort by" }),
  ).toHaveValue("name");
  await expect(
    page.getByRole("combobox", { name: "Virtual keys order" }),
  ).toHaveValue("asc");
});
test("detail error drops prior metadata and invalidates parent bootstrap", async ({
  page,
}) => {
  const spec = specs[0];
  await setup(page, spec, {
    handler: (route, n) =>
      n === 1
        ? route.fulfill({ json: detail(spec) })
        : route.fulfill({
            status: 403,
            json: { error: { message: "Synthetic permission removed" } },
          }),
  });
  await open(page, spec);
  await page
    .getByRole("button", { name: "Refresh detail", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "Synthetic permission removed",
  );
  await expect(
    page.getByRole("heading", { name: spec.label, exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByText("synthetic-service-principal", { exact: true }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: "Back to Virtual keys", exact: true })
    .click();
  await expect(
    page.getByText(
      "Declarative bootstrap inventory requires a fresh authorized configuration.",
      { exact: false },
    ),
  ).toBeVisible();
});
test("flag off removes detail links and never fetches details", async ({
  page,
}) => {
  const spec = specs[0],
    state = await setup(page, spec, { enabled: false });
  await expect(page.getByText(spec.label, { exact: true })).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: `${spec.view} ${spec.label}`,
      exact: true,
    }),
  ).toHaveCount(0);
  expect(state.requests()).toBe(0);
});
test("mismatched successful response fails closed in the view", async ({
  page,
}) => {
  const spec = specs[0];
  await setup(page, spec, {
    handler: (route) =>
      route.fulfill({ json: { ...detail(spec), id: "key_foreign" } }),
  });
  await openReport(page, spec);
  await expect(page.getByRole("alert")).toContainText(
    "Invalid entity detail response",
  );
  await expect(
    page.getByText("synthetic-service-principal", { exact: true }),
  ).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`key detail shows savings and auto-router usage at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const spec = specs[0];
    const state = await setup(page, spec);
    await open(page, spec);
    const tabs = page.getByRole("tablist", { name: "Key detail" });
    await tabs.getByRole("tab", { name: "Savings" }).click();
    const savings = page.locator('[aria-label="Key savings"]');
    await expect(savings).toContainText("$12.50");
    await expect(savings).toContainText("300 without a price");
    // The running total grows; per day shows each day alone.
    const days = savings.locator(".key-savings-day");
    await expect(days.nth(1)).toContainText("$12.50");
    await savings.getByLabel("Savings view").selectOption("daily");
    await expect(days.nth(1)).toContainText("$7.50");
    // The report reads the same window as the detail.
    const report = state.params[state.params.length - 1];
    expect(report.get("from")).toBe("2026-10-24T00:00:00Z");
    expect(report.get("to")).toBe("2026-10-24T01:00:00Z");
    await tabs.getByRole("tab", { name: "Auto-router usage" }).click();
    const router = page.locator('[aria-label="Router smart-router"]');
    await expect(router).toContainText("$10.00");
    await expect(router).toContainText("83.3% of the baseline");
    await expect(router.locator(".key-savings-buckets tbody tr")).toHaveCount(
      3,
    );
    await expect(
      router.locator(".key-savings-buckets tbody tr").first(),
    ).toContainText("75.0%");
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth > window.innerWidth + 1,
    );
    expect(overflow).toBe(false);
    await tabs.getByRole("tab", { name: "Overview" }).click();
    await expect(
      page.getByRole("heading", { name: "Configured access", exact: true }),
    ).toBeVisible();
  });
test("savings tabs are absent without analytics", async ({ page }) => {
  const spec = specs[0];
  await setup(page, { ...spec, noAnalytics: true });
  await open(page, spec);
  await expect(page.getByRole("tablist", { name: "Key detail" })).toHaveCount(
    0,
  );
});
