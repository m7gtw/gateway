import { test, expect } from "./audited.mjs";
import { keySetting, openKeySettings } from "./row-menu.mjs";
import { fixtures } from "./fixtures.mjs";

const key = fixtures.keys[0];
const credential = {
  id: "cr_0123456789abcdef0123456789abcdef",
  version: 0,
  created_at: "2026-10-23T15:00:00Z",
  expires_at: "2027-01-23T15:00:00Z",
  status: "active",
};

async function openCredentials(
  page,
  { viewer = false, pending = false, failure = false, enabled = true } = {},
) {
  const requests = [];
  const config = structuredClone(fixtures.config);
  config.features.key_rotation = enabled;
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.can_manage_keys = false;
    config.permissions = config.permissions.filter(
      (permission) => !permission.endsWith(":manage"),
    );
  }
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      method: request.method(),
      body: request.postData(),
      csrf: request.headers()["x-csrf-token"],
    });
    if (request.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Fixtures reject writes" } },
      });
      return;
    }
    let data;
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/keys") data = { data: fixtures.keys };
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === `/keys/${key.id}/credentials`) {
      if (failure) {
        await route.fulfill({
          status: 503,
          json: { error: { message: "Credential history unavailable" } },
        });
        return;
      }
      data = {
        key_id: key.id,
        version: pending ? 1 : 0,
        items: pending
          ? [
              {
                ...credential,
                id: "cr_new_0123456789abcdef",
                version: 1,
                replaces_id: credential.id,
              },
              {
                ...credential,
                retire_at: "2026-10-23T16:00:00Z",
                status: "retiring",
              },
            ]
          : [credential],
        has_more: false,
      };
    } else {
      await route.fulfill({
        status: 404,
        json: { error: { message: "Unexpected fixture route" } },
      });
      return;
    }
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
  if (
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .isVisible()
  ) {
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  }
  await page
    .locator("nav")
    .getByRole("button", { name: "Virtual keys", exact: true })
    .click();
  if (enabled) {
    await keySetting(await openKeySettings(page, key.alias), "Credentials")
      .getByRole("button", { name: "Edit", exact: true })
      .click();
  }
  return requests;
}

for (const width of [1440, 390]) {
  test(`credential rotation form and metadata stay contained at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const requests = await openCredentials(page);
    const panel = page.getByRole("region", { name: "Credential rotation" });
    await expect(
      panel.getByRole("heading", { name: /Credentials/ }),
    ).toBeVisible();
    await expect(panel.getByText(credential.id, { exact: true })).toBeVisible();
    await expect(
      panel.getByLabel("Overlap with previous credential"),
    ).toHaveValue("900");
    await panel
      .getByLabel("Overlap with previous credential")
      .selectOption("0");
    await panel
      .getByRole("button", { name: "Rotate credential", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toHaveText("Fixtures reject writes");
    const mutation = requests.find((request) =>
      request.path.endsWith("/rotate"),
    );
    expect(mutation.csrf).toBe("synthetic-csrf");
    const payload = JSON.parse(mutation.body);
    expect(payload.version).toBe(0);
    expect(payload.overlap_seconds).toBe(0);
    expect(payload.expires_at).toBe(null);
    expect(Object.keys(payload).sort()).toEqual([
      "expires_at",
      "overlap_seconds",
      "version",
    ]);
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth <=
          document.documentElement.clientWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `test-results/credential-rotation-${width}.png`,
      fullPage: true,
    });
  });
}

test("read-only viewer sees credential history without rotation controls", async ({
  page,
}) => {
  await openCredentials(page, { viewer: true });
  const panel = page.getByRole("region", { name: "Credential rotation" });
  await expect(panel.getByText(credential.id, { exact: true })).toBeVisible();
  await expect(
    panel.getByRole("button", { name: "Rotate credential", exact: true }),
  ).toHaveCount(0);
  await expect(
    panel.getByLabel("Overlap with previous credential"),
  ).toHaveCount(0);
});

test("active previous credential prevents another rotation and history errors stay explicit", async ({
  page,
}) => {
  await openCredentials(page, { pending: true });
  const panel = page.getByRole("region", { name: "Credential rotation" });
  await expect(
    panel.getByRole("button", { name: "Rotate credential", exact: true }),
  ).toBeDisabled();
  await expect(
    panel.getByRole("button", { name: "Retire now", exact: true }),
  ).toBeVisible();
  await page.unrouteAll({ behavior: "wait" });
  await openCredentials(page, { failure: true });
  await expect(panel.getByRole("alert")).toHaveText(
    "Credential history unavailable",
  );
  await expect(
    panel.getByRole("button", { name: "Rotate credential", exact: true }),
  ).toHaveCount(0);
});

test("disabled rotation does not expose its history action", async ({
  page,
}) => {
  await openCredentials(page, { enabled: false });
  const settings = await openKeySettings(page, key.alias);
  await expect(keySetting(settings, "Credentials")).toHaveCount(0);
});
