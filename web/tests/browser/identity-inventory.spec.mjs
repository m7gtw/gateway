import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect, endsOnPlantedDefect } from "./audited.mjs";
import { fixtures, revealHelp } from "./fixtures.mjs";

const resources = [
  {
    resource: "keys",
    menu: "Virtual keys",
    heading: "Virtual keys",
    filter: "Key status",
    status: "revoked",
  },
  {
    resource: "teams",
    menu: "Teams",
    heading: "Teams",
    filter: "Team status",
    status: "deleted",
  },
  {
    resource: "users",
    menu: "Console users",
    heading: "Console users",
    filter: "User status",
    status: "disabled",
  },
];
const item = (resource, index) =>
  resource === "keys"
    ? {
        id: `key_${index}`,
        alias: `Inventory key ${index}`,
        principal: "synthetic",
        kind: "virtual",
        team: "team_0",
        allowed_models: ["chat-default"],
        scopes: ["route:chat"],
        source: "console",
        status: "active",
      }
    : resource === "teams"
      ? {
          id: `team_${index}`,
          name: `Inventory team ${index}`,
          source: "console",
          version: 1,
          status: "active",
        }
      : {
          id: `user_${index}`,
          name: `Inventory user ${index}`,
          role: "viewer",
          team_ids: [],
          created_at: "2026-10-24T12:00:00Z",
          version: 1,
        };
function payload(resource, params, total = 601) {
  const limit = Number(params.get("limit") || 25),
    offset = Number(params.get("offset") || 0);
  const filtered =
    params.get("search") || params.get("status") || params.get("team_id");
  const count = filtered ? 1 : total;
  return {
    items: filtered
      ? [item(resource, 600)]
      : Array.from(
          { length: Math.max(0, Math.min(limit, count - offset)) },
          (_, i) => item(resource, offset + i),
        ),
    total: count,
    limit,
    offset,
    truncated: offset + limit < count,
  };
}
async function setup(
  page,
  { resource, enabled = true, role = "admin", handler, poisoned = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  if (poisoned)
    config.infrastructure.parameter_catalog.parameters[96].values.push("admin");
  config.features.identity_inventory = enabled;
  config.admin_role = role;
  config.can_manage = role === "admin";
  config.can_manage_keys = role === "admin" || role === "team_admin";
  if (role === "team_viewer" || role === "team_admin") {
    config.viewer_team_ids = ["team_0"];
    config.permissions = [
      "config:read",
      "session:read",
      "keys:read",
      "teams:read",
      "analytics:read",
      "logs:read",
    ];
  }
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (route.request().method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic fixture forbids writes" } },
      });
    if (path === `/${resource}/page`) {
      requests.push(new URLSearchParams(url.search));
      if (handler && (await handler(route, url.searchParams, requests.length)))
        return;
      return route.fulfill({ json: payload(resource, url.searchParams) });
    }
    if (path === "/teams/page")
      return route.fulfill({ json: payload("teams", url.searchParams) });
    const json =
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
                : path === "/users"
                  ? { data: [item("users", 0)] }
                  : { data: [], items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  return { config, requests };
}
for (const spec of resources) {
  test(`${spec.resource} inventory pages and filters the full server universe with explicit apply`, async ({
    page,
  }) => {
    const { requests } = await setup(page, spec);
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: spec.menu, exact: true })
      .click();
    await expect(
      page.getByText("1–25 of 601 matching records", { exact: true }),
    ).toBeVisible();
    await page.getByRole("button", { name: "Next", exact: true }).click();
    await expect(
      page.getByText("26–50 of 601 matching records", { exact: true }),
    ).toBeVisible();
    expect(requests.at(-1).get("offset")).toBe("25");
    // Typing asks nothing; Apply filters does.
    const before = requests.length;
    await page
      .getByRole("searchbox", { name: `Search ${spec.menu}` })
      .fill("literal_%_600");
    expect(requests.length).toBe(before);
    await page
      .getByRole("button", { name: "Apply filters", exact: true })
      .click();
    await expect(
      page.getByText("1–1 of 1 matching records", { exact: true }),
    ).toBeVisible();
    expect(requests.at(-1).get("search")).toBe("literal_%_600");
    expect(requests.at(-1).get("offset")).toBe("0");
    await expect(
      page.getByText(
        `Inventory ${spec.resource === "keys" ? "key" : spec.resource === "teams" ? "team" : "user"} 600`,
        { exact: true },
      ),
    ).toBeVisible();
    await page
      .getByRole("button", { name: "Clear filters", exact: true })
      .click();
    await expect(
      page.getByText("1–25 of 601 matching records", { exact: true }),
    ).toBeVisible();
    await page
      .getByLabel(`${spec.menu} rows per page`, { exact: true })
      .selectOption("50");
    await expect(
      page.getByText("1–50 of 601 matching records", { exact: true }),
    ).toBeVisible();
    expect(requests.at(-1).get("limit")).toBe("50");
  });
  test(`${spec.resource} inventory clears prior data on denied filter response`, async ({
    page,
  }) => {
    await setup(page, {
      ...spec,
      handler: async (route, params) => {
        if (!params.has("status")) return false;
        await route.fulfill({
          status: 403,
          json: { error: { message: "Access revoked by synthetic policy" } },
        });
        return true;
      },
    });
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: spec.menu, exact: true })
      .click();
    await expect(
      page.getByText("1–25 of 601 matching records", { exact: true }),
    ).toBeVisible();
    await page
      .getByLabel(spec.filter, { exact: true })
      .selectOption(spec.resource === "keys" ? "Revoked" : spec.status);
    await page
      .getByRole("button", { name: "Apply filters", exact: true })
      .click();
    await expect(
      page
        .getByRole("alert")
        .filter({ hasText: "Access revoked by synthetic policy" }),
    ).toBeVisible();
    await expect(
      page.getByText("Inventory unavailable", { exact: true }),
    ).toBeVisible();
    await expect(
      page.locator(
        spec.resource === "teams"
          ? '[aria-label="Team results"] .identity-row'
          : spec.resource === "keys"
            ? '[aria-label="Managed API key results"] .identity-row'
            : ".identity-row",
      ),
    ).toHaveCount(0);
  });
}
test("older inventory response cannot restore rows after newer filters", async ({
  page,
}) => {
  let release, arrived;
  const held = new Promise((resolve) => (release = resolve)),
    entered = new Promise((resolve) => (arrived = resolve));
  await setup(page, {
    resource: "keys",
    handler: async (route, params) => {
      if (params.get("search") !== "older") return false;
      arrived();
      await held;
      try {
        await route.fulfill({
          json: { ...payload("keys", params), items: [item("keys", 999)] },
        });
      } catch {
        /* Request was aborted. */
      }
      return true;
    },
  });
  try {
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Virtual keys", exact: true })
      .click();
    await expect(
      page.getByText("1–25 of 601 matching records", { exact: true }),
    ).toBeVisible();
    const search = page.getByRole("searchbox", { name: "Search Virtual keys" });
    await search.fill("older");
    await page
      .getByRole("button", { name: "Apply filters", exact: true })
      .click();
    await entered;
    await search.fill("newer");
    await page
      .getByRole("button", { name: "Apply filters", exact: true })
      .click();
    await expect(
      page.getByText("Inventory key 600", { exact: true }),
    ).toBeVisible();
    release();
    await page.waitForTimeout(100);
    await expect(
      page.getByText("Inventory key 999", { exact: true }),
    ).toHaveCount(0);
  } finally {
    release();
  }
});
test("flag off retains legacy reads and labels their limited coverage", async ({
  page,
}) => {
  const { requests } = await setup(page, { resource: "keys", enabled: false });
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await expect(
    await revealHelp(
      page,
      "Filters cover the loaded keys; the API lists up to 500 managed keys.",
    ),
  ).toBeVisible();
  expect(requests.length).toBe(0);
  await expect(
    page.getByRole("button", { name: "Apply filters", exact: true }),
  ).toHaveCount(0);
});
test("team viewer sees authorized inventory without mutation controls", async ({
  page,
}) => {
  await setup(page, { resource: "keys", role: "team_viewer" });
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await expect(
    page.getByText("1–25 of 601 matching records", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Revoke", exact: true }),
  ).toHaveCount(0);
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Console users", exact: true }),
  ).toHaveCount(0);
});

test("key creation finds a team beyond the legacy cap without loading an incomplete selector", async ({
  page,
}) => {
  await setup(page, { resource: "keys" });
  const teamQueries = [];
  await page.route("**/api/v1/admin/teams/page?**", async (route) => {
    const params = new URL(route.request().url()).searchParams;
    teamQueries.push(params);
    return route.fulfill({ json: payload("teams", params) });
  });
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await expect(
    page.getByText("1–25 of 601 matching records", { exact: true }),
  ).toHaveCount(2);
  await page
    .getByRole("searchbox", { name: "Available teams search", exact: true })
    .fill("team 600");
  await page.getByRole("button", { name: "Find teams", exact: true }).click();
  await page
    .getByRole("radio", { name: "Inventory team 600 (team_600)", exact: true })
    .check();
  await expect(
    page.getByRole("button", { name: "Remove team_600", exact: true }),
  ).toBeVisible();
  expect(teamQueries.at(-1).get("search")).toBe("team 600");
});

test("malformed inventory response fails visibly without keeping old counts", async ({
  page,
}) => {
  await setup(page, {
    resource: "keys",
    handler: async (route, params) => {
      if (!params.has("search")) return false;
      await route.fulfill({
        json: {
          items: null,
          total: 601,
          limit: 25,
          offset: 0,
          truncated: true,
        },
      });
      return true;
    },
  });
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await expect(
    page.getByText("1–25 of 601 matching records", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("searchbox", { name: "Search Virtual keys" })
    .fill("invalid");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect(
    page.getByRole("alert").filter({ hasText: "Invalid inventory response" }),
  ).toBeVisible();
  await expect(
    page.locator('[aria-label="Managed API key results"]'),
  ).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`inventory controls retain the theme and fit at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 960 });
    await setup(page, { resource: "keys" });
    if (width < 800)
      await page
        .getByRole("button", { name: "Open navigation", exact: true })
        .click();
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Virtual keys", exact: true })
      .click();
    await expect(
      page.getByText("1–25 of 601 matching records", { exact: true }),
    ).toBeVisible();
    if (width < 800)
      await expect
        .poll(() =>
          page
            .locator(".sidebar")
            .evaluate((element) => element.getBoundingClientRect().right),
        )
        .toBeLessThanOrEqual(0);
    await page.getByRole("button", { name: "Create key", exact: true }).click();
    await expect(
      page.getByRole("radio", {
        name: "Inventory team 0 (team_0)",
        exact: true,
      }),
    ).toBeVisible();
    const controls = page.locator(".inventory-pager").first();
    const selects = controls.getByRole("combobox");
    await expect(selects).toHaveCount(3);
    for (const name of [
      "Available teams sort by",
      "Available teams order",
      "Available teams rows per page",
    ]) {
      const select = controls.getByRole("combobox", { name, exact: true });
      const presentation = await select.evaluate((element) => {
        const style = getComputedStyle(element);
        return {
          radius: parseFloat(style.borderRadius),
          bg: style.backgroundColor,
        };
      });
      expect(presentation.radius).toBeGreaterThanOrEqual(8);
      expect(presentation.bg).not.toBe("rgb(255, 255, 255)");
    }
    const geometry = await controls.evaluate(() => ({
      viewport: document.documentElement.clientWidth,
      docWidth: document.documentElement.scrollWidth,
    }));
    expect(geometry.docWidth).toBeLessThanOrEqual(geometry.viewport + 1);
    await page.screenshot({
      path: `test-results/identity-inventory-${width}.png`,
      fullPage: false,
    });
    const pageSize = controls.getByRole("combobox", {
      name: "Available teams rows per page",
      exact: true,
    });
    await endsOnPlantedDefect(page);
    await pageSize.evaluate((element) => {
      element.style.setProperty("border-radius", "0", "important");
      element.style.setProperty("background", "white", "important");
    });
    const broken = await pageSize.evaluate((element) => {
      const style = getComputedStyle(element);
      return {
        radius: parseFloat(style.borderRadius),
        bg: style.backgroundColor,
      };
    });
    expect(broken.radius).toBe(0);
    expect(broken.bg).toBe("rgb(255, 255, 255)");
    // The inverse changes one explicit control; its siblings retain their theme.
    expect(
      await controls
        .getByRole("combobox", { name: "Available teams sort by", exact: true })
        .evaluate((element) =>
          parseFloat(getComputedStyle(element).borderRadius),
        ),
    ).toBeGreaterThanOrEqual(8);
  });

test("inventory returns to a valid page when concurrent deletion empties the last page", async ({
  page,
}) => {
  let vanished = false;
  await setup(page, {
    resource: "keys",
    handler: async (route, params) => {
      const offset = Number(params.get("offset"));
      if (offset === 25) vanished = true;
      await route.fulfill({
        json: payload("keys", params, vanished ? 25 : 26),
      });
      return true;
    },
  });
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await expect(
    page.getByText("1–25 of 26 matching records", { exact: true }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Next", exact: true }).click();
  await expect(
    page.getByText("1–25 of 25 matching records", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Previous", exact: true }),
  ).toBeDisabled();
});

for (const spec of resources.filter((item) => item.resource !== "keys"))
  test(`${spec.resource} inventory accepts migrated identities at version zero`, async ({
    page,
  }) => {
    await setup(page, {
      ...spec,
      handler: async (route, params) => {
        await route.fulfill({
          json: {
            ...payload(spec.resource, params, 1),
            items: [{ ...item(spec.resource, 0), version: 0 }],
          },
        });
        return true;
      },
    });
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: spec.menu, exact: true })
      .click();
    await expect(
      page.getByText("1–1 of 1 matching records", { exact: true }),
    ).toBeVisible();
    await expect(
      page.getByText(
        `Inventory ${spec.resource === "teams" ? "team" : "user"} 0`,
        { exact: true },
      ),
    ).toBeVisible();
    await expect(page.getByRole("alert")).toHaveCount(0);
  });

test("V11 malformed entity choices disable issuance without hiding authorized inventory", async ({
  page,
}) => {
  await setup(page, { resource: "keys", poisoned: true });
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await expect(
    page.getByText("1–25 of 601 matching records", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Create key", exact: true }),
  ).toHaveCount(0);
});
