import {
  featureRow,
  openSettingsGroup,
  fixtures,
  controlHeight,
} from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";

async function open(
  page,
  {
    width = 1440,
    role = "admin",
    flag = true,
    sensitive = false,
    mcpUserOAuth = false,
    malformed = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.can_manage = role === "admin";
  config.features.managed_key_cache = flag;
  config.features.attribution_requirements = sensitive;
  config.features.identity_ownership = false;
  config.features.mcp_user_oauth = mcpUserOAuth;
  if (role !== "admin")
    config.permissions = [
      "session:read",
      "config:read",
      "features:read",
      "endpoints:read",
      "models:read",
      "catalog:read",
    ];
  config.feature_catalog.push({
    id: "managed_key_cache",
    group: "Security",
    description: "Bounded local managed credential snapshots",
    enabled: flag,
    base_enabled: false,
    source: "console",
    runtime_mutable: true,
  });
  let version = 4,
    override = null,
    writeStatus = 204,
    getStatus = 200,
    holdWrite = false,
    held = null;
  const initial = {
    ttl: "10s",
    stale_on_database_error: "30s",
    max_entries: 4096,
    max_bytes_mib: 8,
  };
  const writes = [],
    reads = [],
    errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const snapshot = () => {
    const raw = override ?? initial;
    const effective = {
      ttl: raw.ttl || "0s",
      stale_on_database_error: raw.stale_on_database_error || "0s",
      max_entries: raw.max_entries || 4096,
      max_bytes_mib: raw.max_bytes_mib || 8,
    };
    const reasons = [];
    if (!config.features.managed_key_cache) reasons.push("feature_disabled");
    if (effective.ttl === "0s" && effective.stale_on_database_error === "0s")
      reasons.push("zero_windows");
    if (config.features.attribution_requirements)
      reasons.push("attribution_requirements");
    if (config.features.identity_ownership) reasons.push("identity_ownership");
    if (config.features.mcp_user_oauth) reasons.push("mcp_user_oauth");
    return {
      version,
      base_fingerprint: "a".repeat(64),
      stored_base_fingerprint: override ? "a".repeat(64) : "",
      base_mismatch: false,
      source: override ? "console" : "yaml",
      override,
      effective,
      enabled: config.features.managed_key_cache,
      active: reasons.length === 0,
      bypass_reasons: reasons,
      restart_required: false,
      applies_to: "new_managed_bearer_lookups",
      cache: {
        entries: 2,
        bytes: 512,
        hits: 9,
        misses: 2,
        stale_hits: 1,
        evictions: 0,
      },
    };
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/security/managed-key-cache") {
      if (request.method() === "GET") {
        reads.push(path);
        return route.fulfill({
          status: getStatus,
          json:
            getStatus !== 200
              ? { error: { message: "PRIVATE_DIAGNOSTIC" } }
              : malformed === "false_active"
                ? {
                    ...snapshot(),
                    effective: {
                      ...initial,
                      ttl: "0s",
                      stale_on_database_error: "0s",
                    },
                    active: true,
                    bypass_reasons: [],
                  }
                : malformed
                  ? {
                      ...snapshot(),
                      effective: "PRIVATE_POLICY",
                      endpoint: "PRIVATE_URL",
                    }
                  : snapshot(),
        });
      }
      const body = request.postDataJSON();
      writes.push({
        method: request.method(),
        body,
        csrf: request.headers()["x-csrf-token"],
      });
      if (holdWrite) {
        holdWrite = false;
        await new Promise((resolve) => {
          held = { release: resolve };
        });
      }
      if (writeStatus !== 204)
        return route
          .fulfill({
            status: writeStatus,
            json: { error: { message: "PRIVATE_DIAGNOSTIC" } },
          })
          .catch(() => {});
      expect(body.version).toBe(version);
      expect(body.expected_base_fingerprint).toBe("a".repeat(64));
      override = request.method() === "DELETE" ? null : body.managed_key_cache;
      version++;
      return route.fulfill({ status: 204 }).catch(() => {});
    }
    if (path === "/features/managed_key_cache" && request.method() === "PUT") {
      config.features.managed_key_cache = request.postDataJSON().enabled;
      config.feature_catalog.at(-1).enabled = config.features.managed_key_cache;
      // A concurrent operation already carries its original version. This
      // fixture intentionally lets it finish to test the stale UI fence.
      return route.fulfill({ status: 204 });
    }
    if (request.method() !== "GET")
      return route.fulfill({ status: 405, json: {} });
    reads.push(path);
    config.version = version;
    if (path === "/price-book")
      return route.fulfill({ json: { version, source: "yaml", prices: [] } });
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
                : path === "/keys"
                  ? { data: fixtures.keys }
                  : { items: [] },
    });
  });
  await page.goto("/ui/#/configuration");
  if (role !== "operator") await openSettingsGroup(page, "Gateway");
  await page.locator(".app-shell").waitFor();
  return {
    panel: page.getByRole("region", {
      name: "Managed key authentication cache",
      exact: true,
    }),
    config,
    writes,
    reads,
    errors,
    conflict() {
      version++;
      writeStatus = 409;
    },
    allow() {
      writeStatus = 204;
    },
    deny() {
      writeStatus = 403;
      config.admin_role = "viewer";
      config.can_manage = false;
      config.permissions = config.permissions.filter(
        (p) => !p.endsWith(":manage"),
      );
    },
    hold() {
      holdWrite = true;
    },
    held() {
      return held;
    },
    denyReads() {
      getStatus = 403;
    },
    restoreReads() {
      getStatus = 200;
    },
  };
}

for (const width of [1440, 390]) {
  test(`managed key cache staged replacement, source and bounded layout at ${width}`, async ({
    page,
  }, info) => {
    const { panel, writes, errors } = await open(page, { width, flag: false });
    await expect(panel.getByLabel("Fresh TTL", { exact: true })).toHaveValue(
      "10s",
    );
    await expect(panel.getByLabel("Cache bypass reasons")).toContainText(
      "operational feature flag is disabled",
    );
    await panel.getByLabel("Fresh TTL", { exact: true }).fill("5s");
    await panel.getByLabel("Maximum entries", { exact: true }).fill("0");
    await panel
      .getByRole("button", {
        name: "Save managed key cache policy",
        exact: true,
      })
      .click();
    await expect(panel.getByRole("definition").nth(2)).toHaveText("console");
    expect(writes[0]).toEqual({
      method: "PUT",
      body: {
        version: 4,
        expected_base_fingerprint: "a".repeat(64),
        managed_key_cache: {
          ttl: "5s",
          stale_on_database_error: "30s",
          max_entries: 0,
          max_bytes_mib: 8,
        },
      },
      csrf: "synthetic-csrf",
    });
    await panel.scrollIntoViewIfNeeded();
    if (width === 1440) {
      const tops = await panel
        .locator(".managed-key-cache-control__fields input")
        .evaluateAll((inputs) =>
          inputs.map((input) => input.getBoundingClientRect().top),
        );
      expect(Math.max(...tops) - Math.min(...tops)).toBeLessThanOrEqual(1);
    }
    await page.screenshot({
      path: info.outputPath(`managed-key-cache-${width}.png`),
      fullPage: true,
    });
    await page.screenshot({
      path: info.outputPath(`managed-key-cache-${width}-viewport.png`),
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    const style = await panel
      .getByLabel("Fresh TTL", { exact: true })
      .evaluate((element) => ({
        background: getComputedStyle(element).backgroundColor,
        height: element.getBoundingClientRect().height,
      }));
    expect(style.background).not.toBe("rgb(255, 255, 255)");
    expect(style.height).toBeGreaterThanOrEqual(await controlHeight(page));
    await panel
      .getByRole("button", {
        name: "Revert managed key cache to YAML",
        exact: true,
      })
      .click();
    await expect(panel.getByRole("definition").nth(2)).toHaveText("yaml");
    expect(writes[1].body).toEqual({
      version: 5,
      expected_base_fingerprint: "a".repeat(64),
    });
    expect(errors).toEqual([]);
  });
}
test("managed key cache conflict retains original guard until explicit review", async ({
  page,
}) => {
  const { panel, writes, conflict, allow } = await open(page);
  const input = panel.getByLabel("Fresh TTL", { exact: true });
  await expect(input).toHaveValue("10s");
  await input.fill("20s");
  conflict();
  await panel
    .getByRole("button", { name: "Save managed key cache policy", exact: true })
    .click();
  await expect(panel.getByRole("alert")).toContainText(
    "reviewed version are preserved",
  );
  await expect(input).toHaveValue("20s");
  await expect(
    panel.getByRole("button", {
      name: "Save managed key cache policy",
      exact: true,
    }),
  ).toBeDisabled();
  await panel
    .getByRole("button", {
      name: "Reload managed key cache policy",
      exact: true,
    })
    .click();
  await expect(panel.getByRole("status")).toContainText(
    "Draft version 4; current version 5",
  );
  await panel
    .getByRole("button", {
      name: "Keep draft with reviewed current version",
      exact: true,
    })
    .click();
  allow();
  await panel
    .getByRole("button", { name: "Save managed key cache policy", exact: true })
    .click();
  await expect(panel.getByRole("definition").nth(3)).toHaveText("20s / 30s");
  expect(writes.map((w) => w.body.version)).toEqual([4, 5]);
});
for (const role of ["viewer", "operator"]) {
  test(`managed key cache ${role} reads safe state without unrelated controls`, async ({
    page,
  }) => {
    const { panel, reads, writes } = await open(page, { role });
    await expect(panel.getByRole("definition").nth(2)).toHaveText("yaml");
    await expect(panel.locator("form")).toHaveCount(0);
    expect(writes).toEqual([]);
    if (role === "operator") {
      for (const path of [
        "/boot-settings",
        "/logging",
        "/log-destination-policy",
        "/realtime-policy",
        "/cache-backend",
        "/license",
      ])
        expect(reads).not.toContain(path);
      await expect(
        page.getByRole("region", { name: "Realtime policy", exact: true }),
      ).toHaveCount(0);
      await expect(
        page.getByRole("heading", { name: "Feature flags", exact: true }),
      ).toHaveCount(0);
    }
  });
}
test("MCP user OAuth viewer sees a safe inactive projection without credential controls", async ({
  page,
}) => {
  const { panel, writes, errors } = await open(page, {
    role: "viewer",
    mcpUserOAuth: true,
  });
  await expect(panel.getByLabel("Cache bypass reasons")).toContainText(
    "MCP user OAuth needs current key owner proof",
  );
  await expect(panel.getByRole("definition").nth(1)).toHaveText(
    "Bypassed; live lookup applies",
  );
  await expect(panel.locator("form")).toHaveCount(0);
  expect(writes).toEqual([]);
  expect(errors).toEqual([]);
});
test("managed key cache sensitive policy remains bypassed and invalid limits never send", async ({
  page,
}) => {
  const { panel, writes } = await open(page, { sensitive: true });
  await expect(panel.getByLabel("Cache bypass reasons")).toContainText(
    "current key and team proof",
  );
  const save = panel.getByRole("button", {
    name: "Save managed key cache policy",
    exact: true,
  });
  for (const value of ["1us", "60.001s", "-1ms"]) {
    await panel.getByLabel("Fresh TTL", { exact: true }).fill(value);
    await expect(save).toBeDisabled();
  }
  await panel.getByLabel("Fresh TTL", { exact: true }).fill("1ms");
  await panel.getByLabel("Maximum entries", { exact: true }).fill("1e2");
  await expect(save).toBeDisabled();
  expect(writes).toEqual([]);
});
test("malformed managed key cache state never exposes private diagnostics or forms", async ({
  page,
}) => {
  const { panel, writes } = await open(page, { malformed: true });
  await expect(panel.getByRole("alert")).toContainText("unavailable");
  await expect(panel.locator("form")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("PRIVATE_");
  expect(writes).toEqual([]);
});
test("impossible cache eligibility is rejected rather than advertised as active", async ({
  page,
}) => {
  const { panel, writes } = await open(page, { malformed: "false_active" });
  await expect(panel.getByRole("alert")).toContainText("unavailable");
  await expect(panel.locator("form")).toHaveCount(0);
  await expect(panel).not.toContainText("Eligible");
  expect(writes).toEqual([]);
});
test("managed key cache observed denial discards draft and cannot restore editing from a read", async ({
  page,
}) => {
  const { panel, deny, writes } = await open(page);
  await expect(panel.getByLabel("Fresh TTL", { exact: true })).toHaveValue(
    "10s",
  );
  await panel.getByLabel("Fresh TTL", { exact: true }).fill("55s");
  deny();
  await panel
    .getByRole("button", { name: "Save managed key cache policy", exact: true })
    .click();
  await expect(panel.locator("form")).toHaveCount(0);
  await panel
    .getByRole("button", {
      name: "Reload managed key cache policy",
      exact: true,
    })
    .click();
  await expect(panel.getByRole("definition").nth(2)).toHaveText("yaml");
  await expect(panel.locator("form")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("PRIVATE_DIAGNOSTIC");
  expect(writes).toHaveLength(1);
});
test("managed key cache flag change aborts pending writes and clears the private draft", async ({
  page,
}) => {
  const { panel, hold, held, errors } = await open(page);
  await expect(panel.getByLabel("Fresh TTL", { exact: true })).toHaveValue(
    "10s",
  );
  await panel.getByLabel("Fresh TTL", { exact: true }).fill("55s");
  hold();
  await panel
    .getByRole("button", { name: "Save managed key cache policy", exact: true })
    .click();
  await expect.poll(() => !!held()).toBe(true);
  const row = await featureRow(page, "managed key cache");
  await row.getByRole("button", { name: "Disable", exact: true }).click();
  await expect(panel.getByLabel("Fresh TTL", { exact: true })).toHaveValue(
    "10s",
  );
  held().release();
  await expect(panel.getByLabel("Cache bypass reasons")).toContainText(
    "operational feature flag is disabled",
  );
  await expect(panel.getByLabel("Fresh TTL", { exact: true })).toHaveValue(
    "10s",
  );
  expect(errors).toEqual([]);
});
