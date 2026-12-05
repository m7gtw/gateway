import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { skillFixture } from "./skill-fixture.mjs";

async function replaceFlag(page, flag, value) {
  await page.evaluate(
    ({ flag, value }) => {
      const node = document.querySelector(".content");
      let fiber =
        node[Object.keys(node).find((key) => key.startsWith("__reactFiber$"))];
      while (fiber) {
        let hook = fiber.memoizedState;
        while (hook && typeof hook === "object") {
          const config = hook.memoizedState;
          if (
            config?.features?.skill_registry &&
            config?.permissions &&
            hook.queue?.dispatch
          ) {
            hook.queue.dispatch({
              ...config,
              features: { ...config.features, [flag]: value },
            });
            return;
          }
          hook = hook.next;
        }
        fiber = fiber.return;
      }
      throw Error("Synthetic skill configuration state missing");
    },
    { flag, value },
  );
}

for (const [width, operation, flag, enabled] of [
  [1440, "revision", "plan_entitlements", false],
  [390, "bundle", "skill_entitlements", true],
  [1440, "revision", "organization_plan_entitlements", true],
  [390, "bundle", "organization_plan_entitlements", false],
  [1440, "revision", "feature_plan_entitlements", true],
  [390, "bundle", "feature_plan_entitlements", false],
]) {
  test(`independent skill ceiling ${flag}=${enabled} discards held ${operation} at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const config = structuredClone(fixtures.config),
      value = skillFixture({ scoped: true });
    config.admin_role = "user";
    config.viewer_team_ids = ["team_reader"];
    config.permissions = [
      "session:read",
      "config:read",
      "skills:read",
      "analytics:read",
    ];
    config.features.skill_registry = true;
    config.features.skill_entitlements = false;
    config.features.plan_entitlements = true;
    config.features[flag] = !enabled;
    // Under feature plans a scoped user without a projection sees no feature
    // (missing evidence denies). Grant the enabled ones, so the flip
    // itself, not a denial, is what discards the held response.
    if (flag === "feature_plan_entitlements")
      config.feature_access = Object.fromEntries(
        Object.keys(config.features).map((id) => [id, true]),
      );
    const downloads = [],
      paths = [],
      writes = [];
    let changed = false,
      entered,
      release,
      finished;
    const pending = new Promise((resolve) => {
      entered = resolve;
    });
    const held = new Promise((resolve) => {
      release = resolve;
    });
    const completed = new Promise((resolve) => {
      finished = resolve;
    });
    page.on("download", (download) => downloads.push(download));
    await page.route("**/api/v1/admin/**", async (route) => {
      const path = new URL(route.request().url()).pathname.replace(
        "/api/v1/admin",
        "",
      );
      paths.push(path);
      if (route.request().method() !== "GET") {
        writes.push(path);
        return route.fulfill({ status: 405, json: {} });
      }
      if (
        path ===
        `/skills/review-request/${operation === "bundle" ? "bundle" : "versions/1"}`
      ) {
        entered();
        await held;
        const old = structuredClone(
          operation === "bundle" ? value.detail : value.version,
        );
        old.skill.files[0].content = "PRIVATE_LATE_SKILL_CONTENT";
        try {
          await route.fulfill({ json: old });
        } catch {}
        finished();
        return;
      }
      const json =
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "synthetic-review" }
            : path === "/analytics"
              ? fixtures.report
              : path === "/skills"
                ? changed
                  ? { ...value.page, items: [], total: 0 }
                  : value.page
                : path === "/skills/review-request"
                  ? value.detail
                  : path === "/skills/review-request/versions"
                    ? value.history
                    : { items: [], data: [] };
      return route.fulfill({ json });
    });
    await page.goto("/ui/");
    await page.locator(".app-shell .topbar").waitFor({ state: "attached" });
    if (width < 800)
      await page
        .getByRole("button", { name: "Open navigation", exact: true })
        .click();
    await page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Skill registry", exact: true })
      .click();
    if (width < 800)
      await expect
        .poll(() =>
          page
            .locator(".sidebar")
            .evaluate((el) => el.getBoundingClientRect().right),
        )
        .toBeLessThanOrEqual(1);
    await page
      .getByRole("button")
      .filter({ hasText: value.skill.name })
      .click();
    await expect(
      page.getByRole("heading", { name: "Text bundle preview", exact: true }),
    ).toBeVisible();
    await page
      .getByRole("button", {
        name:
          operation === "bundle"
            ? "Download JSON bundle"
            : "Inspect revision 1",
        exact: true,
      })
      .click();
    await pending;
    changed = true;
    await replaceFlag(page, flag, enabled);
    await expect(
      page.getByText("No authorized skills match these filters.", {
        exact: true,
      }),
    ).toBeVisible();
    release();
    await completed;
    await expect(
      page.getByRole("heading", { name: "Text bundle preview", exact: true }),
    ).toHaveCount(0);
    await expect(page.locator("main")).not.toContainText(
      "PRIVATE_LATE_SKILL_CONTENT",
    );
    expect(downloads).toEqual([]);
    expect(writes).toEqual([]);
    expect(paths.filter((path) => path.startsWith("/entitlements"))).toEqual(
      [],
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
  });
}
