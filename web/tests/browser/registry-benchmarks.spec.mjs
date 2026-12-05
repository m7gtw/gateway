import { test, expect } from "./audited.mjs";
import { metadata, family } from "../registryFixtures.mjs";
import { compareResponse, familyID } from "../registryCompareFixtures.mjs";
import { benchmarkResponse } from "../registryBenchmarksFixtures.mjs";
async function setup(
  page,
  {
    path = "/registry/benchmarks",
    coding = true,
    value = true,
    long = false,
  } = {},
) {
  const state = {
    coding,
    value,
    error: false,
    empty: false,
    hold: false,
    release: null,
    paginate: false,
    requests: [],
    private: [],
    pageErrors: [],
  };
  page.on("pageerror", (e) => state.pageErrors.push(e.message));
  await page.context().addCookies([
    {
      name: "operator-test",
      value: "PRIVATE_COOKIE",
      url: process.env.PLAYWRIGHT_TEST_BASE_URL,
    },
  ]);
  await page.route(
    (url) =>
      url.pathname.startsWith("/registry/benchmarks") ||
      url.pathname.startsWith("/registry/compare"),
    async (route) => route.fulfill({ response: await page.request.get("/ui") }),
  );
  await page.route("**/api/v1/admin/**", async (route) => {
    state.private.push(route.request().url());
    await route.fulfill({ status: 401, json: {} });
  });
  await page.route("**/v1/registry/**", async (route) => {
    const url = new URL(route.request().url());
    state.requests.push({ url, headers: route.request().headers() });
    if (url.pathname === "/v1/registry/models")
      return route.fulfill({
        json: {
          ...metadata,
          coding_benchmarks_enabled: state.coding,
          value_benchmarks_enabled: state.value,
          compare_enabled: true,
          providers_enabled: true,
          cost_comparison_enabled: true,
          models: [family],
          total: 1,
          limit: 1,
          offset: 0,
          filters_enabled: false,
          facets: {
            providers: [],
            modes: [],
            input_modalities: [],
            output_modalities: [],
          },
        },
      });
    if (url.pathname === "/v1/registry/compare")
      return route.fulfill({
        json: {
          ...compareResponse([familyID], false),
          coding_benchmarks_enabled: state.coding,
          value_benchmarks_enabled: state.value,
        },
      });
    if (url.pathname !== "/v1/registry/benchmarks")
      return route.fulfill({ status: 404, json: {} });
    if (state.error)
      return route.fulfill({ status: 503, json: { secret: "PRIVATE_CANARY" } });
    const query = {
        profile: url.searchParams.get("profile"),
        model_id: url.searchParams.get("model_id") || undefined,
        q: url.searchParams.get("q") || "",
        offset: Number(url.searchParams.get("offset") || 0),
      },
      response = benchmarkResponse(query, { long });
    response.coding_enabled = state.coding;
    response.value_enabled = state.value;
    if (!(query.profile === "coding" ? state.coding : state.value))
      return route.fulfill({ status: 404, json: {} });
    if (state.empty) {
      response.total = 0;
      response.rows = [];
    }
    if (state.paginate) {
      response.total = 51;
      if (query.offset === 50) {
        response.rows[0].id = "r_" + "d".repeat(64);
        response.rows[0].source_id = "second-page.json";
        response.rows[0].source_url = response.rows[0].source_url.replace(
          "original-run.json",
          "second-page.json",
        );
      }
    }
    if (state.hold) await new Promise((resolve) => (state.release = resolve));
    await route.fulfill({ json: response }).catch(() => {});
  });
  await page.goto(path);
  return state;
}
async function load(page) {
  await page
    .getByLabel("Source dataset cohort")
    .selectOption("terminal_bench_4");
  await page
    .getByRole("button", { name: "Load original runs", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Original benchmark runs", exact: true }),
  ).toBeVisible();
}
test("explicit source cohort, original coding/counts/settings/rights, public-only requests and profile separation", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("heading", { name: "Coding success. Reported value." }),
  ).toBeVisible();
  expect(
    state.requests.filter((r) => r.url.pathname.endsWith("/benchmarks")),
  ).toHaveLength(0);
  await page
    .getByRole("button", { name: "Load original runs", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "Choose the explicit source dataset cohort",
  );
  await load(page);
  await expect(page.getByText("50.000000%", { exact: true })).toBeVisible();
  await expect(
    page.getByText("10 successes / 20 trials", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("Value profile not requested", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("Published model release date: 2026-08-01"),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Original benchmark source provenance" }),
  ).toContainText("Apache-2.0");
  await page.getByText("Exact ratios and limitations", { exact: true }).click();
  await expect(
    page.getByText("Coding: 1000 / 20 percent", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Source-reported value", exact: true })
    .click();
  await expect(page.getByText("40.000000", { exact: true })).toBeVisible();
  await expect(page.getByText("50.000000%", { exact: true })).toHaveCount(0);
  await expect(
    page.getByText("Cost coverage unknown", { exact: true }),
  ).toBeVisible();
  expect(state.private).toEqual([]);
  expect(state.pageErrors).toEqual([]);
  for (const req of state.requests) {
    expect(req.headers.authorization).toBeUndefined();
    expect(req.headers.cookie).toBeUndefined();
  }
});
test("value-only instance preserves independent flag, exact filter, share URL reload and pagination", async ({
  page,
}) => {
  const state = await setup(page, { value: true, coding: false });
  await expect(
    page.getByRole("button", { name: "Coding success", exact: true }),
  ).toBeDisabled();
  await page
    .getByRole("button", { name: "Source-reported value", exact: true })
    .click();
  await page.getByLabel("Exact source model ID").fill("vendor/exact-model");
  state.paginate = true;
  await load(page);
  await expect(
    page.getByText("vendor/exact-model", { exact: true }),
  ).toBeVisible();
  expect(state.requests.at(-1).url.searchParams.get("model_id")).toBe(
    "vendor/exact-model",
  );
  await page
    .getByRole("button", { name: "Next benchmark runs", exact: true })
    .click();
  await expect(
    page.getByText("second-page.json", { exact: true }),
  ).toBeVisible();
  expect(page.url()).toContain("profile=value");
  expect(page.url()).toContain("offset=50");
  await page.reload();
  await expect(
    page.getByText("second-page.json", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Clear exact model filter", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Original benchmark runs", exact: true }),
  ).toBeVisible();
  expect(state.requests.at(-1).url.searchParams.has("model_id")).toBe(false);
});
test("held old source results clear on draft/cohort or independent flag loss", async ({
  page,
}) => {
  const state = await setup(page);
  state.hold = true;
  await page
    .getByLabel("Source dataset cohort")
    .selectOption("terminal_bench_4");
  await page
    .getByRole("button", { name: "Load original runs", exact: true })
    .click();
  await expect.poll(() => !!state.release).toBe(true);
  await page.getByLabel("Search original runs").fill("changed");
  state.hold = false;
  state.release();
  await expect(
    page.getByRole("region", { name: "Original benchmark runs", exact: true }),
  ).toHaveCount(0);
  state.coding = false;
  await page
    .getByRole("button", { name: "Refresh captured source", exact: true })
    .click();
  await expect(
    page.getByRole("heading", {
      name: "This benchmark profile is not enabled.",
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Original benchmark runs", exact: true }),
  ).toHaveCount(0);
});
test("empty/error/invalid URL never invent a zero score or fall into administration", async ({
  page,
}) => {
  const state = await setup(page);
  state.empty = true;
  await load(page);
  await expect(
    page.getByText("No original runs match these exact source filters.", {
      exact: false,
    }),
  ).toBeVisible();
  state.error = true;
  await page
    .getByRole("button", { name: "Refresh captured source", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("could not be verified");
  await expect(
    page.getByRole("region", { name: "Original benchmark runs", exact: true }),
  ).toHaveCount(0);
  expect(await page.locator("body").innerText()).not.toContain(
    "PRIVATE_CANARY",
  );
  await page.goto("/registry/benchmarks?profile=coding&cohort=other");
  await expect(
    page.getByRole("heading", { name: "That benchmark URL is not valid." }),
  ).toBeVisible();
  expect(state.private).toEqual([]);
});
test("selected comparison handoff is an explicit literal source search, never a matched score or alias claim", async ({
  page,
}) => {
  await setup(page, { path: `/registry/compare?models=${familyID}` });
  const link = page.getByRole("link", {
    name: "Search original coding runs",
    exact: true,
  });
  await expect(link).toBeVisible();
  const href = new URL(await link.getAttribute("href"), "http://localhost");
  expect(href.searchParams.get("q")).toBe(family.model_id);
  expect(href.searchParams.has("model_id")).toBe(false);
  await link.click();
  await expect(page.getByLabel("Search original runs")).toHaveValue(
    family.model_id,
  );
  await expect(
    page.getByRole("region", { name: "Original benchmark runs", exact: true }),
  ).toBeVisible();
});
for (const width of [1440, 390, 300])
  test(`benchmark original fields stay contained at ${width}px`, async ({
    page,
  }, info) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page, { long: true });
    await load(page);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    const failures = await page
      .locator(".benchmark-table")
      .evaluate((table) => {
        const failed = [];
        for (const td of table.querySelectorAll("th,td")) {
          const bounds = td.getBoundingClientRect();
          for (const el of td.querySelectorAll("a,code,strong,small")) {
            const range = document.createRange();
            range.selectNodeContents(el);
            for (const box of range.getClientRects())
              if (
                box.width &&
                (box.left < bounds.left - 1 || box.right > bounds.right + 1)
              )
                failed.push(el.textContent);
          }
        }
        return failed;
      });
    expect(failures).toEqual([]);
    await page.screenshot({
      path: info.outputPath(`benchmarks-${width}.png`),
      fullPage: true,
    });
  });
