import { test, expect, endsOnPlantedDefect } from "./audited.mjs";
import { dropBaseFieldRule } from "./layout-probe.mjs";
import { fixtures } from "./fixtures.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
const snapshot = {
  version: 7,
  source: "console",
  base_fingerprint: "a".repeat(64),
  effective: {
    allowed_values: { environment: ["production", "staging"], app: ["batch"] },
  },
};
async function mock(
  page,
  {
    disabled = false,
    denied = false,
    unavailable = false,
    management = true,
    scoped = false,
    effective = snapshot.effective,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.usage_tags = !disabled;
  config.features.usage_tag_scoped_defaults = scoped;
  config.features.usage_tag_management = management;
  config.features.durable_usage = true;
  config.features.usage_valuation = true;
  if (denied) {
    config.admin_role = "team_viewer";
    config.viewer_team_ids = ["authorized-team"];
  } else config.permissions.push("usage_tags:manage");
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      query: Object.fromEntries(url.searchParams),
      method: req.method(),
      raw: req.postData(),
      csrf: req.headers()["x-csrf-token"],
    });
    if (req.method() !== "GET")
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic version conflict; reload" } },
      });
    if (path === "/usage-tags")
      return route.fulfill(
        unavailable
          ? {
              status: 503,
              json: { error: { message: "Synthetic taxonomy unavailable" } },
            }
          : { json: { ...snapshot, effective } },
      );
    let data;
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics")
      data = {
        ...fixtures.report,
        tag_dimension: url.searchParams.get("tag_dimension") || undefined,
        by_tag: url.searchParams.has("tag_dimension")
          ? [
              {
                name: "retired",
                requests: 40,
                errors: 2,
                input_tokens: 0,
                output_tokens: 0,
                token_reports: 0,
              },
            ]
          : undefined,
      };
    else if (path === "/logs")
      data = {
        items: [{ ...fixtures.event, tags: { environment: "retired" } }],
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/valuation")
      data = {
        coverage: { events: 1, known: 0, partial: 0, unknown: 1, unvalued: 0 },
        known_amount_usd: null,
        items: [],
        timeline: [],
        by_model: [],
        by_team: [],
        by_provider: [],
        by_tag: [],
        tag_dimension: url.searchParams.get("tag_dimension"),
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/durable-usage")
      data = {
        from: new Date().toISOString(),
        to: new Date().toISOString(),
        coverage: { events: 0, pending: 0, completed: 0, indeterminate: 0 },
        items: [],
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/analytics/export" || path === "/logs/export")
      return route.fulfill({
        contentType: "text/csv",
        body: "synthetic,metadata\n",
      });
    else data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
  return requests;
}
async function navigate(page, name) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page.getByRole("button", { name, exact: true }).click();
  if (await toggle.isVisible())
    await expect
      .poll(
        async () =>
          (await page.locator(".sidebar").boundingBox()).x +
          (await page.locator(".sidebar").boundingBox()).width,
      )
      .toBeLessThanOrEqual(1);
}
for (const width of [1440, 1024, 390])
  test(`usage tag taxonomy is readable and controls themed at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await mock(page);
    await navigate(page, "Usage tags");
    await page.getByRole("button", { name: "Edit tag policy" }).click();
    const input = page.getByLabel("Allowed values policy JSON");
    await expect(input).toHaveValue(
      JSON.stringify(snapshot.effective, null, 2),
    );
    const style = await input.evaluate((e) => {
      const s = getComputedStyle(e);
      return {
        bg: s.backgroundColor,
        color: s.color,
        radius: parseFloat(s.borderRadius),
        padding: parseFloat(s.paddingLeft),
        scheme: s.colorScheme,
      };
    });
    expect(style.bg).toBe("rgb(12, 24, 35)");
    expect(style.color).toBe("rgb(244, 248, 251)");
    expect(style.radius).toBeGreaterThanOrEqual(8);
    expect(style.padding).toBeGreaterThanOrEqual(10);
    expect(style.scheme).toContain("dark");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/usage-tags-${width}.png`,
      fullPage: true,
    });
  });
test("policy mutation preserves reviewed duplicate JSON for strict rejection and sends CSRF/current guard", async ({
  page,
}) => {
  const requests = await mock(page);
  await navigate(page, "Usage tags");
  await page.getByRole("button", { name: "Edit tag policy" }).click();
  await page
    .getByLabel("Allowed values policy JSON")
    .fill(
      '{"allowed_values":{"environment":["production"],"environment":["staging"]}}',
    );
  await page
    .getByRole("button", { name: "Save tag policy", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("version conflict");
  const write = requests.find((r) => r.method === "PUT");
  expect(write.raw.match(/"environment"/g)).toHaveLength(2);
  expect(JSON.parse(write.raw)).toMatchObject({
    version: 7,
    expected_base_fingerprint: "a".repeat(64),
  });
  expect(write.csrf).toBe("synthetic-csrf");
});
test("historical exact tags compose analytics, cost, CSV and log investigation without taxonomy discovery", async ({
  page,
}) => {
  const requests = await mock(page, { denied: true });
  await navigate(page, "Usage");
  const tags =
    '{"environment":"retired","app":"batch","stage":"old","region":"south"}';
  await page.getByLabel("Exact tag filters JSON").fill(tags);
  await page.getByLabel("Tag breakdown dimension").fill("environment");
  await page
    .getByRole("button", { name: "Apply analytics filters", exact: true })
    .click();
  await expect(
    page.getByText("Usage by tag · environment", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("cell", { name: "Not reported", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("Unavailable", { exact: true }).last(),
  ).toBeVisible();
  await page.getByRole("tab", { name: "Cost estimates", exact: true }).click();
  await expect
    .poll(
      () =>
        requests.filter((r) => r.path === "/valuation" && r.query.tags).length,
    )
    .toBeGreaterThan(0);
  const cost = requests.findLast((r) => r.path === "/valuation");
  expect(JSON.parse(cost.query.tags)).toEqual(JSON.parse(tags));
  expect(cost.query.tag_dimension).toBe("environment");
  const download = page.waitForEvent("download");
  await page
    .getByRole("button", { name: "Export summary CSV", exact: true })
    .click();
  await download;
  expect(
    JSON.parse(
      requests.findLast((r) => r.path === "/analytics/export").query.tags,
    ),
  ).toEqual(JSON.parse(tags));
  expect(requests.some((r) => r.path === "/usage-tags")).toBe(false);
});
test("malformed tag filter is contained on every explorer with no invalid network call", async ({
  page,
}) => {
  const requests = await mock(page);
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  for (const [name, button] of [
    ["Usage", "Apply analytics filters"],
    ["Logs", "Apply filters"],
    ["Delivery receipts", "Apply receipt filters"],
  ]) {
    if (name === "Delivery receipts") {
      await navigate(page, "Logs");
      await page
        .getByRole("tab", { name: "Delivery receipts", exact: true })
        .click();
    } else await navigate(page, name);
    const before = requests.length;
    await page.getByLabel("Exact tag filters JSON").fill('{"env":null}');
    await page.getByRole("button", { name: button, exact: true }).click();
    await expect(page.getByRole("alert").first()).toBeVisible();
    expect(requests.slice(before).some((r) => r.query.tags)).toBe(false);
  }
  expect(errors).toEqual([]);
});
test("disabled and denied taxonomy never issues global policy read", async ({
  page,
}) => {
  for (const options of [{ disabled: true }, { denied: true }]) {
    const requests = await mock(page, options);
    await expect(
      page.getByRole("button", { name: "Usage tags", exact: true }),
    ).toHaveCount(0);
    expect(requests.some((r) => r.path === "/usage-tags")).toBe(false);
    await page.unrouteAll({ behavior: "wait" });
  }
});
test("policy error and disabled management retain readable context without mutation", async ({
  page,
}) => {
  await mock(page, { unavailable: true });
  await navigate(page, "Usage tags");
  await expect(page.getByRole("alert")).toContainText("taxonomy unavailable");
  await page.unrouteAll({ behavior: "wait" });
  const requests = await mock(page, { management: false });
  await navigate(page, "Usage tags");
  await expect(
    page.getByRole("button", { name: "Edit tag policy" }),
  ).toHaveCount(0);
  await page
    .locator("summary")
    .getByText("Tag policy and request metadata", { exact: true })
    .click();
  await page
    .locator("summary")
    .getByText("Effective policy JSON", { exact: true })
    .click();
  await expect(page.getByLabel("Effective tag policy JSON")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Save tag policy", exact: true }),
  ).toHaveCount(0);
  expect(requests.some((r) => r.method !== "GET")).toBe(false);
});
test("inverse removal of taxonomy textarea styles is detectable", async ({
  page,
}) => {
  await mock(page);
  await navigate(page, "Usage tags");
  await page.getByRole("button", { name: "Edit tag policy" }).click();
  await endsOnPlantedDefect(page);
  await page.evaluate(() => {
    for (const sheet of document.styleSheets) {
      try {
        for (let i = sheet.cssRules.length - 1; i >= 0; i--)
          if (
            sheet.cssRules[i].selectorText?.includes(
              ".usage-tags-page textarea",
            )
          )
            sheet.deleteRule(i);
      } catch {}
    }
  });
  // The base rule every field starts from goes too.
  await dropBaseFieldRule(page);
  expect(
    await page
      .getByLabel("Allowed values policy JSON")
      .evaluate((e) => getComputedStyle(e).backgroundColor),
  ).not.toBe("rgb(12, 24, 35)");
});

test("model and key defaults are shown with their flag and kept in the editable policy", async ({
  page,
}) => {
  await mock(page, {
    scoped: true,
    effective: {
      ...snapshot.effective,
      defaults_by_model: { "chat-default": { environment: "production" } },
      defaults_by_key: { key_checkout: { app: "batch" } },
    },
  });
  await navigate(page, "Usage tags");
  await expect(page.locator(".usage-tag-facts")).toContainText(
    "Model and key defaults: Enabled · 1 / 128 models · 1 / 256 keys",
  );
  await page.getByRole("button", { name: "Edit tag policy" }).click();
  const draft = await page
    .getByLabel("Allowed values policy JSON")
    .inputValue();
  expect(JSON.parse(draft)).toMatchObject({
    defaults_by_model: { "chat-default": { environment: "production" } },
    defaults_by_key: { key_checkout: { app: "batch" } },
  });
});

test("a scoped default outside the allowed values is refused as an invalid response", async ({
  page,
}) => {
  await mock(page, {
    effective: {
      ...snapshot.effective,
      defaults_by_key: { key_checkout: { app: "unlisted" } },
    },
  });
  await navigate(page, "Usage tags");
  await expect(page.getByText("Invalid tag policy response")).toBeVisible();
  await expect(page.locator(".usage-tag-facts")).toHaveCount(0);
});
