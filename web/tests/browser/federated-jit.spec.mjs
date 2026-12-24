import { openManage } from "./row-menu.mjs";
import { test, expect } from "./audited.mjs";
import { chooseRowAction, fixtures } from "./fixtures.mjs";

// A user a first federated login created waits for an
// administrator, who approves or rejects it from Console users.
test("console users approves and rejects pending JIT users", async ({
  page,
}) => {
  const pending = (id, name) => ({
    ...fixtures.users[0],
    id: "usr_" + id.repeat(32),
    name,
    role: "user",
    team_ids: [],
    disabled_at: "2026-11-07T12:00:00Z",
    provisioning: "jit",
    approval: "pending",
    federation: "oidc",
  });
  let users = [
    pending("a", "ana@example.com"),
    pending("b", "bob@example.com"),
    {
      ...fixtures.users[0],
      id: "usr_" + "c".repeat(32),
      name: "Local operator",
    },
  ];
  const decisions = [];
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = false;
  config.features.federated_jit = true;
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    const decision = path.match(
      /^\/users\/(usr_[a-f0-9]{32})\/(approve|reject)$/,
    );
    if (decision && request.method() === "POST") {
      decisions.push([
        decision[1],
        decision[2],
        request.headers()["x-csrf-token"],
      ]);
      users = users.map((u) =>
        u.id === decision[1]
          ? {
              ...u,
              approval: decision[2] === "approve" ? "approved" : "rejected",
              disabled_at:
                decision[2] === "approve" ? undefined : u.disabled_at,
            }
          : u,
      );
      return route.fulfill({ status: 204, body: "" });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/users") data = { data: users };
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/analytics") data = fixtures.report;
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
  const ana = page.locator(".identity-row", { hasText: "ana@example.com" });
  await expect(ana).toContainText("Pending approval");
  await expect(ana).toContainText("Created on first OIDC login");
  await expect(
    page.locator(".identity-row", { hasText: "Local operator" }),
  ).not.toContainText("Pending");
  await chooseRowAction(page, ana, "Approve");
  await expect(
    page.getByText("Add a team to give them console access."),
  ).toBeVisible();
  await expect(ana).toContainText("Active");
  const anaMenu = await openManage(page, "ana@example.com");
  await expect(
    anaMenu.getByRole("button", { name: "Approve", exact: true }),
  ).toHaveCount(0);

  // Bob's action opens even when Ana's menu was the last one used.
  const bob = page.locator(".identity-row", { hasText: "bob@example.com" });
  page.once("dialog", (dialog) => dialog.dismiss());
  await chooseRowAction(page, bob, "Reject");
  await expect(bob).toContainText("Pending approval");
  page.once("dialog", (dialog) => dialog.accept());
  await chooseRowAction(page, bob, "Reject");
  await expect(bob).toContainText("Rejected");
  await expect(
    bob.getByRole("button", { name: "Manage bob@example.com", exact: true }),
  ).toHaveCount(0);
  expect(decisions).toEqual([
    ["usr_" + "a".repeat(32), "approve", "synthetic-csrf"],
    ["usr_" + "b".repeat(32), "reject", "synthetic-csrf"],
  ]);

  // Without the flag the decision buttons are gone.
  config.features.federated_jit = false;
  users = [pending("d", "dee@example.com")];
  await page.reload();
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Console users", exact: true })
    .click();
  const dee = page.locator(".identity-row", { hasText: "dee@example.com" });
  await expect(dee).toContainText("Pending approval");
  await expect(
    dee.getByRole("button", { name: "Manage dee@example.com", exact: true }),
  ).toHaveCount(0);
});

// The gateway sends a pending first login back to the console with a fixed
// fragment; the login screen says so and clears it from the address bar.
test("login screen explains a pending JIT account", async ({ page }) => {
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path.endsWith("/auth/providers"))
      return route.fulfill({ json: { providers: [] } });
    return route.fulfill({
      status: 401,
      json: {
        error: { code: "unauthorized", message: "Admin session required" },
      },
    });
  });
  await page.goto("/ui/#login=pending");
  await expect(
    page.getByText(
      "Your account was created and is waiting for an administrator",
    ),
  ).toBeVisible();
  await expect.poll(() => new URL(page.url()).hash).toBe("");
});
