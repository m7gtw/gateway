import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const box = (id, team, status, extra = {}) => ({
  id,
  owner: team ? `team:${team}` : "key:key_solo",
  ...(team ? { team_id: team } : {}),
  key_id: "key_production_0123456789abcdef",
  provider_id: "openai",
  name: `analysis-${id}`,
  status,
  source: "api",
  request_id: "req-synthetic",
  created_at: "2026-10-23T15:00:00Z",
  updated_at: "2026-10-23T15:05:00Z",
  deleted: false,
  last_active_at: 1761231900,
  expires_after_minutes: 20,
  memory_limit: "1g",
  ...extra,
});

async function mockContainers(
  page,
  { viewer = false, more = false, teamsOff = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.containers = true;
  config.permissions.push("containers:read");
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  } else {
    config.permissions.push("containers:manage");
  }
  let rows = [
    box("cntr_running", fixtures.teams[0].id, "running"),
    box("cntr_auto", fixtures.teams[1].id, "expired", {
      source: "responses",
      name: "",
      memory_limit: undefined,
      expires_after_minutes: undefined,
    }),
    box("cntr_solo", "", "running"),
  ];
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      search: url.search,
      method: req.method(),
      headers: req.headers(),
    });
    if (path === "/containers") {
      await route.fulfill({ json: { data: rows, has_more: more } });
      return;
    }
    if (path === "/teams" && teamsOff) {
      await route.fulfill({
        status: 404,
        json: {
          error: { code: "feature_disabled", message: "Feature is disabled" },
        },
      });
      return;
    }
    if (path === "/containers/cntr_running" && req.method() === "DELETE") {
      rows = rows.filter((r) => r.id !== "cntr_running");
      await route.fulfill({
        json: {
          id: "cntr_running",
          object: "container.deleted",
          deleted: true,
        },
      });
      return;
    }
    // Gone at the provider already: the provider's 404 comes back, and the
    // gateway retired the row.
    if (path === "/containers/cntr_solo" && req.method() === "DELETE") {
      rows = rows.filter((r) => r.id !== "cntr_solo");
      await route.fulfill({
        status: 404,
        json: {
          error: { message: "Container with id 'cntr_solo' not found." },
        },
      });
      return;
    }
    if (req.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic writes are blocked" } },
      });
      return;
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/keys"
                ? { data: fixtures.keys }
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : path === "/users"
                    ? { data: fixtures.users }
                    : path === "/routing-status"
                      ? {
                          scope: "process",
                          process_instance_id: "synthetic-routing",
                          aliases: [],
                          destinations: [],
                          totals: { in_flight: 0, queued: 0 },
                        }
                      : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return requests;
}

async function navigate(page, label) {
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await open.isVisible()) await open.click();
  await page.getByRole("button", { name: label, exact: true }).click();
}

for (const width of [1440, 390]) {
  test(`containers are listed per team and deletable at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const requests = await mockContainers(page, { more: true });
    await navigate(page, "Containers");
    const list = page.getByRole("region", { name: "Containers" });
    await expect(
      page.getByRole("heading", { name: "Containers" }),
    ).toBeVisible();
    await expect(list.getByText("analysis-cntr_running")).toBeVisible();
    await expect(
      list
        .getByText(
          new RegExp(
            `cntr_running · ${fixtures.teams[0].name} · key .* · openai · created through the API`,
          ),
        )
        .first(),
    ).toBeVisible();
    // A container created by a Responses call has no name: its ID stands in.
    await expect(list.getByText("cntr_auto").first()).toBeVisible();
    await expect(
      list.getByText(/created by a Responses call/).first(),
    ).toBeVisible();
    await expect(
      list.getByText(/cntr_solo · owned by the key \(no team\) · key /),
    ).toBeVisible();
    await expect(
      list.getByText("expires 20 min after last activity").first(),
    ).toBeVisible();
    await expect(
      page.getByText(/Showing the newest 100 containers/),
    ).toBeVisible();
    await list.getByText("Columns", { exact: true }).click();
    const limits = list.getByRole("checkbox", { name: "Limits", exact: true });
    await limits.uncheck();
    await expect(
      list.getByText("expires 20 min after last activity"),
    ).toHaveCount(0);
    await limits.check();
    await list.getByText("Columns", { exact: true }).click();
    await expect(list.getByRole("button", { name: /^Manage / })).toHaveCount(3);
    await list
      .getByRole("button", { name: "Manage analysis-cntr_running" })
      .click();
    await page
      .getByRole("button", { name: "Delete container cntr_running" })
      .click();
    await expect(list.getByText("analysis-cntr_running")).toHaveCount(0);
    const deleted = requests.find((r) => r.path === "/containers/cntr_running");
    expect(deleted.method).toBe("DELETE");
    expect(deleted.headers["x-csrf-token"]).toBe("synthetic-csrf");
    expect(requests.find((r) => r.path === "/containers").search).toBe(
      "?limit=100",
    );
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
    // The delete control is the product's link button, not a bare native one.
    const style = await list
      .getByRole("button", { name: /^Manage / })
      .first()
      .evaluate((el) => {
        const s = getComputedStyle(el);
        return { border: s.borderStyle, background: s.backgroundColor };
      });
    expect(style.border).not.toBe("outset");
    await page.screenshot({
      path: `test-results/containers-${width}.png`,
      fullPage: true,
    });
  });
}

test("deleting a container the provider no longer has reports it and refreshes", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await mockContainers(page);
  await navigate(page, "Containers");
  const list = page.getByRole("region", { name: "Containers" });
  await list.getByRole("button", { name: "Manage analysis-cntr_solo" }).click();
  await page
    .getByRole("button", { name: "Delete container cntr_solo" })
    .click();
  await expect(
    page.getByText("Container with id 'cntr_solo' not found."),
  ).toBeVisible();
  await expect(list.getByText("analysis-cntr_solo")).toHaveCount(0);
  await expect(list.getByText("analysis-cntr_running")).toBeVisible();
});

test("a read-only viewer sees containers without delete", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await mockContainers(page, { viewer: true });
  await navigate(page, "Containers");
  const list = page.getByRole("region", { name: "Containers" });
  await expect(list.getByText("analysis-cntr_running")).toBeVisible();
  await expect(list.getByRole("button", { name: /^Manage / })).toHaveCount(0);
  await expect(page.getByText(/Showing the newest 100 containers/)).toHaveCount(
    0,
  );
});

test("containers stay listed when team names are unavailable", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await mockContainers(page, { teamsOff: true });
  await navigate(page, "Containers");
  const list = page.getByRole("region", { name: "Containers" });
  await expect(
    list.getByText(new RegExp(`cntr_running · ${fixtures.teams[0].id} · key`)),
  ).toBeVisible();
  await expect(page.getByText("Feature is disabled")).toHaveCount(0);
});

test("the menu hides containers without the flag", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    const config = structuredClone(fixtures.config);
    config.features.containers = false;
    config.permissions.push("containers:read");
    await route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : { data: [], items: [] },
    });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await expect(
    page.getByRole("button", { name: "Containers", exact: true }),
  ).toHaveCount(0);
});
