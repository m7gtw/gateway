import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

const endpoints = {
  openrouter: "https://openrouter.ai/api/v1/models",
  deepinfra: "https://api.deepinfra.com/models/list",
  cost_map: "https://raw.githubusercontent.com/community/data/main/prices.json",
  modelsdev: "https://models.dev/api.json",
};
function snapshot(source, override = {}) {
  return {
    source,
    source_url: endpoints[source],
    fetched_at: "2026-11-06T09:00:00Z",
    stale: false,
    models: [
      {
        id: `lab/${source}`,
        name: `Published ${source}`,
        source,
        provider: "lab",
        mode: "chat",
        parameters: ["tools", "response_format"],
        context_length: 131072,
        input_modalities: ["text"],
        output_modalities: ["text"],
        ...(source === "openrouter"
          ? {
              expiration_date: "2027-01-01",
              replaced_by: "lab/replacement",
              pricing: { prompt: "0.000001", completion: "0.000002" },
            }
          : {}),
        ...(source === "cost_map" ? { deprecated: true } : {}),
        ...(source === "modelsdev"
          ? { pricing: { input: 1.25, output: 0 } }
          : {}),
      },
    ],
    ...override,
  };
}
async function setup(page, { hold = false, malformed = false } = {}) {
  await page.clock.setFixedTime(new Date("2026-11-06T12:00:00Z"));
  const config = structuredClone(fixtures.config);
  config.features.automatic_price_catalog = false;
  config.admin_user_id = "catalog-test-admin";
  const requests = [];
  let release, enter, complete;
  const waiting = new Promise((r) => (release = r)),
    entered = new Promise((r) => (enter = r)),
    done = new Promise((r) => (complete = r));
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") return route.fulfill({ status: 405, json: {} });
    if (path === "/catalog/models") {
      const source = url.searchParams.get("source");
      requests.push(source);
      if (hold && source === "openrouter") {
        enter();
        await waiting;
        try {
          await route.fulfill({
            json: snapshot(source, {
              models: [
                {
                  id: "private-old-account",
                  name: "Private old account",
                  source,
                },
              ],
            }),
          });
        } catch {
        } finally {
          complete();
        }
        return;
      }
      if (source === "deepinfra")
        return route.fulfill({
          status: 503,
          json: { error: { message: "private synthetic provider detail" } },
        });
      const body = snapshot(
        source,
        source === "openrouter" ? { stale: true } : {},
      );
      if (source === "cost_map") delete body.stale;
      if (malformed && source === "modelsdev") body.stale = "false";
      return route.fulfill({ json: body });
    }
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
  return { requests, release, entered, done };
}

for (const width of [1440, 390])
  test(`published source status, lifecycle and filters remain usable at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 950 });
    const state = await setup(page);
    await expect(page.locator(".external-catalog-sources")).toContainText(
      "Stale · last valid snapshot",
    );
    await expect(page.locator(".external-model-row")).toContainText(
      "Expires 2027-01-01",
    );
    await expect(page.locator(".external-model-row")).toContainText(
      "Replacement: lab/replacement",
    );
    await page
      .getByLabel("Catalog source", { exact: true })
      .selectOption("all");
    const statuses = page.getByRole("list", { name: "Catalog source status" });
    await expect(statuses.locator("li")).toHaveCount(4);
    await expect(statuses.locator('[data-freshness="stale"]')).toContainText(
      "OpenRouter",
    );
    await expect(
      statuses.locator('[data-freshness="unavailable"]'),
    ).toContainText("DeepInfra");
    await expect(statuses.locator('[data-freshness="unknown"]')).toContainText(
      "Community cost map",
    );
    await expect(statuses.locator('[data-freshness="fresh"]')).toContainText(
      "models.dev",
    );
    await expect(page.locator(".external-model-row")).toHaveCount(3);
    await expect(page.locator("body")).not.toContainText(
      "private synthetic provider detail",
    );
    await page
      .getByLabel("Model lifecycle", { exact: true })
      .selectOption("deprecated");
    await expect(page.locator(".external-model-row")).toHaveCount(1);
    await expect(page.locator(".external-model-row")).toContainText("cost_map");
    await page.getByLabel("Model lifecycle", { exact: true }).selectOption("");
    await page
      .getByLabel("Search discovered models", { exact: true })
      .fill("replacement");
    await expect(page.locator(".external-model-row")).toHaveCount(1);
    await page
      .getByLabel("Search discovered models", { exact: true })
      .fill("response_format");
    await expect(page.locator(".external-model-row")).toHaveCount(3);
    await page
      .getByLabel("Catalog source", { exact: true })
      .selectOption("modelsdev");
    await expect(page.locator(".external-model-row")).toContainText(
      "$1.25 input · $0.00 output / 1M tokens",
    );
    await expect(
      page
        .locator(".external-model-row")
        .getByRole("button", { name: "Prepare alias", exact: true }),
    ).toHaveCount(0);
    const count = state.requests.length;
    await page
      .getByRole("button", { name: "Reload catalog", exact: true })
      .click();
    await expect.poll(() => state.requests.length).toBe(count + 1);
    await expect(page.locator(".external-model-row")).toHaveCount(1);
    await expect(
      page.locator(".external-catalog-sources time"),
    ).toHaveAttribute("datetime", "2026-11-06T09:00:00Z");
    await expect
      .poll(() =>
        page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
      )
      .toBe(true);
    await page.screenshot({
      path: `test-results/catalog-freshness-${width}.png`,
      fullPage: true,
    });
  });

test("a late source reply cannot replace the current catalog", async ({
  page,
}) => {
  const state = await setup(page, { hold: true });
  try {
    await state.entered;
    await page
      .getByLabel("Catalog source", { exact: true })
      .selectOption("modelsdev");
    await expect(page.locator(".external-model-row")).toContainText(
      "modelsdev",
    );
  } finally {
    state.release();
  }
  await state.done;
  await expect(page.locator(".external-model-row")).toContainText("modelsdev");
  await expect(page.locator("body")).not.toContainText("Private old account");
});

test("malformed freshness cannot become fresh and failed feeds retain no private reason", async ({
  page,
}) => {
  await setup(page, { malformed: true });
  await page
    .getByLabel("Catalog source", { exact: true })
    .selectOption("modelsdev");
  await expect(page.getByRole("alert")).toContainText("Catalog unavailable");
  await expect(page.locator(".external-model-row")).toHaveCount(0);
  await page.getByLabel("Catalog source", { exact: true }).selectOption("all");
  await expect(
    page.locator('.external-catalog-sources [data-freshness="unavailable"]'),
  ).toHaveCount(2);
  await expect(page.locator(".external-model-row")).toHaveCount(2);
});

test("late account content cannot reappear after identity and catalog access loss", async ({
  page,
}) => {
  const state = await setup(page, { hold: true });
  try {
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
            config?.admin_user_id === "catalog-test-admin" &&
            hook.queue?.dispatch
          ) {
            hook.queue.dispatch({
              ...config,
              admin_user_id: "different-reader",
              can_manage: false,
              permissions: config.permissions.filter(
                (p) => p !== "catalog:read",
              ),
            });
            return;
          }
          hook = hook.next;
        }
        fiber = fiber.return;
      }
      throw Error("Synthetic configuration not found");
    });
    await expect(page.locator(".external-catalog")).toHaveCount(0);
  } finally {
    state.release();
  }
  await state.done;
  await expect(page.locator("body")).not.toContainText("Private old account");
  await expect(page.locator(".external-model-row")).toHaveCount(0);
});
