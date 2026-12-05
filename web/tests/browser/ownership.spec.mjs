import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { openManage, openManageIfAny } from "./row-menu.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const workload = fixtures.workloads.items[0];
const admin = fixtures.users[0];

async function mockOwnership(page, role = "admin") {
  const writes = [];
  const reads = [];
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  config.admin_role = role;
  if (role !== "admin")
    config.permissions = config.permissions.filter(
      (x) => !x.endsWith(":manage"),
    );
  config.can_manage = role === "admin";
  config.can_manage_keys = role === "admin";
  config.features.identity_inventory = false;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        method: req.method(),
        path,
        body: req.postDataJSON?.() ?? null,
      });
      if (path === "/workloads")
        return route.fulfill({
          status: 201,
          json: { ...workload, id: "wl_" + "9".repeat(24) },
        });
      if (path.endsWith("/owner"))
        return route.fulfill({ json: { ...fixtures.keys[0] } });
      if (path.endsWith("/revoke-keys"))
        return route.fulfill({
          json: { revoked_key_ids: ["sa_1"], declared_key_ids: [] },
        });
      if (path === "/keys")
        return route.fulfill({
          status: 201,
          json: { key: fixtures.keys[0], secret: "gw_synthetic_once" },
        });
      return route.fulfill({ json: {} });
    }
    reads.push({ path, query: Object.fromEntries(url.searchParams) });
    let data;
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/keys")
      data = {
        data: fixtures.keys.map((k, i) =>
          i === 0
            ? {
                ...k,
                owner: { kind: "workload", id: workload.id },
                owner_version: 4,
              }
            : k,
        ),
      };
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/users") data = { data: fixtures.users };
    else if (path === "/workloads") data = fixtures.workloads;
    else if (path === `/workloads/${workload.id}`)
      data = {
        workload,
        managed_keys: [
          { ...fixtures.keys[0], owner: { kind: "workload", id: workload.id } },
        ],
        declared_keys: [],
        keys_note: "Synthetic attribution",
      };
    else if (path === "/logs")
      data = {
        items: [
          {
            ...fixtures.event,
            owner_kind: "workload",
            owner_id: workload.id,
          },
        ],
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/analytics") data = fixtures.report;
    else data = { data: [], items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { writes, reads };
}

async function open(page, label, heading = label) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveText(heading);
  if (await toggle.isVisible())
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
}

test("workload create, edit, kill switch and detail send exact contracts", async ({
  page,
}) => {
  page.on("dialog", (d) => d.accept());
  const { writes, reads } = await mockOwnership(page);
  await open(page, "Workloads");
  await expect(page.getByLabel("Workload results")).toContainText(
    "Invoice agent",
  );
  // YAML workloads are operator-owned: no Edit or Delete controls.
  const yamlRow = page.locator(".identity-row", { hasText: "Billing batch" });
  await expect(yamlRow.getByRole("button", { name: "Edit" })).toHaveCount(0);
  await page.getByRole("button", { name: "Create workload" }).first().click();
  const form = page.getByLabel("Workload form");
  const submit = form.getByRole("button", { name: "Create workload" });
  await expect(submit).toBeDisabled();
  await form.getByLabel("Name").fill("Support bot");
  await form.getByLabel("Description").fill("Answers tickets");
  await form.getByLabel("Responsible user").selectOption(admin.id);
  await form
    .getByRole("combobox", { name: /Team \(cannot change later\)/ })
    .selectOption(fixtures.teams[0].id);
  await submit.click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "POST",
    path: "/workloads",
    body: {
      team: fixtures.teams[0].id,
      name: "Support bot",
      description: "Answers tickets",
      responsible: admin.id,
      disabled: false,
    },
  });
  const row = page.locator(".identity-row", { hasText: "Invoice agent" });
  await row.getByRole("button", { name: "Edit" }).click();
  await page
    .getByLabel("Workload form")
    .getByLabel(/Disabled/)
    .check();
  await page.getByRole("button", { name: "Save workload" }).click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1]).toMatchObject({
    method: "PUT",
    path: `/workloads/${workload.id}`,
    body: { disabled: true, version: workload.version },
  });
  expect(Object.keys(writes[1].body)).not.toContain("team");
  await row.getByRole("button", { name: /Revoke keys/ }).click();
  await expect.poll(() => writes.length).toBe(3);
  expect(writes[2]).toMatchObject({
    method: "POST",
    path: `/workloads/${workload.id}/revoke-keys`,
  });
  await expect(page.locator(".identity-message")).toContainText(
    "1 managed key(s) revoked",
  );
  await page
    .getByRole("button", { name: "View workload Invoice agent" })
    .click();
  await expect(
    page.getByLabel("Workload detail", { exact: true }),
  ).toContainText("Synthetic attribution");
  const status = page.getByLabel("Workload status");
  await status.selectOption("all");
  await page.getByRole("button", { name: "Apply filters" }).click();
  await expect
    .poll(
      () => reads.filter((r) => r.path === "/workloads").at(-1)?.query.status,
    )
    .toBe("all");
});

test("key creation and owner rebind send the owner only when chosen", async ({
  page,
}) => {
  const { writes } = await mockOwnership(page);
  await open(page, "Virtual keys");
  await expect(page.locator(".owner-chip").first()).toContainText(
    `Workload ${workload.id}`,
  );
  await page.getByRole("button", { name: "Create key" }).click();
  await page.getByLabel("Alias").fill("owned-key");
  await page.getByLabel("Principal").fill("support-bot");
  await page
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(fixtures.teams[0].id);
  await page.getByLabel("Owner type").selectOption("workload");
  const generate = page.getByRole("button", { name: "Generate key" });
  await expect(generate).toBeDisabled();
  await page.getByLabel("Owner workload").selectOption(workload.id);
  await generate.click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.owner).toEqual({ kind: "workload", id: workload.id });
  await page.getByRole("button", { name: "Dismiss key" }).click();
  await openManage(page);
  await page
    .getByRole("button", { name: "Owner", exact: true })
    .first()
    .click();
  const editor = page.getByLabel("Key owner editor");
  await editor.getByLabel("Owner type").selectOption("");
  await editor.getByRole("button", { name: "Save owner" }).click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1]).toEqual({
    method: "PUT",
    path: `/keys/${fixtures.keys[0].id}/owner`,
    body: { owner: null, version: 4 },
  });
});

test("request logs filter and show the captured owner", async ({ page }) => {
  const { reads } = await mockOwnership(page);
  await open(page, "Logs", "Request logs");
  await page
    .getByRole("textbox", { name: "Owner", exact: true })
    .fill(`workload:${workload.id}`);
  await page.getByRole("button", { name: /Apply/ }).first().click();
  await expect
    .poll(() => reads.filter((r) => r.path === "/logs").at(-1)?.query.owner)
    .toBe(`workload:${workload.id}`);
});

test("viewer reads workloads without any mutation control", async ({
  page,
}) => {
  const { writes } = await mockOwnership(page, "viewer");
  await open(page, "Workloads");
  await expect(page.getByLabel("Workload results")).toContainText(
    "Invoice agent",
  );
  await expect(
    page.getByRole("button", { name: "Create workload" }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Edit" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /Revoke keys/ })).toHaveCount(
    0,
  );
  await open(page, "Virtual keys");
  await openManageIfAny(page);
  await expect(
    page.getByRole("button", { name: "Owner", exact: true }),
  ).toHaveCount(0);
  expect(writes).toEqual([]);
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`workload form and owner fields stay readable at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height });
    await mockOwnership(page);
    await open(page, "Workloads");
    await page.getByRole("button", { name: "Create workload" }).first().click();
    const layout = await page.evaluate(() => ({
      overflow: document.documentElement.scrollWidth - innerWidth,
      checkbox: getComputedStyle(
        document.querySelector(".identity-check-inline input"),
      ).width,
    }));
    expect(layout.overflow).toBeLessThanOrEqual(0);
    // Inverse control for the shared full-width input rule.
    expect(layout.checkbox).not.toBe(
      await page
        .locator(".identity-grid input[maxlength='128']")
        .first()
        .evaluate((el) => getComputedStyle(el).width),
    );
    await page.screenshot({
      path: `test-results/screenshots/workloads-${width}.png`,
      fullPage: true,
    });
    await open(page, "Virtual keys");
    await page.getByRole("button", { name: "Create key" }).click();
    await page.getByLabel("Owner type").selectOption("user");
    const owner = await page.locator(".owner-fields").boundingBox();
    expect(owner.width).toBeLessThanOrEqual(width);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
    await page.screenshot({
      path: `test-results/screenshots/key-owner-${width}.png`,
      fullPage: true,
    });
  });
}

test("V11 required owner kind retains the separate no-owner choice", async ({
  page,
}) => {
  const { writes } = await mockOwnership(page);
  await open(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await expect(
    page.getByRole("combobox", { name: "Type", exact: true }).locator("option"),
  ).toHaveText(["Virtual key", "Service account"]);
  await expect(page.getByLabel("Owner type").locator("option")).toHaveText([
    "No owner",
    "Console user",
    "Team workload",
  ]);
  await expect(page.getByLabel("Owner type")).toHaveValue("");
  expect(writes).toHaveLength(0);
});
