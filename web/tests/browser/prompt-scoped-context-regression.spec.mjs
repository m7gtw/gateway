import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const entry = (id) => ({
  id,
  team: "synthetic-team",
  name: id,
  description: "Synthetic only",
  version: 1,
  current_revision: 1,
  published_revision: null,
  revision_count: 1,
  source: "console",
  declared: false,
  base_changed: false,
  base_fingerprint: "",
  disabled: false,
  deleted: false,
  owner_active: true,
});
const prompt = (id, content) => ({
  id,
  team: "synthetic-team",
  name: id,
  disabled: false,
  schema_profile: "flat_strings_v1",
  messages: [{ role: "user", content }],
  variables: null,
});
const revision = {
  revision: 1,
  content_hash: "a".repeat(64),
  base_fingerprint: "",
  source: "console",
  created_at: "2026-10-24T00:00:00Z",
};
function configuration() {
  const config = structuredClone(fixtures.config);
  Object.assign(config, {
    admin_role: "team_viewer",
    admin_user_id: "synthetic-reader",
    viewer_team_ids: ["synthetic-team"],
    can_manage: false,
    permissions: ["session:read", "config:read", "prompts:read"],
  });
  Object.assign(config.features, {
    prompt_registry: true,
    prompt_scoped_read: true,
    prompt_management: true,
    prompt_render: true,
  });
  return config;
}
async function open(page) {
  await page.goto("/ui/");
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Prompt registry", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Team templates", exact: true }),
  ).toBeVisible();
}
async function mock(page, handler) {
  const config = configuration(),
    writes = [],
    errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (request.method() !== "GET") {
      writes.push(path);
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic read-only fixture" } },
      });
    }
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    return handler(route, path);
  });
  return { writes, errors, config };
}

for (const failure of [false, true])
  test(`scoped prompt selection ignores late ${failure ? "failure" : "content"}`, async ({
    page,
  }) => {
    let release, entered, done;
    const held = new Promise((resolve) => {
      release = resolve;
    });
    const started = new Promise((resolve) => {
      entered = resolve;
    });
    const finished = new Promise((resolve) => {
      done = resolve;
    });
    const state = await mock(page, async (route, path) => {
      if (path === "/prompts")
        return route.fulfill({
          json: {
            items: [entry("first"), entry("second")],
            has_more: false,
            next_offset: 0,
          },
        });
      if (path === "/prompts/first") {
        entered();
        await held;
        try {
          await route.fulfill(
            failure
              ? {
                  status: 503,
                  json: { error: { message: "OLD_PRIVATE_ERROR" } },
                }
              : {
                  json: {
                    entry: entry("first"),
                    prompt: prompt("first", "OLD_PRIVATE_CONTENT"),
                  },
                },
          );
        } catch {
          /* Aborted request is expected. */
        }
        done();
        return;
      }
      const id = path.split("/")[2];
      return route.fulfill({
        json: path.endsWith("/versions")
          ? { entry: entry(id), items: [revision] }
          : { entry: entry(id), prompt: prompt(id, "CURRENT_SCOPED_CONTENT") },
      });
    });
    try {
      await open(page);
      await page.getByRole("button", { name: "first", exact: true }).click();
      await started;
      await page.getByRole("button", { name: "second", exact: true }).click();
      await expect(
        page.getByRole("region", { name: "Read-only prompt" }),
      ).toContainText("CURRENT_SCOPED_CONTENT");
      release();
      await finished;
      await page.evaluate(
        () =>
          new Promise((resolve) =>
            requestAnimationFrame(() => requestAnimationFrame(resolve)),
          ),
      );
      await expect(
        page.getByRole("region", { name: "Read-only prompt" }),
      ).toContainText("CURRENT_SCOPED_CONTENT");
      await expect(
        page.getByText("OLD_PRIVATE_CONTENT", { exact: false }),
      ).toHaveCount(0);
      await expect(page.getByRole("alert")).toHaveCount(0);
      expect(state.writes).toEqual([]);
      expect(state.errors).toEqual([]);
    } finally {
      release();
    }
  });

for (const malformed of [
  "inventory-owner",
  "detail-owner",
  "detail-id",
  "messages",
  "revision-owner",
])
  test(`scoped prompt rejects malformed200 ${malformed} without content or crash`, async ({
    page,
  }) => {
    const state = await mock(page, async (route, path) => {
      const row = entry("own-template"),
        body = prompt(row.id, "FORBIDDEN_RESPONSE_CONTENT");
      if (path === "/prompts") {
        if (malformed === "inventory-owner") row.team = "outside-membership";
        return route.fulfill({
          json: { items: [row], has_more: false, next_offset: 0 },
        });
      }
      if (path.endsWith("/versions/1"))
        return route.fulfill({
          json: {
            ...revision,
            prompt: { ...body, team: "outside-membership" },
          },
        });
      if (path.endsWith("/versions"))
        return route.fulfill({ json: { entry: row, items: [revision] } });
      if (malformed === "detail-owner")
        row.team = body.team = "outside-membership";
      if (malformed === "detail-id") row.id = body.id = "different-template";
      if (malformed === "messages")
        body.messages = { content: "FORBIDDEN_RESPONSE_CONTENT" };
      if (malformed === "revision-owner")
        body.messages[0].content = "VALID_CURRENT_CONTENT";
      return route.fulfill({ json: { entry: row, prompt: body } });
    });
    await open(page);
    if (malformed !== "inventory-owner")
      await page
        .getByRole("button", { name: "own-template", exact: true })
        .click();
    if (malformed === "revision-owner") {
      await expect(
        page.getByRole("region", { name: "Read-only prompt" }),
      ).toContainText("VALID_CURRENT_CONTENT");
      await page
        .getByRole("button", { name: "Inspect revision 1", exact: true })
        .click();
    }
    await expect(page.getByRole("alert")).toContainText("unavailable");
    await expect(
      page.getByRole("region", { name: "Read-only prompt" }),
    ).toHaveCount(0);
    await expect(
      page.getByText("FORBIDDEN_RESPONSE_CONTENT", { exact: false }),
    ).toHaveCount(0);
    expect(state.writes).toEqual([]);
    expect(state.errors).toEqual([]);
  });

test("prompt login context change cannot resurrect late global content", async ({
  page,
}) => {
  let phase = 0,
    release,
    entered,
    done;
  const held = new Promise((resolve) => {
    release = resolve;
  });
  const started = new Promise((resolve) => {
    entered = resolve;
  });
  const finished = new Promise((resolve) => {
    done = resolve;
  });
  const state = await mock(page, async (route, path) => {
    const id = phase ? "scoped-current" : "global-previous";
    if (path === "/prompts")
      return route.fulfill({
        json: { items: [entry(id)], has_more: false, next_offset: 0 },
      });
    if (path === "/prompts/global-previous") {
      entered();
      await held;
      try {
        await route.fulfill({
          json: {
            entry: entry("global-previous"),
            prompt: prompt(
              "global-previous",
              "PREVIOUS_GLOBAL_PRIVATE_CONTENT",
            ),
          },
        });
      } catch {
        /* Logout must abort this request. */
      }
      done();
      return;
    }
    return route.fulfill({
      json: path.endsWith("/versions")
        ? { entry: entry(id), items: [revision] }
        : { entry: entry(id), prompt: prompt(id, "CURRENT_TEAM_ONLY_CONTENT") },
    });
  });
  Object.assign(state.config, {
    admin_role: "admin",
    admin_user_id: "synthetic-global-admin",
    can_manage: true,
    permissions: [
      "session:read",
      "config:read",
      "prompts:read",
      "prompts:manage",
      "prompts:render",
    ],
  });
  await page.route("**/api/v1/admin/logout", (route) => {
    phase = 1;
    Object.assign(state.config, configuration());
    return route.fulfill({ json: {} });
  });
  await page.route("**/api/v1/admin/login", (route) =>
    route.fulfill({ json: { csrf_token: "synthetic-new-context-csrf" } }),
  );
  try {
    await page.goto("/ui/");
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Prompt registry", exact: true })
      .click();
    await page.locator(".prompt-rows .identity-row > div > button").click();
    await started;
    await page.getByRole("button", { name: "Sign out", exact: true }).click();
    await page
      .getByLabel("Console access token", { exact: true })
      .fill("synthetic-login-only");
    await page
      .getByRole("button", { name: "Open console", exact: false })
      .click();
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Prompt registry", exact: true })
      .click();
    await expect(
      page.getByRole("heading", { name: "Team templates", exact: true }),
    ).toBeVisible();
    await page
      .getByRole("button", { name: "scoped-current", exact: true })
      .click();
    await expect(
      page.getByRole("region", { name: "Read-only prompt" }),
    ).toContainText("CURRENT_TEAM_ONLY_CONTENT");
    release();
    await finished;
    await page.evaluate(
      () =>
        new Promise((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(resolve)),
        ),
    );
    await expect(
      page.getByText("PREVIOUS_GLOBAL_PRIVATE_CONTENT", { exact: false }),
    ).toHaveCount(0);
    await expect(
      page.getByText("global-previous", { exact: false }),
    ).toHaveCount(0);
    await expect(
      page.locator(
        ".scoped-prompts .prompt-editor :is(input, textarea, select)",
      ),
    ).toHaveCount(0);
    expect(state.writes).toEqual([]);
    expect(state.errors).toEqual([]);
  } finally {
    release();
  }
});

for (const flag of [
  "plan_entitlements",
  "organization_plan_entitlements",
  "feature_plan_entitlements",
])
  for (const enabled of [true, false])
    test(`scoped prompt ${flag}=${enabled} discards pending content and refreshes its ceiling`, async ({
      page,
    }) => {
      let changed = false,
        release,
        entered,
        done;
      const held = new Promise((resolve) => {
        release = resolve;
      });
      const started = new Promise((resolve) => {
        entered = resolve;
      });
      const finished = new Promise((resolve) => {
        done = resolve;
      });
      const state = await mock(page, async (route, path) => {
        if (path === "/prompts")
          return route.fulfill({
            json: {
              items: changed ? [] : [entry("ceiling-scoped")],
              has_more: false,
              next_offset: 0,
            },
          });
        if (path === "/prompts/ceiling-scoped") {
          entered();
          await held;
          try {
            await route.fulfill({
              json: {
                entry: entry("ceiling-scoped"),
                prompt: prompt(
                  "ceiling-scoped",
                  "PRIVATE_BEFORE_CEILING_REFRESH",
                ),
              },
            });
          } catch {
            /* The remounted reader aborts this request. */
          }
          done();
          return;
        }
        return route.fulfill({
          json: {
            entry: entry("ceiling-scoped"),
            items: [revision],
          },
        });
      });
      state.config.features[flag] = !enabled;
      // Under feature plans a scoped user without a projection sees no feature
      // (missing evidence denies). Grant the enabled ones, so the flip
      // itself, not a denial, is what discards the pending content.
      if (flag === "feature_plan_entitlements")
        state.config.feature_access = Object.fromEntries(
          Object.keys(state.config.features).map((id) => [id, true]),
        );
      try {
        await open(page);
        await page
          .getByRole("button", { name: "ceiling-scoped", exact: true })
          .click();
        await started;
        changed = true;
        // Simulate the existing parent's successful config refresh while the
        // prompt reader remains mounted; changing a ceiling is not a grant.
        await page.evaluate(
          ({ flag, enabled }) => {
            const node = document.querySelector(".content");
            let fiber =
              node[
                Object.keys(node).find((key) => key.startsWith("__reactFiber$"))
              ];
            while (fiber) {
              let hook = fiber.memoizedState;
              while (hook && typeof hook === "object") {
                const config = hook.memoizedState;
                if (
                  config?.features?.prompt_registry &&
                  config?.permissions &&
                  hook.queue?.dispatch
                ) {
                  hook.queue.dispatch({
                    ...config,
                    features: { ...config.features, [flag]: enabled },
                  });
                  return;
                }
                hook = hook.next;
              }
              fiber = fiber.return;
            }
            throw Error("Synthetic prompt parent config missing");
          },
          { flag, enabled },
        );
        await expect(
          page.getByText("No active templates available to your teams.", {
            exact: true,
          }),
        ).toBeVisible();
        release();
        await finished;
        await page.evaluate(
          () =>
            new Promise((resolve) =>
              requestAnimationFrame(() => requestAnimationFrame(resolve)),
            ),
        );
        await expect(
          page.getByRole("region", { name: "Read-only prompt" }),
        ).toHaveCount(0);
        await expect(page.locator("main")).not.toContainText(
          "PRIVATE_BEFORE_CEILING_REFRESH",
        );
        expect(state.writes).toEqual([]);
        expect(state.errors).toEqual([]);
      } finally {
        release();
      }
    });
