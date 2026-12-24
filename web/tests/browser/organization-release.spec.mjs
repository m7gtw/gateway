import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// An organization admin releases an unknown reservation of its own
// organization from My organization. The screen needs quota_finance,
// quota_manual_release and the quota_reservations:release permission; a
// reservation that holds a ceiling set above the organization is listed and
// cannot be selected.
const windows = [
  {
    subject: "team",
    subject_id: "team_acme_a",
    dimension: "month",
    window_start: "2026-11-01T00:00:00Z",
    amount: 5000000000,
    amount_usd: "0.005",
    open: true,
  },
];
const held = (id, extra = {}) => ({
  id,
  request_id: "request-" + id.slice(0, 12),
  organization_id: "org_acme",
  team_id: "team_acme_a",
  key_id: "key_acme_application_with_a_long_identifier",
  model: "chat-default",
  provider_id: "synthetic-openai",
  upstream_model: "text-synthetic",
  reserved_tokens: 5000,
  reserved_usd: "0.005",
  budget_applied: true,
  created_at: "2026-11-27T12:00:00Z",
  releasable: true,
  windows,
  ...extra,
});

async function mockOrgAdmin(page, { release = true } = {}) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    organizations: true,
    organization_admins: true,
    team_scoped_console: true,
    team_admin_console: true,
    identity_inventory: false,
    quota_management: true,
    quota_finance: true,
    quota_manual_release: true,
  });
  config.admin_role = "team_admin";
  config.admin_organization_id = "org_acme";
  config.can_manage = false;
  config.permissions = [
    "teams:read",
    "keys:read",
    "users:manage",
    "quotas:manage",
    "session:read",
    "config:read",
    ...(release ? ["quota_reservations:release"] : []),
  ];
  const own = {
    organization: { id: "org_acme", name: "Acme", teams: 1 },
    ceilings: {
      restricted: false,
      allowed_models: [],
      quota_policies: [],
      rate_policies: [],
      read_only: true,
    },
    teams: [{ id: "team_acme_a", name: "Acme apps" }],
    budgets: {
      quota_policies: [],
      quota_version: 7,
      base_fingerprint: "f".repeat(64),
      rate_policies: [],
      rate_read_only: [],
      configuration_version: 12,
      quota_management: true,
      rate_policy_management: false,
    },
    model_aliases: [],
  };
  // An earlier release whose provider charge arrived and was attested.
  const released = [
    {
      reservation_id: "c".repeat(32),
      operation_id: "release-earlier",
      team_id: "team_acme_a",
      model: "chat-default",
      provider_id: "synthetic-openai",
      reason: "No export at the time of the release",
      reserved_tokens: 5000,
      reserved_usd: "0.005",
      budget_applied: true,
      windows,
      actor: "usr_acme_admin",
      released_at: "2026-11-20T12:30:00Z",
      charge: {
        id: "charge-earlier",
        import_id: "statement_november",
        line_id: "line-1",
        charged_usd: "0.0031",
        windows: [],
        windows_applied: 5,
        windows_skipped: 1,
        actor: "usr_global_admin",
        request_id: "request-charge",
        applied_at: "2026-11-25T09:00:00Z",
      },
    },
  ];
  const writes = [];
  let version = 9;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = req.postDataJSON?.();
      writes.push({
        method: req.method(),
        path,
        body,
        csrf: req.headers()["x-csrf-token"],
      });
      if (path === "/quota-finance/release-unknown") {
        for (const id of body.reservation_ids)
          released.push({
            reservation_id: id,
            operation_id: body.id,
            team_id: "team_acme_a",
            model: "chat-default",
            provider_id: "synthetic-openai",
            reason: body.reason,
            reserved_tokens: 5000,
            reserved_usd: "0.005",
            budget_applied: true,
            windows,
            actor: "usr_acme_admin",
            released_at: "2026-11-27T12:30:00Z",
          });
        return route.fulfill({
          json: {
            id: body.id,
            version: ++version,
            released: released.filter((r) => r.operation_id === body.id),
            notice: "The provider may still have charged for these calls.",
          },
        });
      }
      return route.fulfill({ status: 200, json: {} });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/organization") data = own;
    else if (path === "/teams") data = { data: own.teams };
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/quota-finance/unknown-reservations") {
      const items = [
        held("a".repeat(32)),
        held("b".repeat(32), {
          releasable: false,
          blocked: "outside_organization",
        }),
      ].filter((i) => !released.some((r) => r.reservation_id === i.id));
      data = {
        items,
        total: items.length,
        limit: 50,
        offset: 0,
        version,
        confirmation: "RELEASE_UNKNOWN_PROVIDER_MAY_HAVE_CHARGED",
        max_per_release: 100,
        notice: "The provider may still have charged for these calls.",
      };
    } else if (path === "/quota-finance/manual-releases")
      data = { items: released, notice: "" };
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
    .getByRole("button", { name: "My organization", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Acme");
  return { writes };
}

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`the organization admin releases an unknown reservation at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height });
    const { writes } = await mockOrgAdmin(page);
    await page
      .locator("summary")
      .filter({ hasText: "Unknown reservations and manual releases" })
      .click();
    const panel = page.getByRole("region", { name: "Unknown reservations" });
    await expect(panel).toContainText("2 unknown reservations");
    // The one that holds a ceiling set from above is the global admin's.
    await expect(panel).toContainText(
      "Also holds a ceiling set above your organization",
    );
    await expect(
      panel.getByLabel("Select reservation " + "b".repeat(32)),
    ).toHaveCount(0);
    const submit = panel.getByRole("button", {
      name: /^Release \d+ selected$/,
    });
    await panel.getByLabel("Select reservation " + "a".repeat(32)).check();
    await panel
      .getByLabel(/^Reason/)
      .fill("Provider answered 400 after the request was sent");
    await expect(submit).toBeDisabled();
    await panel
      .getByLabel(/I understand that a release proves nothing/)
      .check();
    await submit.click();
    await expect(panel.getByRole("status")).toContainText(
      "Released 1 reservation. The provider may still have charged",
    );
    const sent = writes.find(
      (w) => w.path === "/quota-finance/release-unknown",
    );
    expect(sent.csrf).toBe("c");
    expect(sent.body).toMatchObject({
      version: 9,
      reason: "Provider answered 400 after the request was sent",
      confirmation: "RELEASE_UNKNOWN_PROVIDER_MAY_HAVE_CHARGED",
      reservation_ids: ["a".repeat(32)],
    });
    await expect(panel).toContainText("1 unknown reservation;");
    const trail = page.getByRole("region", { name: "Manual releases" });
    // The earlier release shows the charge that came back into the budget;
    // the new one has none yet.
    await expect(trail).toContainText("US$0.0031 charged");
    await expect(trail).toContainText("back in 5 open windows, 1 skipped");
    await expect(trail).toContainText("No charge attested");
    await expect(trail).toContainText("usr_acme_admin");
    await expect(trail).toContainText("400 after the request was sent");
  });
}

test("an organization admin without the permission has no release screen", async ({
  page,
}) => {
  await mockOrgAdmin(page, { release: false });
  await expect(
    page.getByRole("region", { name: "Unknown reservations" }),
  ).toHaveCount(0);
});
