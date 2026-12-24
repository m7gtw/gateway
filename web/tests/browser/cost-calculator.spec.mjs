import { test, expect } from "./audited.mjs";
import { pageScrollWidth, scrollPageTop } from "./page-scroll.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

function quote(body, mode = "available") {
  const media = body.quantity !== undefined;
  const out = {
    status: mode === "partial" || mode === "unknown" ? mode : "available",
    currency: "USD",
    basis_id: "a".repeat(64),
    source: body.source,
    model_id: body.model_id,
    ...(body.source === "configured"
      ? {
          alias: body.alias,
          provider_id: body.provider_id,
          rate_source: "manual",
          manual_fallback: true,
          effective_from: "2026-01-01T00:00:00Z",
        }
      : {}),
    source_url: "https://example.com/pricing",
    fetched_at: "2026-11-06T09:00:00Z",
    stale: true,
    confidence:
      mode === "disagreement" ? "higher_of_disagreeing" : "single_source",
    unit: media ? body.unit : "per_million_text_tokens",
    ...(media
      ? {
          quantity: body.quantity
            .replace(/(\.\d*?)0+$/, "$1")
            .replace(/\.$/, ""),
          unit_price: "0.02",
        }
      : {
          input_tokens: body.input_tokens,
          output_tokens: body.output_tokens,
          input_per_million: "0.15",
          output_per_million: "0.6",
        }),
    requests_per_day: body.requests_per_day || "1",
    known_subtotal_usd: media ? "0.05" : "0.00045",
    known_daily_subtotal_usd: media ? "1" : "0.009",
    known_thirty_day_subtotal_usd: media ? "30" : "0.27",
    total_usd: media ? "0.05" : "0.00045",
    daily_usd: media ? "1" : "0.009",
    thirty_day_usd: media ? "30" : "0.27",
    coverage: [media ? "published_media_unit" : "base_text_tokens"],
    warnings: ["excludes_cache_context_tiers", "not_an_invoice"],
  };
  if (mode === "disagreement") out.warnings.push("sources_disagree");
  if (out.status !== "available")
    for (const key of ["total_usd", "daily_usd", "thirty_day_usd"])
      delete out[key];
  if (mode === "unknown")
    for (const key of [
      "known_subtotal_usd",
      "known_daily_subtotal_usd",
      "known_thirty_day_subtotal_usd",
    ])
      delete out[key];
  if (mode === "malformed") out.total_usd = null;
  return out;
}
async function setup(
  page,
  { enabled = true, access = true, automatic = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_user_id = "calculator-test-admin";
  config.features.advisory_cost_calculator = enabled;
  config.features.automatic_price_catalog = automatic;
  if (automatic)
    config.models[0] = {
      ...config.models[0],
      id: "image-route",
      capabilities: ["images"],
      targets: [{ provider: "openai", model: "lab/image" }],
    };
  if (!access)
    config.permissions = config.permissions.filter(
      (value) => value !== "catalog:read",
    );
  const requests = [];
  const state = {
    mode: "available",
    conflict: false,
    hold: false,
    release: () => {},
    entered: Promise.resolve(),
    done: Promise.resolve(),
  };
  let enter, finish, release;
  state.entered = new Promise((resolve) => (enter = resolve));
  state.done = new Promise((resolve) => (finish = resolve));
  const waiting = new Promise((resolve) => (release = resolve));
  state.release = release;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/pricing/estimate") {
      const body = req.postDataJSON();
      requests.push(body);
      if (state.hold) {
        enter();
        await waiting;
        try {
          await route.fulfill({ json: quote(body) });
        } catch {
        } finally {
          finish();
        }
        return;
      }
      if (state.conflict)
        return route.fulfill({
          status: 409,
          json: { error: { message: "Private synthetic detail" } },
        });
      return route.fulfill({ json: quote(body, state.mode) });
    }
    if (req.method() !== "GET") return route.fulfill({ status: 405, json: {} });
    if (path === "/catalog/models") {
      const source = url.searchParams.get("source");
      return route.fulfill({
        json: {
          source,
          source_url:
            source === "modelsdev"
              ? "https://models.dev/api.json"
              : "https://openrouter.ai/api/v1/models",
          fetched_at: "2026-11-06T09:00:00Z",
          stale: false,
          models: [
            {
              id: "lab/exact",
              name: "Published model",
              source,
              parameters: ["tools"],
            },
          ],
        },
      });
    }
    if (path === "/pricing")
      return route.fulfill({
        json: {
          generated_at: "2026-11-06T12:00:00Z",
          currency: "USD",
          items: [
            {
              alias: config.models[0].id,
              provider_id: config.models[0].targets[0].provider,
              model_id: config.models[0].targets[0].model,
              status: "available",
              stale: false,
              input_per_million: "0.15",
              output_per_million: "0.6",
              unit: "per_image",
              unit_price: "0.02",
            },
          ],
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
  await openFold(page, "Discover available models");
  if (await nav.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  if (automatic) await openFold(page, "Automatic model pricing");
  await openFold(page, "Cost calculator");
  const panel = page.getByRole("region", {
    name: "Advisory cost calculator",
    exact: true,
  });
  return { config, requests, state, panel };
}
async function selected(page, panel) {
  await page
    .locator(".external-model-row")
    .getByRole("button", { name: "Estimate cost", exact: true })
    .click();
  await expect(
    panel.getByLabel("Published model ID", { exact: true }),
  ).toHaveValue("lab/exact");
  await panel.getByLabel("Requests per day", { exact: true }).fill("20");
}
for (const width of [1440, 390])
  test(`exact cost quote, periods and source coverage at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 950 });
    const { panel, requests } = await setup(page);
    await selected(page, panel);
    await panel
      .getByRole("button", { name: "Calculate estimate", exact: true })
      .click();
    const result = panel.getByLabel("Advisory quote", { exact: true });
    await expect(result.getByText("$0.27", { exact: true })).toBeVisible();
    await expect(result).toContainText("Stale reference rate");
    await expect(result).toContainText(
      "Fixed 30-day projection, not a calendar bill",
    );
    expect(requests[0]).toEqual({
      source: "openrouter",
      model_id: "lab/exact",
      input_tokens: "1000",
      output_tokens: "500",
      requests_per_day: "20",
    });
    const layout = await panel.evaluate((el) => ({
      padding: parseFloat(getComputedStyle(el).paddingLeft),
      rem: parseFloat(getComputedStyle(document.documentElement).fontSize),
      columns: getComputedStyle(
        el.querySelector(".cost-calculator-fields"),
      ).gridTemplateColumns.split(" ").length,
      width: document.documentElement.scrollWidth,
      viewport: innerWidth,
      background: getComputedStyle(el.querySelector("input")).backgroundColor,
    }));
    expect(layout.width).toBeLessThanOrEqual(layout.viewport);
    expect(layout.columns).toBe(width === 390 ? 1 : 3);
    expect(layout.padding).toBeGreaterThanOrEqual(layout.rem - 1 / 64);
    expect(layout.background).not.toBe("rgb(255, 255, 255)");
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/cost-calculator-${width}.png`,
      fullPage: true,
    });
    await panel.evaluate((el) =>
      el.style.setProperty("min-width", "1600px", "important"),
    );
    expect(await pageScrollWidth(page)).toBeGreaterThan(width);
    await panel.evaluate((el) => el.style.removeProperty("min-width"));
    expect(await pageScrollWidth(page)).toBeLessThanOrEqual(width);
  });
test("calculator distinguishes complete, partial and unknown quotes", async ({
  page,
}) => {
  const { panel, state } = await setup(page);
  await selected(page, panel);
  state.mode = "partial";
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
    .click();
  await expect(panel.getByLabel("Advisory quote")).toContainText(
    "Known subtotal · incomplete",
  );
  await expect(panel.getByLabel("Advisory quote")).toContainText(
    "$0.27 known only",
  );
  state.mode = "unknown";
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
    .click();
  await expect(panel.getByLabel("Advisory quote")).toContainText(
    "No complete total",
  );
  await expect(panel.getByLabel("Advisory quote")).not.toContainText("$0.00");
  state.mode = "disagreement";
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
    .click();
  await expect(panel.getByLabel("Advisory quote")).toContainText(
    "Covered estimate",
  );
  await expect(panel.getByLabel("Advisory quote")).toContainText(
    "Catalogs disagree; using the higher price",
  );
  state.mode = "malformed";
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toBeVisible();
  await expect(panel.getByLabel("Advisory quote")).toHaveCount(0);
});
test("rate drift requires explicit fresh calculation and quantities stay typed", async ({
  page,
}) => {
  const { panel, state, requests } = await setup(page);
  await selected(page, panel);
  const submit = panel.getByRole("button", {
    name: "Calculate estimate",
    exact: true,
  });
  await submit.click();
  await expect(panel.getByLabel("Advisory quote")).toBeVisible();
  state.conflict = true;
  await submit.click();
  await expect(panel.getByRole("alert")).toContainText(
    "reference rate changed",
  );
  expect(requests[1].expected_basis_id).toBe("a".repeat(64));
  await expect(panel.getByLabel("Advisory quote")).toHaveCount(0);
  await expect(panel).not.toContainText("Private synthetic detail");
  state.conflict = false;
  await submit.click();
  await expect(panel.getByLabel("Advisory quote")).toBeVisible();
  expect(requests[2].expected_basis_id).toBeUndefined();
  await panel.getByLabel("Input tokens", { exact: true }).fill("1e3");
  await submit.click();
  await expect(panel.getByRole("alert")).toBeVisible();
  expect(requests).toHaveLength(3);
});
test("configured target and media profiles use explicit source IDs and units", async ({
  page,
}) => {
  const { panel, config, requests } = await setup(page, { automatic: true });
  await page
    .locator(".insight-row")
    .getByRole("button", { name: "Estimate cost", exact: true })
    .click();
  await panel.getByLabel("Requests per day", { exact: true }).fill("20");
  await panel
    .getByLabel("Quantity profile", { exact: true })
    .selectOption("media");
  await panel
    .getByLabel("Media unit", { exact: true })
    .selectOption("per_image");
  await panel.getByLabel("Quantity", { exact: true }).fill("2.50");
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
    .click();
  await expect(panel.getByLabel("Advisory quote")).toContainText("$30");
  await expect(panel.getByLabel("Advisory quote")).toContainText(
    "Manual price",
  );
  expect(requests[0]).toEqual({
    source: "configured",
    alias: config.models[0].id,
    provider_id: config.models[0].targets[0].provider,
    model_id: config.models[0].targets[0].model,
    quantity: "2.50",
    unit: "per_image",
    requests_per_day: "20",
  });
});
test("held results cannot survive a selected model change", async ({
  page,
}) => {
  const { panel, state } = await setup(page);
  await selected(page, panel);
  state.hold = true;
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
    .click();
  await state.entered;
  await panel
    .getByLabel("Published model ID", { exact: true })
    .fill("different/model");
  state.release();
  await state.done;
  await expect(panel.getByLabel("Advisory quote")).toHaveCount(0);
  await expect(
    panel.getByRole("button", { name: "Calculate estimate", exact: true }),
  ).toBeEnabled();
});
test("authority loss hides the panel and rejects a held quote", async ({
  page,
}) => {
  const { panel, state } = await setup(page);
  await selected(page, panel);
  state.hold = true;
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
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
          config?.admin_user_id === "calculator-test-admin" &&
          hook.queue?.dispatch
        ) {
          hook.queue.dispatch({
            ...config,
            admin_user_id: "different-reader",
            features: { ...config.features, advisory_cost_calculator: false },
            permissions: config.permissions.filter((p) => p !== "catalog:read"),
          });
          return;
        }
        hook = hook.next;
      }
      fiber = fiber.return;
    }
    throw new Error("Config owner not found");
  });
  await expect(panel).toHaveCount(0);
  state.release();
  await state.done;
  await expect(page.getByLabel("Advisory quote")).toHaveCount(0);
});
test("disabled calculator never appears or offers row actions", async ({
  page,
}) => {
  const { panel, requests } = await setup(page, { enabled: false });
  await expect(panel).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Estimate cost", exact: true }),
  ).toHaveCount(0);
  expect(requests).toHaveLength(0);
});

test("clearing a configured target never silently selects or quotes the first target", async ({
  page,
}) => {
  const { panel, requests } = await setup(page, { automatic: true });
  await page
    .locator(".insight-row")
    .getByRole("button", { name: "Estimate cost", exact: true })
    .click();
  await panel.getByLabel("Requests per day", { exact: true }).fill("20");
  await panel
    .getByLabel("Quantity profile", { exact: true })
    .selectOption("media");
  await panel.getByLabel("Quantity", { exact: true }).fill("2.50");
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
    .click();
  await expect(panel.getByLabel("Advisory quote")).toBeVisible();
  await panel
    .getByLabel("Configured price target", { exact: true })
    .selectOption("");
  await expect(
    panel.getByLabel("Configured price target", { exact: true }),
  ).toHaveValue("");
  await expect(panel.getByLabel("Advisory quote")).toHaveCount(0);
  await panel
    .getByRole("button", { name: "Calculate estimate", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toBeVisible();
  expect(requests).toHaveLength(1);
});
