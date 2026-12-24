import {
  chooseKeyModel,
  fillKeyPrincipal,
  formDialog,
  newKeyDialog,
} from "./form-dialog.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { openManageIfAny } from "./row-menu.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold, openRequestLogFilters } from "./fixtures.mjs";

const workload = fixtures.workloads.items[0];
const admin = fixtures.users[0];

async function mockOwnership(
  page,
  role = "admin",
  {
    projects = false,
    ownership = true,
    limits = false,
    organizations = [],
    bootstrap = false,
  } = {},
) {
  const writes = [];
  const reads = [];
  let created;
  const projectsCatalog = [
    {
      id: "research",
      name: "Research",
      team_id: fixtures.users[1].team_ids[0],
      source: "console",
      version: 1,
    },
    {
      id: "other",
      name: "Other project",
      team_id: fixtures.teams[0].id,
      source: "console",
      version: 1,
    },
  ];
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  config.admin_role = role;
  config.admin_user_id = bootstrap ? "bootstrap_admin" : admin.id;
  if (role !== "admin")
    config.permissions = config.permissions.filter(
      (x) => !x.endsWith(":manage"),
    );
  config.can_manage = role === "admin";
  config.can_manage_keys = role === "admin";
  config.features.identity_inventory = false;
  config.features.identity_ownership = ownership;
  config.features.quota_management = projects;
  if (organizations.length) {
    config.features.organizations = true;
    config.permissions.push("organizations:read");
  }
  const keyID = fixtures.keys[0].id;
  const fingerprint = "b".repeat(64);
  const quotaPolicies = [
    {
      id: "research-monthly",
      subject: "team",
      subject_id: fixtures.teams[0].id,
      budget_usd: "100",
      budget_period: "month",
    },
    {
      id: "other-team-monthly",
      subject: "team",
      subject_id: fixtures.teams[1].id,
      budget_usd: "1",
      budget_period: "month",
    },
  ];
  let quotaVersion = 2;
  if (limits) {
    config.features.budget_limits = true;
    config.features.quota_management = true;
    config.permissions.push("quotas:read", "quotas:manage");
  }
  if (projects) config.permissions.push("quotas:read", "quotas:manage");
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
      if (path === "/keys") {
        const body = req.postDataJSON();
        created = {
          ...fixtures.keys[0],
          ...body,
          project_name: projectsCatalog.find(
            (project) => project.id === body.project_id,
          )?.name,
          created_by: admin.id,
          created_by_name: admin.name,
          owner_version: 4,
        };
        return route.fulfill({
          status: 201,
          json: { key: created, secret: ["test", "issued", "once"].join("-") },
        });
      }
      if (limits && path === `/quota-policies/spend-${keyID}`) {
        quotaPolicies.push({ ...req.postDataJSON().policy, source: "console" });
        quotaVersion++;
        return route.fulfill({
          status: 503,
          json: { error: { message: "Quota response unavailable" } },
        });
      }
      if (limits && path === `/rate-policies/rpm-${keyID}`) {
        config.version++;
        if (config.version === 5) {
          return route.fulfill({
            status: 409,
            json: { error: { message: "Configuration changed" } },
          });
        }
        config.rate_policies.push({
          ...req.postDataJSON().policy,
          source: "console",
          declared: false,
        });
        return route.fulfill({ json: { version: config.version } });
      }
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
            ? created || {
                ...k,
                owner: { kind: "workload", id: workload.id },
                owner_version: 4,
              }
            : k,
        ),
      };
    else if (path === "/organizations") data = { data: organizations };
    else if (path === "/teams")
      data = {
        data: fixtures.teams.map((team, index) => ({
          ...team,
          ...(organizations.length
            ? {
                organization_id: organizations[index % organizations.length].id,
              }
            : {}),
        })),
      };
    else if (path === "/users") data = { data: fixtures.users };
    else if (path === "/projects")
      data = { items: projects ? projectsCatalog : [] };
    else if (limits && path === "/quota-policies")
      data = {
        version: quotaVersion,
        base_fingerprint: fingerprint,
        policies: quotaPolicies,
        rates: [],
        connections: [],
      };
    else if (limits && path === "/quota-policies/status")
      data = {
        schema_version: 5,
        version: quotaVersion,
        base_fingerprint: fingerprint,
        observed_at: "2026-10-23T15:00:30Z",
        tpm_enabled: false,
        budget_enabled: true,
        calendar_budget_periods_enabled: false,
        lifetime_budget_limits_enabled: false,
        temporary_budget_increases_enabled: false,
        global_budget_limits_enabled: false,
        provider_budget_limits_enabled: false,
        items: quotaPolicies.map(({ source, ...policy }) => ({
          ...policy,
          committed_usd: policy.id === "research-monthly" ? "96.25" : "0",
          remaining_usd:
            policy.id === "research-monthly" ? "3.75" : policy.budget_usd,
          budget_window_start: "2026-10-01T00:00:00Z",
          budget_resets_at: "2026-11-01T00:00:00Z",
          effective_budget_usd: policy.budget_usd,
          temporary_budget_increase: null,
          temporary_increase_applied: false,
          temporary_increase_state: "not_configured",
        })),
      };
    else if (limits && path === "/rate-policies/status")
      data = {
        schema_version: 2,
        configuration_version: config.version,
        observed_at: "2026-10-23T15:00:30Z",
        items: config.rate_policies
          .filter((p) => !p.disabled)
          .map((p) => ({
            id: p.id,
            subject: p.subject,
            subject_id: p.subject_id,
            rpm: p.rpm,
            window: "1m",
            window_start: "2026-10-23T15:00:00Z",
            resets_at: "2026-10-23T15:01:00Z",
            used: 2,
            remaining: p.rpm - 2,
          })),
      };
    else if (path === "/workloads") {
      const team = url.searchParams.get("team");
      const search = url.searchParams.get("search") || "";
      const items =
        team === workload.team &&
        workload.name.toLowerCase().includes(search.toLowerCase())
          ? [workload]
          : [];
      data = team
        ? { items, total: items.length, limit: 100, offset: 0 }
        : fixtures.workloads;
    } else if (path === `/workloads/${workload.id}`)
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
  await expect(page.locator(".content h1")).toHaveAccessibleName(heading);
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
  const form = page.getByRole("dialog", {
    name: /^(New workload|Edit Invoice agent)$/,
  });
  const submit = form.getByRole("button", { name: "Create workload" });
  await expect(submit).toBeDisabled();
  await form.getByLabel("Name").fill("Support bot");
  await form
    .locator("summary")
    .getByText("Responsible user, description and status")
    .click();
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
  await row.getByRole("button", { name: "Manage Invoice agent" }).click();
  await page
    .getByRole("group", { name: "Manage Invoice agent" })
    .getByRole("button", { name: "Edit" })
    .click();
  await form
    .locator("summary")
    .getByText("Responsible user, description and status")
    .click();
  await page
    .getByRole("dialog", { name: "Edit Invoice agent", exact: true })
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
  await row.getByRole("button", { name: "Manage Invoice agent" }).click();
  await page
    .getByRole("group", { name: "Manage Invoice agent" })
    .getByRole("button", { name: /Revoke keys/ })
    .click();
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
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  const form = newKeyDialog(page);
  await form.getByLabel("Name", { exact: true }).fill("owned-key");
  await form.getByRole("button", { name: "Workload or agent" }).click();
  await fillKeyPrincipal(form, "support-bot");
  const generate = form.getByRole("button", {
    name: "Create key",
    exact: true,
  });
  await expect(generate).toBeDisabled();
  await form
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(fixtures.teams[0].id);
  await expect(form.getByLabel("Owner workload")).toHaveValue(workload.id);
  await generate.click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toMatchObject({
    kind: "virtual",
    principal: "support-bot",
    owner: { kind: "workload", id: workload.id },
  });
  await page.getByRole("button", { name: "Dismiss key" }).click();
  await page
    .getByRole("button", { name: "Open key owned-key", exact: true })
    .click();
  await expect(
    page.locator(".key-field", { hasText: "Owned by" }),
  ).toContainText(workload.name);
  await page.getByRole("tab", { name: "Settings" }).click();
  await page
    .locator(".key-setting-row", { hasText: "Owner" })
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  const editor = formDialog(page, "Key owner editor");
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
  const form = await openRequestLogFilters(page);
  await form
    .getByRole("textbox", { name: "Owner", exact: true })
    .fill(`workload:${workload.id}`);
  await form
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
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
    await page
      .locator("summary")
      .getByText("Responsible user, description and status")
      .click();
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
    await formDialog(page, "New workload")
      .getByRole("button", { name: "Close", exact: true })
      .click();
    await open(page, "Virtual keys");
    await page.getByRole("button", { name: "Create key", exact: true }).click();
    await page
      .getByRole("button", { name: "Another user", exact: true })
      .click();
    const ownerGroup = page.getByRole("group", { name: "Owner", exact: true });
    const owner = await ownerGroup.boundingBox();
    expect(owner.width).toBeLessThanOrEqual(width);
    if (width > 850) {
      const rows = await ownerGroup
        .getByRole("button")
        .evaluateAll((buttons) =>
          buttons.map((button) => button.getBoundingClientRect().top),
        );
      expect(new Set(rows).size).toBe(1);
    }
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

test("the Service account choice searches the team directory by name", async ({
  page,
}) => {
  const { writes } = await mockOwnership(page, "admin", { bootstrap: true });
  await open(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  const form = newKeyDialog(page);
  await expect(
    form
      .getByRole("group", { name: "Owner", exact: true })
      .getByRole("button")
      .first(),
  ).toHaveText("Me");
  await expect(
    form.getByRole("button", { name: "Me", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await form.getByLabel("Name", { exact: true }).fill("service-key");
  await form
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(workload.team);
  await form
    .getByRole("button", { name: "Service account", exact: true })
    .click();
  const search = form.getByRole("searchbox", { name: "Find service accounts" });
  const owner = form.getByRole("combobox", { name: "Owner service account" });
  await search.fill("é".repeat(65));
  await expect(search).toHaveAttribute("aria-invalid", "true");
  await expect(search).toBeEditable();
  await search.fill("no such account");
  await expect(
    owner.getByRole("option", { name: "No matching owners" }),
  ).toHaveCount(1);
  await search.fill(workload.name);
  const account = owner.getByRole("option", {
    name: workload.name,
    exact: true,
  });
  await expect(account).toHaveAttribute("title", workload.id);
  await owner.selectOption({ label: workload.name });
  await chooseKeyModel(form, fixtures.config.models[0].id);
  await form.getByRole("button", { name: "Create key", exact: true }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toMatchObject({
    kind: "service_account",
    principal: workload.id,
    owner: { kind: "workload", id: workload.id },
  });
});

test("without identity ownership the form defaults to a service account", async ({
  page,
}) => {
  const { writes } = await mockOwnership(page, "admin", {
    ownership: false,
    organizations: [{ id: "org_default", name: "Default organization" }],
  });
  await open(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  const form = newKeyDialog(page);
  await expect(form.getByRole("group", { name: "Owner" })).toHaveCount(0);
  await expect(form.getByLabel("Organization", { exact: true })).toHaveText(
    "Default organization",
  );
  await expect(
    form.getByRole("combobox", { name: "Organization" }),
  ).toHaveCount(0);
  await expect(form.getByLabel("Project (optional)")).toBeDisabled();
  await openFold(form, "Limits");
  await expect(form.getByLabel("Spending limit (USD)")).toHaveCount(0);
  await expect(form.getByLabel("Requests per minute")).toBeVisible();
  await form.getByLabel("Name", { exact: true }).fill("service-key");
  await form
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(fixtures.teams[0].id);
  await chooseKeyModel(form, fixtures.config.models[0].id);
  await form.getByRole("button", { name: "Create key", exact: true }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toMatchObject({
    kind: "service_account",
    principal: "service-key",
  });
  expect(writes[0].body).not.toHaveProperty("owner");
});

test("key ownership is saved in one request and the modal keeps the table in place", async ({
  page,
}) => {
  const organizations = [
    { id: "org_default", name: "Platform organization" },
    { id: "org_research", name: "Research organization" },
  ];
  const { writes } = await mockOwnership(page, "admin", {
    projects: true,
    organizations,
  });
  const member = fixtures.users[1];
  await open(page, "Virtual keys");
  const table = page.locator("table").first();
  await expect(table).toBeVisible();
  const bounds = await table.boundingBox();
  const create = page.getByRole("button", { name: "Create key", exact: true });
  await create.click();
  const dialog = page.getByRole("dialog", { name: "New virtual key" });
  await expect(dialog).toHaveAttribute("aria-modal", "true");
  expect(await table.boundingBox()).toEqual(bounds);

  await dialog.getByRole("button", { name: "Close", exact: true }).focus();
  await page.keyboard.press("Shift+Tab");
  expect(
    await dialog.evaluate((node) => node.contains(document.activeElement)),
  ).toBe(true);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(create).toBeFocused();
  expect(await table.boundingBox()).toEqual(bounds);

  await create.click();
  await expect(
    dialog.getByRole("button", { name: "Me", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(dialog.getByLabel("Reason (optional)")).toHaveCount(0);
  await dialog.getByLabel("Name", { exact: true }).fill("research-key");
  await dialog
    .getByRole("button", { name: "Another user", exact: true })
    .click();
  await dialog
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(member.team_ids[0]);
  const organization = dialog.getByRole("combobox", {
    name: "Organization",
    exact: true,
  });
  const memberOrganization =
    organizations[
      fixtures.teams.findIndex((team) => team.id === member.team_ids[0])
    ];
  await expect(organization).toHaveValue(memberOrganization.id);
  await expect(
    organization.getByRole("option", { name: memberOrganization.name }),
  ).toHaveAttribute("title", memberOrganization.id);
  await expect(
    dialog
      .getByRole("combobox", { name: "Team", exact: true })
      .getByRole("option"),
  ).toHaveCount(2);
  await expect(dialog.getByLabel("Owner user")).toHaveValue(member.id);
  await expect(
    dialog.getByLabel("Owner user").getByRole("option", { name: member.name }),
  ).toHaveAttribute("title", member.id);
  const project = dialog.getByLabel("Project (optional)");
  await expect(
    project.getByRole("option", { name: "Other project" }),
  ).toHaveCount(0);
  await project.selectOption({ label: "Research" });
  await dialog.getByLabel("Reason (optional)").fill("Ticket 123");
  await chooseKeyModel(dialog, fixtures.config.models[0].id);
  await dialog.getByRole("button", { name: "Create key", exact: true }).click();
  await expect(page.getByRole("button", { name: "Dismiss key" })).toBeVisible();
  await expect(dialog).toHaveCount(0);
  expect(writes).toHaveLength(1);
  expect(writes[0].body).toMatchObject({
    project_id: "research",
    reason: "Ticket 123",
    owner: { kind: "user", id: member.id },
  });
  expect(writes[0].body).not.toHaveProperty("created_by");
  await page.getByRole("button", { name: "Dismiss key" }).click();
  const row = page.getByRole("row").filter({ hasText: "research-key" });
  await expect(row.getByText("Research", { exact: true })).toHaveAttribute(
    "title",
    "research",
  );
  await row.getByRole("button", { name: "Manage research-key" }).click();
  await page
    .getByRole("group", { name: "Manage research-key" })
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  const edit = page.getByRole("dialog", { name: "Edit virtual key" });
  await expect(edit.getByLabel("Project (optional)")).toHaveValue("research");
  await edit.getByLabel("Reason (optional)").fill("Ticket 456");
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(edit).toHaveCount(0);
  expect(writes[1]).toMatchObject({
    path: `/keys/${fixtures.keys[0].id}/ownership`,
    method: "PATCH",
    body: { project_id: "research", reason: "Ticket 456" },
  });
});

test("key limits retry reuses the key and recognizes an already committed budget", async ({
  page,
}) => {
  const { writes } = await mockOwnership(page, "admin", {
    ownership: false,
    limits: true,
  });
  const keyID = fixtures.keys[0].id;
  await open(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  const form = newKeyDialog(page);
  await form.getByLabel("Name", { exact: true }).fill("limited-key");
  await form
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(fixtures.teams[0].id);
  await openFold(form, "Limits");
  const period = form.getByLabel("Budget period");
  await expect(period).toHaveValue("month");
  await expect(period.locator("option")).toHaveCount(2);
  await form.getByLabel("Spending limit (USD)").fill("25.00");
  await form.getByLabel("Requests per minute").fill("30");
  await chooseKeyModel(form, fixtures.config.models[0].id);
  await form.getByRole("button", { name: "Create key", exact: true }).click();
  await expect(page.getByRole("button", { name: "Dismiss key" })).toBeVisible();
  await expect(page.getByText(/Quota response unavailable/)).toBeVisible();
  await expect(page.getByText(/Configuration changed/)).toBeVisible();
  const retry = page.getByRole("button", { name: "Retry limits" });
  await retry.click();
  await expect(retry).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Dismiss key" })).toBeVisible();
  expect(writes).toHaveLength(4);
  expect(writes[0].path).toBe("/keys");
  expect(writes[0].body).not.toHaveProperty("budget_usd");
  expect(writes[1]).toEqual({
    method: "PUT",
    path: `/quota-policies/spend-${keyID}`,
    body: {
      version: 2,
      base_fingerprint: "b".repeat(64),
      policy: {
        id: `spend-${keyID}`,
        subject: "key",
        subject_id: keyID,
        budget_usd: "25.00",
        budget_period: "month",
        disabled: false,
      },
    },
  });
  expect(writes[2].body.version).toBe(4);
  expect(writes[3]).toEqual({
    method: "PUT",
    path: `/rate-policies/rpm-${keyID}`,
    body: {
      version: 5,
      policy: {
        id: `rpm-${keyID}`,
        subject: "key",
        subject_id: keyID,
        rpm: 30,
        disabled: false,
      },
    },
  });

  await page
    .getByRole("button", { name: "Open key limited-key", exact: true })
    .click();
  const limitsPanel = page.getByRole("region", { name: "Limits", exact: true });
  await expect(limitsPanel).toContainText("US$3.75");
  await expect(limitsPanel).toContainText("research-monthly binds first");
  await expect(limitsPanel).toContainText("28 of 30 requests this minute left");
  await expect(limitsPanel).not.toContainText("other-team-monthly");
  await limitsPanel
    .getByRole("link", { name: "research-monthly", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Edit quota policy" }),
  ).toBeVisible();
  await page.goBack();
  await limitsPanel
    .getByRole("link", { name: `rpm-${keyID}`, exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Edit rate policy" }),
  ).toBeVisible();
});
