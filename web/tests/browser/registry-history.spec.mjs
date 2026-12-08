import { test, expect } from "./audited.mjs";
import { metadata, family } from "../registryFixtures.mjs";
import { defaultUpdates } from "../../src/registryHistory.ts";
import {
  historyResponse,
  lifecycleResponse,
} from "../registryHistoryFixtures.mjs";
async function setup(
  page,
  {
    path = "/registry/updates",
    history = true,
    lifecycle = true,
    rss = true,
    long = false,
  } = {},
) {
  const state = {
    history,
    lifecycle,
    rss,
    error: false,
    empty: false,
    paginate: false,
    hold: false,
    release: null,
    requests: [],
    private: [],
    errors: [],
  };
  page.on("pageerror", (e) => state.errors.push(e.message));
  await page.context().addCookies([
    {
      name: "operator-test",
      value: "PRIVATE_COOKIE",
      url: process.env.PLAYWRIGHT_TEST_BASE_URL,
    },
  ]);
  await page.route(
    (url) => url.pathname.startsWith("/registry/updates"),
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
          history_enabled: state.history,
          lifecycle_enabled: state.lifecycle,
          rss_enabled: state.rss,
          providers_enabled: true,
          compare_enabled: true,
          cost_comparison_enabled: true,
          coding_benchmarks_enabled: true,
          value_benchmarks_enabled: true,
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
    if (
      !["/v1/registry/history", "/v1/registry/lifecycle"].includes(url.pathname)
    )
      return route.fulfill({ status: 404, json: {} });
    if (state.error)
      return route.fulfill({
        status: 503,
        json: { private: "PRIVATE_CANARY" },
      });
    if (
      (url.pathname.endsWith("/history") && !state.history) ||
      (url.pathname.endsWith("/lifecycle") && !state.lifecycle)
    )
      return route.fulfill({ status: 404, json: {} });
    const query = {
      ...defaultUpdates(),
      view: url.pathname.endsWith("/history")
        ? "history"
        : url.searchParams.get("state"),
      kind: url.searchParams.get("kind") || "all",
      page: Number(url.searchParams.get("page") || 1),
      offset: Number(url.searchParams.get("offset") || 0),
      q: url.searchParams.get("q") || "",
      provider: url.searchParams.get("provider") || "",
      offer_id: url.searchParams.get("offer_id") || "",
      model_id: url.searchParams.get("model_id") || "",
    };
    const data = url.pathname.endsWith("/history")
      ? historyResponse(query, { empty: state.empty, long })
      : lifecycleResponse(query, { empty: state.empty, long });
    data.history_enabled = state.history;
    data.lifecycle_enabled = state.lifecycle;
    data.rss_enabled = state.rss;
    if (state.paginate) {
      data.total = 51;
      if (query.offset === 50 && data.events) {
        data.events[0].id = "e_" + "e".repeat(64);
        data.events[0].offer_id = "lab-one/second-result";
        data.events[0].before.id = "lab-one/second-result";
        data.events[0].after.id = "lab-one/second-result";
      }
    }
    if (state.hold && data.events)
      await new Promise((resolve) => (state.release = resolve));
    await route.fulfill({ json: data }).catch(() => {});
  });
  await page.goto(path);
  return state;
}
test("original commit window, exact before/after native prices and filtered RSS keep clocks/identities distinct", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("region", {
      name: "Original history source window",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByText("Price changes", { exact: true }).last(),
  ).toBeVisible();
  await page
    .getByText("Before and after source facts", { exact: false })
    .click();
  await expect(
    page.getByRole("heading", { name: "Parent snapshot", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("0.0000009", { exact: false }).first(),
  ).toBeVisible();
  await expect(
    page.getByText("0.000000123456789123456789", { exact: false }).first(),
  ).toBeVisible();
  await page.getByLabel("Exact original offer ID").fill("vendor/exact-listing");
  await page
    .getByRole("button", { name: "Apply source filters", exact: true })
    .click();
  await expect(
    page.getByRole("region", {
      name: "Original source change events",
      exact: true,
    }),
  ).toContainText("vendor/exact-listing");
  const href = new URL(
    await page
      .getByRole("link", { name: "Subscribe to selected source RSS" })
      .getAttribute("href"),
    "http://localhost",
  );
  expect(href.pathname).toBe("/v1/registry/history.rss");
  expect(href.searchParams.get("offer_id")).toBe("vendor/exact-listing");
  expect(href.searchParams.get("offset")).toBe("0");
  expect(state.private).toEqual([]);
  expect(state.errors).toEqual([]);
  for (const r of state.requests) {
    expect(r.headers.authorization).toBeUndefined();
    expect(r.headers.cookie).toBeUndefined();
  }
});
test("older source pages differ from event pagination and share/reload preserve both", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("region", {
      name: "Original history source window",
      exact: true,
    }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Older source commits", exact: true })
    .click();
  await expect(
    page.getByText("Original source page 2 · 1 selected commits", {
      exact: true,
    }),
  ).toBeVisible();
  expect(page.url()).toContain("page=2");
  state.paginate = true;
  await page
    .getByRole("button", { name: "Refresh source capture", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Next result listings", exact: true }),
  ).toBeEnabled();
  await page
    .getByRole("button", { name: "Next result listings", exact: true })
    .click();
  await expect(
    page.getByRole("region", {
      name: "Original source change events",
      exact: true,
    }),
  ).toContainText("second-result");
  expect(page.url()).toContain("offset=50");
  await page.reload();
  await expect(
    page.getByRole("region", {
      name: "Original source change events",
      exact: true,
    }),
  ).toContainText("second-result");
  await expect(
    page.getByText("Original source page 2 · 1 selected commits", {
      exact: true,
    }),
  ).toBeVisible();
});
test("new listings and current declared/replacement views retain separate source semantics and fetch boundaries", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("region", {
      name: "Original history source window",
      exact: true,
    }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Added listings", exact: true })
    .click();
  await page
    .getByText("Before and after source facts", { exact: false })
    .click();
  await expect(
    page.getByText("Listing not present in the parent snapshot.", {
      exact: true,
    }),
  ).toBeVisible();
  const before = state.requests.length;
  await page
    .getByRole("button", { name: "Published deprecations", exact: true })
    .click();
  await expect(
    page.getByRole("region", {
      name: "Published source lifecycle listings",
      exact: true,
    }),
  ).toBeVisible();
  await expect(page.getByText("Scheduled date", { exact: true })).toBeVisible();
  expect(
    state.requests
      .slice(before)
      .some((r) => r.url.pathname === "/v1/registry/history"),
  ).toBe(false);
  await page.getByRole("button", { name: "Replacements", exact: true }).click();
  await expect(
    page.getByText("source-replacement-label", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("No inferred equivalent model or automatic migration", {
      exact: true,
    }),
  ).toBeVisible();
});
test("current lifecycle works independently when history/RSS disabled", async ({
  page,
}) => {
  const state = await setup(page, {
    path: "/registry/updates?view=declared",
    history: false,
    rss: false,
  });
  await expect(
    page.getByRole("region", {
      name: "Published source lifecycle listings",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Catalog history", exact: true }),
  ).toBeDisabled();
  await expect(
    page.getByRole("link", { name: "Subscribe to selected source RSS" }),
  ).toHaveCount(0);
  expect(
    state.requests.some((r) => r.url.pathname === "/v1/registry/history"),
  ).toBe(false);
});
test("invalid drafts do not execute RSS links and held history never reappears after scope/flag loss", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("region", {
      name: "Original history source window",
      exact: true,
    }),
  ).toBeVisible();
  await page.getByLabel("Exact provider ID").fill(" padded");
  await expect(
    page.getByRole("link", { name: "Subscribe to selected source RSS" }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: "Apply source filters", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "bounded exact source filters",
  );
  expect(state.errors).toEqual([]);
  await page.getByLabel("Exact provider ID").fill("");
  // Clearing the field brings the draft back to the applied filters, so the
  // console reloads that view, and Apply stays disabled while it loads.
  // Holding before that load landed held it instead of Apply's, and Apply
  // never came back (public CI run 48013393694): wait for it to land.
  await expect(
    page.getByRole("region", {
      name: "Original source change events",
      exact: true,
    }),
  ).toBeVisible();
  state.hold = true;
  await page
    .getByRole("button", { name: "Apply source filters", exact: true })
    .click();
  await expect.poll(() => !!state.release).toBe(true);
  state.history = false;
  state.rss = false;
  await page
    .getByRole("button", { name: "Refresh source capture", exact: true })
    .click();
  await expect(
    page.getByRole("heading", {
      name: "This source update view is not enabled.",
    }),
  ).toBeVisible();
  state.release();
  await expect(
    page.getByRole("region", {
      name: "Original source change events",
      exact: true,
    }),
  ).toHaveCount(0);
});
test("empty source pages/error/invalid URLs preserve unknowns without invented history", async ({
  page,
}) => {
  const state = await setup(page);
  await expect(
    page.getByRole("region", {
      name: "Original history source window",
      exact: true,
    }),
  ).toBeVisible();
  state.empty = true;
  await page
    .getByRole("button", { name: "Older source commits", exact: true })
    .click();
  await expect(
    page.getByText("No selected commits", { exact: true }).first(),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Older source commits", exact: true }),
  ).toBeDisabled();
  state.error = true;
  await page
    .getByRole("button", { name: "Refresh source capture", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("could not be verified");
  expect(await page.locator("body").innerText()).not.toContain(
    "PRIVATE_CANARY",
  );
  await page.goto("/registry/updates?view=declared&page=2");
  await expect(
    page.getByRole("heading", { name: "That updates URL is not valid." }),
  ).toBeVisible();
  expect(state.private).toEqual([]);
});
for (const width of [1440, 390])
  test(`expanded original history and lifecycle layouts contain long fields at ${width}px`, async ({
    page,
  }, info) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page, { long: true });
    await expect(
      page.getByRole("region", {
        name: "Original history source window",
        exact: true,
      }),
    ).toBeVisible();
    await page
      .getByText("Before and after source facts", { exact: false })
      .click();
    await expect(
      page.getByRole("heading", { name: "Parent snapshot", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "Commit snapshot", exact: true }),
    ).toBeVisible();
    const badgeLines = await page
      .locator(".update-snapshots .registry-tag")
      .evaluateAll((tags) =>
        tags.map((tag) => {
          const range = document.createRange();
          range.selectNodeContents(tag);
          return range.getClientRects().length;
        }),
      );
    expect(badgeLines).toEqual([1, 1]);
    const textLeaks = await page.locator(".update-event").evaluate((event) => {
      const bounds = event.getBoundingClientRect(),
        leaks = [];
      for (const el of event.querySelectorAll("h3,p,code")) {
        const range = document.createRange();
        range.selectNodeContents(el);
        for (const box of range.getClientRects())
          if (
            box.width &&
            (box.left < bounds.left - 1 || box.right > bounds.right + 1)
          )
            leaks.push(el.tagName);
      }
      return leaks;
    });
    expect(textLeaks).toEqual([]);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    if (width === 390) {
      const oldWrapping = await page.evaluate(() => {
        const rule = [...document.styleSheets]
          .flatMap((sheet) => [...sheet.cssRules])
          .find(
            (rule) =>
              rule.selectorText === ".registry-updates-page .update-event p",
          );
        if (!rule) throw new Error("Missing owned wrapping rule");
        const previous = rule.style.getPropertyValue("overflow-wrap");
        rule.style.setProperty("overflow-wrap", "normal");
        return previous;
      });
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth > innerWidth + 1,
        ),
      ).toBe(true);
      await page.evaluate((previous) => {
        const rule = [...document.styleSheets]
          .flatMap((sheet) => [...sheet.cssRules])
          .find(
            (rule) =>
              rule.selectorText === ".registry-updates-page .update-event p",
          );
        rule.style.setProperty("overflow-wrap", previous);
      }, oldWrapping);
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth + 1,
        ),
      ).toBe(true);
    }
    await page.screenshot({
      path: info.outputPath(`history-${width}.png`),
      fullPage: true,
    });
    await page
      .getByRole("button", { name: "Replacements", exact: true })
      .click();
    await expect(
      page.getByRole("region", {
        name: "Published source lifecycle listings",
        exact: true,
      }),
    ).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    const overflow = await page
      .locator(".lifecycle-table")
      .evaluate((table) => {
        const failures = [];
        for (const cell of table.querySelectorAll("td,th")) {
          const bounds = cell.getBoundingClientRect();
          for (const el of cell.querySelectorAll("strong,small,code,a")) {
            const range = document.createRange();
            range.selectNodeContents(el);
            for (const box of range.getClientRects())
              if (
                box.width &&
                (box.left < bounds.left - 1 || box.right > bounds.right + 1)
              )
                failures.push(el.textContent);
          }
        }
        return failures;
      });
    expect(overflow).toEqual([]);
    await page.screenshot({
      path: info.outputPath(`lifecycle-${width}.png`),
      fullPage: true,
    });
  });
