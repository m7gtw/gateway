import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const token = "gw_invite_" + "a".repeat(64);
const team = fixtures.teams[0];

test("invitation link is accepted from the fragment and then signs in", async ({
  page,
}) => {
  const calls = [];
  let loggedIn = false;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ method: req.method(), path, body: req.postDataJSON?.() });
    if (path === "/session")
      return loggedIn
        ? route.fulfill({ json: { csrf_token: "c" } })
        : route.fulfill({ status: 401, json: { error: { message: "no" } } });
    if (path === "/auth/providers")
      return route.fulfill({ json: { providers: [] } });
    if (path === "/invitations/accept")
      return route.fulfill({
        status: 201,
        json: {
          user: { id: "usr_x", name: "Invited Alice", role: "team_viewer" },
          secret: "gw_console_" + "b".repeat(64),
        },
      });
    if (path === "/login") {
      loggedIn = true;
      return route.fulfill({ json: { csrf_token: "c" } });
    }
    if (path === "/config") return route.fulfill({ json: fixtures.config });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/#invite=" + token);
  // The fragment is removed before anything else happens.
  await expect.poll(() => page.evaluate(() => window.location.hash)).toBe("");
  await expect(page.locator("#admin-token")).toHaveCount(0);
  await page.getByRole("button", { name: "Accept invitation" }).click();
  await expect(page.getByLabel("Your access token")).toContainText(
    "gw_console_",
  );
  expect(calls.find((c) => c.path === "/invitations/accept").body).toEqual({
    token,
  });
  await page.getByRole("button", { name: "Open console" }).click();
  await expect
    .poll(() => calls.find((c) => c.path === "/login")?.body)
    .toEqual({ token: "gw_console_" + "b".repeat(64) });
  for (const c of calls) expect(c.path).not.toContain(token);
});

test("a malformed fragment falls back to normal token login", async ({
  page,
}) => {
  await page.route("**/api/v1/admin/**", (route) =>
    route.fulfill({ status: 401, json: { error: { message: "no" } } }),
  );
  await page.goto("/ui/#invite=not-a-token");
  await expect(page.locator("#admin-token")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Accept invitation" }),
  ).toHaveCount(0);
});

async function mockAdmin(page) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.user_invitations = true;
  config.features.user_bulk_management = true;
  config.features.identity_inventory = false;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = req.postDataJSON?.();
      writes.push({ method: req.method(), path, body });
      if (path === "/invitations")
        return route.fulfill({
          status: 201,
          json: {
            invitation: { id: "inv_1" },
            token,
            accept_path: "/ui/#invite=" + token,
          },
        });
      if (path === "/users/bulk")
        return route.fulfill({
          json: {
            rows: body.rows.map((r, i) => ({
              row: i + 1,
              name: r.name,
              status: body.dry_run ? "valid" : "created",
              accept_path: body.dry_run ? undefined : "/ui/#invite=" + token,
            })),
          },
        });
      return route.fulfill({ status: 204, body: "" });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/users") data = { data: fixtures.users };
    else if (path === "/invitations")
      data = {
        data: [
          {
            id: "inv_" + "c".repeat(24),
            name: "Pending Bob",
            role: "viewer",
            team_ids: [],
            status: "pending",
            expires_at: fixtures.event.at,
          },
        ],
      };
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/price-book")
      data = { version: 1, source: "yaml", prices: config.price_book };
    else if (path === "/pricing") data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Console users", exact: true })
    .click();
  if (await toggle.isVisible()) {
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  return { writes };
}

test("admin invites, revokes and imports in bulk only after a valid preview", async ({
  page,
}) => {
  const { writes } = await mockAdmin(page);
  await page.locator("summary").filter({ hasText: "Invitations" }).click();
  const panel = page.getByRole("region", { name: "Invitations", exact: true });
  await panel.getByRole("button", { name: "New invitation" }).click();
  const form = formDialog(page, "New invitation");
  await form.getByLabel("Name").fill("Alice Example");
  await form.getByLabel("Role").selectOption("team_viewer");
  await form
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(team.id);
  await form.getByRole("button", { name: "Create invitation" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toEqual({
    name: "Alice Example",
    role: "team_viewer",
    team_ids: [team.id],
    expires_in_hours: 72,
  });
  await expect(panel.getByRole("alert")).toContainText("#invite=" + token);
  await panel.getByRole("button", { name: "Revoke" }).click();
  await expect.poll(() => writes.at(-1).method).toBe("DELETE");
  const apply = panel.getByRole("button", { name: "Apply import" });
  await panel
    .getByLabel("Bulk import rows")
    .fill(`name,role,teams\nCarol,team_viewer,${team.id}\nDan,viewer`);
  await expect(apply).toBeDisabled();
  await panel.getByRole("button", { name: "Preview" }).click();
  await expect(apply).toBeEnabled();
  await apply.click();
  await expect
    .poll(() => writes.filter((w) => w.path === "/users/bulk").length)
    .toBe(2);
  const [previewCall, applyCall] = writes.filter(
    (w) => w.path === "/users/bulk",
  );
  expect(previewCall.body.dry_run).toBe(true);
  expect("idempotency_key" in previewCall.body).toBe(false);
  expect(applyCall.body.dry_run).toBe(false);
  expect(applyCall.body.idempotency_key).toMatch(/^import-[a-f0-9]{24}$/);
  expect(applyCall.body.rows).toEqual([
    { name: "Carol", role: "team_viewer", team_ids: [team.id] },
    { name: "Dan", role: "viewer", team_ids: [] },
  ]);
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`invitations panel fits at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height });
    await mockAdmin(page);
    await page.locator("summary").filter({ hasText: "Invitations" }).click();
    const panel = page.getByRole("region", {
      name: "Invitations",
      exact: true,
    });
    await expect(panel).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
    // Row cells never overlap, and the bulk textarea is themed and full width.
    const layout = await panel.evaluate((root) => {
      const cells = [...root.querySelectorAll(".identity-row > *")].map((el) =>
        el.getBoundingClientRect(),
      );
      let overlap = false;
      for (let i = 0; i < cells.length; i++)
        for (let j = i + 1; j < cells.length; j++) {
          const a = cells[i],
            b = cells[j];
          if (
            Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
            Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1
          )
            overlap = true;
        }
      const area = root.querySelector(".bulk-import textarea");
      return {
        overlap,
        bg: getComputedStyle(area).backgroundColor,
        ratio:
          area.getBoundingClientRect().width /
          root.querySelector(".bulk-import").getBoundingClientRect().width,
      };
    });
    expect(layout.overlap).toBe(false);
    expect(layout.bg).toBe("rgb(12, 24, 35)");
    expect(layout.ratio).toBeGreaterThan(0.95);
    await panel.screenshot({
      path: `test-results/screenshots/invitations-${width}.png`,
    });
  });
}
