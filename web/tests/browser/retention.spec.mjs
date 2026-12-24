import { formDialog } from "./form-dialog.mjs";
import { openManage } from "./row-menu.mjs";
import { test, expect } from "./audited.mjs";
import { openFold, controlHeight, fixtures } from "./fixtures.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { scrollPageTop } from "./page-scroll.mjs";
const fingerprint = "a".repeat(64);
const policy = { retain_days: 0, batch_size: 250, interval: "10m" };
const initial = () => ({
  metadata_retention: { revision: 3 },
  base_fingerprint: fingerprint,
  base: { ...policy },
  effective: { ...policy },
  source: "yaml",
  version: 2,
  base_conflict: false,
  next_run_at: null,
  last_run_at: null,
  last_cutoff: null,
  deleted_usage: 0,
  deleted_receipts: 0,
});
async function setup(
  page,
  {
    role = "admin",
    disabled = false,
    conflict = false,
    error = false,
    stalePreview = false,
    poisonedCatalog = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.features.metadata_retention = !disabled;
  if (poisonedCatalog) {
    config.infrastructure = {
      ...(config.infrastructure || {}),
      parameter_catalog: structuredClone(parameterCatalog),
    };
    config.infrastructure.parameter_catalog.parameters[66].zero_is_preserve = false;
  }
  if (role === "admin") config.permissions.push("retention:manage");
  else
    config.permissions = [
      "session:read",
      "config:read",
      "analytics:read",
      "models:read",
    ];
  if (["user", "team_viewer", "team_admin"].includes(role))
    config.viewer_team_ids = [fixtures.teams[0].id];
  let view = initial();
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    const body = request.postData() ? JSON.parse(request.postData()) : null;
    requests.push({
      path,
      method: request.method(),
      body,
      csrf: request.headers()["x-csrf-token"],
    });
    if (path === "/retention" && request.method() !== "GET") {
      if (conflict)
        return route.fulfill({
          status: 409,
          json: { error: { message: "Reviewed retention policy changed" } },
        });
      view = {
        ...view,
        effective:
          request.method() === "DELETE"
            ? { ...view.base }
            : {
                ...body.policy,
                batch_size: body.policy.batch_size || 250,
                interval: body.policy.interval || "10m",
              },
        version: view.version + 1,
        source: request.method() === "DELETE" ? "yaml" : "console",
      };
      return route.fulfill({ status: 204 });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: {
          error: { message: "No unrelated writes in synthetic fixture" },
        },
      });
    if (path === "/retention" && error)
      return route.fulfill({
        status: 503,
        json: { error: { message: "Synthetic retention outage" } },
      });
    const preview = {
      policy_version: view.version + (stalePreview ? 1 : 0),
      base_fingerprint: view.base_fingerprint,
      retain_days: view.effective.retain_days,
      cutoff: view.effective.retain_days ? "2026-10-16T15:00:00Z" : null,
      sample_limit: 1000,
      eligible_usage_sample: view.effective.retain_days ? 1000 : 0,
      eligible_receipts_sample: view.effective.retain_days ? 900 : 0,
      truncated: view.effective.retain_days > 0,
      preserving: view.effective.retain_days === 0,
    };
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/retention"
                ? view
                : path === "/retention/preview"
                  ? preview
                  : { items: [] },
    });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  const menu = page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Metadata retention", exact: true });
  if (role === "admin" && !disabled) {
    await menu.click();
    if (await nav.isVisible()) {
      await expect(nav).toHaveAttribute("aria-expanded", "false");
      await expect
        .poll(() =>
          page
            .locator(".sidebar")
            .evaluate((el) => el.getBoundingClientRect().right),
        )
        .toBeLessThanOrEqual(0);
    }
  }
  return {
    requests,
    config,
    menu,
    advance: () => {
      view = {
        ...view,
        base_fingerprint: "b".repeat(64),
        version: view.version + 1,
      };
    },
  };
}
async function darkControl(control) {
  return control.evaluate(
    (el, minHeight) => {
      const s = getComputedStyle(el),
        rgb = (value) => (value.match(/[\d.]+/g) || []).slice(0, 3).map(Number);
      const bg = rgb(s.backgroundColor),
        fg = rgb(s.color);
      return (
        bg.every((v) => v < 80) &&
        fg.every((v) => v > 180) &&
        parseFloat(s.borderRadius) >= 8 &&
        el.getBoundingClientRect().height >= minHeight &&
        s.borderTopStyle === "solid"
      );
    },
    await controlHeight(control.page()),
  );
}
for (const width of [1440, 390])
  test(`retention opt-in is confirmed, versioned and themed at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await setup(page);
    await expect(
      page.getByRole("heading", {
        name: "Preserving all metadata",
        exact: true,
      }),
    ).toBeVisible();
    await page
      .locator("summary")
      .filter({ hasText: /^Worker status and batch limits$/ })
      .click();
    await expect(
      page.getByText("None reported", { exact: true }),
    ).toBeVisible();
    await page
      .locator("summary")
      .filter({ hasText: /^Eligibility preview$/ })
      .click();
    await page
      .getByRole("button", {
        name: "Preview retention eligibility",
        exact: true,
      })
      .click();
    await expect(
      page.getByText("Preserve policy: nothing is eligible for deletion", {
        exact: true,
      }),
    ).toBeVisible();
    expect(requests.filter((x) => x.method !== "GET")).toHaveLength(0);
    await page
      .getByRole("button", { name: "Edit retention policy", exact: true })
      .click();
    const form = formDialog(
      page,
      /^(Edit metadata retention|Revert retention override)$/,
    );
    await form.locator("summary").click();
    for (const label of ["Retain days", "Batch size", "Run interval"])
      expect(await darkControl(form.getByLabel(label, { exact: true }))).toBe(
        true,
      );
    await form.getByLabel("Retain days", { exact: true }).fill("7");
    await form.getByLabel("Batch size", { exact: true }).fill("50");
    await form.getByLabel("Run interval", { exact: true }).fill("1m");
    await form
      .getByRole("button", { name: "Save retention policy", exact: true })
      .click();
    expect(requests.filter((x) => x.method === "PUT")).toHaveLength(0);
    await form.getByRole("checkbox").check();
    await form
      .getByRole("button", { name: "Save retention policy", exact: true })
      .click();
    await expect(form).toHaveCount(0);
    expect(requests.findLast((x) => x.method === "PUT")).toMatchObject({
      csrf: "synthetic-csrf",
      body: {
        base_fingerprint: fingerprint,
        version: 2,
        confirm_delete_expired_metadata: true,
        policy: { retain_days: 7, batch_size: 50, interval: "1m" },
      },
    });
    await page
      .getByRole("button", {
        name: "Preview retention eligibility",
        exact: true,
      })
      .click();
    await expect(
      page.getByText(
        "1000 usage events and 900 finalized receipts in this sample",
        { exact: true },
      ),
    ).toBeVisible();
    await expect(page.getByText(/this is a lower bound/)).toBeVisible();
    await page
      .getByRole("button", { name: "Edit retention policy", exact: true })
      .click();
    await expect(form.getByRole("checkbox")).not.toBeChecked();
    if (width === 390) {
      const rule = await page.evaluate(() => {
        const sheet = document.styleSheets[0],
          i = sheet.cssRules.length;
        sheet.insertRule(
          '.retention-editor input:not([type="checkbox"]) { background: white !important; color: black !important; border-radius: 0 !important; }',
          i,
        );
        return i;
      });
      expect(
        await darkControl(form.getByLabel("Retain days", { exact: true })),
      ).toBe(false);
      await page.evaluate((i) => document.styleSheets[0].deleteRule(i), rule);
      expect(
        await darkControl(form.getByLabel("Retain days", { exact: true })),
      ).toBe(true);
    }
    const geometry = await page.evaluate(() => ({
      width: innerWidth,
      scroll: document.documentElement.scrollWidth,
      native: [...document.querySelectorAll(".retention-page button")].some(
        (el) => getComputedStyle(el).borderTopStyle === "outset",
      ),
    }));
    expect(geometry).toEqual({ width, scroll: width, native: false });
    await scrollPageTop(page);
    await page.screenshot({
      path: `test-results/retention-${width}.png`,
      fullPage: true,
    });
  });

test("retention draft preserves reviewed versions and rejects invalid active durations before writing", async ({
  page,
}) => {
  const { requests, advance } = await setup(page, { conflict: true });
  await page
    .getByRole("button", { name: "Edit retention policy", exact: true })
    .click();
  const form = formDialog(
    page,
    /^(Edit metadata retention|Revert retention override)$/,
  );
  await form.getByLabel("Retain days", { exact: true }).fill("1");
  await form.getByRole("checkbox").check();
  await form
    .getByRole("button", { name: "Save retention policy", exact: true })
    .click();
  await expect(page.getByRole("alert")).toHaveText(
    "Choose valid retention days, batch size or interval; zero days preserves and zero batch/empty interval use defaults",
  );
  expect(requests.filter((x) => x.method === "PUT")).toHaveLength(0);
  await form.getByLabel("Retain days", { exact: true }).fill("7");
  await form.getByRole("checkbox").check();
  await form.locator("summary").click();
  await form.getByLabel("Run interval", { exact: true }).fill("59.999999999s");
  await form
    .getByRole("button", { name: "Save retention policy", exact: true })
    .click();
  await expect(page.getByRole("alert")).toHaveText(
    "Choose valid retention days, batch size or interval; zero days preserves and zero batch/empty interval use defaults",
  );
  expect(requests.filter((x) => x.method === "PUT")).toHaveLength(0);
  await form.getByLabel("Run interval", { exact: true }).fill("1m");
  await form.getByRole("checkbox").uncheck();
  await form
    .getByRole("button", { name: "Save retention policy", exact: true })
    .click();
  expect(requests.filter((x) => x.method === "PUT")).toHaveLength(0);
  await form.getByRole("checkbox").check();
  advance();
  const refreshed = page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname.endsWith("/retention"),
  );
  await form
    .getByRole("button", { name: "Refresh retention policy", exact: true })
    .click();
  expect((await (await refreshed).json()).version).toBe(3);
  await form
    .getByRole("button", { name: "Save retention policy", exact: true })
    .click();
  await expect(page.getByRole("alert")).toHaveText(
    "Reviewed retention policy changed",
  );
  await expect(form).toBeVisible();
  expect(requests.findLast((x) => x.method === "PUT").body).toMatchObject({
    version: 2,
    base_fingerprint: fingerprint,
    confirm_delete_expired_metadata: true,
    policy: { retain_days: 7, batch_size: 250, interval: "1m" },
  });
  expect(requests.findLast((x) => x.method === "PUT").csrf).toBe(
    "synthetic-csrf",
  );
  expect(requests.filter((x) => x.method === "POST")).toHaveLength(0);
});

test("reverting a retention override reviews the base and can restore preservation", async ({
  page,
}) => {
  const { requests } = await setup(page);
  await page
    .getByRole("button", { name: "Edit retention policy", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Save retention policy", exact: true })
    .click();
  await page.getByRole("button", { name: "Manage retention policy" }).click();
  await page
    .getByRole("button", { name: "Revert retention override", exact: true })
    .click();
  const form = formDialog(
    page,
    /^(Edit metadata retention|Revert retention override)$/,
  );
  await expect(form).toContainText("preserve all metadata");
  await expect(form.getByRole("checkbox")).toHaveCount(0);
  expect(requests.filter((x) => x.method === "DELETE")).toHaveLength(0);
  await form
    .getByRole("button", { name: "Confirm reversion", exact: true })
    .click();
  await expect(form).toHaveCount(0);
  expect(requests.findLast((x) => x.method === "DELETE")).toMatchObject({
    csrf: "synthetic-csrf",
    body: {
      base_fingerprint: fingerprint,
      version: 3,
      confirm_delete_expired_metadata: false,
    },
  });
});

test("retention read scopes, disabled feature, errors and stale preview never fabricate deletion counts", async ({
  page,
}) => {
  for (const role of [
    "viewer",
    "operator",
    "user",
    "team_admin",
    "team_viewer",
  ]) {
    const { requests, menu } = await setup(page, { role });
    await expect(menu).toHaveCount(0);
    expect(
      requests.filter((x) => x.path.startsWith("/retention")),
    ).toHaveLength(0);
    await page.unrouteAll({ behavior: "wait" });
  }
  let f = await setup(page, { disabled: true });
  await expect(f.menu).toHaveCount(0);
  expect(
    f.requests.filter((x) => x.path.startsWith("/retention")),
  ).toHaveLength(0);
  await page.unrouteAll({ behavior: "wait" });
  await setup(page, { error: true });
  await expect(page.getByRole("alert")).toHaveText(
    "Synthetic retention outage",
  );
  await expect(
    page.getByRole("button", { name: "Edit retention policy", exact: true }),
  ).toHaveCount(0);
  await page.unrouteAll({ behavior: "wait" });
  await setup(page, { stalePreview: true });
  await page
    .locator("summary")
    .filter({ hasText: /^Eligibility preview$/ })
    .click();
  await page
    .getByRole("button", { name: "Preview retention eligibility", exact: true })
    .click();
  await expect(page.getByRole("alert")).toHaveText(
    "Policy changed while previewing; refresh and review again",
  );
  await expect(page.locator(".retention-preview")).toHaveCount(0);
});

test("retention preserves uncapped duration spelling and accepts raw default selectors", async ({
  page,
}) => {
  const { requests } = await setup(page);
  const edit = async () => {
    await openManage(page, "retention policy");
    await page
      .getByRole("button", { name: "Edit retention policy", exact: true })
      .click();
  };
  await edit();
  const form = formDialog(
    page,
    /^(Edit metadata retention|Revert retention override)$/,
  );
  const long = "0".repeat(100) + "1m";
  await openFold(form, "Batch size and run interval");
  await form.getByLabel("Run interval", { exact: true }).fill(long);
  await expect(form.getByLabel("Run interval", { exact: true })).toHaveValue(
    long,
  );
  await form
    .getByRole("button", { name: "Save retention policy", exact: true })
    .click();
  await expect(form).toHaveCount(0);
  expect(
    requests.filter((x) => x.method === "PUT").at(-1).body.policy.interval,
  ).toBe(long);
  await edit();
  await openFold(form, "Batch size and run interval");
  await form.getByLabel("Batch size", { exact: true }).fill("0");
  await form.getByLabel("Run interval", { exact: true }).fill("");
  await form
    .getByRole("button", { name: "Save retention policy", exact: true })
    .click();
  await expect(form).toHaveCount(0);
  expect(requests.filter((x) => x.method === "PUT").at(-1).body.policy).toEqual(
    { retain_days: 0, batch_size: 0, interval: "" },
  );
  await expect(
    page.getByRole("heading", { name: "Preserving all metadata", exact: true }),
  ).toBeVisible();
});

test("malformed V8 authority on entry denies retention fetch and editor", async ({
  page,
}) => {
  const { requests } = await setup(page, { poisonedCatalog: true });
  await expect(
    formDialog(page, /^(Edit metadata retention|Revert retention override)$/),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Edit retention policy", exact: true }),
  ).toHaveCount(0);
  expect(requests.filter((r) => r.path === "/retention")).toHaveLength(0);
  expect(requests.filter((r) => r.method !== "GET")).toHaveLength(0);
  await expect(page.locator("body")).not.toContainText("zero_is_preserve");
});
