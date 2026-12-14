import { test, expect } from "./audited.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
import {
  providerID,
  otherProviderID,
  providerIndex,
  providerDetail,
  plainProvider,
} from "../registryProvidersFixtures.mjs";
import { familyID, detail, list } from "../registryFixtures.mjs";
async function setup(
  page,
  {
    path = "/registry/providers",
    mode = "normal",
    hold = false,
    long = false,
    enabled = true,
  } = {},
) {
  const admin = [],
    requests = [];
  let enter, done, release;
  const entered = new Promise((resolve) => (enter = resolve)),
    finished = new Promise((resolve) => (done = resolve)),
    waiting = new Promise((resolve) => (release = resolve));
  const state = {
    mode,
    hold,
    enabled,
    admin,
    requests,
    entered,
    finished,
    release,
  };
  await page.context().addCookies([
    {
      name: "operator-synthetic",
      value: "PRIVATE_COOKIE",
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
  await page.route("**/v1/registry/**", async (route) => {
    const url = new URL(route.request().url());
    requests.push({ url, headers: route.request().headers() });
    if (url.pathname === "/v1/registry/models") {
      const body = list();
      body.providers_enabled = state.enabled;
      return route.fulfill({ json: body });
    }
    if (url.pathname.startsWith("/v1/registry/models/")) {
      const body = detail();
      body.providers_enabled = state.enabled;
      body.model.offers[0].supported_endpoints = ["/v1/chat/completions"];
      return route.fulfill({ json: body });
    }
    const isDetail = url.pathname !== "/v1/registry/providers";
    let body = structuredClone(isDetail ? providerDetail() : providerIndex());
    if (url.searchParams.get("offset") === "50") {
      body.offset = 50;
      if (isDetail) {
        body.provider.offer_count = 51;
        body.total = 51;
      } else body.providers = [plainProvider];
    }
    if (url.searchParams.get("q") === "none") {
      body.total = 0;
      if (isDetail) body.offers = [];
      else body.providers = [];
    }
    if (long) {
      const path = "/v1/" + "published_path_".repeat(45);
      if (isDetail) {
        body.provider.provider_id = "lab-" + "unbroken_identifier".repeat(20);
        body.provider.name = "Long source provider " + "long_title".repeat(15);
        body.provider.supported_endpoints = [path];
        body.offers[0].offer.provider = body.provider.provider_id;
        body.offers[0].offer.supported_endpoints = [path];
        body.offers[0].offer.id = "source/" + "original_offer".repeat(20);
      } else {
        body.providers[0].provider_id =
          "lab-" + "unbroken_identifier".repeat(20);
        body.providers[0].name =
          "Long source provider " + "long_title".repeat(15);
        body.providers[0].supported_endpoints = [path];
        body.facets.supported_endpoints = [path];
      }
    }
    if (state.mode === "malformed") {
      if (isDetail) body.offers[0].offer.provider = "private-account";
      else body.providers[0].price_coverage.input_price.lowest_models = 999;
    }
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
    if (!state.enabled || state.mode === "disabled")
      return route.fulfill({
        status: 404,
        json: { error: { message: "PRIVATE_CANARY" } },
      });
    if (state.mode === "down")
      return route.fulfill({
        status: 503,
        json: { error: { message: "PRIVATE_CANARY" } },
      });
    return route.fulfill({ json: body });
  });
  await page.goto(path);
  return state;
}
for (const width of [1440, 390, 300])
  test(`public provider index/detail native rates and containment at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const state = await setup(page, { long: width === 300 });
    await expect(page.getByRole("table")).toBeVisible();
    await expect(page.getByRole("table")).toContainText("2 / 3");
    await expect(page.getByRole("table")).toContainText("1 tied");
    await expect(page.getByRole("table")).toContainText(
      "No eligible comparison",
    );
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/registry-providers-index-${width}.png`,
      fullPage: true,
    });
    await page.getByRole("table").getByRole("link").first().click();
    await expect(page).toHaveURL(
      new RegExp(`/registry/providers/${providerID}$`),
    );
    await expect(page.getByLabel("Published provider metadata")).toBeVisible();
    await expect(
      page.getByLabel("Provider comparable rate coverage"),
    ).toContainText("2 / 3");
    await page
      .getByText("Inspect original rates, conditions, limits and endpoints", {
        exact: true,
      })
      .click();
    const offer = page.getByLabel("Original provider offers");
    await expect(offer).toContainText("0.000000123456789123456789");
    await expect(offer).toContainText("DBU 0.00006 / token");
    await expect(offer).toContainText("input cost per token batches");
    await expect(offer).toContainText("input cost per token priority");
    await expect(offer).toContainText("Published model endpoints");
    const fits = await page
      .locator(".registry-providers-page")
      .evaluate((el) => ({
        width: document.documentElement.scrollWidth,
        viewport: innerWidth,
        contained: [...el.querySelectorAll("code")].every((node) => {
          const range = document.createRange();
          range.selectNodeContents(node);
          return range.getBoundingClientRect().right <= innerWidth;
        }),
      }));
    expect(fits.width).toBeLessThanOrEqual(width);
    expect(fits.contained).toBe(true);
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/registry-providers-detail-${width}.png`,
      fullPage: true,
    });
    expect(state.admin).toHaveLength(0);
    for (const request of state.requests) {
      expect(request.headers.cookie).toBeUndefined();
      expect(request.headers.authorization).toBeUndefined();
    }
    await expect(page.locator("body")).not.toContainText("PRIVATE_CANARY");
    await page
      .getByLabel("Original provider offers")
      .getByRole("link")
      .first()
      .click();
    await expect(page).toHaveURL(new RegExp(`/registry/models/${familyID}$`));
    await expect(
      page.getByLabel("Original public provider offers"),
    ).toBeVisible();
    await expect(
      page
        .getByRole("navigation", { name: "Public registry navigation" })
        .getByRole("link", { name: "Providers", exact: true }),
    ).toBeVisible();
  });
test("provider query, endpoint/sort and pagination remain shareable and distinct from configured providers", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(page.getByRole("table")).toBeVisible();
  await page.getByLabel("Search source providers", { exact: true }).fill("lab");
  await page
    .getByLabel("Published model endpoint", { exact: true })
    .selectOption("/v1/messages");
  await page
    .getByRole("button", { name: "Apply provider search", exact: true })
    .click();
  await expect(page).toHaveURL(/endpoint=%2Fv1%2Fmessages/);
  await page
    .getByLabel("Sort providers", { exact: true })
    .selectOption("input_lowest");
  await page.getByLabel("Direction", { exact: true }).selectOption("desc");
  await page
    .getByRole("button", { name: "Next provider page", exact: true })
    .click();
  await expect(page).toHaveURL(/offset=50/);
  const query = state.requests.at(-1).url.searchParams;
  expect(query.get("endpoint")).toBe("/v1/messages");
  expect(query.get("sort")).toBe("input_lowest");
  expect(query.get("direction")).toBe("desc");
  await page.reload();
  await expect(page.getByLabel("Sort providers", { exact: true })).toHaveValue(
    "input_lowest",
  );
  await page
    .getByRole("button", { name: "Reset provider search", exact: true })
    .click();
  await expect(page).toHaveURL(/\/registry\/providers$/);
  expect(state.admin).toHaveLength(0);
});
for (const mode of ["disabled", "down", "malformed"])
  test(`provider public ${mode} never fabricates private fallback metadata`, async ({
    page,
  }) => {
    const state = await setup(page, { mode });
    await expect(page.getByRole("alert")).toBeVisible();
    await expect(page.getByRole("table")).toHaveCount(0);
    await expect(page.locator("body")).not.toContainText("PRIVATE_CANARY");
    expect(state.admin).toHaveLength(0);
  });
test("valid unmatched source query has honest empty state and invalid paths stay public", async ({
  page,
}) => {
  const state = await setup(page, { path: "/registry/providers?q=none" });
  await expect(
    page.getByText("No matching source providers", { exact: true }),
  ).toBeVisible();
  await page.goto("/registry/providers?endpoint=%2Fv1%2F..%2Fprivate");
  await expect(
    page.getByText("That provider address is not valid.", { exact: true }),
  ).toBeVisible();
  await page.goto(`/registry/providers/${providerID}?sort=provider`);
  await expect(
    page.getByText("That provider address is not valid.", { exact: true }),
  ).toBeVisible();
  expect(state.requests).toHaveLength(1);
  expect(state.admin).toHaveLength(0);
});
test("late provider source response cannot resurrect data after newer disabled result", async ({
  page,
}) => {
  const state = await setup(page, { hold: true });
  await state.entered;
  state.enabled = false;
  await page
    .getByLabel("Search source providers", { exact: true })
    .fill("changed");
  await page
    .getByRole("button", { name: "Apply provider search", exact: true })
    .click();
  await expect(page.getByRole("alert")).toBeVisible();
  state.release();
  await state.finished;
  await expect(page.getByRole("table")).toHaveCount(0);
  expect(state.admin).toHaveLength(0);
});
test("provider navigation remains hidden on baseline public models when feature is off", async ({
  page,
}) => {
  const state = await setup(page, { path: "/registry", enabled: false });
  await expect(page.getByLabel("Public model families")).toBeVisible();
  await expect(
    page
      .getByRole("navigation")
      .getByRole("link", { name: "Providers", exact: true }),
  ).toHaveCount(0);
  expect(state.admin).toHaveLength(0);
});
