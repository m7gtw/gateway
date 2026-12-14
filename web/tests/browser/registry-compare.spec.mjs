import { test, expect } from "./audited.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
import {
  familyID,
  otherID,
  compareModel,
  compareImage,
  eciSource,
} from "../registryCompareFixtures.mjs";
import { metadata } from "../registryFixtures.mjs";
function pool() {
  return Array.from({ length: 7 }, (_, i) => {
    if (i === 0) return compareModel();
    if (i === 1) return compareImage();
    const model = compareModel();
    model.id = "m_" + String(i).repeat(64);
    model.model_id = `source-model-${i}`;
    model.name = `Research model ${i}`;
    model.offers = model.offers.map((offer) => ({
      ...offer,
      id: offer.provider + "/" + model.model_id,
      model_id: model.model_id,
    }));
    model.matching_offer_ids = model.offers.map((offer) => offer.id);
    for (const metric of Object.values(model.columns))
      metric.offer_id = model.offers[0].id;
    return model;
  });
}
async function setup(
  page,
  {
    path = "/registry/compare",
    enabled = true,
    mode = "normal",
    hold = false,
    long = false,
  } = {},
) {
  const models = pool(),
    requests = [],
    admin = [];
  let enter, done, release;
  const entered = new Promise((resolve) => (enter = resolve)),
    finished = new Promise((resolve) => (done = resolve)),
    waiting = new Promise((resolve) => (release = resolve));
  const state = {
    enabled,
    mode,
    hold,
    requests,
    admin,
    entered,
    finished,
    release,
  };
  await page.context().addCookies([
    {
      name: "operator-test",
      value: "PRIVATE_COOKIE",
      url: process.env.PLAYWRIGHT_TEST_BASE_URL,
    },
  ]);
  await page.route(
    (url) =>
      url.pathname === "/registry/compare" ||
      url.pathname.startsWith("/registry/compare/"),
    async (route) => route.fulfill({ response: await page.request.get("/ui") }),
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    admin.push(route.request().url());
    await route.fulfill({ status: 401, json: {} });
  });
  await page.route("**/v1/registry/**", async (route) => {
    const url = new URL(route.request().url());
    requests.push({ url, headers: route.request().headers() });
    if (url.pathname === "/v1/registry/models") {
      const q = (url.searchParams.get("q") || "").toLowerCase(),
        offset = Number(url.searchParams.get("offset") || 0),
        found = models.filter((model) =>
          [model.name, model.model_id].some((text) =>
            text.toLowerCase().includes(q),
          ),
        ),
        selected = structuredClone(found.slice(offset, offset + 12));
      for (const model of selected) {
        delete model.columns;
        delete model.matching_offer_ids;
      }
      return route.fulfill({
        json: {
          ...metadata,
          providers_enabled: true,
          compare_enabled: state.enabled,
          total: found.length,
          limit: 12,
          offset,
          models: selected,
          filters_enabled: false,
          facets: {
            providers: [],
            modes: [],
            input_modalities: [],
            output_modalities: [],
          },
        },
      });
    }
    if (url.pathname !== "/v1/registry/compare")
      return route.fulfill({ status: 404, json: {} });
    const ids = (url.searchParams.get("models") || "").split(","),
      include = url.searchParams.get("include_general_eci") === "true";
    if (
      !state.enabled ||
      ids.some((id) => !models.some((model) => model.id === id))
    )
      return route.fulfill({
        status: 404,
        json: { error: { message: "PRIVATE_CANARY" } },
      });
    const selected = ids.map((id) =>
      structuredClone(models.find((model) => model.id === id)),
    );
    if (long)
      for (const model of selected) {
        model.name = "Long source title " + "unbroken".repeat(20);
      }
    let body = {
      ...metadata,
      compare_enabled: true,
      general_eci_requested: include,
      ...(include &&
      selected.some((model) => model.mode === "chat") &&
      state.mode !== "unavailable"
        ? { general_eci_source: eciSource }
        : {}),
      models: selected.map((model) => ({
        model,
        general_eci: {
          status: !include
            ? "not_requested"
            : model.mode !== "chat"
              ? "not_applicable"
              : state.mode === "unavailable"
                ? "unavailable"
                : state.mode === "unmatched"
                  ? "unmatched"
                  : "matched",
          ...(include &&
          model.mode === "chat" &&
          !["unavailable", "unmatched"].includes(state.mode)
            ? {
                result: {
                  rank: 151,
                  model: model.model_id,
                  name: "Source ECI entry",
                  score: "131.770000000000000001",
                  ci_low: "130.1",
                  ci_high: "133.2",
                  source_date: "2026-01-01",
                },
              }
            : {}),
        },
      })),
    };
    if (state.mode === "malformed")
      ((body.models[0].general_eci_requested = "PRIVATE_CANARY"),
        (body.models[0].model.matching_offer_ids = []));
    if (
      state.hold &&
      requests.filter(
        (request) => request.url.pathname === "/v1/registry/compare",
      ).length === 1
    ) {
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
    return route.fulfill({ json: body });
  });
  await page.goto(path);
  return state;
}
for (const width of [1440, 390, 300])
  test(`side-by-side source comparison and optional ECI at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const state = await setup(page, {
      path: `/registry/compare?models=${familyID},${otherID}&include_general_eci=true`,
      long: width === 300,
    });
    await expect(page.getByRole("table")).toBeVisible();
    const table = page.getByRole("table");
    await expect(table).toContainText("Mixed published values");
    await expect(table).toContainText("Partial source coverage");
    await expect(table).toContainText("1 Yes · 1 No · 0 Unknown");
    await expect(table).toContainText("0 Yes · 1 No · 1 Unknown");
    await expect(table).toContainText("131.770000000000000001 ECI points");
    await expect(table).toContainText("Full-snapshot rank #151");
    await expect(table).toContainText("Not applicable to this source mode");
    await expect(
      page.getByLabel("General ECI source provenance"),
    ).toContainText("Stale source capture");
    const fit = await page.locator(".comparison-table").evaluate((el) =>
      [...el.querySelectorAll("td strong,td code")].every((node) => {
        const r = document.createRange();
        r.selectNodeContents(node);
        return (
          r.getBoundingClientRect().right <=
          node.closest("td").getBoundingClientRect().right
        );
      }),
    );
    expect(fit).toBe(true);
    expect(
      await page
        .locator(".comparison-table td")
        .evaluateAll((nodes) =>
          nodes.every((node) => getComputedStyle(node).textAlign === "left"),
        ),
    ).toBe(true);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/registry-compare-${width}.png`,
      fullPage: true,
    });
    expect(state.admin).toHaveLength(0);
    for (const request of state.requests) {
      expect(request.headers.cookie).toBeUndefined();
      expect(request.headers.authorization).toBeUndefined();
    }
    await expect(page.locator("body")).not.toContainText("PRIVATE_CANARY");
  });
test("selection search/add/remove/reorder and shared URL preserve explicit ECI-off default", async ({
  page,
}) => {
  const state = await setup(page);
  const selector = page.getByLabel("Public comparison model selector");
  await expect(selector.locator("article")).toHaveCount(7);
  await expect(page.getByRole("table")).toHaveCount(0);
  await selector
    .locator("article")
    .filter({ hasText: "Orion Research" })
    .getByRole("button", { name: "Add model", exact: true })
    .click();
  await expect(page.getByRole("table")).toBeVisible();
  expect(
    state.requests
      .filter((r) => r.url.pathname === "/v1/registry/compare")
      .every((r) => r.url.searchParams.get("include_general_eci") !== "true"),
  ).toBe(true);
  await selector
    .locator("article")
    .filter({ hasText: "Image Research" })
    .getByRole("button", { name: "Add model", exact: true })
    .click();
  await expect(page.getByLabel("Selected comparison models")).toContainText(
    "2 / 6",
  );
  await page
    .getByRole("button", { name: "Move selected model 2 earlier", exact: true })
    .click();
  expect(new URL(page.url()).searchParams.get("models")).toBe(
    [otherID, familyID].join(","),
  );
  await page.reload();
  await expect(page.getByRole("table")).toBeVisible();
  await page
    .getByLabel("Include original general ECI source · explicit opt-in", {
      exact: true,
    })
    .check();
  await expect(page.getByRole("table")).toContainText("ECI points");
  await page
    .getByRole("button", { name: "Remove selected model 1", exact: true })
    .click();
  expect(new URL(page.url()).searchParams.get("models")).toBe(familyID);
  await page
    .getByRole("button", { name: "Clear comparison", exact: true })
    .click();
  await expect(page).toHaveURL(/\/registry\/compare$/);
  await expect(page.getByRole("table")).toHaveCount(0);
});
test("six-selection ceiling is explicit and never auto-selects a seventh source", async ({
  page,
}) => {
  const state = await setup(page);
  const selector = page.getByLabel("Public comparison model selector");
  await expect(selector.locator("article")).toHaveCount(7);
  for (let i = 0; i < 6; i++) {
    await selector
      .locator("article")
      .nth(i)
      .getByRole("button", { name: "Add model", exact: true })
      .click();
    await expect(page.getByLabel("Selected comparison models")).toContainText(
      `${i + 1} / 6`,
    );
  }
  await expect(
    selector
      .locator("article")
      .nth(6)
      .getByRole("button", { name: "Add model", exact: true }),
  ).toBeDisabled();
  expect(
    new URL(page.url()).searchParams.get("models").split(","),
  ).toHaveLength(6);
  expect(state.admin).toHaveLength(0);
});
for (const mode of ["unavailable", "unmatched"])
  test(`optional general ECI ${mode} never becomes zero quality`, async ({
    page,
  }) => {
    await setup(page, {
      path: `/registry/compare?models=${familyID}&include_general_eci=true`,
      mode,
    });
    await expect(page.getByRole("table")).toBeVisible();
    await expect(page.getByRole("table")).toContainText("score unknown");
    await expect(page.getByRole("table")).not.toContainText("0 ECI points");
  });
test("disabled and invalid selections stay public without fallback", async ({
  page,
}) => {
  const state = await setup(page, { enabled: false });
  await expect(
    page.getByText("Public comparison is not enabled.", { exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("table")).toHaveCount(0);
  await page.goto(`/registry/compare?models=${familyID},${familyID}`);
  await expect(
    page.getByText("That comparison URL is not valid.", { exact: true }),
  ).toBeVisible();
  expect(
    state.requests.filter((r) => r.url.pathname === "/v1/registry/compare"),
  ).toHaveLength(0);
  expect(state.admin).toHaveLength(0);
});
test("held comparison cannot restore facts after newer public flag-off metadata", async ({
  page,
}) => {
  const state = await setup(page, {
    path: `/registry/compare?models=${familyID}`,
    hold: true,
  });
  await state.entered;
  state.enabled = false;
  await page.getByText("Find and add source models", { exact: true }).click();
  await page
    .getByLabel("Search original models and service listings", { exact: true })
    .fill("changed");
  await page
    .getByRole("button", { name: "Search comparison models", exact: true })
    .click();
  await expect(
    page.getByText("Public comparison is not enabled.", { exact: true }),
  ).toBeVisible();
  state.release();
  await state.finished;
  await expect(page.getByRole("table")).toHaveCount(0);
  expect(state.admin).toHaveLength(0);
});

test("malformed comparison and missing exact source selection never reuse a visible table", async ({
  page,
}) => {
  const state = await setup(page, {
    path: `/registry/compare?models=${familyID}`,
    mode: "malformed",
  });
  await expect(
    page.getByText("Selected comparison unavailable", { exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("table")).toHaveCount(0);
  state.mode = "normal";
  await page.goto("/registry/compare?models=m_" + "f".repeat(64));
  await expect(
    page.getByText("Selected comparison unavailable", { exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("table")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("PRIVATE_CANARY");
  expect(state.admin).toHaveLength(0);
});
