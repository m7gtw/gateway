import { test, expect } from "./audited.mjs";
import { pageScrollWidth, scrollPageTop } from "./page-scroll.mjs";
import { openFold, fixtures } from "./fixtures.mjs";
function snapshot() {
  return {
    source: "epoch_eci",
    source_url: "https://epoch.ai/eci",
    data_url: "https://epoch.ai/data/benchmark_data.zip",
    license: "CC BY 4.0",
    license_url: "https://creativecommons.org/licenses/by/4.0/",
    attribution: "Epoch AI — Epoch Capabilities Index",
    method: "Composite general capability index",
    window: "Cumulative source snapshot",
    unit: "eci_points",
    data_sha256: "b".repeat(64),
    fetched_at: "2026-11-06T12:00:00Z",
    stale: true,
    warnings: [
      "Sampling counts unavailable",
      "Benchmark coverage and selection bias apply",
    ],
    models: Array.from({ length: 28 }, (_, i) => ({
      rank: i + 1,
      model: `epoch-exact-${String(i + 1).padStart(2, "0")}-long-source-identifier-abcdefghijklmnopqrstuvwxyz`,
      name: `Published model ${i + 1}`,
      ...(i === 1 ? {} : { organization: i % 2 ? "Lab B" : "Lab A" }),
      score: String(130 - i),
      ...(i === 1 ? {} : { ci_low: String(129 - i), ci_high: String(131 - i) }),
      source_date: "2026-01-01",
    })),
  };
}
async function setup(
  page,
  {
    enabled = true,
    access = true,
    mode = "normal",
    hold = false,
    management = false,
    writable = true,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_user_id = "rankings-test-admin";
  config.features.model_rankings = enabled;
  config.features.model_rankings_management = management;
  if (!writable)
    config.permissions = config.permissions.filter(
      (value) => value !== "models:manage",
    );
  config.features.advisory_cost_calculator = false;
  config.features.automatic_price_catalog = false;
  if (!access)
    config.permissions = config.permissions.filter(
      (value) => value !== "catalog:read",
    );
  let enter, done, release;
  const entered = new Promise((resolve) => (enter = resolve)),
    finished = new Promise((resolve) => (done = resolve)),
    waiting = new Promise((resolve) => (release = resolve));
  const state = {
    mode,
    hold,
    requests: 0,
    entered,
    finished,
    release,
    settingsWrites: [],
    writeMode: "normal",
    settings: {
      version: 3,
      override: null,
      effective: { fetch_timeout: "30s", cache_ttl: "15m" },
      sources: { fetch_timeout: "yaml", cache_ttl: "default" },
      restart_required: false,
      applies_to: "new_fetches_and_cache_lookups",
    },
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/model-rankings/settings") {
      if (route.request().method() === "GET")
        return route.fulfill({ json: state.settings });
      const body = route.request().postDataJSON();
      state.settingsWrites.push({
        method: route.request().method(),
        body,
        csrf: route.request().headers()["x-csrf-token"],
      });
      if (state.writeMode === "conflict")
        return route.fulfill({
          status: 409,
          json: { error: { message: "private" } },
        });
      if (state.writeMode === "denied")
        return route.fulfill({
          status: 403,
          json: { error: { message: "private" } },
        });
      if (state.writeMode === "invalid")
        return route.fulfill({
          status: 400,
          json: { error: { message: "private" } },
        });
      const removing = route.request().method() === "DELETE";
      state.settings = {
        ...state.settings,
        version: state.settings.version + 1,
        override: removing ? null : body.model_rankings,
        effective: removing
          ? { fetch_timeout: "30s", cache_ttl: "15m" }
          : body.model_rankings,
        sources: removing
          ? { fetch_timeout: "yaml", cache_ttl: "default" }
          : { fetch_timeout: "console", cache_ttl: "console" },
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
    if (path === "/model-rankings") {
      state.requests++;
      if (state.hold && state.requests === 1) {
        enter();
        await waiting;
        try {
          await route.fulfill({ json: snapshot() });
        } catch {
        } finally {
          done();
        }
        return;
      }
      if (state.mode === "denied")
        return route.fulfill({
          status: 403,
          json: { error: { message: "private synthetic detail" } },
        });
      if (state.mode === "down")
        return route.fulfill({
          status: 503,
          json: { error: { message: "private synthetic upstream detail" } },
        });
      const body = snapshot();
      if (state.hold && state.requests > 1) body.models = [];
      if (state.mode === "empty") body.models = [];
      if (state.mode === "malformed") body.models[0].ci_low = "140";
      return route.fulfill({ json: body });
    }
    if (path === "/catalog/models")
      return route.fulfill({
        json: {
          source: "openrouter",
          source_url: "https://openrouter.ai/api/v1/models",
          fetched_at: "2026-11-06T12:00:00Z",
          models: [],
          stale: false,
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
  await page.goto("/ui/");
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
  if (await nav.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  if (enabled && access) {
    const fold = page.locator("details").filter({
      has: page
        .locator("summary")
        .getByText("Capability rankings", { exact: true }),
    });
    await expect(fold).toHaveJSProperty("open", false);
    await openFold(page, "Capability rankings");
  }
  return {
    panel: page.getByRole("region", {
      name: "Attributed public model rankings",
      exact: true,
    }),
    state,
  };
}
for (const width of [1440, 390])
  test(`attributed ECI source ranks, filters and layout at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 950 });
    const { panel } = await setup(page, { management: true });
    await expect(panel.getByRole("table")).toBeVisible();
    await expect(panel).toContainText("Stale source capture");
    await expect(panel).toContainText("Not a percentage");
    await expect(panel).toContainText("no gateway usage window");
    await expect(
      panel.getByRole("link", { name: "CC BY 4.0" }),
    ).toHaveAttribute("href", "https://creativecommons.org/licenses/by/4.0/");
    await expect(
      panel.getByText("Source credible interval 129–131", { exact: true }),
    ).toBeVisible();
    await panel
      .getByLabel("Organization", { exact: true })
      .selectOption("unknown");
    await expect(
      panel.getByRole("row").filter({ hasText: "Published model 2" }),
    ).toContainText("#2");
    await expect(panel).toContainText("Interval unpublished");
    await expect(panel).toContainText("1 of 28 source models");
    await panel.getByRole("button", { name: "Clear ranking filters" }).click();
    await panel.getByRole("button", { name: "Next ranking page" }).click();
    await expect(panel).toContainText("Page 2 of 2");
    await expect(
      panel.getByRole("row").filter({ hasText: "Published model 28" }),
    ).toContainText("#28");
    await panel.getByLabel("Search source models").fill("does not exist");
    await expect(panel).toContainText("No source models match these filters");
    await panel.getByRole("button", { name: "Clear ranking filters" }).click();
    const layout = await panel.evaluate((el) => ({
      viewport: innerWidth,
      width: document.documentElement.scrollWidth,
      padding: parseFloat(getComputedStyle(el).paddingLeft),
      rem: parseFloat(getComputedStyle(document.documentElement).fontSize),
      columns: getComputedStyle(
        el.querySelector(".model-rankings-row:not(.model-rankings-columns)"),
      ).gridTemplateColumns.split(" ").length,
    }));
    expect(layout.width).toBeLessThanOrEqual(layout.viewport);
    expect(layout.padding).toBeGreaterThanOrEqual(layout.rem - 1 / 64);
    expect(layout.columns).toBe(width === 390 ? 1 : 4);
    await panel.getByLabel("Search source models").fill("epoch-exact-01-");
    await panel.getByText("Source fetch settings", { exact: true }).click();
    await expect(
      panel.getByLabel("Fetch timeout", { exact: true }),
    ).toHaveValue("30s");
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/model-rankings-${width}.png`,
      fullPage: true,
    });
    await panel.evaluate((el) =>
      el.style.setProperty("min-width", "1600px", "important"),
    );
    expect(await pageScrollWidth(page)).toBeGreaterThan(width);
    await panel.evaluate((el) => el.style.removeProperty("min-width"));
    expect(await pageScrollWidth(page)).toBeLessThanOrEqual(width);
  });
test("source errors, empty and malformed data have no fabricated ranking", async ({
  page,
}) => {
  const { panel, state } = await setup(page, { mode: "down" });
  await expect(panel.getByRole("alert")).toContainText("source is unavailable");
  await expect(panel.getByRole("table")).toHaveCount(0);
  state.mode = "empty";
  await panel.getByRole("button", { name: "Reload rankings" }).click();
  await expect(panel).toContainText("contains no ranked models");
  state.mode = "malformed";
  await panel.getByRole("button", { name: "Reload rankings" }).click();
  await expect(panel.getByRole("alert")).toContainText("could not be verified");
  await expect(panel.getByRole("table")).toHaveCount(0);
  state.mode = "denied";
  await panel.getByRole("button", { name: "Reload rankings" }).click();
  await expect(panel.getByRole("alert")).toContainText(
    "current identity cannot",
  );
  await expect(panel).not.toContainText("private synthetic");
});
for (const options of [{ enabled: false }, { access: false }])
  test(`rankings inverse ${JSON.stringify(options)}`, async ({ page }) => {
    const { panel, state } = await setup(page, options);
    await expect(panel).toHaveCount(0);
    await expect(
      page.locator("summary").getByText("Capability rankings", { exact: true }),
    ).toHaveCount(0);
    expect(state.requests).toBe(0);
  });
for (const loss of ["identity", "role", "permission", "flag"])
  test(`authority ${loss} change discards a held rankings snapshot`, async ({
    page,
  }) => {
    const { panel, state } = await setup(page, { hold: true });
    await state.entered;
    await page.evaluate((loss) => {
      const node = document.querySelector(".content");
      let fiber =
        node[Object.keys(node).find((key) => key.startsWith("__reactFiber$"))];
      while (fiber) {
        let hook = fiber.memoizedState;
        while (hook && typeof hook === "object") {
          const config = hook.memoizedState;
          if (
            config?.features &&
            config.admin_user_id === "rankings-test-admin" &&
            hook.queue?.dispatch
          ) {
            hook.queue.dispatch({
              ...config,
              ...(loss === "identity" ? { admin_user_id: "other-reader" } : {}),
              ...(loss === "role" ? { admin_role: "viewer" } : {}),
              ...(loss === "permission"
                ? {
                    permissions: config.permissions.filter(
                      (p) => p !== "catalog:read",
                    ),
                  }
                : {}),
              ...(loss === "flag"
                ? { features: { ...config.features, model_rankings: false } }
                : {}),
            });
            return;
          }
          hook = hook.next;
        }
        fiber = fiber.return;
      }
      throw new Error("Config owner absent");
    }, loss);
    if (["permission", "flag"].includes(loss))
      await expect(panel).toHaveCount(0);
    else await expect(panel.getByRole("table")).toHaveCount(0);
    state.release();
    await state.finished;
    await expect(
      page.getByRole("table", { name: "Epoch ECI rankings" }),
    ).toHaveCount(0);
  });
test("ranking settings save and revert preserve CAS, CSRF and effective provenance", async ({
  page,
}) => {
  const { panel, state } = await setup(page, { management: true });
  await panel.getByText("Source fetch settings", { exact: true }).click();
  const editor = panel.locator(".model-rankings-settings");
  await expect(editor).toContainText("Settings version 3");
  await editor.getByLabel("Fetch timeout", { exact: true }).fill("45s");
  await editor.getByLabel("Cache TTL", { exact: true }).fill("20m");
  await editor
    .getByRole("button", { name: "Save ranking settings", exact: true })
    .click();
  await expect(editor).toContainText("Settings version 4");
  expect(state.settingsWrites[0]).toEqual({
    method: "PUT",
    csrf: "synthetic-csrf",
    body: {
      version: 3,
      model_rankings: { fetch_timeout: "45s", cache_ttl: "20m" },
    },
  });
  await expect(editor).toContainText("console");
  await editor
    .getByRole("button", { name: "Revert ranking settings to YAML" })
    .click();
  await expect(editor).toContainText("Settings version 5");
  expect(state.settingsWrites[1].body).toEqual({ version: 4 });
  await expect(editor.getByLabel("Fetch timeout", { exact: true })).toHaveValue(
    "30s",
  );
  state.writeMode = "conflict";
  await editor
    .getByRole("button", { name: "Save ranking settings", exact: true })
    .click();
  await expect(editor.getByRole("alert")).toContainText("changed elsewhere");
  await expect(
    editor.getByRole("button", { name: "Save ranking settings", exact: true }),
  ).toBeDisabled();
  state.writeMode = "invalid";
  await editor
    .getByRole("button", { name: "Reload settings", exact: true })
    .click();
  await expect(
    editor.getByRole("button", { name: "Save ranking settings", exact: true }),
  ).toBeEnabled();
  await editor
    .getByRole("button", { name: "Save ranking settings", exact: true })
    .click();
  await expect(editor.getByRole("alert")).toContainText("1s to 2m");
  state.writeMode = "denied";
  await editor
    .getByRole("button", { name: "Save ranking settings", exact: true })
    .click();
  await expect(editor.getByRole("alert")).toContainText(
    "current identity cannot",
  );
  await expect(editor).not.toContainText("private");
});
test("ranking settings read-only permission and disabled management never permit a write", async ({
  page,
}) => {
  const { panel, state } = await setup(page, {
    management: true,
    writable: false,
  });
  await panel.getByText("Source fetch settings", { exact: true }).click();
  await expect(
    panel.getByLabel("Fetch timeout", { exact: true }),
  ).toHaveAttribute("readonly", "");
  await expect(
    panel.getByRole("button", { name: "Save ranking settings", exact: true }),
  ).toHaveCount(0);
  expect(state.settingsWrites).toHaveLength(0);
});
test("management flag loss discards a held settings write without resurrecting editor state", async ({
  page,
}) => {
  const { panel, state } = await setup(page, { management: true });
  await panel.getByText("Source fetch settings", { exact: true }).click();
  await expect(panel.getByLabel("Fetch timeout", { exact: true })).toHaveValue(
    "30s",
  );
  state.holdWrite = true;
  await panel
    .getByRole("button", { name: "Save ranking settings", exact: true })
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
          config.admin_user_id === "rankings-test-admin" &&
          hook.queue?.dispatch
        ) {
          hook.queue.dispatch({
            ...config,
            features: { ...config.features, model_rankings_management: false },
          });
          return;
        }
        hook = hook.next;
      }
      fiber = fiber.return;
    }
    throw new Error("Config owner absent");
  });
  await expect(
    panel.getByText("Source fetch settings", { exact: true }),
  ).toHaveCount(0);
  state.release();
  await state.finished;
  await expect(panel.getByRole("table")).toBeVisible();
  await expect(
    panel.getByText("Source fetch settings", { exact: true }),
  ).toHaveCount(0);
});
