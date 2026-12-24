import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

async function open(
  page,
  {
    width = 1440,
    viewer = false,
    disabled = false,
    unowned = false,
    malformed = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.realtime_management = !disabled;
  config.permissions.push("realtime:read");
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (value) => !value.endsWith(":manage"),
    );
  } else config.permissions.push("realtime:manage");
  config.feature_catalog.push({
    id: "realtime_management",
    group: "Observability",
    description: "Realtime new-session policy",
    enabled: !disabled,
    base_enabled: false,
    source: "console",
    runtime_mutable: true,
  });
  let version = 4,
    override = null,
    status = 204,
    held = null,
    holdNext = false;
  const reads = [],
    writes = [],
    errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const base = {
    max_session: "30m0s",
    max_sessions_per_key: 100,
    key_session_limits: {},
    default_max_output_tokens: 4096,
  };
  const snapshot = () => ({
    version,
    override,
    effective: override
      ? {
          ...override,
          max_session: override.max_session || "30m0s",
          max_sessions_per_key: override.max_sessions_per_key || 100,
          default_max_output_tokens: override.default_max_output_tokens || 4096,
        }
      : base,
    sources: Object.fromEntries(
      Object.keys(base).map((k) => [k, override ? "console" : "yaml"]),
    ),
    restart_required: false,
    applies_to: "new_sessions",
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/realtime-policy") {
      if (request.method() === "GET") {
        reads.push(path);
        const value = malformed
          ? {
              ...snapshot(),
              effective: "PRIVATE_VALUE",
              endpoint: "PRIVATE_URL",
            }
          : snapshot();
        if (holdNext) {
          holdNext = false;
          await new Promise((resolve) => {
            held = { release: resolve };
          });
        }
        return route.fulfill({ json: value });
      }
      writes.push({
        method: request.method(),
        body: request.postDataJSON(),
        csrf: request.headers()["x-csrf-token"],
      });
      if (status !== 204)
        return route.fulfill({
          status,
          json: { error: { message: "PRIVATE_DIAGNOSTIC" } },
        });
      expect(request.postDataJSON().version).toBe(version);
      version++;
      override =
        request.method() === "DELETE" ? null : request.postDataJSON().realtime;
      return route.fulfill({ status: 204 });
    }
    if (
      path === "/features/realtime_management" &&
      request.method() === "PUT"
    ) {
      config.features.realtime_management = request.postDataJSON().enabled;
      config.feature_catalog.at(-1).enabled =
        config.features.realtime_management;
      version++;
      return route.fulfill({ status: 204 });
    }
    if (request.method() !== "GET")
      return route.fulfill({ status: 405, json: {} });
    config.version = version;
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
  if (width < 768) {
    await expect(nav).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((node) => node.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  return {
    panel: page.getByRole("region", { name: "Realtime policy", exact: true }),
    reads,
    writes,
    errors,
    conflict: () => {
      version++;
      status = 409;
    },
    allowWrites: () => {
      status = 204;
    },
    denyWrites: () => {
      status = 403;
    },
    demote: () => {
      status = 403;
      config.admin_role = "viewer";
      config.can_manage = false;
      config.permissions = config.permissions.filter(
        (value) => !value.endsWith(":manage"),
      );
    },
    hold: () => {
      holdNext = true;
    },
    held: () => held,
  };
}

for (const width of [1440, 390]) {
  test(`Realtime policy full replacement, sentinel defaults and revert at ${width}`, async ({
    page,
  }, info) => {
    const { panel, writes, errors } = await open(page, { width });
    await expect(
      panel.getByLabel("Maximum session duration", { exact: true }),
    ).toHaveValue("30m0s");
    await panel
      .getByLabel("Maximum session duration", { exact: true })
      .fill("1h");
    await panel.getByLabel("Sessions per key", { exact: true }).fill("0");
    await panel
      .getByLabel("Output reservation tokens", { exact: true })
      .fill("777");
    await panel
      .getByRole("button", { name: "Add key override", exact: true })
      .click();
    await panel.getByLabel("Key ID 1", { exact: true }).fill("__proto__");
    await panel.getByLabel("Session limit 1", { exact: true }).fill("2");
    await panel
      .getByRole("button", { name: "Save Realtime policy", exact: true })
      .click();
    await expect(panel.getByRole("definition").first()).toHaveText(
      "1h · console",
    );
    expect(writes).toEqual([
      {
        method: "PUT",
        body: {
          version: 4,
          realtime: {
            max_session: "1h",
            max_sessions_per_key: 0,
            key_session_limits: JSON.parse('{"__proto__":2}'),
            default_max_output_tokens: 777,
          },
        },
        csrf: "synthetic-csrf",
      },
    ]);
    await panel.scrollIntoViewIfNeeded();
    await panel.screenshot({ path: info.outputPath(`realtime-${width}.png`) });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(errors).toEqual([]);
    await panel
      .getByRole("button", { name: "Revert Realtime to YAML", exact: true })
      .click();
    await expect(panel.getByRole("definition").first()).toHaveText(
      "30m0s · yaml",
    );
    expect(writes[1]).toEqual({
      method: "DELETE",
      body: { version: 5 },
      csrf: "synthetic-csrf",
    });
  });
  test(`Realtime conflict requires explicit reviewed version at ${width}`, async ({
    page,
  }) => {
    const { panel, writes, conflict, allowWrites } = await open(page, {
      width,
    });
    const input = panel.getByLabel("Output reservation tokens", {
      exact: true,
    });
    await expect(input).toHaveValue("4096");
    await input.fill("123");
    conflict();
    await panel
      .getByRole("button", { name: "Save Realtime policy", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Your draft is preserved",
    );
    await expect(input).toHaveValue("123");
    await panel
      .getByRole("button", { name: "Reload Realtime policy", exact: true })
      .click();
    await expect(panel.getByRole("status")).toContainText(
      "Draft version 4; current version 5",
    );
    await expect(
      panel.getByRole("button", { name: "Save Realtime policy", exact: true }),
    ).toBeDisabled();
    await panel
      .getByRole("button", {
        name: "Keep draft with current version",
        exact: true,
      })
      .click();
    allowWrites();
    await panel
      .getByRole("button", { name: "Save Realtime policy", exact: true })
      .click();
    await expect(panel.getByRole("definition").nth(2)).toHaveText(
      "123 · console",
    );
    expect(writes.map((w) => w.body.version)).toEqual([4, 5]);
  });
}
test("Realtime viewer, flag-off and malformed response never expose write forms or private diagnostics", async ({
  page,
}) => {
  for (const options of [
    { viewer: true },
    { disabled: true },
    { malformed: true },
  ]) {
    await page.unrouteAll({ behavior: "wait" });
    const { panel, reads, writes } = await open(page, options);
    if (options.disabled) {
      await expect(panel).toHaveCount(0);
      expect(reads).toEqual([]);
    } else {
      await expect(panel).toBeVisible();
      if (options.malformed)
        await expect(panel.getByRole("alert")).toContainText("unavailable");
      else
        await expect(panel.getByRole("definition").first()).toHaveText(
          "30m0s · yaml",
        );
      await expect(panel.locator("form")).toHaveCount(0);
    }
    expect(writes).toEqual([]);
    await expect(page.locator("body")).not.toContainText("PRIVATE_VALUE");
  }
});
test("Realtime duplicate key IDs and invalid limits cannot issue a mutation", async ({
  page,
}) => {
  const { panel, writes } = await open(page);
  const save = panel.getByRole("button", {
    name: "Save Realtime policy",
    exact: true,
  });
  await panel.getByLabel("Sessions per key", { exact: true }).fill("1e2");
  await expect(save).toBeDisabled();
  await panel.getByLabel("Sessions per key", { exact: true }).fill("1");
  for (const i of [1, 2]) {
    await panel
      .getByRole("button", { name: "Add key override", exact: true })
      .click();
    await panel.getByLabel(`Key ID ${i}`, { exact: true }).fill("same");
  }
  await expect(save).toBeDisabled();
  await panel.getByLabel("Key ID 2", { exact: true }).fill("other");
  await expect(save).toBeEnabled();
  expect(writes).toEqual([]);
});
test("Realtime known role downgrade cannot restore editing after a successful read", async ({
  page,
}) => {
  const { panel, writes, demote } = await open(page);
  const input = panel.getByLabel("Sessions per key", { exact: true });
  await expect(input).toHaveValue("100");
  await input.fill("2");
  demote();
  await panel
    .getByRole("button", { name: "Save Realtime policy", exact: true })
    .click();
  await expect(panel.locator("form")).toHaveCount(0);
  await panel
    .getByRole("button", { name: "Reload Realtime policy", exact: true })
    .click();
  await expect(panel.getByRole("definition").first()).toHaveText(
    "30m0s · yaml",
  );
  await expect(panel.locator("form")).toHaveCount(0);
  expect(writes).toHaveLength(1);
  await expect(page.locator("body")).not.toContainText("PRIVATE_DIAGNOSTIC");
});
