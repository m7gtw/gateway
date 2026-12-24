import { openFold } from "./fixtures.mjs";
import { formDialog, openFormDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// (legal holds, audit retention, audit tamper evidence) and end-user
// deletion console page against a synthetic API that enforces the
// same contract rules.
const fingerprint = "c".repeat(64);
const basePolicy = {
  retain_days: 0,
  minimum_days: 365,
  maximum_days: 0,
  batch_size: 500,
  interval: "1h",
};
async function setup(
  page,
  {
    role = "admin",
    features = {},
    retention = {},
    mcpChain = "",
    providerErrors,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  Object.assign(
    config.features,
    {
      legal_holds: true,
      audit_retention: true,
      end_user_deletion: true,
      audit_tamper_evidence: true,
    },
    features,
  );
  config.client_source_metadata = { retention_days: 7, read: "global" };
  if (providerErrors !== undefined) config.provider_errors = providerErrors;
  if (role === "admin") config.permissions.push("retention:manage");
  else
    config.permissions = [
      "session:read",
      "config:read",
      "analytics:read",
      "models:read",
    ];
  let view = {
    audit_retention: { revision: 1 },
    base_fingerprint: fingerprint,
    base: { ...basePolicy },
    effective: { ...basePolicy },
    source: "yaml",
    version: 0,
    base_conflict: false,
    next_run_at: null,
    last_run_at: null,
    last_cutoff: null,
    last_skip: "",
    deleted_identity: 0,
    deleted_control: 0,
    total_deleted: 0,
    purged_through: null,
    active_legal_holds: 0,
    ...retention,
  };
  let holds = [];
  let jobs = [];
  // The chain verifies until the test marks a row as tampered.
  let tampered = false;
  let chain = {
    started: true,
    started_at: "2026-11-14T02:00:00Z",
    head_seq: 42,
    head_hash: "ab".repeat(32),
    sealed_at: "2026-11-14T03:00:00Z",
    anchor_seq: 0,
    anchor_hash: "0".repeat(64),
    unsealed: 3,
    last_verified_at: null,
    last_verify_status: "",
    last_verify_rows: 0,
    last_failure: null,
    checkpoints: [],
  };
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      method = request.method(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    const body = request.postData() ? JSON.parse(request.postData()) : null;
    requests.push({
      path,
      method,
      body,
      csrf: request.headers()["x-csrf-token"],
    });
    const active = () => holds.filter((h) => h.active).length;
    if (path === "/legal-holds" && method === "POST") {
      const hold = {
        id: "lh_" + String(holds.length + 1).padStart(32, "0"),
        reason: body.reason,
        reference: body.reference,
        placed_by: "user:admin",
        placed_at: "2026-11-14T03:00:00Z",
        released_at: null,
        active: true,
      };
      holds = [hold, ...holds];
      return route.fulfill({ status: 201, json: hold });
    }
    if (path.endsWith("/release") && method === "POST") {
      const id = path.split("/")[2];
      holds = holds.map((h) =>
        h.id === id
          ? {
              ...h,
              active: false,
              released_at: "2026-11-14T04:00:00Z",
              release_reason: body.reason,
            }
          : h,
      );
      return route.fulfill({ status: 204 });
    }
    if (path === "/audit-retention" && method === "PUT") {
      if (body.policy.minimum_days < view.base.minimum_days)
        return route.fulfill({
          status: 400,
          json: { error: { message: "below the YAML contract" } },
        });
      if (!body.confirm_delete_expired_audit && body.policy.retain_days > 0)
        return route.fulfill({
          status: 400,
          json: { error: { message: "confirmation required" } },
        });
      view = {
        ...view,
        effective: { ...body.policy },
        source: "console",
        version: view.version + 1,
      };
      return route.fulfill({ status: 204 });
    }
    if (path === "/end-user-deletions" && method === "POST") {
      if (active() > 0 && !body.dry_run)
        return route.fulfill({
          status: 409,
          json: { error: { message: "An active legal hold blocks deletion" } },
        });
      const counts = {
        usage_events: 3,
        durable_receipts: 3,
        content_captures: 1,
        eval_captures: 0,
        eval_annotations: 1,
        client_sources: 2,
        retained_quota_counters: 1,
        retained_budget_alerts: 1,
      };
      if (body.dry_run)
        return route.fulfill({
          json: {
            dry_run: true,
            counts,
            blocked_by_legal_hold: active() > 0,
          },
        });
      const job = {
        id: "eud_" + String(jobs.length + 1).padStart(32, "0"),
        team: body.team,
        state: "completed",
        requested_by: "user:admin",
        created_at: "2026-11-14T03:10:00Z",
        completed_at: "2026-11-14T03:10:01Z",
        counts,
        deferred_receipts: 0,
      };
      jobs = [job, ...jobs];
      return route.fulfill({ status: 201, json: job });
    }
    if (path === "/audit-chain/verify" && method === "POST") {
      const failure = tampered
        ? {
            kind: "altered",
            seq: 7,
            source: "control",
            row_id: 19,
            detail:
              "the row content or its position no longer matches its seal",
          }
        : null;
      chain = {
        ...chain,
        last_verified_at: "2026-11-14T03:05:00Z",
        last_verify_status: tampered ? "tampered" : "ok",
        last_verify_rows: tampered ? 6 : 42,
        last_failure: failure,
      };
      return route.fulfill({
        json: {
          status: chain.last_verify_status,
          verified_rows: chain.last_verify_rows,
          head_seq: 42,
          head_hash: chain.head_hash,
          anchor_seq: 0,
          anchor_hash: chain.anchor_hash,
          unsealed: 3,
          failure,
          verified_at: chain.last_verified_at,
          ...(mcpChain
            ? {
                mcp_executions: {
                  status: mcpChain,
                  verified_rows: mcpChain === "ok" ? 5 : 2,
                  head_seq: 5,
                  head_hash: "cd".repeat(32),
                  anchor_seq: 0,
                  anchor_hash: "00".repeat(32),
                  unsealed: 0,
                  open: 1,
                  failure:
                    mcpChain === "ok"
                      ? null
                      : {
                          kind: "missing",
                          seq: 3,
                          source: "mcp",
                          detail:
                            "a sealed MCP record is missing from the chain",
                        },
                  verified_at: chain.last_verified_at,
                },
              }
            : {}),
        },
      });
    }
    if (method !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "unexpected write" } },
      });
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/legal-holds"
              ? { holds, active: active() }
              : path === "/audit-chain"
                ? chain
                : path === "/audit-retention"
                  ? { ...view, active_legal_holds: active() }
                  : path === "/audit-retention/preview"
                    ? {
                        preserving: view.effective.retain_days === 0,
                        cutoff: null,
                        eligible_identity_sample: 0,
                        eligible_control_sample: 0,
                        sample_limit: 10000,
                        truncated: false,
                        blocked: active() > 0,
                        oldest: null,
                      }
                    : path === "/end-user-deletions"
                      ? { jobs }
                      : path === "/teams"
                        ? { items: fixtures.teams }
                        : { items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  const menu = page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Data governance", exact: true });
  return { requests, menu, nav, tamper: () => (tampered = true) };
}

async function noHorizontalScroll(page) {
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(1);
}

for (const width of [1440, 390])
  test(`legal hold and audit retention at ${width}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests, menu } = await setup(page);
    await menu.click();
    await expect(
      page.getByRole("heading", { name: "Data governance", exact: true }),
    ).toBeVisible();
    await expect(page.getByText("No hold is in force.")).toBeVisible();
    await page
      .getByRole("button", { name: "Place legal hold", exact: true })
      .click();
    await page.getByLabel("Hold reason").fill("Litigation 42");
    await page.getByLabel("Hold reference").fill("CASE-42");
    await page
      .getByRole("button", { name: "Save legal hold", exact: true })
      .click();
    await expect(page.getByText(/1 active hold:/)).toBeVisible();
    await expect(formDialog(page, "Place legal hold")).toHaveCount(0);
    await page
      .locator("summary")
      .filter({ hasText: /^Audit retention$/ })
      .click();
    await expect(
      page.getByText(/the audit purge is\s+suspended/),
    ).toBeVisible();
    const placed = requests.find(
      (r) => r.path === "/legal-holds" && r.method === "POST",
    );
    expect(placed.csrf).toBe("synthetic-csrf");
    expect(placed.body).toEqual({
      reason: "Litigation 42",
      reference: "CASE-42",
    });

    // Audit retention: a floor below the YAML contract is explained and
    // cannot be sent; a valid period needs the confirmation box.
    await page.getByRole("button", { name: "Edit audit retention" }).click();
    await page.getByLabel("Minimum days").fill("100");
    await expect(
      page.getByText("Minimum days cannot go below the YAML contract (365)."),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "Save audit retention" }),
    ).toBeDisabled();
    await page.getByLabel("Minimum days").fill("400");
    await page.getByLabel("Audit retain days").fill("500");
    await expect(
      page.getByRole("button", { name: "Save audit retention" }),
    ).toBeEnabled();
    await page
      .getByText(
        "I authorize irreversible deletion of administrative audit rows",
      )
      .click();
    await page.getByRole("button", { name: "Save audit retention" }).click();
    await expect(page.getByText("Audit retention saved.")).toBeVisible();
    await expect(
      page.getByRole("heading", { name: "Audit log: retaining 500 days" }),
    ).toBeVisible();
    const put = requests.find(
      (r) => r.path === "/audit-retention" && r.method === "PUT",
    );
    expect(put.body.policy.minimum_days).toBe(400);
    expect(put.body.confirm_delete_expired_audit).toBe(true);
    expect(put.body.base_fingerprint).toBe(fingerprint);

    await page.getByRole("button", { name: "Manage hold CASE-42" }).click();
    await page.getByRole("button", { name: "Release", exact: true }).click();
    await page.getByLabel("Release reason").fill("Case closed");
    await page.getByRole("button", { name: "Confirm release" }).click();
    await expect(page.getByText("Legal hold released.")).toBeVisible();
    await expect(page.getByText("No hold is in force.")).toBeVisible();
    await noHorizontalScroll(page);
    await page.screenshot({
      path: `test-results/evidence/governance/governance-${width}.png`,
      fullPage: true,
    });
  });

for (const width of [1440, 390])
  test(`end-user deletion dry run, confirmation and hold at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests, menu } = await setup(page);
    await menu.click();
    await openFold(page, "End-user deletion");
    await expect(
      page.getByRole("heading", { name: "End-user deletion", exact: true }),
    ).toBeVisible();
    await expect(page.getByText("No end-user deletions yet")).toBeVisible();
    const newRequest = page.getByRole("button", {
      name: "New deletion request",
      exact: true,
    });
    const editor = await openFormDialog(
      page,
      newRequest,
      "New deletion request",
    );
    const dryRun = editor.getByRole("button", { name: "Dry run", exact: true });
    const team = editor.getByLabel("Team ID", { exact: true });
    const endUser = editor.getByLabel("End user", { exact: true });
    await expect(dryRun).toBeDisabled();
    await team.fill("platform");
    await endUser.fill("alice@example.test");
    await dryRun.click();
    await expect(
      page.getByText("3 request-log rows match in team platform."),
    ).toBeVisible();
    await expect(
      page.getByText("Budget counters (kept, financial)"),
    ).toBeVisible();
    await expect(
      page.getByText("Budget alerts (kept, financial)"),
    ).toBeVisible();
    const del = editor.getByRole("button", { name: "Delete end-user data" });
    await expect(del).toBeDisabled();
    // Editing the subject discards the reviewed counts.
    await endUser.fill("alice@example.tes");
    await expect(del).toHaveCount(0);
    await endUser.fill("alice@example.test");
    await dryRun.click();
    await editor
      .getByRole("checkbox", {
        name: /^I authorize irreversible erasure of this end user/,
      })
      .check();
    await del.click();
    await expect(editor).toHaveCount(0);
    await expect(page.getByText(/Deletion eud_0+1: Completed/)).toBeVisible();
    await expect(page.getByRole("cell", { name: "Completed" })).toBeVisible();
    const posts = requests.filter(
      (r) => r.path === "/end-user-deletions" && r.method === "POST",
    );
    expect(posts.map((r) => r.body)).toEqual([
      { team: "platform", end_user: "alice@example.test", dry_run: true },
      { team: "platform", end_user: "alice@example.test", dry_run: true },
      { team: "platform", end_user: "alice@example.test", confirm: true },
    ]);
    expect(posts.every((r) => r.csrf === "synthetic-csrf")).toBe(true);
    // The job list never shows the erased value.
    await expect(
      page.locator(".governance-table").getByText("alice@example.test"),
    ).toHaveCount(0);
    // A legal hold blocks the next request.
    const hold = await openFormDialog(
      page,
      page.getByRole("button", { name: "Place legal hold", exact: true }),
      "Place legal hold",
    );
    await hold.getByLabel("Hold reason").fill("Preserve");
    await hold
      .getByRole("button", { name: "Save legal hold", exact: true })
      .click();
    await expect(hold).toHaveCount(0);
    await openFormDialog(page, newRequest, "New deletion request");
    await team.fill("platform");
    await endUser.fill("bob");
    await dryRun.click();
    await expect(
      editor
        .getByRole("alert")
        .getByText("An active legal hold blocks deletion."),
    ).toBeVisible();
    await expect(del).toHaveCount(0);
    await noHorizontalScroll(page);
    await page.screenshot({
      path: `test-results/evidence/deletion/end-user-deletion-${width}.png`,
      fullPage: true,
    });
  });

for (const width of [1440, 390])
  test(`audit tamper evidence indicator and verification at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests, menu, tamper } = await setup(page);
    await menu.click();
    await page
      .locator("summary")
      .filter({ hasText: /^Audit tamper evidence$/ })
      .click();
    const section = page.getByRole("region", { name: "Audit tamper evidence" });
    await expect(section.getByLabel("Audit chain state")).toHaveText(
      "Not verified yet",
    );
    await expect(section.getByText("ab".repeat(32))).toBeVisible();
    await section.getByRole("button", { name: "Verify now" }).click();
    await expect(section.getByText("Verified 42 sealed rows.")).toBeVisible();
    await expect(section.getByLabel("Audit chain state")).toContainText(
      "Verified",
    );
    tamper();
    await section.getByRole("button", { name: "Verify now" }).click();
    await expect(section.getByRole("alert")).toContainText(
      "Position 7 (altered, control row 19)",
    );
    await expect(section.getByLabel("Audit chain state")).toContainText(
      "Tampering detected",
    );
    const verifies = requests.filter((r) => r.path === "/audit-chain/verify");
    expect(verifies.length).toBe(2);
    expect(verifies.every((r) => r.csrf === "synthetic-csrf")).toBe(true);
    await noHorizontalScroll(page);
    await page.screenshot({
      path: `test-results/evidence/governance/audit-chain-${width}.png`,
      fullPage: true,
    });
  });

test("a broken audit chain explains the stopped purge", async ({ page }) => {
  const { menu } = await setup(page, {
    retention: { last_skip: "chain_broken" },
  });
  await menu.click();
  await page
    .locator("summary")
    .filter({ hasText: /^Audit retention$/ })
    .click();
  await expect(
    page.getByText("Skipped: audit chain does not verify"),
  ).toBeVisible();
  const alert = page
    .getByRole("alert")
    .filter({ hasText: "Run a verification" });
  await expect(alert).toBeVisible();
  await alert
    .getByRole("button", { name: "Why audit retention stopped" })
    .click();
  await expect(alert.getByRole("tooltip")).toContainText(
    "keeps them as evidence",
  );
});

test("client address retention and readers show as read-only settings", async ({
  page,
}) => {
  const { menu } = await setup(page, {
    features: { client_source_metadata: true },
  });
  await menu.click();
  await page
    .locator("summary")
    .filter({ hasText: /^Client addresses$/ })
    .click();
  const section = page.getByRole("region", {
    name: "Client address retention",
  });
  await expect(section).toContainText("kept 7 days");
  await expect(section).toContainText("Only global administrator and viewer");
  await expect(section).toContainText("Restart required to change");
});

for (const width of [1440, 390])
  test(`provider error redaction shows the field names at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { menu } = await setup(page, {
      providerErrors: {
        credential_field_names: [
          "password",
          "connectionstring",
          "subscriptionkey",
          "x".repeat(64),
        ],
        source: "default",
      },
    });
    await menu.click();
    await page
      .locator("summary")
      .filter({ hasText: /^Provider error redaction$/ })
      .click();
    const section = page.getByRole("region", {
      name: "Provider error redaction",
    });
    await expect(section).toContainText("these 4 names");
    await expect(section).toContainText(
      "security.provider_errors.credential_field_names",
    );
    await expect(section).toContainText("Restart required to change");
    await expect(section.locator("code")).toHaveCount(4);
    await noHorizontalScroll(page);
  });

test("an empty name list reads as off", async ({ page }) => {
  const { menu } = await setup(page, {
    providerErrors: { credential_field_names: [], source: "yaml" },
  });
  await menu.click();
  await page
    .locator("summary")
    .filter({ hasText: /^Provider error redaction$/ })
    .click();
  const section = page.getByRole("region", {
    name: "Provider error redaction",
  });
  await expect(section).toContainText("Redaction by field name is off");
  await expect(section).toContainText("set in the YAML");
  await expect(section.locator("code")).toHaveCount(0);
});

test("audit tamper evidence is hidden when its flag is off", async ({
  page,
}) => {
  const { menu } = await setup(page, {
    features: { audit_tamper_evidence: false },
  });
  await menu.click();
  await expect(
    page.getByRole("region", { name: "Audit tamper evidence" }),
  ).toHaveCount(0);
});

test("data governance is hidden from non-admin roles", async ({ page }) => {
  const { menu } = await setup(page, { role: "viewer" });
  await expect(menu).toHaveCount(0);
});

test("data governance is hidden when every flag is off", async ({ page }) => {
  const { menu } = await setup(page, {
    features: {
      legal_holds: false,
      audit_retention: false,
      end_user_deletion: false,
      audit_tamper_evidence: false,
    },
  });
  await expect(menu).toHaveCount(0);
});

for (const chainState of ["ok", "tampered"])
  test(`verification reports the MCP execution chain (${chainState})`, async ({
    page,
  }) => {
    const { menu } = await setup(page, { mcpChain: chainState });
    await menu.click();
    await page
      .locator("summary")
      .filter({ hasText: /^Audit tamper evidence$/ })
      .click();
    const section = page.getByRole("region", { name: "Audit tamper evidence" });
    await section.getByRole("button", { name: "Verify now" }).click();
    await expect(section.getByRole("status").first()).toContainText(
      chainState === "ok"
        ? "Verified 42 sealed rows. MCP execution trail: verified 5 sealed records (1 still open)."
        : "MCP execution trail: tampering detected at position 3: a sealed MCP record is missing from the chain.",
    );
  });
