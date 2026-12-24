import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";
import fs from "node:fs";

// The parameter catalog version the console asks /config for (getConfig in
// web/src/api.ts).
const consoleCatalogVersion = /parameter_catalog_version=(\d+)/.exec(
  fs.readFileSync(new URL("../../src/api.ts", import.meta.url), "utf8"),
)[1];
async function open(
  page,
  {
    width = 1440,
    viewer = false,
    caps = { model_write: true, keymodel_write: true, window_write: true },
    statusCode = 200,
    malformed = false,
    staged = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  config.rate_policy_access = caps;
  config.infrastructure = { parameter_catalog: trustedParameterCatalog(14) };
  Object.assign(config.features, {
    rate_limits: true,
    concurrency_limits: true,
    rate_policy_management: true,
    model_rate_limits: !staged,
    key_model_rate_limits: true,
    long_window_rate_limits: true,
  });
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (v) => !v.endsWith(":manage"),
    );
  }
  const canonical = config.models[0].id;
  config.models.push({
    ...structuredClone(config.models[0]),
    id: "friendly-copy",
    alias_of: canonical,
  });
  config.rate_policies = [
    {
      id: "model-hour",
      subject: "model",
      subject_id: canonical,
      requests_per_window: 60,
      window: "1h",
      disabled: false,
      source: "console",
      declared: false,
    },
    {
      id: "key-day",
      subject: "key_model",
      subject_id: fixtures.keys[0].id,
      model_id: canonical,
      requests_per_window: 50,
      window: "1d",
      disabled: false,
      source: "yaml",
      declared: true,
    },
  ];
  const writes = [],
    queries = [],
    errors = [];
  let held = null,
    hold = false,
    holdConfig = false,
    heldConfig = null;
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      u = new URL(r.url()),
      path = u.pathname.replace("/api/v1/admin", "");
    queries.push({ path, query: u.search, method: r.method() });
    if (r.method() !== "GET") {
      writes.push({
        path,
        body: r.postDataJSON(),
        csrf: r.headers()["x-csrf-token"],
      });
      if (hold) {
        hold = false;
        await new Promise((resolve) => (held = resolve));
      }
      return route
        .fulfill({
          status: statusCode,
          json:
            statusCode === 200
              ? { version: config.version + 1 }
              : { error: { message: "controlled outcome" } },
        })
        .catch(() => {});
    }
    if (path === "/config" && holdConfig) {
      holdConfig = false;
      await new Promise((resolve) => (heldConfig = resolve));
    }
    let json =
      path === "/config"
        ? config
        : path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/teams"
            ? { data: fixtures.teams }
            : path === "/keys"
              ? { data: fixtures.keys }
              : path === "/analytics"
                ? fixtures.report
                : { data: [], items: [] };
    if (path === "/rate-policies/status")
      json = {
        schema_version: 2,
        configuration_version: config.version + (malformed ? 1 : 0),
        observed_at: "2026-11-12T12:00:30Z",
        items: config.rate_policies
          .filter((p) => !(staged && p.subject === "model"))
          .map((p) => ({
            id: p.id,
            subject: p.subject,
            subject_id: p.subject_id,
            ...(p.model_id ? { model_id: p.model_id } : {}),
            requests_per_window: p.requests_per_window,
            window: p.window,
            window_start:
              p.window === "1h"
                ? "2026-11-12T12:00:00Z"
                : "2026-11-12T00:00:00Z",
            resets_at:
              p.window === "1h"
                ? "2026-11-12T13:00:00Z"
                : "2026-11-13T00:00:00Z",
            used: 2,
            remaining: p.requests_per_window - 2,
          })),
        concurrency: {
          scope: "process",
          process_instance_id: "replica-fixture",
          items: [],
        },
      };
    return route.fulfill({ json }).catch(() => {});
  });
  if (new URL(page.url()).hash === "#/rate_policies") await page.reload();
  else await page.goto("/ui/#/rate_policies");
  await page
    .locator(".content h1")
    .filter({ hasText: "Rate policies" })
    .waitFor();
  return {
    config,
    canonical,
    writes,
    queries,
    errors,
    hold: () => (hold = true),
    release: () => held?.(),
    holdConfig: () => {
      holdConfig = true;
    },
    hasHeldConfig: () => !!heldConfig,
    releaseConfig: () => heldConfig?.(),
  };
}
for (const width of [1440, 390])
  test(`model windows render correct units and edit key×model at ${width}px`, async ({
    page,
  }) => {
    const state = await open(page, { width });
    const hourly = page.locator(".rate-policy-card", { hasText: "model-hour" }),
      daily = page.locator(".rate-policy-card", { hasText: "key-day" });
    await expect(hourly).toContainText("requests / hour");
    await expect(hourly).toContainText("58 remaining");
    await expect(daily).toContainText("requests / day");
    await expect(daily).toContainText("Nov 13, 2026");
    await expect(hourly).not.toContainText("requests / minute");
    await daily.getByRole("button", { name: /^Manage / }).click();
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    const editor = formDialog(page, /^(New|Edit) rate policy$/);
    await expect(editor.getByLabel("Subject", { exact: true })).toHaveValue(
      "key_model",
    );
    await expect(
      editor.getByLabel("Canonical model", { exact: true }),
    ).toHaveValue(state.canonical);
    await expect(
      editor
        .getByLabel("Canonical model")
        .locator('option[value="friendly-copy"]'),
    ).toHaveCount(0);
    await expect(editor.getByLabel("Requests per window")).toHaveValue("50");
    await expect(editor.getByLabel("Window", { exact: true })).toHaveValue(
      "1d",
    );
    await expect(
      editor.getByText("Requests per minute", { exact: false }),
    ).toHaveCount(0);
    await editor.getByLabel("Requests per window").fill("51");
    await page.screenshot({
      path: test.info().outputPath(`rate-windows-${width}.png`),
      fullPage: true,
    });
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth > innerWidth,
    );
    expect(overflow).toBe(false);
    await editor.getByRole("button", { name: "Save policy" }).click();
    await expect.poll(() => state.writes.length).toBe(1);
    expect(state.writes[0].body).toEqual({
      version: state.config.version,
      policy: {
        id: "key-day",
        subject: "key_model",
        subject_id: fixtures.keys[0].id,
        model_id: state.canonical,
        requests_per_window: 51,
        window: "1d",
        disabled: false,
      },
    });
    expect(state.writes[0].csrf).toBe("synthetic-csrf");
    expect(
      state.queries.some(
        (q) =>
          q.query === `?parameter_catalog_version=${consoleCatalogVersion}`,
      ),
    ).toBe(true);
    expect(
      state.queries.some(
        (q) =>
          q.path === "/rate-policies/status" && q.query === "?status_version=2",
      ),
    ).toBe(true);
    expect(state.errors).toEqual([]);
  });
test("scoped capabilities, staged flags and malformed counters preserve truthful readonly state", async ({
  page,
}) => {
  const state = await open(page, {
    caps: { model_write: true, keymodel_write: true, window_write: false },
    staged: true,
    malformed: true,
  });
  const hourly = page.locator(".rate-policy-card", { hasText: "model-hour" });
  await expect(hourly).toContainText("Staged");
  await expect(
    page.locator(".rate-policy-card", { hasText: "key-day" }),
  ).not.toContainText("48 remaining");
  await hourly.getByRole("button", { name: /^Manage / }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await expect(
    formDialog(page, /^(New|Edit) rate policy$/).getByRole("button", {
      name: "Save policy",
    }),
  ).toBeDisabled();
  await expect(formDialog(page, /^(New|Edit) rate policy$/)).toContainText(
    "read only",
  );
  expect(state.writes).toEqual([]);
});
test("viewer sees windows without fetching mutation identities", async ({
  page,
}) => {
  const state = await open(page, { viewer: true });
  await expect(
    page.getByRole("button", { name: "Add policy", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.locator(".rate-policy-card", { hasText: "model-hour" }),
  ).toContainText("requests / hour");
  expect(
    state.queries.filter((q) => ["/teams", "/keys"].includes(q.path)),
  ).toEqual([]);
  expect(state.writes).toEqual([]);
});
test("conflict retains reviewed CAS and permission denial discards drafts", async ({
  page,
}) => {
  const state = await open(page, { statusCode: 409 });
  await page.getByRole("button", { name: "Manage model-hour" }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const editor = formDialog(page, /^(New|Edit) rate policy$/);
  await editor.getByLabel("Requests per window").fill("61");
  await editor.getByRole("button", { name: "Save policy" }).click();
  await expect(editor).toContainText(
    `Draft configuration version ${state.config.version}`,
  );
  await expect(
    editor.getByRole("button", { name: "Save policy" }),
  ).toBeDisabled();
  state.config.version++;
  await editor
    .getByRole("button", { name: "Reload policy snapshot for review" })
    .click();
  await expect(
    editor.getByRole("button", {
      name: "Keep draft with reviewed configuration version",
    }),
  ).toBeVisible();
  await expect(editor).toContainText(
    `Draft configuration version ${state.config.version - 1}`,
  );
  await editor
    .getByRole("button", {
      name: "Keep draft with reviewed configuration version",
    })
    .click();
  await expect(editor).toContainText(
    `Draft configuration version ${state.config.version}`,
  );
  expect(state.writes[0].body.version).toBe(state.config.version - 1);
  // A second fresh console response restores authority; a denied write itself cannot.
  await page.unrouteAll({ behavior: "wait" });
  const denied = await open(page, { statusCode: 403 });
  await page.getByRole("button", { name: "Manage model-hour" }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await formDialog(page, /^(New|Edit) rate policy$/)
    .getByRole("button", { name: "Save policy" })
    .click();
  await expect(formDialog(page, /^(New|Edit) rate policy$/)).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Add policy", exact: true }),
  ).toBeDisabled();
  await expect(page.getByRole("alert")).toContainText("drafts were discarded");
  expect(denied.writes.length).toBe(1);
});

test("closing a pending version review cannot stamp a new draft", async ({
  page,
}) => {
  const state = await open(page, { statusCode: 409 });
  await page.getByRole("button", { name: "Manage model-hour" }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const editor = formDialog(page, /^(New|Edit) rate policy$/);
  await editor.getByRole("button", { name: "Save policy" }).click();
  await expect(
    editor.getByRole("button", { name: "Reload policy snapshot for review" }),
  ).toBeVisible();
  state.holdConfig();
  await editor
    .getByRole("button", { name: "Reload policy snapshot for review" })
    .click();
  await expect.poll(() => state.hasHeldConfig()).toBe(true);
  await editor.getByRole("button", { name: "Close", exact: true }).click();
  await page.getByRole("button", { name: "Add policy", exact: true }).click();
  await expect(editor).toContainText("New rate policy");
  state.config.version++;
  state.releaseConfig();
  await expect(editor).toContainText(
    `Draft configuration version ${state.config.version - 1}`,
  );
  await expect(
    editor.getByRole("button", {
      name: "Keep draft with reviewed configuration version",
    }),
  ).toHaveCount(0);
  expect(state.errors).toEqual([]);
});
