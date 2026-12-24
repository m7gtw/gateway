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
    emptyTemplates = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.log_destinations = true;
  config.permissions.push("logs:read");
  config.features.log_destination_management = !disabled;
  config.permissions.push("destinations:read");
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (value) => !value.endsWith(":manage"),
    );
  } else config.permissions.push("destinations:manage");
  config.feature_catalog.push({
    id: "log_destination_management",
    group: "Observability",
    description: "Destination management",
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
  const templates = emptyTemplates
    ? []
    : [
        {
          id: "approved",
          type: "http",
          target: "https://sink.example/records",
        },
      ];
  const base = emptyTemplates
    ? []
    : [
        {
          id: "approved",
          template_id: "approved",
          flush_seconds: 30,
          max_batch: 100,
          prefix: "usage/",
          service: "gateway",
        },
      ];
  const snapshot = () => ({
    version,
    override,
    effective: (override ?? base).map((r) => ({
      ...r,
      flush_seconds: r.flush_seconds || 10,
      max_batch: r.max_batch || 500,
    })),
    templates,
    source: override === null ? "yaml" : "console",
    restart_required: false,
    applies_to: "new_completions",
    trust_requires_restart: true,
  });
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/log-destination-policy") {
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
        request.method() === "DELETE"
          ? null
          : request.postDataJSON().destinations;
      return route.fulfill({ status: 204 });
    }
    if (
      path === "/features/log_destination_management" &&
      request.method() === "PUT"
    ) {
      config.features.log_destination_management =
        request.postDataJSON().enabled;
      config.feature_catalog.at(-1).enabled =
        config.features.log_destination_management;
      version++;
      return route.fulfill({ status: 204 });
    }
    if (path === "/log-destinations" && request.method() === "GET")
      return route.fulfill({
        json: {
          data: snapshot().effective.map((r) => ({
            id: r.id,
            type: "http",
            target: "https://sink.example/records",
            flush_seconds: r.flush_seconds,
            max_batch: r.max_batch,
            queued: 0,
            sent: 0,
            batches: 0,
            dropped: 0,
            failed_batches: 0,
          })),
          dropped_during_reconfiguration: 0,
        },
      });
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
  await openSettingsGroup(page, "Observability");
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
    panel: page.getByRole("region", {
      name: "Destination configuration",
      exact: true,
    }),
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
  test(`destination creation, status refresh, removal and YAML reversion at ${width}`, async ({
    page,
  }, info) => {
    const { panel, writes, errors } = await open(page, { width });
    await expect(
      panel.getByLabel("Destination ID 1", { exact: true }),
    ).toHaveValue("approved");
    await panel
      .getByRole("button", { name: "Add destination", exact: true })
      .click();
    await panel.getByLabel("Destination ID 2", { exact: true }).fill("created");
    await panel.getByLabel("Maximum batch 2", { exact: true }).fill("2");
    await panel
      .getByRole("button", {
        name: "Save destination configuration",
        exact: true,
      })
      .click();
    await expect(panel.getByRole("definition").nth(2)).toHaveText("2");
    expect(writes[0].body.destinations[1]).toEqual({
      id: "created",
      template_id: "approved",
      flush_seconds: 0,
      max_batch: 2,
      prefix: "",
      service: "",
    });
    expect(writes[0].csrf).toBe("synthetic-csrf");
    await expect(
      page.getByRole("region", { name: "Log destinations", exact: true }),
    ).toContainText("created · HTTP endpoint");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    const measureOffsets = async () =>
      panel
        .locator("fieldset")
        .first()
        .locator(".destination-policy-control__fields > label")
        .evaluateAll((labels) => {
          const groups = new Map();
          for (const label of labels) {
            const top = Math.round(label.getBoundingClientRect().top),
              control = label.querySelector("input,select,textarea");
            if (!control) continue;
            const list = groups.get(top) || [];
            list.push({
              top: control.getBoundingClientRect().top,
              height:
                control.tagName === "TEXTAREA"
                  ? null
                  : control.getBoundingClientRect().height,
            });
            groups.set(top, list);
          }
          return [...groups.values()]
            .filter((x) => x.length > 1)
            .map((x) => ({
              top:
                Math.max(...x.map((v) => v.top)) -
                Math.min(...x.map((v) => v.top)),
              height:
                Math.max(
                  ...x.filter((v) => v.height !== null).map((v) => v.height),
                ) -
                Math.min(
                  ...x.filter((v) => v.height !== null).map((v) => v.height),
                ),
            }));
        });
    for (const delta of await measureOffsets()) {
      expect(delta.top).toBeLessThanOrEqual(1);
      expect(delta.height).toBeLessThanOrEqual(1);
    }
    if (width === 1440) {
      const inverse = await page.evaluate(() => {
        const sheets = [...document.styleSheets];
        const sheet = sheets.find((s) => {
          try {
            return [...s.cssRules].some((r) =>
              r.cssText.includes(".destination-policy-control"),
            );
          } catch {
            return false;
          }
        });
        if (!sheet) throw new Error("Owned destination stylesheet unavailable");
        const start = sheet.cssRules.length;
        sheet.insertRule(
          ".destination-policy-control__fields{align-items:stretch!important}",
          start,
        );
        sheet.insertRule(
          ".destination-policy-control label{align-content:normal!important}",
          start + 1,
        );
        return { index: sheets.indexOf(sheet), start };
      });
      expect(
        Math.max(0, ...(await measureOffsets()).map((v) => v.top)),
      ).toBeGreaterThan(1);
      await page.evaluate(({ index, start }) => {
        const sheet = document.styleSheets[index];
        sheet.deleteRule(start + 1);
        sheet.deleteRule(start);
      }, inverse);
      for (const delta of await measureOffsets()) {
        expect(delta.top).toBeLessThanOrEqual(1);
        expect(delta.height).toBeLessThanOrEqual(1);
      }
    }
    expect(errors).toEqual([]);
    await panel.scrollIntoViewIfNeeded();
    await panel.screenshot({
      path: info.outputPath(`destination-${width}.png`),
    });
    await panel
      .getByRole("button", { name: "Remove destination 2", exact: true })
      .click();
    await panel
      .getByRole("button", {
        name: "Save destination configuration",
        exact: true,
      })
      .click();
    await expect(panel.getByRole("definition").nth(2)).toHaveText("1");
    await panel
      .getByRole("button", { name: "Disable all destinations", exact: true })
      .click();
    await panel
      .getByRole("button", {
        name: "Save destination configuration",
        exact: true,
      })
      .click();
    await expect(panel.getByRole("definition").nth(2)).toHaveText("0");
    await expect(
      page.getByRole("region", { name: "Log destinations", exact: true }),
    ).toContainText("No destination declared");
    await panel
      .getByRole("button", { name: "Revert destinations to YAML", exact: true })
      .click();
    await expect(panel.getByRole("definition").nth(1)).toHaveText("yaml");
    expect(writes.map((w) => w.method)).toEqual([
      "PUT",
      "PUT",
      "PUT",
      "DELETE",
    ]);
  });
  test(`destination conflict retains draft and requires version review at ${width}`, async ({
    page,
  }) => {
    const { panel, writes, conflict, allowWrites } = await open(page, {
      width,
    });
    await expect(
      panel.getByLabel("Maximum batch 1", { exact: true }),
    ).toHaveValue("100");
    await panel.getByLabel("Maximum batch 1", { exact: true }).fill("7");
    conflict();
    await panel
      .getByRole("button", {
        name: "Save destination configuration",
        exact: true,
      })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Your draft is preserved",
    );
    await panel
      .getByRole("button", {
        name: "Reload destination configuration",
        exact: true,
      })
      .click();
    await expect(panel.getByRole("status")).toContainText(
      "Draft version 4; current version 5",
    );
    await panel
      .getByRole("button", {
        name: "Keep draft with current version",
        exact: true,
      })
      .click();
    allowWrites();
    await panel
      .getByRole("button", {
        name: "Save destination configuration",
        exact: true,
      })
      .click();
    await expect(
      panel.getByLabel("Maximum batch 1", { exact: true }),
    ).toHaveValue("7");
    expect(writes.map((w) => w.body.version)).toEqual([4, 5]);
  });
}
test("destination viewer, disabled feature and malformed state do not expose a writer", async ({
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
      await expect(panel.locator("form")).toHaveCount(0);
      if (options.malformed)
        await expect(panel.getByRole("alert")).toContainText("unavailable");
    }
    expect(writes).toEqual([]);
    await expect(page.locator("body")).not.toContainText("PRIVATE_VALUE");
  }
});
test("destination duplicate IDs and relative prefix guard cannot send invalid rows", async ({
  page,
}) => {
  const { panel, writes } = await open(page);
  await expect(
    panel.getByLabel("Object prefix 1", { exact: true }),
  ).toHaveValue("usage/");
  await panel.getByLabel("Object prefix 1", { exact: true }).fill("../secret");
  await expect(
    panel.getByRole("button", {
      name: "Save destination configuration",
      exact: true,
    }),
  ).toBeDisabled();
  await panel.getByLabel("Object prefix 1", { exact: true }).fill("");
  await panel
    .getByRole("button", { name: "Add destination", exact: true })
    .click();
  await panel.getByLabel("Destination ID 2", { exact: true }).fill("approved");
  await expect(
    panel.getByRole("button", {
      name: "Save destination configuration",
      exact: true,
    }),
  ).toBeDisabled();
  expect(writes).toEqual([]);
});
test("destination authority cannot return after a viewer-only reload", async ({
  page,
}) => {
  const { panel, writes, demote } = await open(page);
  await expect(
    panel.getByLabel("Maximum batch 1", { exact: true }),
  ).toHaveValue("100");
  await panel.getByLabel("Maximum batch 1", { exact: true }).fill("7");
  demote();
  await panel
    .getByRole("button", {
      name: "Save destination configuration",
      exact: true,
    })
    .click();
  await expect(panel.locator("form")).toHaveCount(0);
  await panel
    .getByRole("button", {
      name: "Reload destination configuration",
      exact: true,
    })
    .click();
  await expect(panel.getByRole("definition").first()).toHaveText("4");
  await expect(panel.locator("form")).toHaveCount(0);
  expect(writes).toHaveLength(1);
  await expect(page.locator("body")).not.toContainText("PRIVATE_DIAGNOSTIC");
});

test("destination trust stays read-only when no boot connection is approved", async ({
  page,
}) => {
  const { panel, writes } = await open(page, { emptyTemplates: true });
  await expect(panel).toContainText("No approved templates");
  await expect(
    panel.getByRole("button", { name: "Add destination", exact: true }),
  ).toBeDisabled();
  await expect(panel.locator('input[name="endpoint"]')).toHaveCount(0);
  expect(writes).toEqual([]);
});
