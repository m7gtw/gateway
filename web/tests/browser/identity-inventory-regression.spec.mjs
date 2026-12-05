import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

function pageOf(items, params, total = items.length) {
  const limit = Number(params.get("limit") || 25);
  const offset = Number(params.get("offset") || 0);
  return {
    items,
    total,
    limit,
    offset,
    truncated: offset + items.length < total,
  };
}

async function mount(page, config, handler) {
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.slice("/api/v1/admin".length);
    if (await handler(route, path, url.searchParams)) return;
    if (route.request().method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Unapproved synthetic mutation" } },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-review-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : { data: [] },
    });
  });
  await page.goto("/ui/");
  if (page.viewportSize().width < 800)
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
}

test("review: managed pagination and filters never hide declarative bootstrap identities", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  config.keys = [
    {
      id: "bootstrap-review",
      principal: "declarative",
      kind: "service_account",
      team: "team_yaml",
      allowed_models: ["chat-default"],
      scopes: ["route:chat"],
    },
  ];
  const legacy = [];
  await mount(page, config, async (route, path, params) => {
    if (["/keys", "/teams"].includes(path)) legacy.push(path);
    if (path !== "/keys/page") return false;
    await route.fulfill({ json: pageOf([], params) });
    return true;
  });
  await expect(
    page.getByText("0–0 of 0 matching records", { exact: true }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: "Declarative bootstrap keys" })
      .getByText("bootstrap-review", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("searchbox", { name: "Search Virtual keys", exact: true })
    .fill("no-managed-match");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect(
    page.getByText("0–0 of 0 matching records", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("bootstrap-review", { exact: true }),
  ).toBeVisible();
  expect(legacy).toEqual([]);
});

test("review: deleted managed key remains historical with no lifecycle action", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  config.keys = [];
  await mount(page, config, async (route, path, params) => {
    if (path !== "/keys/page") return false;
    const key = {
      ...fixtures.keys[0],
      id: "deleted-review-key",
      alias: "Deleted review identity",
      status: "deleted",
      deleted_at: "2026-10-24T15:00:00Z",
    };
    await route.fulfill({
      json: pageOf(params.get("status") === "deleted" ? [key] : [], params),
    });
    return true;
  });
  await page.getByLabel("Key status", { exact: true }).selectOption("Deleted");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect(
    page.getByText("Deleted review identity", { exact: true }),
  ).toBeVisible();
  for (const action of ["Credentials", "Revoke", "Delete"])
    await expect(
      page.getByRole("button", { name: action, exact: true }),
    ).toHaveCount(0);
});

test("review: remote team picker preserves policy in restricted key creation payload", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  config.admin_role = "team_admin";
  config.can_manage = false;
  config.can_manage_keys = true;
  config.viewer_team_ids = ["team_remote_601"];
  config.keys = [];
  config.permissions = [
    "session:read",
    "config:read",
    "keys:read",
    "keys:manage",
    "teams:read",
    "analytics:read",
    "logs:read",
  ];
  const team = {
    id: "team_remote_601",
    name: "Restricted remote team",
    source: "console",
    version: 8,
    policy: {
      source: "console",
      allowed_models: ["chat-default"],
      scopes: ["route:chat"],
    },
  };
  const mutations = [];
  await mount(page, config, async (route, path, params) => {
    if (path === "/keys/page" || path === "/teams/page") {
      await route.fulfill({
        json: pageOf(path === "/teams/page" ? [team] : [], params),
      });
      return true;
    }
    if (path === "/keys" && route.request().method() === "POST") {
      mutations.push(route.request().postDataJSON());
      await route.fulfill({
        status: 201,
        json: {
          key: { ...fixtures.keys[0], id: "review-created" },
          secret: "synthetic-review-once-only",
        },
      });
      return true;
    }
    return false;
  });
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await page
    .getByRole("radio", {
      name: "Restricted remote team (team_remote_601)",
      exact: true,
    })
    .check();
  await page.getByLabel("Alias", { exact: true }).fill("restricted-review");
  await page.getByLabel("Principal", { exact: true }).fill("review-owner");
  await expect(
    page.getByRole("button", { name: "Generate key", exact: true }),
  ).toBeEnabled();
  await page.getByRole("button", { name: "Generate key", exact: true }).click();
  await expect(
    page.getByText("Copy your new key now", { exact: true }),
  ).toBeVisible();
  expect(mutations).toHaveLength(1);
  expect(mutations[0]).toMatchObject({
    team: team.id,
    alias: "restricted-review",
    principal: "review-owner",
    allowed_models: ["chat-default"],
    scopes: ["route:chat"],
  });
});

test("review: null inventory entry becomes a visible error rather than a blank console", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  config.keys = [];
  const crashes = [];
  page.on("pageerror", (error) => crashes.push(error.message));
  await mount(page, config, async (route, path, params) => {
    if (path !== "/keys/page") return false;
    await route.fulfill({ json: pageOf([null], params) });
    return true;
  });
  await expect(
    page.getByRole("alert").filter({ hasText: "Invalid inventory response" }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Virtual keys", exact: true }),
  ).toBeVisible();
  expect(crashes).toEqual([]);
});

test("review: denied inventory does not retain a previous global bootstrap snapshot", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  config.keys = [
    {
      id: "previous-global-bootstrap",
      principal: "former-global-access",
      kind: "service_account",
      team: "other-team",
      allowed_models: ["chat-default"],
      scopes: ["route:chat"],
    },
  ];
  await mount(page, config, async (route, path, params) => {
    if (path !== "/keys/page") return false;
    if (params.get("search") === "downgraded") {
      await route.fulfill({
        status: 403,
        json: {
          error: {
            message: "Current membership no longer authorizes this view",
          },
        },
      });
    } else await route.fulfill({ json: pageOf([], params) });
    return true;
  });
  await expect(
    page.getByText("previous-global-bootstrap", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("searchbox", { name: "Search Virtual keys", exact: true })
    .fill("downgraded");
  await page
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect(
    page
      .getByRole("alert")
      .filter({ hasText: "Current membership no longer authorizes this view" }),
  ).toBeVisible();
  await expect(
    page.getByText("previous-global-bootstrap", { exact: true }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: "Clear filters", exact: true })
    .click();
  await expect(
    page.getByText("0–0 of 0 matching records", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("previous-global-bootstrap", { exact: true }),
  ).toHaveCount(0);
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Teams", exact: true })
    .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  await expect(
    page.getByText("0–0 of 0 matching records", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("previous-global-bootstrap", { exact: true }),
  ).toHaveCount(0);
});

test("review: denied team picker invalidates an already selected key owner", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  // This review is about the team picker, not the team policy: a
  // team without a policy allows no model under enforcement.
  config.features.team_policy_enforcement = false;
  config.keys = [];
  const team = {
    id: "previous-owner",
    name: "Previous owner",
    version: 3,
    source: "console",
  };
  await mount(page, config, async (route, path, params) => {
    if (path === "/keys/page") {
      await route.fulfill({ json: pageOf([], params) });
      return true;
    }
    if (path !== "/teams/page") return false;
    if (params.get("search") === "denied")
      await route.fulfill({
        status: 403,
        json: { error: { message: "Team membership revoked" } },
      });
    else await route.fulfill({ json: pageOf([team], params) });
    return true;
  });
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await page
    .getByRole("radio", {
      name: "Previous owner (previous-owner)",
      exact: true,
    })
    .check();
  await page.getByLabel("Alias", { exact: true }).fill("review-selection");
  await page.getByLabel("Principal", { exact: true }).fill("review-owner");
  await expect(
    page.getByRole("button", { name: "Generate key", exact: true }),
  ).toBeEnabled();
  await page
    .getByRole("searchbox", { name: "Available teams search", exact: true })
    .fill("denied");
  await page.getByRole("button", { name: "Find teams", exact: true }).click();
  await expect(
    page.getByRole("alert").filter({ hasText: "Team membership revoked" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Remove previous-owner", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Generate key", exact: true }),
  ).toBeDisabled();
});

test("review: deleting the last team on a page returns to the surviving page", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  let removed = false;
  const team = (n) => ({
    id: `review-page-team-${n}`,
    name: `Review page team ${n}`,
    version: 1,
    source: "console",
  });
  await mount(page, config, async (route, path, params) => {
    if (path === "/keys/page") {
      await route.fulfill({ json: pageOf([], params) });
      return true;
    }
    if (path === "/teams/page") {
      const offset = Number(params.get("offset") || 0);
      const total = removed ? 25 : 26;
      const items = Array.from(
        { length: Math.max(0, Math.min(25, total - offset)) },
        (_, i) => team(offset + i),
      );
      await route.fulfill({ json: pageOf(items, params, total) });
      return true;
    }
    if (
      path === "/teams/review-page-team-25" &&
      route.request().method() === "DELETE"
    ) {
      removed = true;
      await route.fulfill({ json: { deleted: true } });
      return true;
    }
    return false;
  });
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Teams", exact: true })
    .click();
  await expect(
    page.getByText("1–25 of 26 matching records", { exact: true }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Next", exact: true }).click();
  await expect(
    page.getByText("26–26 of 26 matching records", { exact: true }),
  ).toBeVisible();
  page.once("dialog", (dialog) => dialog.accept());
  await page.getByRole("button", { name: "Delete team", exact: true }).click();
  await expect(
    page.getByText("1–25 of 25 matching records", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("Review page team 25", { exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Previous", exact: true }),
  ).toBeDisabled();
});

for (const width of [1440, 390]) {
  for (const resource of ["teams", "users"]) {
    test(`review: ${resource} paged controls remain readable at ${width}px`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height: 960 });
      const config = structuredClone(fixtures.config);
      config.features.identity_inventory = true;
      const label = resource === "teams" ? "Teams" : "Console users";
      await mount(page, config, async (route, path, params) => {
        if (path === "/keys/page") {
          await route.fulfill({ json: pageOf([], params) });
          return true;
        }
        if (path !== `/${resource}/page`) return false;
        const items =
          resource === "teams"
            ? [
                {
                  id: "team_review_0123456789abcdef0123456789abcdef",
                  name: "Platform engineering and observability",
                  source: "console",
                  version: 0,
                  policy: {
                    source: "console",
                    allowed_models: ["chat-default"],
                    scopes: ["route:chat"],
                  },
                },
              ]
            : [
                {
                  id: "user_review_0123456789abcdef0123456789abcdef",
                  name: "Synthetic governance administrator",
                  role: "admin",
                  version: 0,
                  team_ids: [],
                  created_at: "2026-10-24T12:00:00Z",
                },
              ];
        await route.fulfill({ json: pageOf(items, params) });
        return true;
      });
      if (width < 800)
        await page
          .getByRole("button", { name: "Open navigation", exact: true })
          .click();
      await page
        .locator(".sidebar nav")
        .getByRole("button", { name: label, exact: true })
        .click();
      await expect(
        page.getByText("1–1 of 1 matching records", { exact: true }),
      ).toBeVisible();
      const toolbar = page.getByRole("search", {
        name: `${label} filters`,
        exact: true,
      });
      await toolbar.scrollIntoViewIfNeeded();
      if (width < 800)
        await expect
          .poll(() =>
            page
              .locator(".sidebar")
              .evaluate((element) => element.getBoundingClientRect().right),
          )
          .toBeLessThanOrEqual(0);
      const sizes = await page.evaluate(() => ({
        width: document.documentElement.clientWidth,
        content: document.documentElement.scrollWidth,
      }));
      expect(sizes.content).toBeLessThanOrEqual(sizes.width + 1);
      await page.screenshot({
        path: test
          .info()
          .outputPath(`gateway-b1-review-${resource}-${width}.png`),
        fullPage: false,
      });
      if (resource === "users" && width < 800) {
        await page
          .getByText("Synthetic governance administrator", { exact: true })
          .scrollIntoViewIfNeeded();
        await page.screenshot({
          path: test
            .info()
            .outputPath(`gateway-b1-review-users-${width}-rows.png`),
          fullPage: false,
        });
      }
    });
  }
}
