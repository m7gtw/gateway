import { test, expect } from "./audited.mjs";
import { metadata, family } from "../registryFixtures.mjs";
import { qualityResponse, qualityFlags } from "../registryQualityFixtures.mjs";
import { providerIndex } from "../registryProvidersFixtures.mjs";
import { compareResponse, familyID } from "../registryCompareFixtures.mjs";
import { benchmarkResponse } from "../registryBenchmarksFixtures.mjs";
import { historyResponse } from "../registryHistoryFixtures.mjs";
import { defaultUpdates } from "../../src/registryHistory.ts";
async function setup(
  page,
  {
    path = "/registry/quality",
    hub = false,
    docs = false,
    quality = true,
    long = false,
  } = {},
) {
  const state = {
    hub,
    docs,
    quality,
    error: false,
    hold: false,
    release: null,
    requests: [],
    private: [],
    errors: [],
  };
  page.on("pageerror", (e) => state.errors.push(e.message));
  const flags = () => ({
    ...qualityFlags,
    general_benchmarks_enabled: state.quality,
    hub_enabled: state.hub,
    docs_enabled: state.docs,
    docs_site_url: state.docs ? "https://docs.example.com/" : "",
  });
  await page.context().addCookies([
    {
      name: "operator-test",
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
    state.private.push(route.request().url());
    await route.fulfill({ status: 401, json: {} });
  });
  await page.route("**/v1/registry/**", async (route) => {
    const url = new URL(route.request().url());
    state.requests.push({ url, headers: route.request().headers() });
    if (url.pathname === "/v1/registry/models") {
      const limit = Number(url.searchParams.get("limit") || 50),
        offset = Number(url.searchParams.get("offset") || 0);
      return route.fulfill({
        json: {
          ...metadata,
          ...flags(),
          filters_enabled: false,
          facets: {
            providers: [],
            modes: [],
            input_modalities: [],
            output_modalities: [],
          },
          models: [family],
          total: 1,
          limit,
          offset,
        },
      });
    }
    if (url.pathname === "/v1/registry/providers")
      return route.fulfill({
        json: { ...providerIndex(0, undefined, 2), ...flags() },
      });
    if (url.pathname === "/v1/registry/compare")
      return route.fulfill({
        json: { ...compareResponse([familyID], false), ...flags() },
      });
    if (url.pathname === "/v1/registry/benchmarks") {
      const data = benchmarkResponse({
        profile: url.searchParams.get("profile") || "value",
        offset: 0,
      });
      data.cohorts[0].method = data.method;
      data.source.warnings = ["shared_warning"];
      data.warnings = ["shared_warning", "other_warning"];
      return route.fulfill({ json: { ...data, ...flags() } });
    }
    if (url.pathname === "/v1/registry/history") {
      const q = {
          ...defaultUpdates(),
          page: Number(url.searchParams.get("page") || 1),
          offset: 0,
        },
        data = historyResponse(q);
      data.source.warnings = ["shared_warning"];
      data.warnings = ["shared_warning", "other_warning"];
      return route.fulfill({ json: { ...data, ...flags() } });
    }
    if (url.pathname !== "/v1/registry/quality")
      return route.fulfill({ status: 404, json: {} });
    if (!state.quality)
      return route.fulfill({ status: 404, json: { secret: "PRIVATE_CANARY" } });
    if (state.error)
      return route.fulfill({ status: 503, json: { secret: "PRIVATE_CANARY" } });
    const query = {
        q: url.searchParams.get("q") || "",
        organization: url.searchParams.get("organization") || "",
        offset: Number(url.searchParams.get("offset") || 0),
      },
      data = qualityResponse(query, { long, flags: flags() });
    if (state.hold) await new Promise((resolve) => (state.release = resolve));
    return route.fulfill({ json: data }).catch(() => {});
  });
  await page.goto(path);
  return state;
}
test("full original ECI preserves point scale, uncertainty/unknowns, global-rank filtering and shareable pagination", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("region", {
      name: "Original general ECI results",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByText("200.123456789123456789", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("199.123456789123456789–201.123456789123456789", {
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByText("Organization not published", { exact: true }).first(),
  ).toBeVisible();
  await expect(
    page.getByText("Interval not published", { exact: true }).first(),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Next ECI models", exact: true })
    .click();
  await expect(page.getByText("#51", { exact: true })).toBeVisible();
  expect(page.url()).toContain("offset=50");
  await page.reload();
  await expect(page.getByText("#51", { exact: true })).toBeVisible();
  await page
    .getByRole("button", { name: "Clear ECI filters", exact: true })
    .click();
  await expect(page.getByText("#1", { exact: true })).toBeVisible();
  await page
    .getByRole("combobox", { name: "Published organization", exact: true })
    .selectOption("Published Lab");
  await page
    .getByRole("button", { name: "Apply ECI filters", exact: true })
    .click();
  await expect(page.getByText("#3", { exact: true })).toBeVisible();
  await expect(page.getByText("#2", { exact: true })).toHaveCount(0);
  expect(page.url()).toContain("organization=Published+Lab");
  expect(state.private).toEqual([]);
  for (const req of state.requests) {
    expect(req.headers.authorization).toBeUndefined();
    expect(req.headers.cookie).toBeUndefined();
  }
});
test("quality empty/error/flag loss and held-source replacement never expose old scores or private fallback", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("region", {
      name: "Original general ECI results",
      exact: true,
    }),
  ).toBeVisible();
  await page.getByLabel("Search original ECI models").fill("does-not-exist");
  await page
    .getByRole("button", { name: "Apply ECI filters", exact: true })
    .click();
  await expect(
    page.getByText("No original ECI rows match these source filters.", {
      exact: false,
    }),
  ).toBeVisible();
  state.error = true;
  await page
    .getByRole("button", { name: "Refresh original ECI", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("could not be verified");
  await expect(
    page.getByRole("region", {
      name: "Original general ECI results",
      exact: true,
    }),
  ).toHaveCount(0);
  state.error = false;
  state.hold = true;
  await page
    .getByRole("button", { name: "Clear ECI filters", exact: true })
    .click();
  await expect.poll(() => !!state.release).toBe(true);
  await page.getByLabel("Search original ECI models").fill("changed");
  state.quality = false;
  state.hold = false;
  state.release();
  await page
    .getByRole("button", { name: "Apply ECI filters", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("not enabled");
  await expect(
    page.getByRole("region", {
      name: "Original general ECI results",
      exact: true,
    }),
  ).toHaveCount(0);
  expect(await page.locator("body").innerText()).not.toContain(
    "PRIVATE_CANARY",
  );
  expect(state.errors).toEqual([]);
});
test("all public research controllers advertise General quality while Hub/Docs follow explicit safe flags", async ({
  page,
}) => {
  const state = await setup(page, {
    path: "/registry",
    quality: true,
    hub: false,
    docs: false,
  });
  for (const path of [
    "/registry",
    "/registry/providers",
    "/registry/compare",
    "/registry/calculator",
    "/registry/benchmarks",
    "/registry/updates",
  ]) {
    await page.goto(path);
    const nav = page.getByRole("navigation", {
      name: "Public registry navigation",
      exact: true,
    });
    await expect(
      nav.getByRole("link", { name: "General quality", exact: true }),
    ).toBeVisible();
    await expect(
      nav.getByRole("link", { name: "Published aliases", exact: true }),
    ).toHaveCount(0);
    await expect(
      nav.getByRole("link", { name: "Documentation", exact: false }),
    ).toHaveCount(0);
    await expect(
      page.locator('a[href^="/docs/"], a[href^="https://docs.example.com/"]'),
    ).toHaveCount(0);
  }
  await page
    .getByRole("navigation", { name: "Public registry navigation" })
    .getByRole("link", { name: "General quality", exact: true })
    .click();
  await expect(
    page.getByRole("region", {
      name: "Original general ECI results",
      exact: true,
    }),
  ).toBeVisible();
  state.hub = true;
  state.docs = true;
  await page
    .getByRole("button", { name: "Refresh original ECI", exact: true })
    .click();
  const nav = page.getByRole("navigation", {
    name: "Public registry navigation",
  });
  await expect(
    nav.getByRole("link", { name: "Published aliases", exact: true }),
  ).toBeVisible();
  await expect(
    nav.getByRole("link", { name: "Documentation", exact: true }),
  ).toHaveAttribute(
    "href",
    "https://docs.example.com/features/public-model-research/",
  );
  expect(state.private).toEqual([]);
});
test("coding/value and history source panels deduplicate identical statements; vision stays explicitly unknown", async ({
  page,
}) => {
  await setup(page, {
    path: "/registry/benchmarks?profile=value&cohort=terminal_bench_4",
  });
  const benchmark = page.getByRole("region", {
    name: "Original benchmark source provenance",
    exact: true,
  });
  await expect(benchmark).toBeVisible();
  await expect(
    benchmark.getByText("shared warning", { exact: true }),
  ).toHaveCount(1);
  await expect(
    benchmark.getByText(
      "Original source configurations; exact fractions; source-reported cost/time incomplete",
      { exact: true },
    ),
  ).toHaveCount(1);
  await expect(
    page.getByRole("link", {
      name: "General capability · ECI points",
      exact: true,
    }),
  ).toBeVisible();
  await page.goto("/registry/updates");
  const history = page.getByRole("region", {
    name: "Original history source window",
    exact: true,
  });
  await expect(
    history.getByText("shared warning", { exact: true }),
  ).toHaveCount(1);
  await page.goto(`/registry/compare?models=${familyID}`);
  const vision = page
    .getByRole("rowheader", { name: "vision", exact: true })
    .locator("..");
  await expect(vision).toContainText("Unknown across offers");
  await expect(vision).toContainText("0 Yes · 0 No · 2 Unknown");
});
for (const width of [1440, 390])
  test(`full source quality and integrated public navigation stay aligned at ${width}px`, async ({
    page,
  }, info) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page, { long: true, hub: true, docs: true });
    await expect(
      page.getByRole("region", {
        name: "Original general ECI results",
        exact: true,
      }),
    ).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    const leaks = await page.locator(".quality-table").evaluate((table) => {
      const failed = [];
      for (const cell of table.querySelectorAll("td,th")) {
        const bounds = cell.getBoundingClientRect();
        for (const node of cell.querySelectorAll("strong,small,code,time")) {
          const range = document.createRange();
          range.selectNodeContents(node);
          for (const box of range.getClientRects())
            if (
              box.width &&
              (box.left < bounds.left - 1 || box.right > bounds.right + 1)
            )
              failed.push(node.tagName);
        }
      }
      return failed;
    });
    expect(leaks).toEqual([]);
    await page.screenshot({
      path: info.outputPath(`quality-${width}.png`),
      fullPage: true,
    });
  });
