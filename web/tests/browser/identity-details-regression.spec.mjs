import { openManage } from "./row-menu.mjs";
import { expect, test } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { reviewDetail } from "../identityDetailsRegression.fixture.mjs";

async function setup(page, detailHandler) {
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = true;
  config.features.identity_details = true;
  config.keys = [
    {
      id: "bootstrap_review",
      principal: "PRIVATE_OLD_BOOTSTRAP_LABEL",
      team: "team_review",
      kind: "service_account",
      allowed_models: ["chat-default"],
      scopes: ["route:chat"],
    },
  ];
  const forbiddenWrites = [];
  let detailCalls = 0;
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (request.method() !== "GET") {
      forbiddenWrites.push(path);
      return route.fulfill({ status: 405, json: {} });
    }
    if (path === "/keys/key_review/detail") {
      return detailHandler(route, ++detailCalls, url);
    }
    if (path.endsWith("/page")) {
      const items = path === "/keys/page" ? [reviewDetail().key] : [];
      return route.fulfill({
        json: {
          items,
          total: items.length,
          limit: Number(url.searchParams.get("limit") || 25),
          offset: Number(url.searchParams.get("offset") || 0),
          truncated: false,
        },
      });
    }
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-review-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : { data: [], items: [] },
    });
  });
  await page.goto("/ui/");
  if (page.viewportSize().width < 800) {
    await page.getByRole("button", { name: "Open navigation" }).click();
  }
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  if (page.viewportSize().width < 800) {
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
  }
  await openManage(page, "Regression key");
  await page
    .getByRole("group", { name: "Manage Regression key", exact: true })
    .getByRole("button", { name: "Open", exact: true })
    .click();
  await page.getByRole("button", { name: "Reports", exact: true }).click();
  return { calls: () => detailCalls, forbiddenWrites };
}

test("independent detail denial clears snapshot and cannot resurrect bootstrap on back", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const state = await setup(page, (route, call) =>
    call === 1
      ? route.fulfill({ json: reviewDetail() })
      : route.fulfill({
          status: 403,
          json: { error: { message: "Synthetic access revoked" } },
        }),
  );
  await expect(page.locator(".entity-detail h1")).toHaveText("Regression key");
  await page.getByRole("button", { name: "Refresh detail" }).click();
  await expect(page.locator(".entity-detail [role=alert]")).toContainText(
    "Synthetic access revoked",
  );
  await expect(page.locator(".entity-detail")).not.toContainText(
    "synthetic label",
  );
  await page.getByRole("button", { name: "Back to Virtual keys" }).click();
  await expect(page.getByText("PRIVATE_OLD_BOOTSTRAP_LABEL")).toHaveCount(0);
  await expect(
    page.getByText(/requires a fresh authorized configuration/),
  ).toBeVisible();
  expect(state.forbiddenWrites).toEqual([]);
  await page.screenshot({
    path: test.info().outputPath("denied-desktop.png"),
    fullPage: true,
  });
});

test("independent detail range discards an older completed response", async ({
  page,
}) => {
  let late;
  const state = await setup(page, async (route, call, url) => {
    if (call === 2) {
      late = route;
      return;
    }
    const data = reviewDetail();
    data.key.alias = call === 3 ? "Latest authorized snapshot" : data.key.alias;
    data.from = url.searchParams.get("from");
    data.to = url.searchParams.get("to");
    return route.fulfill({ json: data });
  });
  await expect(page.locator(".entity-detail h1")).toHaveText("Regression key");
  const range = page.getByRole("combobox", { name: "Entity activity window" });
  await range.selectOption("168");
  await expect.poll(() => state.calls()).toBe(2);
  await range.selectOption("1");
  await expect(page.locator(".entity-detail h1")).toHaveText(
    "Latest authorized snapshot",
  );
  const obsolete = reviewDetail();
  obsolete.key.alias = "OBSOLETE_PRIVATE_DETAIL";
  await late.fulfill({ json: obsolete }).catch(() => {});
  await expect(page.locator(".entity-detail h1")).toHaveText(
    "Latest authorized snapshot",
  );
  expect(state.forbiddenWrites).toEqual([]);
});

test("independent malformed contextual team is contained with themed mobile controls", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const state = await setup(page, (route) => {
    const data = reviewDetail();
    data.team.id = "foreign_team";
    data.team.name = "FOREIGN_PRIVATE_TEAM";
    return route.fulfill({ json: data });
  });
  await expect(page.locator(".entity-detail [role=alert]")).toContainText(
    "Invalid entity detail response",
  );
  await expect(page.locator(".entity-detail")).not.toContainText(
    "FOREIGN_PRIVATE_TEAM",
  );
  const controls = page.getByRole("combobox", {
    name: "Entity activity window",
  });
  const style = await controls.evaluate((el) => ({
    radius: getComputedStyle(el).borderRadius,
    background: getComputedStyle(el).backgroundColor,
  }));
  expect(style.radius).not.toBe("0px");
  expect(style.background).not.toBe("rgba(0, 0, 0, 0)");
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth > innerWidth + 1,
    ),
  ).toBe(false);
  expect(errors).toEqual([]);
  expect(state.forbiddenWrites).toEqual([]);
  await page.screenshot({
    path: test.info().outputPath("malformed-mobile.png"),
    fullPage: true,
  });
});
