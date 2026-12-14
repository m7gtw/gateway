import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { skillFixture } from "./skill-fixture.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
async function setup(page, { role = "admin", enabled = true, handler } = {}) {
  const config = structuredClone(fixtures.config),
    scoped = ["user", "team_viewer", "team_admin"].includes(role),
    value = skillFixture({ scoped });
  config.admin_role = role;
  config.can_manage = role === "admin";
  config.can_manage_keys = role === "admin" || role === "team_admin";
  config.viewer_team_ids = scoped ? ["team_reader"] : [];
  config.features.skill_registry = enabled;
  config.features.skill_management = true;
  config.permissions = [
    ...config.permissions.filter((p) => !p.startsWith("skills:")),
    "skills:read",
    ...(role === "admin" ? ["skills:manage"] : []),
  ];
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url()),
      path = url.pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      method: route.request().method(),
      query: url.searchParams,
      body: route.request().postDataJSON(),
    });
    if (handler && (await handler(route, path, value, requests))) return;
    if (route.request().method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic fixture forbids writes" } },
      });
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/skills"
              ? {
                  ...value.page,
                  offset: Number(url.searchParams.get("offset") || 0),
                }
              : path === "/skills/review-request/versions"
                ? value.history
                : path === "/skills/review-request/versions/1"
                  ? value.version
                  : path === "/skills/review-request" ||
                      path === "/skills/review-request/bundle"
                    ? value.detail
                    : { data: [], items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  return { value, requests };
}
async function navigate(page) {
  if (page.viewportSize().width < 800)
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Skill registry", exact: true })
    .click();
  if (page.viewportSize().width < 800)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
}
async function select(page) {
  await page
    .getByRole("button")
    .filter({ hasText: "Request review and release readiness" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Text bundle preview", exact: true }),
  ).toBeVisible();
}
for (const width of [1440, 390])
  test(`skill registry text preview and creation form fit the theme at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page);
    await navigate(page);
    await select(page);
    await expect(page.locator(".skill-preview img")).toHaveCount(0);
    await expect(
      page
        .getByRole("code")
        .filter({ hasText: '<img src="https://synthetic.invalid/image"' }),
    ).toBeVisible();
    await expect(
      page.getByRole("button", {
        name: "Publish current skill revision",
        exact: true,
      }),
    ).toBeVisible();
    await scrollPageTop(page);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
    await page.screenshot({
      path: test.info().outputPath(`skills-${width}.png`),
      fullPage: true,
    });
    await page.getByRole("button", { name: "New skill", exact: true }).click();
    await expect(
      page.getByRole("textbox", { name: "Skill owner team ID", exact: true }),
    ).toBeVisible();
    expect(
      await page
        .getByRole("textbox", { name: "Skill name", exact: true })
        .evaluate((el) => getComputedStyle(el).backgroundColor),
    ).not.toBe("rgb(255, 255, 255)");
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
    await scrollPageTop(page);
    await page.screenshot({
      path: test.info().outputPath(`skill-form-${width}.png`),
      fullPage: true,
    });
  });
test("scoped skill reader sees only published content with no management or YAML base controls", async ({
  page,
}) => {
  const { requests } = await setup(page, { role: "user" });
  await navigate(page);
  await select(page);
  await expect(
    page.getByRole("heading", {
      name: "Published skills shared with your teams",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "New skill", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Edit skill draft", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByText("Review declarative YAML base", { exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Inspect revision 1", exact: true }),
  ).toBeVisible();
  expect(requests.filter((r) => r.method !== "GET")).toEqual([]);
});
test("skill draft edit keeps captured version/current-base fingerprint and rejects a 409 without publishing", async ({
  page,
}) => {
  const writes = [];
  await setup(page, {
    handler: async (route, path, value, requests) => {
      if (route.request().method() !== "PUT") return false;
      writes.push(route.request().postDataJSON());
      await route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic concurrent skill update" } },
      });
      return true;
    },
  });
  await navigate(page);
  await select(page);
  await page
    .getByRole("button", { name: "Edit skill draft", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Skill name", exact: true })
    .fill("Reviewed draft");
  await page
    .getByRole("button", { name: "Save draft revision", exact: true })
    .click();
  await expect(
    page
      .getByRole("alert")
      .filter({ hasText: "Synthetic concurrent skill update" })
      .first(),
  ).toBeVisible();
  expect(writes[0].version).toBe(4);
  expect(writes[0].base_fingerprint).toBe("b".repeat(64));
  expect(writes[0].skill.published).toBe(false);
  await expect(
    page.getByRole("textbox", { name: "Skill name", exact: true }),
  ).toHaveValue("Reviewed draft");
});
test("unsafe file edit is rejected before any mutation request", async ({
  page,
}) => {
  const { requests } = await setup(page);
  await navigate(page);
  await page.getByRole("button", { name: "New skill", exact: true }).click();
  await page
    .getByRole("textbox", { name: "Skill ID", exact: true })
    .fill("new-skill");
  await page
    .getByRole("textbox", { name: "Skill owner team ID", exact: true })
    .fill("team_owner");
  await page
    .getByRole("textbox", { name: "Skill name", exact: true })
    .fill("Synthetic skill");
  await page
    .getByRole("textbox", { name: "Skill file 1 path", exact: true })
    .fill("../SKILL.md");
  await page
    .getByRole("button", { name: "Save draft revision", exact: true })
    .click();
  await expect(page.getByRole("alert")).toBeVisible();
  expect(requests.filter((r) => r.method !== "GET")).toEqual([]);
});
test("scope-mismatched skill definition clears content instead of displaying ungranted text", async ({
  page,
}) => {
  await setup(page, {
    role: "user",
    handler: async (route, path, value) => {
      if (path !== "/skills/review-request") return false;
      await route.fulfill({
        json: {
          ...value.detail,
          skill: { ...value.skill, allowed_teams: ["team_foreign"] },
        },
      });
      return true;
    },
  });
  await navigate(page);
  await page
    .getByRole("button")
    .filter({ hasText: "Request review and release readiness" })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "Skill content or history is unavailable",
  );
  await expect(
    page.getByRole("heading", { name: "Text bundle preview", exact: true }),
  ).toHaveCount(0);
});
test("skill registry flag off removes the menu and performs no registry calls", async ({
  page,
}) => {
  const { requests } = await setup(page, { enabled: false });
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Skill registry", exact: true }),
  ).toHaveCount(0);
  expect(requests.filter((r) => r.path.startsWith("/skills"))).toEqual([]);
});

test("explicit skill lifecycle saves a draft, publishes and disables with current optimistic guards", async ({
  page,
}) => {
  const writes = [];
  const { value } = await setup(page, {
    handler: async (route, path, value) => {
      if (route.request().method() === "GET") return false;
      const body = route.request().postDataJSON();
      writes.push({ method: route.request().method(), body });
      if (route.request().method() === "PUT") {
        value.skill = body.skill;
        value.detail.skill = body.skill;
        value.entry.current_revision++;
        value.history.items.unshift({
          ...value.version,
          skill: undefined,
          revision: value.entry.current_revision,
        });
      }
      if (route.request().method() === "POST")
        value.entry.published_revision = body.revision;
      if (route.request().method() === "DELETE") value.entry.disabled = true;
      value.entry.version++;
      await route.fulfill({ json: {} });
      return true;
    },
  });
  await navigate(page);
  await select(page);
  await page
    .getByRole("button", { name: "Edit skill draft", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Skill name", exact: true })
    .fill("Reviewed lifecycle skill");
  await page
    .getByRole("button", { name: "Save draft revision", exact: true })
    .click();
  await expect(page.locator(".skill-lifecycle")).toContainText("Resource v5");
  expect(writes[0].body.skill.published).toBe(false);
  expect(writes[0].body.version).toBe(4);
  page.once("dialog", (dialog) => dialog.accept());
  await page
    .getByRole("button", {
      name: "Publish current skill revision",
      exact: true,
    })
    .click();
  await expect(page.locator(".skill-lifecycle")).toContainText("Resource v6");
  expect(writes[1].body).toEqual({
    version: 5,
    base_fingerprint: "b".repeat(64),
    revision: 3,
  });
  const download = page.waitForEvent("download");
  await page
    .getByRole("button", { name: "Download JSON bundle", exact: true })
    .click();
  await download;
  page.once("dialog", (dialog) => dialog.accept());
  await page
    .getByRole("button", { name: "Disable skill", exact: true })
    .click();
  await expect(page.locator(".skill-lifecycle")).toContainText("Resource v7");
  expect(writes[2].body).toEqual({
    version: 6,
    base_fingerprint: "b".repeat(64),
    mode: "disable",
  });
  await expect(
    page.getByRole("button", { name: "Download JSON bundle", exact: true }),
  ).toBeDisabled();
});
