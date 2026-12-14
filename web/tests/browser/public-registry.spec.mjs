import { test, expect } from "./audited.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
import {
  familyID,
  otherID,
  family,
  imageFamily,
  list,
  detail,
  settings,
} from "../registryFixtures.mjs";
import { fixtures } from "./fixtures.mjs";
async function setup(
  page,
  {
    path = "/registry",
    mode = "normal",
    hold = false,
    long = false,
    docs = "",
  } = {},
) {
  const admin = [],
    requests = [];
  let enter, done, release;
  const entered = new Promise((resolve) => (enter = resolve)),
    finished = new Promise((resolve) => (done = resolve)),
    waiting = new Promise((resolve) => (release = resolve));
  const state = { mode, hold, entered, finished, release, admin, requests };
  await page.context().addCookies([
    {
      name: "operator-test-session",
      value: "PRIVATE_SESSION",
      url: process.env.PLAYWRIGHT_TEST_BASE_URL,
    },
  ]);
  await page.route(
    (url) =>
      url.pathname === "/registry" || url.pathname.startsWith("/registry/"),
    async (route) => route.fulfill({ response: await page.request.get("/ui") }),
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    admin.push(route.request().url());
    await route.fulfill({ status: 401, json: {} });
  });
  await page.route("**/v1/registry/models**", async (route) => {
    const request = route.request(),
      url = new URL(request.url());
    requests.push({
      path: url.pathname,
      search: url.search,
      headers: request.headers(),
    });
    const isDetail = url.pathname !== "/v1/registry/models";
    let body = isDetail
      ? detail(url.pathname.endsWith(otherID) ? imageFamily : family)
      : url.searchParams.get("offset") === "50"
        ? list(50, [imageFamily], 51)
        : url.searchParams.get("q") === "none"
          ? list(0, [], 0)
          : url.searchParams.get("q") === "image"
            ? list(0, [imageFamily], 1)
            : list();
    body = structuredClone(body);
    if (docs) Object.assign(body, { docs_enabled: true, docs_site_url: docs });
    if (long) {
      const models = isDetail ? [body.model] : body.models;
      for (const model of models) {
        model.name =
          "Research model with a very long source title " +
          "unbroken".repeat(20);
        model.model_id = "source/" + "identifier".repeat(35);
        for (const offer of model.offers) offer.model_id = model.model_id;
        model.offers[0].id = "source/" + "original-offer".repeat(30);
      }
    }
    if (state.mode === "malformed")
      body.sources[0].source_url = "https://private.example.com";
    if (state.hold && requests.length === 1) {
      enter();
      await waiting;
      try {
        await route.fulfill({ json: body });
      } catch {
      } finally {
        done();
      }
      return;
    }
    if (state.mode === "disabled")
      return route.fulfill({
        status: 404,
        json: { error: { message: "PRIVATE_SENTINEL" } },
      });
    if (state.mode === "down")
      return route.fulfill({
        status: 503,
        json: { error: { message: "PRIVATE_SENTINEL" } },
      });
    await route.fulfill({ json: body });
  });
  await page.goto(path);
  return state;
}
for (const width of [1440, 390, 300])
  test(`public registry list and exact model detail at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const state = await setup(page, { long: width === 300 });
    await expect(
      page.getByRole("heading", {
        name: "Find the model. Understand the offer.",
      }),
    ).toBeVisible();
    await expect(page.getByLabel("Public model families")).toBeVisible();
    const first = page.locator(".registry-model-card").first();
    await first.getByRole("link", { name: "View model", exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`/registry/models/${familyID}$`));
    await expect(
      page.getByLabel("Original public provider offers"),
    ).toBeVisible();
    await expect(page.locator(".registry-offer")).toHaveCount(2);
    await expect(page.locator(".registry-offer").first()).toContainText(
      "0.000000123456789123456789",
    );
    await expect(page.locator(".registry-offer").last()).toContainText(
      "DBU 0.00003 / token",
    );
    await expect(page.locator(".registry-offer").last()).toContainText(
      "Not published",
    );
    await expect(page.locator(".registry-feature-no").first()).toHaveText("No");
    await expect(page.getByLabel("Public catalog provenance")).toContainText(
      "Stale capture",
    );
    await expect(
      page.getByRole("link", { name: "MIT license", exact: true }),
    ).toHaveAttribute(
      "href",
      "https://github.com/BerriAI/litellm/blob/main/LICENSE",
    );
    await expect(page.getByLabel("Gateway integration guidance")).toContainText(
      "GATEWAY_MODEL_ALIAS",
    );
    await expect(page.locator("body")).not.toContainText("PRIVATE_SENTINEL");
    expect(state.admin).toEqual([]);
    for (const request of state.requests) {
      expect(request.headers.cookie).toBeUndefined();
      expect(request.headers.authorization).toBeUndefined();
    }
    const layout = await page.locator(".public-registry").evaluate((el) => ({
      width: document.documentElement.scrollWidth,
      viewport: innerWidth,
      columns: getComputedStyle(
        el.querySelector(".registry-offer-columns"),
      ).gridTemplateColumns.split(" ").length,
    }));
    expect(layout.width).toBeLessThanOrEqual(width);
    expect(layout.columns).toBe(width === 1440 ? 2 : 1);
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/public-registry-detail-${width}.png`,
      fullPage: true,
    });
    await page
      .locator(".registry-offer")
      .first()
      .evaluate((el) =>
        el.style.setProperty("min-width", "1600px", "important"),
      );
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeGreaterThan(width);
    await page
      .locator(".registry-offer")
      .first()
      .evaluate((el) => el.style.removeProperty("min-width"));
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
    await page.goBack();
    await expect(page).toHaveURL(/\/registry$/);
    await expect(page.getByLabel("Public model families")).toBeVisible();
    await page.screenshot({
      path: `test-results/public-registry-list-${width}.png`,
      fullPage: true,
    });
  });
test("public list search, pagination, direct detail and image guidance use only public routes", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(page.getByLabel("Public model families")).toBeVisible();
  await page.getByRole("button", { name: "Next models", exact: true }).click();
  await expect(page).toHaveURL(/offset=50/);
  await expect(page.locator(".registry-model-card")).toHaveCount(1);
  await page.getByLabel("Search public source models").fill("none");
  await page
    .getByRole("button", { name: "Search models", exact: true })
    .click();
  await expect(page).toHaveURL(/q=none/);
  await expect(
    page.getByText("No source models found", { exact: true }),
  ).toBeVisible();
  await page.getByLabel("Search public source models").fill("image");
  await page
    .getByRole("button", { name: "Search models", exact: true })
    .click();
  await page.getByRole("link", { name: "View model", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(otherID));
  await expect(page.getByLabel("Gateway integration guidance")).toContainText(
    "matching API contract",
  );
  await expect(
    page.getByLabel("Gateway integration guidance").locator("pre"),
  ).toHaveCount(0);
  await page.reload();
  await expect(
    page.getByLabel("Original public provider offers"),
  ).toBeVisible();
  expect(state.admin).toEqual([]);
});
for (const mode of ["disabled", "down", "malformed"])
  test(`public registry ${mode} does not fabricate data or disclose private errors`, async ({
    page,
  }) => {
    const state = await setup(page, { mode });
    await expect(page.getByRole("alert")).toBeVisible();
    await expect(page.getByLabel("Public model families")).toHaveCount(0);
    await expect(page.locator("body")).not.toContainText("PRIVATE_SENTINEL");
    expect(state.admin).toEqual([]);
  });
// Every documentation link on the public registry follows the
// published site root; with none, the links disappear.
test("public registry documentation links follow the published site", async ({
  page,
}) => {
  await setup(page, { docs: "https://docs.example.com/" });
  await expect(
    page.getByRole("link", { name: "Third-party notices" }).first(),
  ).toHaveAttribute("href", "https://docs.example.com/security/third-party/");
  await expect(
    page.getByRole("link", { name: /^Documentation/ }).first(),
  ).toHaveAttribute("href", "https://docs.example.com/");
  await page.goto(`/registry/models/${encodeURIComponent(familyID)}`);
  await expect(
    page.getByRole("link", { name: /m7gtw documentation/ }),
  ).toHaveAttribute("href", "https://docs.example.com/");
});
test("public registry without a published site shows no documentation links", async ({
  page,
}) => {
  await setup(page);
  await expect(page.getByRole("heading").first()).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Third-party notices" }),
  ).toHaveCount(0);
  await expect(
    page.locator('a[href^="/docs/"]:not([href^="/docs/swagger/"])'),
  ).toHaveCount(0);
});
test("invalid registry route and out-of-bound query never fall into administrative app", async ({
  page,
}) => {
  const state = await setup(page, { path: "/registry/unknown" });
  await expect(
    page.getByText("That registry address is not valid.", { exact: true }),
  ).toBeVisible();
  expect(state.requests).toHaveLength(0);
  expect(state.admin).toHaveLength(0);
  await page.goto("/registry?offset=10001");
  await expect(
    page.getByText("That registry address is not valid.", { exact: true }),
  ).toBeVisible();
  expect(state.requests).toHaveLength(0);
  expect(state.admin).toHaveLength(0);
  await page.goto("/registry?unknown=1");
  await expect(
    page.getByText("That registry address is not valid.", { exact: true }),
  ).toBeVisible();
  await page.goto(`/registry/models/${familyID}?q=ignored`);
  await expect(
    page.getByText("That registry address is not valid.", { exact: true }),
  ).toBeVisible();
  expect(state.requests).toHaveLength(0);
  expect(state.admin).toHaveLength(0);
});
test("a held list response cannot overwrite a new shareable search", async ({
  page,
}) => {
  const state = await setup(page, { hold: true });
  await state.entered;
  await page.getByLabel("Search public source models").fill("image");
  await page
    .getByRole("button", { name: "Search models", exact: true })
    .click();
  await expect(page.locator(".registry-model-card")).toHaveCount(1);
  await expect(page.locator(".registry-model-card")).toContainText(
    "Image Research",
  );
  state.release();
  await state.finished;
  await expect(page.locator(".registry-model-card")).toHaveCount(1);
  await expect(page.locator(".registry-model-card")).toContainText(
    "Image Research",
  );
  expect(state.admin).toHaveLength(0);
});
async function adminSetup(page, { write = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.admin_user_id = "registry-policy-admin";
  config.features.model_registry = true;
  config.features.model_registry_management = true;
  config.features.model_rankings = false;
  config.features.advisory_cost_calculator = false;
  config.features.automatic_price_catalog = false;
  if (!write)
    config.permissions = config.permissions.filter(
      (p) => p !== "models:manage",
    );
  let enter, done, release;
  const entered = new Promise((resolve) => (enter = resolve)),
    finished = new Promise((resolve) => (done = resolve)),
    waiting = new Promise((resolve) => (release = resolve));
  const state = {
    policy: settings(),
    writes: [],
    mode: "normal",
    holdWrite: false,
    entered,
    finished,
    release,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/model-registry/settings") {
      if (route.request().method() === "GET")
        return route.fulfill({ json: state.policy });
      const body = route.request().postDataJSON();
      state.writes.push({
        body,
        method: route.request().method(),
        csrf: route.request().headers()["x-csrf-token"],
      });
      if (state.mode === "conflict")
        return route.fulfill({ status: 409, json: {} });
      if (state.mode === "denied")
        return route.fulfill({ status: 403, json: {} });
      const policy =
        route.request().method() === "DELETE"
          ? settings().effective
          : body.model_registry;
      state.policy = {
        ...state.policy,
        version: state.policy.version + 1,
        effective: policy,
        override: route.request().method() === "DELETE" ? null : policy,
        sources:
          route.request().method() === "DELETE"
            ? settings().sources
            : {
                fetch_timeout: "console",
                cache_ttl: "console",
                sources: "console",
              },
      };
      if (state.holdWrite) {
        enter();
        await waiting;
        try {
          await route.fulfill({ status: 204 });
        } catch {
        } finally {
          done();
        }
        return;
      }
      return route.fulfill({ status: 204 });
    }
    if (path === "/catalog/models")
      return route.fulfill({
        json: {
          source: "openrouter",
          source_url: "https://openrouter.ai/api/v1/models",
          fetched_at: "2026-11-06T15:00:00Z",
          stale: false,
          models: [],
        },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [] },
    });
  });
  await page.goto("/ui");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await page
    .getByText("Public registry source policy", { exact: true })
    .click();
  return { state, editor: page.locator(".registry-policy") };
}
test("registry policy editor saves complete typed source selection and handles CAS/revert", async ({
  page,
}) => {
  const { state, editor } = await adminSetup(page);
  await expect(editor.getByLabel("Fetch timeout", { exact: true })).toHaveValue(
    "30s",
  );
  await editor
    .getByLabel("models.dev exact-name and release metadata", { exact: true })
    .check();
  await editor.getByLabel("Fetch timeout", { exact: true }).fill("45s");
  await editor
    .getByRole("button", { name: "Save registry settings", exact: true })
    .click();
  await expect(editor).toContainText("Settings version 4");
  expect(state.writes[0]).toEqual({
    method: "PUT",
    csrf: "synthetic-csrf",
    body: {
      version: 3,
      model_registry: {
        fetch_timeout: "45s",
        cache_ttl: "15m",
        sources: { cost_map: true, modelsdev: true },
      },
    },
  });
  await editor
    .getByRole("button", { name: "Revert registry settings to YAML" })
    .click();
  await expect(editor).toContainText("Settings version 5");
  await expect(
    editor.getByLabel("models.dev exact-name and release metadata", {
      exact: true,
    }),
  ).not.toBeChecked();
  state.mode = "conflict";
  await editor
    .getByRole("button", { name: "Save registry settings", exact: true })
    .click();
  await expect(editor.getByRole("alert")).toContainText("changed elsewhere");
  await expect(
    editor.getByRole("button", { name: "Save registry settings", exact: true }),
  ).toBeDisabled();
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: 1000 });
    const close = page.getByRole("button", {
      name: "Close navigation",
      exact: true,
    });
    await page.locator(".app-shell").waitFor();
    if (await close.isVisible()) await close.click();
    if (width < 700)
      await expect
        .poll(() =>
          page
            .locator(".sidebar")
            .evaluate((el) => el.getBoundingClientRect().right),
        )
        .toBeLessThanOrEqual(0);
    await editor.evaluate((el) => el.scrollIntoView({ block: "center" }));
    await editor.screenshot({
      path: `test-results/registry-policy-${width}.png`,
    });
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
  }
});
test("registry policy viewer reads provenance but cannot mutate public publication policy", async ({
  page,
}) => {
  const { state, editor } = await adminSetup(page, { write: false });
  await expect(
    editor.getByLabel("Fetch timeout", { exact: true }),
  ).toHaveAttribute("readonly", "");
  await expect(
    editor.getByLabel("models.dev exact-name and release metadata", {
      exact: true,
    }),
  ).toBeDisabled();
  await expect(
    editor.getByRole("button", { name: "Save registry settings", exact: true }),
  ).toHaveCount(0);
  expect(state.writes).toHaveLength(0);
});

test("registry management flag loss discards a held policy mutation reply", async ({
  page,
}) => {
  const { state, editor } = await adminSetup(page);
  await expect(editor.getByLabel("Fetch timeout", { exact: true })).toHaveValue(
    "30s",
  );
  state.holdWrite = true;
  await editor
    .getByRole("button", { name: "Save registry settings", exact: true })
    .click();
  await state.entered;
  await page.evaluate(() => {
    const node = document.querySelector(".content");
    let fiber =
      node[Object.keys(node).find((key) => key.startsWith("__reactFiber$"))];
    while (fiber) {
      let hook = fiber.memoizedState;
      while (hook && typeof hook === "object") {
        const config = hook.memoizedState;
        if (
          config?.features &&
          config.admin_user_id === "registry-policy-admin" &&
          hook.queue?.dispatch
        ) {
          hook.queue.dispatch({
            ...config,
            features: { ...config.features, model_registry_management: false },
          });
          return;
        }
        hook = hook.next;
      }
      fiber = fiber.return;
    }
    throw new Error("Config owner missing");
  });
  await expect(editor).toHaveCount(0);
  state.release();
  await state.finished;
  await expect(editor).toHaveCount(0);
});
