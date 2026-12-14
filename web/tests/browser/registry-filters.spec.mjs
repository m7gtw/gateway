import { test, expect } from "./audited.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
import {
  facets,
  model,
  page as researchPage,
} from "../registryFiltersFixtures.mjs";
import { list, imageFamily, detail, familyID } from "../registryFixtures.mjs";
async function setup(
  page,
  { enabled = true, hold = false, path = "/registry", malformed = false } = {},
) {
  const requests = [],
    admin = [];
  let enter, done, release;
  const entered = new Promise((resolve) => (enter = resolve)),
    finished = new Promise((resolve) => (done = resolve)),
    waiting = new Promise((resolve) => (release = resolve));
  const state = {
    requests,
    admin,
    enabled,
    hold,
    entered,
    finished,
    release,
    malformed,
  };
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
    const url = new URL(route.request().url());
    requests.push(url);
    if (url.pathname !== "/v1/registry/models")
      return route.fulfill({ json: detail() });
    if (!state.enabled) {
      if (
        [...url.searchParams.keys()].some(
          (key) => !["q", "limit", "offset"].includes(key),
        )
      )
        return route.fulfill({ status: 400, json: {} });
      return route.fulfill({ json: list() });
    }
    const first = model(),
      unknown = {
        ...structuredClone(imageFamily),
        matching_offer_ids: [imageFamily.offers[0].id],
        columns: {},
      };
    let body = {
      ...researchPage(),
      models: [first, unknown],
      total: 51,
      offset: Number(url.searchParams.get("offset") || 0),
    };
    if (url.searchParams.get("provider")) body = { ...body, models: [first] };
    if (url.searchParams.get("json") === "false")
      body = { ...body, models: [], total: 0 };
    if (url.searchParams.get("offset") === "50")
      body = { ...body, models: [unknown] };
    if (state.malformed) body.models[0].columns.input_price.currency = "DBU";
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
    await route.fulfill({ json: body });
  });
  await page.goto(path);
  return state;
}
for (const width of [1440, 390, 300])
  test(`research filters and attributed exact table at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const state = await setup(page);
    const form = page.getByRole("form", {
      name: "Advanced public research filters",
    });
    await expect(form).toBeVisible();
    await expect(page.getByRole("table")).toBeVisible();
    await expect(page.getByRole("table")).toContainText(
      "0.000000123456789123456789",
    );
    await expect(page.getByRole("table")).toContainText("Not published");
    await expect(page.getByRole("table")).toContainText(
      "lab-one/orion-2026-11-01",
    );
    await form.getByLabel("Provider", { exact: true }).selectOption("lab-one");
    await form.getByLabel("Source mode", { exact: true }).selectOption("chat");
    await form.getByLabel("text", { exact: true }).check();
    await form.getByLabel("image", { exact: true }).check();
    await form.getByLabel("Tools", { exact: true }).selectOption("true");
    await form.getByLabel("Reasoning", { exact: true }).selectOption("false");
    await form.getByLabel("Minimum input tokens", { exact: true }).fill("10");
    await form
      .getByLabel("Published zero USD rate", { exact: true })
      .selectOption("false");
    await form
      .getByRole("button", { name: "Apply research filters", exact: true })
      .click();
    await expect(page).toHaveURL(/provider=lab-one/);
    const applied = state.requests.at(-1).searchParams;
    expect(applied.get("input_modalities")).toBe("text,image");
    expect(applied.get("tools")).toBe("true");
    expect(applied.get("reasoning")).toBe("false");
    expect(applied.get("zero_listed_price")).toBe("false");
    await page
      .getByRole("columnheader")
      .getByRole("button", { name: "Input rate", exact: true })
      .click();
    await expect(page).toHaveURL(/sort=input_price&direction=asc/);
    await expect(
      page.getByRole("columnheader").filter({ hasText: "Input rate" }),
    ).toHaveAttribute("aria-sort", "ascending");
    const layout = await page
      .locator(".registry-table-scroll")
      .evaluate((el) => ({
        pageWidth: document.documentElement.scrollWidth,
        viewport: innerWidth,
        inside: el.scrollWidth > el.clientWidth,
        overflow: getComputedStyle(el).overflowX,
      }));
    expect(layout.pageWidth).toBeLessThanOrEqual(width);
    expect(layout.overflow).toBe("auto");
    if (width < 700) expect(layout.inside).toBe(true);
    const metricFits = await page
      .locator(".registry-metric strong")
      .evaluateAll((nodes) =>
        nodes.every((node) => {
          const range = document.createRange();
          range.selectNodeContents(node);
          return (
            range.getBoundingClientRect().right <=
            node.closest("td").getBoundingClientRect().right
          );
        }),
      );
    expect(metricFits).toBe(true);
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/registry-filters-${width}.png`,
      fullPage: true,
    });
    await page
      .locator(".registry-research-table")
      .evaluate((el) =>
        el.style.setProperty("min-width", "1600px", "important"),
      );
    await page
      .locator(".registry-table-scroll")
      .evaluate((el) =>
        el.style.setProperty("overflow-x", "visible", "important"),
      );
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeGreaterThan(width);
    await page
      .locator(".registry-table-scroll")
      .evaluate((el) => el.style.removeProperty("overflow-x"));
    await page
      .locator(".registry-research-table")
      .evaluate((el) => el.style.removeProperty("min-width"));
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width);
    expect(state.admin).toHaveLength(0);
  });
test("filter URL survives pagination, direct reload, source sort and explicit reset", async ({
  page,
}) => {
  const state = await setup(page, {
    path: "/registry?tools=true&input_modalities=text&sort=input_price&direction=desc",
  });
  await expect(page.getByRole("table")).toBeVisible();
  await page.getByRole("button", { name: "Next models", exact: true }).click();
  await expect(page).toHaveURL(/offset=50/);
  expect(state.requests.at(-1).searchParams.get("tools")).toBe("true");
  expect(state.requests.at(-1).searchParams.get("sort")).toBe("input_price");
  await page.reload();
  await expect(page.getByLabel("Tools", { exact: true })).toHaveValue("true");
  await expect(page.getByLabel("Direction", { exact: true })).toHaveValue(
    "desc",
  );
  await page
    .getByRole("button", { name: "Reset research filters", exact: true })
    .click();
  await expect(page).toHaveURL(/\/registry$/);
  await expect(page.getByLabel("Tools", { exact: true })).toHaveValue("");
  expect(state.admin).toHaveLength(0);
});
test("unknown facts do not become published false and malformed price proof is refused", async ({
  page,
}) => {
  const state = await setup(page);
  await page.getByLabel("JSON schema", { exact: true }).selectOption("false");
  await page
    .getByRole("button", { name: "Apply research filters", exact: true })
    .click();
  await expect(
    page.getByText("No source models found", { exact: true }),
  ).toBeVisible();
  state.malformed = true;
  await page
    .getByRole("button", { name: "Reset research filters", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("could not be verified");
  await expect(page.getByRole("table")).toHaveCount(0);
});
test("disabled advanced feature keeps legacy cards and refuses advanced bookmarked query", async ({
  page,
}) => {
  const state = await setup(page, { enabled: false });
  await expect(page.locator(".registry-model-card")).toHaveCount(2);
  await expect(
    page.getByRole("form", { name: "Advanced public research filters" }),
  ).toHaveCount(0);
  await expect(page.getByRole("table")).toHaveCount(0);
  await page.goto("/registry?tools=true");
  await expect(page.getByRole("alert")).toContainText("query is invalid");
  expect(state.admin).toHaveLength(0);
});
test("held enabled snapshot cannot restore advanced controls after public flag loss", async ({
  page,
}) => {
  const state = await setup(page, { hold: true });
  await state.entered;
  state.enabled = false;
  await page.getByLabel("Search public source models").fill("changed");
  await page
    .getByRole("button", { name: "Search models", exact: true })
    .click();
  await expect(page.locator(".registry-model-card")).toHaveCount(2);
  state.release();
  await state.finished;
  await expect(
    page.getByRole("form", { name: "Advanced public research filters" }),
  ).toHaveCount(0);
  await expect(page.getByRole("table")).toHaveCount(0);
});
