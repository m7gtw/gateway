import { test, expect } from "./audited.mjs";
import { setupQuotas } from "./quota-fixture.mjs";
import { openFold } from "./fixtures.mjs";
const report = (version = 4) => ({
  version,
  currency: "USD",
  trust: "operator_attested_export",
  invoice_coverage: "not_verified",
  total_lines: 2,
  matched_lines: 1,
  unmatched_lines: 0,
  aggregate_lines: 1,
  charges_usd: "1.2",
  credits_usd: "-0.1",
  taxes_usd: "0",
  adjustments_usd: "0",
  net_usd: "1.1",
  linked_estimated_usd: "0.00002",
  imports: [
    {
      id: "synthetic_statement",
      source: "provider_export",
      account_id: "synthetic_account",
      coverage: "partial",
      source_sha256: "a".repeat(64),
      fingerprint: "b".repeat(64),
    },
  ],
  lines: [
    {
      import_id: "synthetic_statement",
      id: "line_one",
      provider_id: "synthetic-openai",
      connection: "c".repeat(64),
      upstream_model: "text-synthetic",
      inference_id: "a".repeat(32),
      kind: "charge",
      amount_usd: "1.2",
      match_state: "matched",
    },
    {
      import_id: "synthetic_statement",
      id: "credit_one",
      provider_id: "synthetic-openai",
      connection: "c".repeat(64),
      upstream_model: "text-synthetic",
      inference_id: "",
      kind: "credit",
      amount_usd: "-0.1",
      match_state: "aggregate",
    },
  ],
  has_more: false,
});
const heldWindows = [
  {
    subject: "team",
    subject_id: "synthetic-team-with-a-long-identifier",
    dimension: "month",
    window_start: "2026-11-01T00:00:00Z",
    amount: 5000000000,
    amount_usd: "0.005",
    open: true,
  },
  {
    subject: "team",
    subject_id: "synthetic-team-with-a-long-identifier",
    dimension: "tokens",
    window_start: "2026-11-27T12:00:00Z",
    amount: 5000,
    open: false,
  },
];
const held = (id, extra = {}) => ({
  id,
  request_id: "request-" + id.slice(0, 12),
  organization_id: "org_synthetic",
  team_id: "synthetic-team-with-a-long-identifier",
  key_id: "synthetic-key-with-a-long-identifier",
  model: "public-model-alias",
  provider_id: "synthetic-openai",
  upstream_model: "text-synthetic",
  reserved_tokens: 5000,
  reserved_usd: "0.005",
  budget_applied: true,
  created_at: "2026-11-27T12:00:00Z",
  releasable: true,
  windows: heldWindows,
  ...extra,
});
const unknownPage = (version, released) => {
  const items = [
    held("1".repeat(32)),
    held("2".repeat(32)),
    held("3".repeat(32), {
      releasable: false,
      blocked: "measurement_available",
    }),
  ].filter((item) => !released.some((r) => r.reservation_id === item.id));
  return {
    items,
    total: items.length,
    limit: 50,
    offset: 0,
    version,
    confirmation: "RELEASE_UNKNOWN_PROVIDER_MAY_HAVE_CHARGED",
    max_per_release: 100,
    notice: "The provider may still have charged for these calls.",
  };
};
const releaseRow = (id, reason) => ({
  reservation_id: id,
  operation_id: "release-synthetic",
  team_id: "synthetic-team-with-a-long-identifier",
  model: "public-model-alias",
  provider_id: "synthetic-openai",
  reason,
  reserved_tokens: 5000,
  reserved_usd: "0.005",
  budget_applied: true,
  windows: heldWindows,
  actor: "usr_synthetic_admin",
  released_at: "2026-11-27T12:30:00Z",
});
async function setup(page, { role = "admin", conflict = false } = {}) {
  const fixture = await setupQuotas(page, { role });
  let version = 4;
  const writes = [];
  const released = [];
  const reads = [];
  // Feature flag update uses the fixture's synthetic React state; no production
  // test hook or privileged endpoint is introduced.
  await page.evaluate(() => {
    const node = document.querySelector(".content");
    let f = node[Object.keys(node).find((k) => k.startsWith("__reactFiber$"))];
    while (f) {
      let h = f.memoizedState;
      while (h && typeof h === "object") {
        const v = h.memoizedState;
        if (v?.features?.quota_management !== undefined && h.queue?.dispatch) {
          h.queue.dispatch({
            ...v,
            features: {
              ...v.features,
              quota_finance: true,
              quota_manual_release: true,
            },
            permissions:
              v.admin_role === "admin"
                ? [...v.permissions, "quota_reservations:release"]
                : v.permissions,
          });
          return;
        }
        h = h.next;
      }
      f = f.return;
    }
    throw Error("synthetic config not found");
  });
  await page.route("**/api/v1/admin/quota-finance/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.split("/quota-finance/")[1];
    if (req.method() !== "GET") {
      writes.push({
        path,
        body: JSON.parse(req.postData()),
        raw: req.postData(),
        csrf: req.headers()["x-csrf-token"],
      });
      if (path === "release-unknown" && !conflict) {
        const body = JSON.parse(req.postData());
        for (const id of body.reservation_ids)
          released.push(releaseRow(id, body.reason));
        return route.fulfill({
          json: {
            id: body.id,
            version: ++version,
            released,
            notice: "The provider may still have charged for these calls.",
          },
        });
      }
      return route.fulfill(
        conflict
          ? {
              status: 409,
              json: {
                error: { message: "Synthetic finance version conflict" },
              },
            }
          : { json: { version: ++version } },
      );
    }
    if (path.startsWith("unknown-reservations")) {
      reads.push(new URL(req.url()).search);
      return route.fulfill({ json: unknownPage(version, released) });
    }
    if (path.startsWith("manual-releases"))
      return route.fulfill({ json: { items: released, notice: "" } });
    return route.fulfill({
      json:
        path === "report"
          ? report(version)
          : path === "evidence"
            ? {
                measurement_available: true,
                measurement_fingerprint: "e".repeat(64),
                state: "unknown",
              }
            : path === "retention"
              ? {
                  version,
                  retain_days: 90,
                  limit: 500,
                  cutoff: "2026-07-01T00:00:00Z",
                  fingerprint: "f".repeat(64),
                  eligible: 2,
                  unknown_preserved: 3,
                  reserved_preserved: 1,
                  archive_total: 5,
                  confirmation: "ARCHIVE_TERMINAL_LEDGER",
                }
              : { items: [] },
    });
  });
  await page
    .getByRole("tab", { name: "Finance & reconciliation", exact: true })
    .click();
  await expect(
    page.getByRole("heading", {
      name: "Provider billing & reconciliation",
      exact: true,
    }),
  ).toBeVisible();
  const totals = await openFold(page, "Imported billing totals");
  await expect(totals.getByText("US$1.1", { exact: true })).toBeVisible();
  return { ...fixture, writes, reads, advance: () => version++ };
}
test("finance import freezes version, preserves raw JSON for server validation and reports conflicts", async ({
  page,
}) => {
  const { writes, advance } = await setup(page, { conflict: true });
  const raw = '{"id":"one","id":"two","amount_usd":"0.000001"}';
  await page.getByLabel("Billing statement JSON").fill(raw);
  advance();
  await page
    .getByRole("button", { name: "Refresh report", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Import statement", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "Synthetic finance version conflict",
  );
  expect(writes[0].body.version).toBe(4);
  expect(writes[0].raw).toContain('"id":"one","id":"two"');
  expect(writes[0].csrf).toBe("synthetic-csrf");
});
test("finance evidence lookup and archival require explicit server evidence and preview confirmation", async ({
  page,
}) => {
  const { writes } = await setup(page);
  await page
    .getByLabel("Reconciliation ID", { exact: true })
    .fill("recover_synthetic");
  await page
    .getByLabel("Internal reservation ID", { exact: true })
    .fill("a".repeat(32));
  await page
    .getByRole("button", { name: "Look up server evidence", exact: true })
    .click();
  await expect(
    page.getByLabel("Measurement SHA256", { exact: true }),
  ).toHaveValue("e".repeat(64));
  await page
    .getByRole("button", { name: "Verify evidence & reconcile", exact: true })
    .click();
  await expect(page.getByRole("status")).toContainText(
    "validated server measurement",
  );
  expect(writes[0].body.measurement_fingerprint).toBe("e".repeat(64));
  await page
    .getByRole("button", { name: "Preview archival", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Confirm archival", exact: true }),
  ).toBeDisabled();
  await page
    .getByLabel(
      "Archive this exact preview; preserve all financial history and unresolved reservations.",
    )
    .check();
  await page
    .getByRole("button", { name: "Confirm archival", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body.preview.fingerprint).toBe("f".repeat(64));
  expect(writes[1].body.confirmation).toBe("ARCHIVE_TERMINAL_LEDGER");
});
test("finance viewer has full read-only dataset and no attestation or import controls", async ({
  page,
}) => {
  await setup(page, { role: "viewer" });
  await expect(
    page.getByRole("button", { name: "Import statement", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", {
      name: "Attest & reconcile USD only",
      exact: true,
    }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: "Preview archival", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Confirm archival", exact: true }),
  ).toHaveCount(0);
});
test("finance narrow viewport keeps forms and tables contained", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setup(page);
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  await expect(page.getByLabel("Billing statement JSON")).toBeVisible();
});

test("an administrator releases unknown reservations with a written reason", async ({
  page,
}) => {
  const { writes } = await setup(page);
  const panel = page.getByRole("region", { name: "Unknown reservations" });
  await expect(panel).toContainText("3 unknown reservations");
  await expect(panel).toContainText("Nothing is released automatically");
  // A reservation with a measurement is not selectable, and says why.
  await expect(
    panel.getByLabel("Select reservation " + "3".repeat(32)),
  ).toHaveCount(0);
  await expect(panel).toContainText("Has a validated measurement");
  const submit = panel.getByRole("button", { name: /^Release \d+ selected$/ });
  await expect(submit).toBeDisabled();
  await panel.getByLabel("Select reservation " + "1".repeat(32)).check();
  await panel.getByLabel("Select reservation " + "2".repeat(32)).check();
  // Selected is not enough: a reason and the acknowledgement are required.
  await expect(submit).toBeDisabled();
  await panel.getByLabel(/^Reason/).fill("too short");
  await panel.getByLabel(/I understand that a release proves nothing/).check();
  await expect(submit).toBeDisabled();
  await panel
    .getByLabel(/^Reason/)
    .fill("Vertex stream cut before its fix; no native ID to reconcile");
  await expect(submit).toHaveText("Release 2 selected");
  await submit.click();
  await expect(panel.getByRole("status").first()).toContainText(
    "Released 2 reservations. The provider may still have charged",
  );
  const sent = writes.find((w) => w.path === "release-unknown");
  expect(sent.csrf).toBe("synthetic-csrf");
  expect(sent.body).toMatchObject({
    version: 4,
    reason: "Vertex stream cut before its fix; no native ID to reconcile",
    confirmation: "RELEASE_UNKNOWN_PROVIDER_MAY_HAVE_CHARGED",
    reservation_ids: ["1".repeat(32), "2".repeat(32)],
  });
  expect(sent.body.id).toMatch(/^release-[a-z0-9]+-[a-z0-9]+$/);
  await expect(panel).toContainText("1 unknown reservation;");
  const trail = page.getByRole("region", { name: "Manual releases" });
  await expect(trail).toContainText("usr_synthetic_admin");
  await expect(trail).toContainText("no native ID to reconcile");
});

test("a role without the release permission does not see the release screen", async ({
  page,
}) => {
  await setup(page, { role: "viewer" });
  await expect(
    page.getByRole("region", { name: "Unknown reservations" }),
  ).toHaveCount(0);
});

test("a refused release stays on the screen and the filters reach the server", async ({
  page,
}) => {
  const { writes, reads } = await setup(page, { conflict: true });
  const panel = page.getByRole("region", { name: "Unknown reservations" });
  await expect(panel).toContainText("3 unknown reservations");
  // The global administrator filters by organization too.
  await panel.getByLabel("Organization ID").fill("org_synthetic");
  await panel.getByLabel("Provider ID").fill("synthetic-openai");
  await panel.getByRole("button", { name: "Apply filters" }).click();
  await expect
    .poll(() => reads.at(-1))
    .toContain("organization_id=org_synthetic");
  expect(reads.at(-1)).toContain("provider_id=synthetic-openai");
  expect(reads.at(-1)).toContain("limit=50");
  await expect(panel).toContainText("Organization org_synthetic");
  await panel.getByLabel("Select reservation " + "1".repeat(32)).check();
  const reason = panel.getByLabel(/^Reason/);
  await reason.fill("Provider answered 400 after the request was sent");
  await panel.getByLabel(/I understand that a release proves nothing/).check();
  const before = reads.length;
  await panel.getByRole("button", { name: "Release 1 selected" }).click();
  // The list reloads after the refusal, and the refusal is still shown.
  await expect.poll(() => reads.length).toBeGreaterThan(before);
  await expect(panel.getByRole("alert")).toContainText(
    "Nothing was released: Synthetic finance version conflict",
  );
  expect(writes.filter((w) => w.path === "release-unknown")).toHaveLength(1);
  // What the administrator typed is kept for the next attempt.
  await expect(reason).toHaveValue(
    "Provider answered 400 after the request was sent",
  );
  await expect(
    panel.getByLabel("Select reservation " + "1".repeat(32)),
  ).toBeChecked();
});
