import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

const names = [
  "admission_timeout",
  "admin_timeout",
  "background_timeout",
  "lock_timeout",
  "admission_reserved_connections",
  "admin_max_connections",
  "background_max_connections",
];

// A server-shaped /database-settings: the YAML sets admission_timeout 3s,
// a save stores the three bounds for the next restart, and restart()
// adopts them.
async function open(
  page,
  { width = 1440, viewer = false, admission = "3s" } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.boot_settings_management = true;
  config.permissions.push("boot_settings:read");
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (value) => !value.endsWith(":manage"),
    );
  } else config.permissions.push("boot_settings:manage");
  let version = 4,
    override = null,
    adopted = null,
    status = 200;
  const writes = [],
    errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const yaml = { admission_timeout: admission };
  const defaults = {
    admission_timeout: "2s",
    admin_timeout: "5s",
    background_timeout: "5s",
  };
  // admin_timeout left out is 5s or admission_timeout when larger.
  const derived = (name, from) =>
    name === "admin_timeout" &&
    !from &&
    !yaml[name] &&
    parseFloat(yaml.admission_timeout) > 5;
  const step = (name, from) =>
    from?.[name] ??
    yaml[name] ??
    (derived(name, from) ? yaml.admission_timeout : defaults[name]);
  const source = (name, from) =>
    from
      ? "console"
      : yaml[name]
        ? "yaml"
        : derived(name, from)
          ? "derived"
          : "default";
  const snapshot = () => {
    const settings = names.map((name, i) => {
      const duration = i < 4;
      const editable = i < 3;
      const value = editable
        ? step(name, adopted)
        : ({ lock_timeout: "10s" }[name] ?? ["2", "4", "2"][i - 4]);
      const desired = editable ? step(name, override) : value;
      return {
        key: `storage.database.${name}`,
        kind: duration ? "duration" : "integer",
        value,
        source: editable ? source(name, adopted) : "derived",
        default: editable ? defaults[name] : "derived",
        minimum: editable ? "250ms" : i === 4 ? "0" : i === 3 ? "1ms" : "1",
        maximum: editable ? "30s" : i === 4 ? "9" : i === 3 ? "24h" : "8",
        yaml: yaml[name] ?? null,
        desired,
        desired_source: editable ? source(name, override) : "derived",
        editable,
        reload_to_apply: true,
        derived_from: editable
          ? derived(name, adopted) || derived(name, override)
            ? "storage.database.admission_timeout"
            : null
          : name === "lock_timeout"
            ? "storage.database.admin_timeout"
            : "storage.database.max_connections",
      };
    });
    return {
      version,
      process_instance_id: "a".repeat(32),
      manageable: !viewer,
      override,
      settings,
      warnings: [],
      desired_warnings:
        override && override.admin_timeout === "1s"
          ? [
              {
                check: "admin_timeout_below_admission_timeout",
                setting: "storage.database.admin_timeout",
                value: "1s",
                bound: "storage.database.admission_timeout",
                bound_value: override.admission_timeout,
              },
            ]
          : [],
      pending_restart: settings.some(
        (r) => r.value !== r.desired || r.source !== r.desired_source,
      ),
      restart_required: true,
    };
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/database-settings") {
      if (request.method() === "GET")
        return route.fulfill({ json: snapshot() });
      writes.push({
        method: request.method(),
        body: request.postDataJSON(),
        csrf: request.headers()["x-csrf-token"],
      });
      if (status !== 200)
        return route.fulfill({
          status,
          json: { error: { message: "PRIVATE_DIAGNOSTIC" } },
        });
      expect(request.postDataJSON().version).toBe(version);
      version++;
      override =
        request.method() === "DELETE" ? null : request.postDataJSON().database;
      return route.fulfill({ json: snapshot() });
    }
    if (request.method() !== "GET")
      return route.fulfill({ status: 405, json: {} });
    config.version = version;
    if (path === "/boot-settings")
      return route.fulfill({ status: 404, json: {} });
    if (path === "/price-book")
      return route.fulfill({ json: { version, source: "yaml", prices: [] } });
    const value =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/keys"
              ? { data: fixtures.keys }
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [] };
    return route.fulfill({ json: value });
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
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Gateway");
  return {
    panel: page.getByRole("region", {
      name: "Database step bounds",
      exact: true,
    }),
    writes,
    errors,
    restart: () => {
      adopted = override;
    },
    conflict: () => {
      version++;
      status = 409;
    },
  };
}

for (const width of [1440, 390]) {
  test(`database step bounds are saved for the next restart at ${width}`, async ({
    page,
  }) => {
    const { panel, writes, errors, restart } = await open(page, { width });
    const admission = panel.getByRole("region", {
      name: "Request admission timeout",
      exact: true,
    });
    await expect(admission).toContainText("3s · yaml");
    await expect(
      panel.getByRole("region", {
        name: "Connections reserved for admission",
        exact: true,
      }),
    ).toContainText("2 · derived from max_connections");
    await expect(panel).toContainText("Current values match the next start");

    const admin = panel.getByLabel("Next console and admin api step timeout", {
      exact: true,
    });
    await expect(admin).toHaveValue("5s");
    const save = panel.getByRole("button", {
      name: "Save for next restart",
      exact: true,
    });
    // Out of range: the form says so and cannot be saved.
    await admin.fill("31s");
    await expect(save).toBeDisabled();
    await expect(panel).toContainText("Use a duration from 250ms to 30s");
    await admin.fill("1s");
    await save.click();
    await expect(panel).toContainText("Restart pending");
    expect(writes[0]).toEqual({
      method: "PUT",
      body: {
        version: 4,
        database: {
          admission_timeout: "3s",
          admin_timeout: "1s",
          background_timeout: "5s",
        },
      },
      csrf: "synthetic-csrf",
    });
    // Saving changes nothing now; the next restart's cross-check is shown.
    const adminRow = panel.getByRole("region", {
      name: "Console and admin API step timeout",
      exact: true,
    });
    await expect(adminRow).toContainText("5s · default");
    await expect(adminRow).toContainText("1s · console");
    await expect(panel).toContainText("After the next restart:");
    await expect(panel).toContainText("admin timeout below admission timeout");

    restart();
    await panel
      .getByRole("button", { name: "Reload database settings", exact: true })
      .click();
    await expect(adminRow).toContainText("1s · console");
    await expect(adminRow).not.toContainText("5s · default");
    await expect(panel).toContainText("Current values match the next start");

    await panel
      .getByRole("button", { name: "Revert to YAML", exact: true })
      .click();
    await expect(panel).toContainText("Restart pending");
    expect(writes[1]).toEqual({
      method: "DELETE",
      body: { version: 5 },
      csrf: "synthetic-csrf",
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(errors).toEqual([]);
  });
}

test("a conflict keeps the draft and a viewer sees no form", async ({
  page,
}) => {
  const { panel, writes, conflict } = await open(page);
  conflict();
  await panel
    .getByLabel("Next background job step timeout", { exact: true })
    .fill("8s");
  await panel
    .getByRole("button", { name: "Save for next restart", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText("Configuration changed");
  await expect(
    panel.getByLabel("Next background job step timeout", { exact: true }),
  ).toHaveValue("8s");
  expect(writes).toHaveLength(1);
  await expect(panel).not.toContainText("PRIVATE_DIAGNOSTIC");

  const viewer = await open(page, { viewer: true });
  await expect(viewer.panel).toContainText("3s · yaml");
  await expect(
    viewer.panel.getByRole("button", {
      name: "Save for next restart",
      exact: true,
    }),
  ).toHaveCount(0);
});

test("an admin_timeout left out follows a raised admission_timeout", async ({
  page,
}) => {
  const { panel } = await open(page, { admission: "20s" });
  const admin = panel.getByRole("region", {
    name: "Console and admin API step timeout",
    exact: true,
  });
  await expect(admin).toContainText("20s · derived from admission_timeout");
  await expect(
    panel.getByLabel("Next console and admin api step timeout", {
      exact: true,
    }),
  ).toHaveValue("20s");
});
