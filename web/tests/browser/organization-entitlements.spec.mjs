import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { openFold, controlHeight, fixtures } from "./fixtures.mjs";

const fingerprint = "a".repeat(64);
const organization = { id: "org_default", name: "Default organization" };
const freshOrganization = { id: "org_fresh", name: "Fresh organization" };
const initial = () => ({
  base_fingerprint: fingerprint,
  rights: [
    "exact_cache",
    "mcp_execution",
    "prompt_scoped_read",
    "skill_registry",
  ],
  plans: [
    {
      id: "ceiling",
      name: "Organization ceiling",
      rights: ["exact_cache"],
      disabled: false,
      source: "yaml",
      version: 0,
    },
  ],
  team_bindings: [],
  organization_bindings: [
    {
      organization_id: organization.id,
      plan_id: "ceiling",
      disabled: false,
      source: "console",
      version: 3,
    },
  ],
});

async function setup(
  page,
  {
    enabled = true,
    conflict = false,
    malformed = false,
    directoryDenied = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_role = "admin";
  config.features.plan_entitlements = true;
  config.features.entitlement_management = true;
  config.features.organizations = true;
  config.features.organization_plan_entitlements = enabled;
  config.permissions.push("entitlements:manage", "organizations:read");
  let catalog = initial();
  if (malformed) catalog.organization_bindings = null;
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    const body = request.postData() ? JSON.parse(request.postData()) : null;
    requests.push({
      path,
      method: request.method(),
      body,
      csrf: request.headers()["x-csrf-token"],
    });
    if (path === "/entitlements/organizations" && request.method() !== "GET") {
      if (conflict)
        return route.fulfill({
          status: 409,
          json: {
            error: {
              message: "Organization assignment changed; reload and review",
            },
          },
        });
      catalog.organization_bindings =
        request.method() === "DELETE"
          ? [
              {
                organization_id: organization.id,
                plan_id: "",
                disabled: true,
                source: "none",
                version: body.version + 1,
              },
            ]
          : [{ ...body.binding, source: "console", version: body.version + 1 }];
      return route.fulfill({ status: 204 });
    }
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Unrelated writes blocked" } },
      });
    if (path === "/organizations" && directoryDenied)
      return route.fulfill({
        status: 403,
        json: { error: { message: "Organization directory denied" } },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-org-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/organizations"
                  ? { data: [organization, freshOrganization] }
                  : path === "/entitlements"
                    ? catalog
                    : { data: [], items: [] },
    });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const navigation = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await navigation.isVisible()) await navigation.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Plans & entitlements", exact: true })
    .click();
  if (await navigation.isVisible()) {
    await expect(navigation).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  return {
    requests,
    advance() {
      catalog = {
        ...catalog,
        base_fingerprint: "b".repeat(64),
        organization_bindings: catalog.organization_bindings.map((value) => ({
          ...value,
          version: value.version + 1,
        })),
      };
    },
  };
}

for (const width of [1440, 390])
  test(`organization ceiling editor saves/reverts reviewed assignments at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await setup(page);
    await page
      .locator("summary")
      .filter({ hasText: "Organization assignments" })
      .click();
    const region = page.getByRole("region", {
      name: "Organization plan assignments",
    });
    await expect(region).toContainText("Default organization");
    await expect(region).toContainText("console · v3");
    await page
      .getByRole("button", { name: "Manage Default organization", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit organization plan org_default" })
      .click();
    const editor = formDialog(page, "Assign organization plan");
    await expect(
      editor.getByLabel("Organization", { exact: true }),
    ).toBeDisabled();
    await expect(
      editor.getByLabel("Organization", { exact: true }),
    ).toHaveValue("org_default");
    await editor
      .getByLabel("Disable organization assignment", { exact: true })
      .check();
    const styles = await editor
      .getByLabel("Organization ceiling plan", { exact: true })
      .evaluate((el) => ({
        background: getComputedStyle(el).backgroundColor,
        height: el.getBoundingClientRect().height,
        radius: parseFloat(getComputedStyle(el).borderRadius),
      }));
    expect(styles.background).not.toBe("rgb(255, 255, 255)");
    expect(styles.height).toBeGreaterThanOrEqual(await controlHeight(page));
    expect(styles.radius).toBeGreaterThanOrEqual(8);
    await editor
      .getByRole("button", {
        name: "Save organization assignment",
        exact: true,
      })
      .click();
    await expect(editor).toHaveCount(0);
    expect(requests.findLast((request) => request.method === "PUT")).toEqual({
      path: "/entitlements/organizations",
      method: "PUT",
      csrf: "synthetic-org-csrf",
      body: {
        base_fingerprint: fingerprint,
        version: 3,
        binding: {
          organization_id: "org_default",
          plan_id: "ceiling",
          disabled: true,
        },
      },
    });
    await expect(region).toContainText("Disabled");
    page.once("dialog", (dialog) => dialog.dismiss());
    await page
      .getByRole("button", { name: "Manage Default organization", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Revert organization plan org_default" })
      .click();
    expect(requests.some((request) => request.method === "DELETE")).toBe(false);
    page.once("dialog", (dialog) => dialog.accept());
    await page
      .getByRole("button", { name: "Manage Default organization", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Revert organization plan org_default" })
      .click();
    await expect(region).toContainText("No additional ceiling");
    expect(
      requests.findLast((request) => request.method === "DELETE").body,
    ).toEqual({
      base_fingerprint: fingerprint,
      version: 4,
      organization_id: "org_default",
    });
    await region
      .getByRole("button", { name: "Assign organization plan", exact: true })
      .click();
    await expect(
      editor.getByLabel("Organization", { exact: true }),
    ).toBeEnabled();
    await expect(
      editor
        .getByLabel("Organization", { exact: true })
        .locator('option[value="org_default"]'),
    ).toHaveCount(0);
    await editor
      .getByLabel("Organization", { exact: true })
      .selectOption("org_fresh");
    await editor
      .getByLabel("Organization ceiling plan", { exact: true })
      .selectOption("ceiling");
    await expect(
      editor.getByLabel("Disable organization assignment", { exact: true }),
    ).not.toBeChecked();
    await expect
      .poll(() => page.evaluate(() => document.documentElement.scrollWidth))
      .toBe(width);
    await page.evaluate(() => {
      for (const table of document.querySelectorAll(".table-scroll"))
        table.scrollLeft = 0;
      window.scrollTo(0, 0);
      document.querySelector(".main > .page-scroll")?.scrollTo(0, 0);
    });
    await page.screenshot({
      path: `test-results/organization-entitlements-${width}.png`,
      fullPage: true,
    });
  });

test("organization draft retains original version/fingerprint after refresh and conflict", async ({
  page,
}) => {
  const { requests, advance } = await setup(page, { conflict: true });
  await page
    .locator("summary")
    .filter({ hasText: "Organization assignments" })
    .click();
  await page
    .getByRole("button", { name: "Manage Default organization", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit organization plan org_default" })
    .click();
  advance();
  await formDialog(page, "Assign organization plan")
    .getByRole("button", { name: "Refresh entitlements", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Organization plan assignments" }),
  ).toContainText("v4");
  await page
    .getByRole("button", { name: "Save organization assignment", exact: true })
    .click();
  await expect(page.getByRole("alert")).toHaveText(
    "Organization assignment changed; reload and review",
  );
  await expect(formDialog(page, "Assign organization plan")).toBeVisible();
  expect(
    requests.findLast((request) => request.method === "PUT").body,
  ).toMatchObject({ version: 3, base_fingerprint: fingerprint });
});

test("organization ceiling flag off hides its inventory and never fetches its directory", async ({
  page,
}) => {
  const { requests } = await setup(page, { enabled: false });
  await expect(
    page.getByRole("region", { name: "Plan catalog" }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Organization plan assignments" }),
  ).toHaveCount(0);
  expect(
    requests.filter((request) => request.path === "/organizations"),
  ).toHaveLength(0);
});

for (const option of ["malformed", "directoryDenied"])
  test(`organization ${option} fails closed without fabricated editing controls`, async ({
    page,
  }) => {
    await setup(page, { [option]: true });
    await expect(page.getByRole("alert")).toHaveText(
      option === "malformed"
        ? "Invalid entitlement catalog"
        : "Organization directory denied",
    );
    await expect(
      page.getByRole("button", {
        name: "Assign organization plan",
        exact: true,
      }),
    ).toHaveCount(0);
    await expect(formDialog(page, "Assign organization plan")).toHaveCount(0);
  });

for (const change of ["flag", "actor"])
  test(`organization drafts are discarded after ${change} context changes`, async ({
    page,
  }) => {
    await setup(page);
    await page
      .locator("summary")
      .filter({ hasText: "Organization assignments" })
      .click();
    await page
      .getByRole("button", { name: "Manage Default organization", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit organization plan org_default" })
      .click();
    const editor = formDialog(page, "Assign organization plan");
    await expect(editor).toBeVisible();
    // Inject the same parent config update received by an existing console
    // refresh, without navigating away and unmounting the page under test.
    await page.evaluate((change) => {
      const node = document.querySelector(".content");
      let fiber =
        node[Object.keys(node).find((key) => key.startsWith("__reactFiber$"))];
      while (fiber) {
        let hook = fiber.memoizedState;
        while (hook && typeof hook === "object") {
          const config = hook.memoizedState;
          if (
            config?.features?.plan_entitlements &&
            config?.permissions &&
            hook.queue?.dispatch
          ) {
            hook.queue.dispatch(
              change === "flag"
                ? {
                    ...config,
                    features: {
                      ...config.features,
                      organization_plan_entitlements: false,
                    },
                  }
                : { ...config, admin_user_id: "synthetic-other-admin" },
            );
            return;
          }
          hook = hook.next;
        }
        fiber = fiber.return;
      }
      throw Error("Synthetic parent configuration missing");
    }, change);
    await expect(editor).toHaveCount(0);
    if (change === "flag")
      await expect(
        page.getByRole("region", { name: "Organization plan assignments" }),
      ).toHaveCount(0);
    else {
      await openFold(
        page.locator(".entitlements-page details"),
        "Organization assignments",
      );
      await expect(
        page.getByRole("region", { name: "Organization plan assignments" }),
      ).toBeVisible();
    }
  });
