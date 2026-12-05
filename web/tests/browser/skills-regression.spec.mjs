import { expect, test } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { skillFixture } from "./skill-fixture.mjs";

test("independent denied skill filter clears files and invalidates an in-flight bundle download", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config),
    value = skillFixture({ scoped: true });
  config.admin_role = "user";
  config.can_manage = false;
  config.viewer_team_ids = ["team_reader"];
  config.features.skill_registry = true;
  config.features.skill_management = true;
  config.permissions = [
    ...config.permissions.filter((p) => !p.startsWith("skills:")),
    "skills:read",
  ];
  let exports = 0,
    revoked = false,
    releaseExport,
    exportFinished;
  const wait = new Promise((resolve) => {
    releaseExport = resolve;
  });
  const completed = new Promise((resolve) => {
    exportFinished = resolve;
  });
  const downloads = [],
    writes = [];
  page.on("download", (v) => downloads.push(v));
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (route.request().method() !== "GET") {
      writes.push(path);
      return route.fulfill({ status: 405, json: {} });
    }
    if (path === "/skills/review-request/bundle") {
      if (++exports === 2) {
        await wait;
        try {
          await route.fulfill({ json: value.detail });
        } catch {}
        exportFinished();
        return;
      }
      return route.fulfill({ json: value.detail });
    }
    if (revoked && path.startsWith("/skills"))
      return route.fulfill({
        status: 403,
        json: { error: { message: "Independent membership revoked" } },
      });
    return route.fulfill({
      json:
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "synthetic-review" }
            : path === "/analytics"
              ? fixtures.report
              : path === "/skills"
                ? value.page
                : path === "/skills/review-request"
                  ? value.detail
                  : path === "/skills/review-request/versions"
                    ? value.history
                    : { items: [], data: [] },
    });
  });
  await page.goto("/ui/");
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Skill registry", exact: true })
    .click();
  await page.getByRole("button").filter({ hasText: value.skill.name }).click();
  await expect(
    page.getByRole("heading", { name: "Text bundle preview", exact: true }),
  ).toBeVisible();
  const bundle = page.getByRole("button", {
    name: "Download JSON bundle",
    exact: true,
  });
  const positive = page.waitForEvent("download");
  await bundle.click();
  await positive;
  expect(downloads).toHaveLength(1);
  await bundle.click();
  await expect.poll(() => exports).toBe(2);
  revoked = true;
  await page
    .getByRole("button", { name: "Apply skill filters", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "Independent membership revoked",
  );
  releaseExport();
  await completed;
  await expect(
    page.getByRole("heading", { name: "Text bundle preview", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("code").filter({ hasText: "Review authorization" }),
  ).toHaveCount(0);
  expect(downloads).toHaveLength(1);
  expect(writes).toEqual([]);
});
