import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Customer portal: trusted keys, organizations with spend, the
// organization detail with member overrides, usage per customer, the
// viewer's read-only state and the hidden menu when the flag is off.
const effective = (committed, budget) => ({
  budget_usd: budget,
  budget_period: "month",
  source: budget ? "own" : "none",
  soft_budget: false,
  committed_usd: committed,
  window_start: "2026-11-01T00:00:00Z",
});
const record = (kind, id, extra = {}) => ({
  team_id: "platform",
  org_id: "acme-co",
  kind,
  id,
  name: "",
  version: 3,
  budget_period: "month",
  soft_budget: false,
  alert_thresholds: [80, 100],
  disabled: false,
  created_at: "2026-11-14T10:00:00Z",
  updated_at: "2026-11-14T10:00:00Z",
  ...extra,
});

const credential = {
  id: "cpc_0000000000000001",
  team_id: "platform",
  name: "billing-backend",
  access: "manage",
  created_by: "usr_1",
  created_at: "2026-11-15T10:00:00Z",
  state: "active",
};

async function mockPortal(
  page,
  {
    role = "admin",
    enabled = true,
    credentials = false,
    approval = false,
    budget = false,
    windows = false,
  } = {},
) {
  const writes = [];
  const reads = [];
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.features.customer_portal = enabled;
  config.features.customer_portal_credentials = credentials;
  config.features.end_user_deletion = true;
  config.features.customer_self_service = true;
  config.features.customer_budget_windows = windows;
  if (role === "team_admin") {
    config.viewer_team_ids = ["platform"];
    config.admin_team_ids = ["platform"];
  }
  const manages = role === "admin" || role === "team_admin";
  config.permissions = [
    ...(config.permissions ?? []),
    "customers:read",
    ...(role === "admin" ? ["retention:manage"] : []),
    ...(manages
      ? [
          "customers:manage",
          "customer_credentials:manage",
          "customer_overrides:approve",
        ]
      : []),
  ];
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
      if (path === "/end-user-deletions") {
        const body = req.postDataJSON();
        return route.fulfill({
          status: body.dry_run ? 200 : 201,
          json: body.dry_run
            ? {
                dry_run: true,
                counts: {
                  usage_events: 7,
                  durable_receipts: 7,
                  customer_records: 1,
                },
                blocked_by_legal_hold: false,
              }
            : {
                id: "eud_" + "0".repeat(32),
                subject: "customer_member",
                state: "settling",
              },
        });
      }
      if (path.endsWith("/view-tokens"))
        return route.fulfill({
          status: 201,
          json: {
            view_token: { id: "cvt_00000000000000b1" },
            token: "gwcv_" + "cd".repeat(24),
            path: "/customer-view#token=gwcv_" + "cd".repeat(24),
          },
        });
      if (path.endsWith("/import"))
        return route.fulfill({
          json: { org: "acme-co", created: 4, replaced: 0 },
        });
      if (path === "/customer-portal/credentials")
        return route.fulfill({
          status: 201,
          json: {
            credential: { ...credential, id: "cpc_00000000000000ff" },
            secret: "gwcp_" + "ab".repeat(24),
          },
        });
      return route.fulfill({ json: record("member", "alice") });
    }
    let data;
    reads.push(path + url.search);
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/customer-portal")
      data = {
        trusted_keys: [
          {
            key_id: "backend-key",
            team_id: "platform",
            require_identity: true,
            source: "yaml",
          },
          {
            key_id: "k_managed",
            team_id: "platform",
            require_identity: false,
            source: "console",
          },
        ],
        headers: {},
        default_alert_thresholds: [80, 100],
        budget_periods: ["day", "month"],
        customer_portal: {
          require_override_approval: approval,
          override_request_ttl_hours: 168,
          auto_register_members: false,
          view_token_max_minutes: 1440,
          auto_register_organizations: windows,
          max_auto_organizations: 100,
          auto_organization_profile: {
            id: "default",
            budget_usd: "5",
            budget_period: "month",
            organization_budget_usd: "200",
            organization_budget_period: "month",
          },
        },
        max_budget_windows: 4,
      };
    else if (path === "/customer-portal/organizations")
      data = {
        items: [
          record("org", "acme-co", {
            name: "Acme",
            budget_usd: "100",
            effective: effective("12.5", "100"),
          }),
        ],
        truncated: false,
      };
    else if (path === "/customer-portal/organizations/platform/acme-co")
      data = {
        organization: record("org", "acme-co", {
          name: "Acme",
          effective: effective("12.5", "100"),
        }),
        teams: [record("team", "eng", { effective: effective("12.5") })],
        members: [
          record("member", "alice", {
            customer_team: "eng",
            profile_id: "starter",
            tpm: 5000,
            model_allowances: [
              {
                model: "chat-default",
                budget_usd: "2",
                budget_period: "month",
                fallback_model: "research-embedding",
              },
            ],
            effective: { ...effective("10", "20"), source: "override" },
            override: { budget_usd: "20", expires_at: "2026-11-20T00:00:00Z" },
          }),
        ],
        profiles: [record("profile", "starter", { budget_usd: "5" })],
        truncated: false,
        observed_at: "2026-11-15T00:00:00Z",
      };
    else if (path === "/customer-portal/organizations/platform/acme-co/export")
      data = {
        format: "customer-portal/v1",
        team: "platform",
        organization: record("org", "acme-co"),
        profiles: [],
        teams: [],
        members: [],
      };
    else if (path === "/customer-portal/override-requests")
      data = {
        items: [
          {
            id: "cor_00000000000000a1",
            team_id: "platform",
            org_id: "acme-co",
            member: "alice",
            budget_usd: "30",
            expires_at: "2026-11-30T00:00:00Z",
            reason: "launch",
            state: "pending",
            requested_by: "cpc_0000000000000001",
            created_at: "2026-11-15T10:00:00Z",
            decide_by: "2026-11-22T10:00:00Z",
          },
        ],
      };
    else if (path === "/customer-portal/credentials")
      data = { items: [credential] };
    else if (
      path === "/customer-portal/usage" &&
      (url.searchParams.get("by") ?? "").includes("model")
    )
      data = {
        rows: ["2026-11-14", "2026-11-13"].flatMap((d) =>
          ["chat-default", "research-embedding"].map((model, i) => ({
            org: "acme-co",
            ...(url.searchParams.get("by") === "day,model"
              ? { day: d + "T00:00:00Z" }
              : {}),
            model,
            requests: 3 + i,
            input_tokens: 300,
            output_tokens: 30,
            estimated_usd: "0.0033",
            valued_known: 3,
            valued_partial: 0,
            valued_unknown: 0,
            not_valued: 0,
            tokens_unknown: 0,
          })),
        ),
        truncated: false,
      };
    else if (path === "/customer-portal/usage")
      data = {
        rows: [
          {
            org: "acme-co",
            customer_team: "eng",
            member: "alice",
            requests: 4,
            input_tokens: 400,
            output_tokens: 40,
            estimated_usd: "0.0044",
            ...(budget
              ? { budget_charge: { charged_usd: "0.004", charged: 4, held: 0 } }
              : {}),
            valued_known: 4,
            valued_partial: 0,
            valued_unknown: 0,
            not_valued: 0,
            tokens_unknown: 0,
          },
        ],
        truncated: false,
      };
    else data = { data: [], items: [] };
    if (windows && path === "/customer-portal/organizations/platform/acme-co") {
      // A member with a day and a month window, and the server's
      // member search and sort.
      const month = {
        budget_usd: "5",
        budget_period: "month",
        committed_usd: "3",
        window_start: "2026-11-01T00:00:00Z",
        source: "own",
      };
      const day = {
        budget_usd: "1",
        budget_period: "day",
        committed_usd: "0.4",
        window_start: "2026-11-15T00:00:00Z",
        source: "own",
      };
      data.members.push(
        record("member", "bob", {
          name: "Bob Stone",
          budget_usd: "1",
          budget_period: "day",
          budgets: [
            { budget_usd: "1", budget_period: "day" },
            { budget_usd: "5", budget_period: "month" },
          ],
          effective: {
            ...effective("0.4", "1"),
            budget_period: "day",
            windows: [day, month],
          },
        }),
      );
      const q = (url.searchParams.get("member_q") ?? "").toLowerCase();
      data.members = data.members.filter(
        (m) => m.id.includes(q) || m.name.toLowerCase().includes(q),
      );
      if (url.searchParams.get("member_order") === "desc")
        data.members.reverse();
    }
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { writes, reads };
}

async function open(page) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Customer portal", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Customer portal",
  );
}

test("customer portal lists trust and spend, sets an override with the member version and shows usage", async ({
  page,
}) => {
  const { writes } = await mockPortal(page);
  await open(page);
  const settings = page.getByLabel("Portal settings");
  await settings.locator("summary").click();
  await expect(settings).toContainText("Override request lifetime168 hours");
  await expect(settings).toContainText(
    "Longest customer view link1440 minutes",
  );
  await expect(settings).toContainText("restart required to change");
  const keys = page.getByLabel("Trusted keys");
  await keys.locator("summary").click();
  await expect(keys.getByRole("row")).toHaveCount(3);
  await keys.getByRole("button", { name: /^Manage / }).click();
  await expect(
    page
      .getByRole("group", { name: /^Manage / })
      .getByRole("button", { name: "Revoke" }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Revoke", exact: true })
    .press("Escape");
  await expect(page.getByLabel("Customer organizations")).toContainText(
    "$12.5 of $100 / month",
  );
  await page.getByRole("button", { name: "Open acme-co" }).click();
  const detail = page.getByLabel("Organization detail");
  await expect(detail).toContainText("override");
  await expect(detail).toContainText("$10 of $20 / month");
  await detail
    .getByRole("button", { name: "Member budget overrides", exact: true })
    .click();
  const override = formDialog(detail, "Member budget overrides");
  await override.getByLabel("Override member").selectOption("alice");
  await override.getByLabel("Override USD").fill("30");
  await override.getByRole("button", { name: "Set override" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].method).toBe("PUT");
  expect(writes[0].path).toBe(
    "/customer-portal/organizations/platform/acme-co/members/alice/override",
  );
  expect(writes[0].body.version).toBe(3);
  expect(writes[0].body.budget_usd).toBe("30");
  await page.getByLabel("Customer usage").locator("summary").click();
  await page
    .getByLabel("Customer usage")
    .getByLabel("Group by")
    .selectOption("member");
  await page.getByRole("button", { name: "Show usage" }).click();
  await expect(page.getByLabel("Customer usage")).toContainText("$0.0044");
});

test("viewers read the customer portal without write controls", async ({
  page,
}) => {
  await mockPortal(page, { role: "viewer" });
  await open(page);
  await expect(page.getByRole("button", { name: "Trust key" })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "New organization", exact: true }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Revoke" })).toHaveCount(0);
});

test("customer portal menu is absent when the flag is off", async ({
  page,
}) => {
  await mockPortal(page, { enabled: false });
  await page.locator(".app-shell").waitFor();
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Customer portal", exact: true }),
  ).toHaveCount(0);
});

for (const [label, width] of [
  ["desktop", 1280],
  ["phone", 390],
]) {
  test(`team administrators issue and revoke backend credentials (${label})`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { writes } = await mockPortal(page, {
      role: "team_admin",
      credentials: true,
    });
    await open(page);
    const panel = page.getByLabel("Backend credentials");
    await panel.locator("summary").click();
    await expect(panel).toContainText("billing-backend");
    await panel.getByRole("button", { name: "New credential" }).click();
    const form = formDialog(page, "New credential");
    await form.getByLabel("Credential name").fill("ops-backend");
    await form.getByLabel("Access").selectOption("read");
    await form.getByRole("button", { name: "Issue credential" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].path).toBe("/customer-portal/credentials");
    expect(writes[0].body).toEqual({
      team: "platform",
      name: "ops-backend",
      access: "read",
    });
    await expect(panel.getByRole("status")).toContainText("gwcp_");
    await panel.getByRole("button", { name: "Manage billing-backend" }).click();
    await page
      .getByRole("group", { name: "Manage billing-backend" })
      .getByRole("button", { name: "Revoke billing-backend" })
      .click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1].path).toBe(
      "/customer-portal/credentials/cpc_0000000000000001/revoke",
    );
    // The team administrator creates organizations in its own team.
    await expect(
      page.getByRole("button", { name: "New organization", exact: true }),
    ).toBeVisible();
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
}

test("credentials panel is absent without its flag or for viewers", async ({
  page,
}) => {
  await mockPortal(page, { role: "viewer", credentials: true });
  await open(page);
  await expect(page.getByLabel("Backend credentials")).toHaveCount(0);
});

for (const [label, width] of [
  ["desktop", 1280],
  ["phone", 390],
]) {
  test(`per-model allowances and token ceilings are shown and saved (${label})`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { writes } = await mockPortal(page);
    await open(page);
    await page.getByRole("button", { name: "Open acme-co" }).click();
    const detail = page.getByLabel("Organization detail");
    await expect(detail).toContainText(
      "TPM 5000 · chat-default $2/month → research-embedding",
    );
    await detail
      .getByRole("button", { name: "Add or edit a customer record" })
      .click();
    await detail.getByLabel("ID", { exact: true }).fill("bob");
    await detail
      .locator("summary")
      .getByText("Budget period, windows and limits", { exact: true })
      .click();
    await detail.getByLabel("TPM").fill("1200");
    await detail.getByLabel("Allowance model").selectOption("chat-default");
    await detail.getByLabel("Allowance USD").fill("3");
    await detail
      .getByLabel("Fallback model")
      .selectOption("research-embedding");
    await detail.getByRole("button", { name: "Save record" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].path).toBe(
      "/customer-portal/organizations/platform/acme-co/members/bob",
    );
    expect(writes[0].body.tpm).toBe(1200);
    expect(writes[0].body.model_allowances).toEqual([
      {
        model: "chat-default",
        budget_usd: "3",
        budget_period: "month",
        fallback_model: "research-embedding",
      },
    ]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
}

for (const [label, width] of [
  ["desktop", 1280],
  ["phone", 390],
]) {
  test(`override requests are filed, approved and denied (${label})`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { writes } = await mockPortal(page, {
      role: "team_admin",
      approval: true,
    });
    await open(page);
    const panel = page.getByLabel("Override requests");
    await panel.locator("summary").click();
    await expect(panel).toContainText("$30 until");
    await page.getByRole("button", { name: "Open acme-co" }).click();
    const detail = page.getByLabel("Organization detail");
    // Direct overrides are reserved to global administrators here.
    await expect(
      detail.getByRole("button", { name: "Set override" }),
    ).toHaveCount(0);
    await detail
      .getByRole("button", { name: "Member budget overrides", exact: true })
      .click();
    const override = formDialog(detail, "Member budget overrides");
    await override.getByLabel("Override member").selectOption("alice");
    await override.getByLabel("Override USD").fill("40");
    await override.getByRole("button", { name: "Request override" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].method).toBe("POST");
    expect(writes[0].path).toBe(
      "/customer-portal/organizations/platform/acme-co/members/alice/override-requests",
    );
    expect(writes[0].body.budget_usd).toBe("40");
    await panel
      .getByRole("button", { name: "Manage override for alice" })
      .click();
    await page
      .getByRole("group", { name: "Manage override for alice" })
      .getByRole("button", { name: "Approve alice" })
      .click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1].path).toBe(
      "/customer-portal/override-requests/cor_00000000000000a1/approve",
    );
    await panel
      .getByRole("button", { name: "Manage override for alice" })
      .click();
    await page
      .getByRole("group", { name: "Manage override for alice" })
      .getByRole("button", { name: "Deny alice" })
      .click();
    await expect.poll(() => writes.length).toBe(3);
    expect(writes[2].path).toBe(
      "/customer-portal/override-requests/cor_00000000000000a1/deny",
    );
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
}

test("viewers see override requests without decisions", async ({ page }) => {
  await mockPortal(page, { role: "viewer" });
  await open(page);
  await expect(page.getByLabel("Override requests")).toContainText("alice");
  await expect(page.getByRole("button", { name: "Approve alice" })).toHaveCount(
    0,
  );
});

for (const [label, width] of [
  ["desktop", 1280],
  ["phone", 390],
]) {
  test(`organizations are imported, exported and members erased (${label})`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { writes } = await mockPortal(page);
    await open(page);
    await page
      .getByRole("button", { name: "Import organizations", exact: true })
      .click();
    const orgs = formDialog(page, "Import organizations");
    await orgs.getByLabel("Import team").fill("platform");
    await orgs
      .getByLabel("Import document")
      .fill(
        '{"format":"customer-portal/v1","organization":{"id":"acme-co"},"profiles":[],"teams":[],"members":[]}',
      );
    await orgs.getByLabel("Mode").selectOption("create");
    await orgs.getByRole("button", { name: "Import organization" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].path).toBe(
      "/customer-portal/organizations/platform/import",
    );
    await expect(page.getByRole("status").first()).toContainText(
      "Imported acme-co: 4 created",
    );
    await page.getByRole("button", { name: "Open acme-co" }).click();
    const detail = page.getByLabel("Organization detail");
    const download = page.waitForEvent("download");
    await page
      .getByLabel("Customer organizations")
      .getByRole("button", { name: /^Manage / })
      .click();
    await page.getByRole("button", { name: "Export acme-co" }).click();
    expect((await download).suggestedFilename()).toBe(
      "customer-platform-acme-co.json",
    );
    await detail
      .locator("summary")
      .getByText("Member erasure", { exact: true })
      .click();
    await detail.getByLabel("Erase member").selectOption("alice");
    await detail.getByRole("button", { name: "Dry run erasure" }).click();
    await expect(detail).toContainText("7 request-log rows");
    await expect(
      detail.getByRole("button", { name: "Erase alice" }),
    ).toBeDisabled();
    await detail.getByLabel("I understand this cannot be undone").check();
    await detail.getByRole("button", { name: "Erase alice" }).click();
    await expect.poll(() => writes.length).toBe(3);
    expect(writes[2].path).toBe("/end-user-deletions");
    expect(writes[2].body).toEqual({
      team: "platform",
      customer_org: "acme-co",
      customer_member: "alice",
      confirm: true,
    });
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
}

test("team administrators cannot erase members", async ({ page }) => {
  await mockPortal(page, { role: "team_admin" });
  await open(page);
  await page.getByRole("button", { name: "Open acme-co" }).click();
  await expect(page.getByLabel("Erase member")).toHaveCount(0);
});

for (const [label, width] of [
  ["desktop", 1280],
  ["phone", 390],
]) {
  test(`view links are created for one member (${label})`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { writes } = await mockPortal(page);
    await open(page);
    await page.getByRole("button", { name: "Open acme-co" }).click();
    await page
      .getByRole("button", { name: "Customer view link", exact: true })
      .click();
    const group = formDialog(page, "Customer view link");
    await group.getByLabel("View link for").selectOption("alice");
    await group.getByLabel("Valid minutes").fill("30");
    await group.getByRole("button", { name: "Create view link" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].path).toBe(
      "/customer-portal/organizations/platform/acme-co/view-tokens",
    );
    expect(writes[0].body).toEqual({ member: "alice", ttl_minutes: 30 });
    await expect(
      page
        .getByRole("group", { name: "Customer view link" })
        .getByRole("status"),
    ).toContainText("/customer-view#token=gwcv_");
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });

  test(`a customer reads only its own view (${label})`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const token = "gwcv_" + "ef".repeat(24);
    const seen = [];
    await page.context().clearCookies();
    await page.route("**/customer-view", async (route) =>
      route.fulfill({ response: await page.request.get("/ui") }),
    );
    await page.route("**/api/v1/admin/**", (route) =>
      route.fulfill({ status: 401, json: {} }),
    );
    await page.route("**/v1/customer-view", (route) => {
      seen.push(route.request().headers()["authorization"]);
      return route.fulfill({
        json: {
          view: {
            scope: "member",
            organization: "acme-co",
            member: "alice",
            effective: {
              budget_usd: "20",
              budget_period: "month",
              source: "own",
              soft_budget: false,
              committed_usd: "3.5",
              window_start: "2026-11-01T00:00:00Z",
            },
            expires_at: "2026-11-16T12:00:00Z",
          },
          usage: [
            {
              day: "2026-11-15T00:00:00Z",
              requests: 4,
              input_tokens: 40,
              output_tokens: 10,
              estimated_usd: "0.0005",
              not_valued: 0,
              // What the budget counted for the same requests.
              budget_charge: { charged_usd: "0.0004", charged: 4, held: 0 },
            },
          ],
          truncated: false,
        },
      });
    });
    await page.goto("/customer-view#token=" + token);
    await expect(page.locator("h1")).toHaveAccessibleName("Usage of alice");
    await expect(page.getByLabel("Budget")).toContainText(
      "$3.5 of $20 / month",
    );
    await expect(page.getByLabel("Daily usage")).toContainText("$0.0005");
    await expect(
      page
        .getByLabel("Daily usage")
        .getByRole("columnheader", { name: "Charged against budget" }),
    ).toBeVisible();
    await expect(page.getByLabel("Daily usage")).toContainText("$0.0004");
    expect(seen).toEqual(["Bearer " + token]);
    // The token leaves the address bar at once.
    expect(new URL(page.url()).hash).toBe("");
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
}

test("an expired view link explains itself", async ({ page }) => {
  await page.route("**/customer-view", async (route) =>
    route.fulfill({ response: await page.request.get("/ui") }),
  );
  await page.route("**/v1/customer-view", (route) =>
    route.fulfill({ status: 401, json: {} }),
  );
  await page.goto("/customer-view#token=gwcv_" + "01".repeat(24));
  await expect(page.getByRole("alert")).toContainText(
    "invalid, expired or revoked",
  );
});

for (const [label, width] of [
  ["desktop", 1440],
  ["phone", 390],
])
  test(`customer usage shows what the budgets took (${label})`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await mockPortal(page, { budget: true });
    await open(page);
    await page.getByRole("button", { name: "Open acme-co" }).click();
    await page.getByLabel("Customer usage").locator("summary").click();
    await page.getByRole("button", { name: "Show usage" }).click();
    const usage = page.getByLabel("Customer usage");
    await expect(
      usage.getByRole("columnheader", { name: "Charged against budget" }),
    ).toBeVisible();
    await expect(usage).toContainText("$0.004");
    await expect(usage).toContainText("priced from the price book");
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });

// Several budget windows per level, member search and sort done by
// the server, daily usage per model on the organization page and usage by
// model, at the two reference widths.
for (const [label, width] of [
  ["desktop", 1440],
  ["phone", 390],
]) {
  test(`budget windows, member search and usage by model (${label})`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { writes, reads } = await mockPortal(page, { windows: true });
    await open(page);
    await page.getByLabel("Portal settings").locator("summary").click();
    await expect(page.getByLabel("Portal settings")).toContainText(
      "Register unknown organizations automaticallyYes, up to 100 per team, each capped at $200 / month, with profile default ($5 / month)",
    );
    await page.getByRole("button", { name: "Open acme-co" }).click();
    const detail = page.getByLabel("Organization detail");
    // Both windows of the member, each with its own committed spend.
    await expect(detail).toContainText("$0.4 of $1 / day · $3 of $5 / month");
    const search = detail.getByLabel("Member search");
    await expect(search.getByRole("status")).toHaveText("2 of 2 members");
    // The daily usage per model of the organization.
    const daily = detail.getByLabel("Daily usage by model");
    await daily.locator("summary").click();
    await expect(daily.getByRole("row")).toHaveCount(5);
    await expect(daily.getByRole("row").nth(1)).toContainText("2026-11-14");
    await expect(daily).toContainText("research-embedding");
    await expect(daily.getByRole("note")).toHaveCount(0);
    expect(
      reads.some(
        (r) =>
          r.startsWith("/customer-portal/usage?") &&
          r.includes("org=acme-co") &&
          r.includes("by=day%2Cmodel"),
      ),
    ).toBe(true);
    // Search by name: the server filters, the table follows.
    await search.getByLabel("Search members").fill("stone");
    await expect(search.getByRole("status")).toHaveText("1 of 2 members");
    await expect(
      detail.locator("table").first().getByRole("row", { name: /alice/ }),
    ).toHaveCount(0);
    await search.getByLabel("Search members").fill("");
    await search.getByLabel("Sort members by").selectOption("utilization");
    await search.getByLabel("Member order").selectOption("desc");
    await expect
      .poll(() =>
        reads.some(
          (r) =>
            r.includes("member_sort=utilization") &&
            r.includes("member_order=desc"),
        ),
      )
      .toBe(true);
    await expect(
      detail.locator("table").first().getByRole("row").nth(2),
    ).toContainText("bob");
    // A list that is not "amount/period" is reported, never sent.
    await detail
      .getByRole("button", { name: "Add or edit a customer record" })
      .click();
    await detail.getByLabel("ID", { exact: true }).fill("dora");
    await detail
      .locator("summary")
      .getByText("Budget period, windows and limits", { exact: true })
      .click();
    await detail.getByLabel("Record budget windows").fill("1 per day");
    await detail.getByRole("button", { name: "Save record" }).click();
    await expect(page.getByRole("alert")).toContainText("1/day, 5/month");
    expect(writes).toHaveLength(0);
    await detail.getByLabel("Record budget windows").fill("1/day, 5/month");
    await detail.getByRole("button", { name: "Save record" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].path).toBe(
      "/customer-portal/organizations/platform/acme-co/members/dora",
    );
    expect(writes[0].body.budgets).toEqual([
      { budget_usd: "1", budget_period: "day" },
      { budget_usd: "5", budget_period: "month" },
    ]);
    expect(writes[0].body.budget_usd).toBeUndefined();
    // An override names the window it replaces.
    await detail
      .getByRole("button", { name: "Member budget overrides", exact: true })
      .click();
    const override = formDialog(detail, "Member budget overrides");
    await override.getByLabel("Override member").selectOption("bob");
    await override.getByLabel("Override window").selectOption("month");
    await override.getByLabel("Override USD").fill("9");
    await override.getByRole("button", { name: "Set override" }).click();
    await expect.poll(() => writes.length).toBe(2);
    expect(writes[1].body.budget_period).toBe("month");
    // Another member has one window: the choice does not travel with it.
    await detail
      .getByRole("button", { name: "Member budget overrides", exact: true })
      .click();
    await override.getByLabel("Override member").selectOption("alice");
    await expect(override.getByLabel("Override window")).toHaveCount(0);
    await override.getByRole("button", { name: "Set override" }).click();
    await expect.poll(() => writes.length).toBe(3);
    expect(writes[2].body.budget_period).toBeUndefined();
    // Usage grouped by model.
    const usage = page.getByLabel("Customer usage");
    await usage.locator("summary").click();
    await usage.getByLabel("Group by").selectOption("model");
    await usage.getByRole("button", { name: "Show usage" }).click();
    await expect(
      usage.getByRole("columnheader", { name: "Model" }),
    ).toBeVisible();
    await expect(usage).toContainText("chat-default");
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
}

test("one budget per level without the windows flag", async ({ page }) => {
  await mockPortal(page);
  await open(page);
  await page.getByRole("button", { name: "Open acme-co" }).click();
  const detail = page.getByLabel("Organization detail");
  await expect(detail.getByLabel("Record budget windows")).toHaveCount(0);
  await expect(page.getByLabel("Organization budget windows")).toHaveCount(0);
  await expect(page.getByLabel("Portal settings")).toContainText(
    "Register unknown organizations automaticallyNo",
  );
});
