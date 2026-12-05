import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function openBook(
  page,
  {
    viewer = false,
    disabled = false,
    conflict = false,
    concurrent = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.price_book_management = !disabled;
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  }
  let book = {
    version: config.version,
    source: "yaml",
    prices: structuredClone(config.price_book),
  };
  const writes = [];
  let bookCalls = 0;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/price-book") {
      bookCalls++;
      if (req.method() !== "GET") {
        writes.push({
          method: req.method(),
          body: req.postDataJSON(),
          csrf: req.headers()["x-csrf-token"],
        });
        if (conflict || req.postDataJSON().version !== book.version)
          return route.fulfill({
            status: 409,
            json: {
              error: { message: "Configuration changed; reload before saving" },
            },
          });
        book = {
          version: book.version + 1,
          source: req.method() === "PUT" ? "console" : "yaml",
          prices:
            req.method() === "PUT"
              ? req.postDataJSON().prices
              : config.price_book,
        };
        config.version = book.version;
      }
      return route.fulfill({ json: book });
    }
    if (concurrent && path.startsWith("/features/") && req.method() === "PUT") {
      // Another writer changed control/price state while this draft was open.
      // The feature action makes the UI refresh its ordinary config props.
      book = {
        ...book,
        version: book.version + 1,
        prices: book.prices.map((price) => ({
          ...price,
          input_per_million: "9",
        })),
      };
      config.version = book.version;
      return route.fulfill({ json: { version: book.version } });
    }
    if (req.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: {
          error: { message: "Only synthetic price book writes allowed" },
        },
      });
    let data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/pricing"
              ? { items: [] }
              : path === "/price-book/history"
                ? {
                    items: [
                      {
                        version: 2,
                        at: "2026-10-23T20:00:00Z",
                        source: "console",
                        entry_count: 1,
                      },
                    ],
                    has_more: false,
                  }
                : path === "/price-book/history/2"
                  ? { prices: book.prices }
                  : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  if (await nav.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  return {
    panel: page.getByRole("region", { name: "Manual price book revisions" }),
    writes,
    bookCalls: () => bookCalls,
  };
}

test("manual price editor sends exact rate strings, control version and CSRF; revert restores YAML", async ({
  page,
}) => {
  const { panel, writes } = await openBook(page);
  await panel.getByRole("button", { name: "Edit rates", exact: true }).click();
  await panel
    .getByLabel("Input USD / 1M text tokens", { exact: true })
    .fill("0.000000001");
  await panel
    .getByRole("button", { name: "Save override", exact: true })
    .click();
  await expect(
    panel.getByText("Source: console", { exact: false }),
  ).toBeVisible();
  expect(writes[0]).toMatchObject({
    method: "PUT",
    csrf: "synthetic-csrf",
    body: {
      version: fixtures.config.version,
      prices: [{ input_per_million: "0.000000001" }],
    },
  });
  await panel
    .getByRole("button", { name: "Revert to YAML", exact: true })
    .click();
  await expect(panel.getByText("Source: yaml", { exact: false })).toBeVisible();
  expect(writes[1]).toMatchObject({
    method: "DELETE",
    body: { version: fixtures.config.version + 1 },
  });
});

test("service-tier prices are optional per rate and sent only when entered", async ({
  page,
}) => {
  const { panel, writes } = await openBook(page);
  await panel.getByRole("button", { name: "Edit rates", exact: true }).click();
  await panel
    .getByLabel("Priority input USD / 1M", { exact: true })
    .fill("1.5");
  await panel.getByLabel("Priority output USD / 1M", { exact: true }).fill("9");
  await panel
    .getByLabel("Priority cache read USD / 1M", { exact: true })
    .fill("0.15");
  // A tier field typed and cleared leaves no empty tier behind.
  await panel.getByLabel("Flex input USD / 1M", { exact: true }).fill("1");
  await panel.getByLabel("Flex input USD / 1M", { exact: true }).fill("");
  await panel
    .getByRole("button", { name: "Save override", exact: true })
    .click();
  await expect(
    panel.getByText("Source: console", { exact: false }),
  ).toBeVisible();
  expect(writes[0].body.prices[0].service_tiers).toEqual({
    priority: {
      input_per_million: "1.5",
      output_per_million: "9",
      cache_read_per_million: "0.15",
    },
  });
});

test("a provisioned throughput price is sent as the provisioned tier", async ({
  page,
}) => {
  const { panel, writes } = await openBook(page);
  await panel.getByRole("button", { name: "Edit rates", exact: true }).click();
  await panel
    .getByLabel("Provisioned input USD / 1M", { exact: true })
    .fill("0");
  await panel
    .getByLabel("Provisioned output USD / 1M", { exact: true })
    .fill("0");
  await panel
    .getByRole("button", { name: "Save override", exact: true })
    .click();
  await expect(
    panel.getByText("Source: console", { exact: false }),
  ).toBeVisible();
  expect(writes[0].body.prices[0].service_tiers).toEqual({
    provisioned: { input_per_million: "0", output_per_million: "0" },
  });
});

test("a media unit entry sends unit and unit price without text rates or tiers", async ({
  page,
}) => {
  const { panel, writes } = await openBook(page);
  await panel.getByRole("button", { name: "Edit rates", exact: true }).click();
  await panel.getByRole("button", { name: "Add rate", exact: true }).click();
  const entry = panel.getByRole("group", { name: "Rate 2", exact: true });
  await entry
    .getByRole("combobox", { name: "Price unit", exact: true })
    .selectOption({ label: "Per image" });
  // A media entry has no text rate or tier fields to fill.
  await expect(
    entry.getByLabel("Input USD / 1M text tokens", { exact: true }),
  ).toHaveCount(0);
  await expect(entry.getByText("Service tier prices (optional)")).toHaveCount(
    0,
  );
  await entry
    .getByLabel("Provider connection ID", { exact: true })
    .fill("replicate");
  await entry
    .getByLabel("Exact upstream model ID", { exact: true })
    .fill("black-forest-labs/flux-schnell");
  await entry.getByLabel("USD per unit", { exact: true }).fill("0.003");
  await entry
    .getByLabel("Effective from (RFC3339)", { exact: true })
    .fill("2026-01-01T00:00:00Z");
  await entry
    .getByLabel("Published HTTPS source", { exact: true })
    .fill("https://replicate.com/black-forest-labs/flux-schnell");
  await panel
    .getByRole("button", { name: "Save override", exact: true })
    .click();
  await expect(
    panel.getByText("Source: console", { exact: false }),
  ).toBeVisible();
  expect(writes[0].body.prices[1]).toEqual({
    provider_id: "replicate",
    model_id: "black-forest-labs/flux-schnell",
    unit: "per_image",
    unit_price: "0.003",
    effective_from: "2026-01-01T00:00:00Z",
    source_url: "https://replicate.com/black-forest-labs/flux-schnell",
  });
  // The existing text entry keeps its rates.
  expect(writes[0].body.prices[0].input_per_million).toBeTruthy();
});

test("mobile editor keeps conflict draft and history preparation never writes", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 1000 });
  const { panel, writes } = await openBook(page, { conflict: true });
  await panel
    .getByRole("button", { name: "Revision history", exact: true })
    .click();
  await panel
    .getByRole("button", { name: "Prepare revision 2", exact: true })
    .click();
  expect(writes).toHaveLength(0);
  await panel
    .getByLabel("Input USD / 1M text tokens", { exact: true })
    .fill("0.2");
  await panel
    .getByRole("button", { name: "Save override", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText("Configuration changed");
  await expect(
    panel.getByLabel("Input USD / 1M text tokens", { exact: true }),
  ).toHaveValue("0.2");
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    ),
  ).toBe(0);
});

test("price history reader has no mutators, and disabled management never fetches book", async ({
  page,
}) => {
  let view = await openBook(page, { viewer: true });
  await expect(
    view.panel.getByRole("button", { name: "Edit rates", exact: true }),
  ).toHaveCount(0);
  await view.panel
    .getByRole("button", { name: "Revision history", exact: true })
    .click();
  await expect(
    view.panel.getByText("Revision 2", { exact: true }),
  ).toBeVisible();
  await expect(
    view.panel.getByRole("button", { name: "Prepare revision 2", exact: true }),
  ).toHaveCount(0);
  await page.unrouteAll({ behavior: "wait" });
  view = await openBook(page, { disabled: true });
  await expect(view.panel).toHaveCount(0);
  expect(view.bookCalls()).toBe(0);
});

test("a price draft keeps its original optimistic version when control refreshes", async ({
  page,
}) => {
  const { panel, writes } = await openBook(page, { concurrent: true });
  await panel.getByRole("button", { name: "Edit rates", exact: true }).click();
  await panel
    .getByLabel("Input USD / 1M text tokens", { exact: true })
    .fill("0.12");
  await page
    .locator(".setting-row")
    .filter({ has: page.getByText("circuit breaker", { exact: true }) })
    .getByRole("button", { name: "Disable", exact: true })
    .click();
  await expect(
    panel.getByText("Configuration changed while editing.", { exact: false }),
  ).toBeVisible();
  await panel
    .getByRole("button", { name: "Save override", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText("Configuration changed");
  expect(writes[0].body.version).toBe(fixtures.config.version);
  await expect(
    panel.getByLabel("Input USD / 1M text tokens", { exact: true }),
  ).toHaveValue("0.12");
});
