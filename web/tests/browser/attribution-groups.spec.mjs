import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Governed attribution groups: coverage, spend rows, versioned
// publication with CAS and the viewer's read-only state.
const snapshot = {
  version: 2,
  source: "console",
  fingerprint: "a".repeat(64),
  policy: {
    groups: [{ id: "support-bot", kind: "application", team_id: "platform" }],
    rules: [
      {
        id: "support-keys",
        group: "support-bot",
        precedence: 10,
        key_ids: ["k1"],
      },
    ],
    teams: [
      {
        team_id: "platform",
        unmatched: "default_group",
        default_group: "support-bot",
      },
    ],
  },
  created_at: "2026-11-14T10:00:00Z",
  base_fingerprint: "b".repeat(64),
  base_differs: true,
  group_kinds: ["application", "harness", "repository", "custom"],
};

async function mockGroups(
  page,
  { role = "admin", enabled = true, budget = false } = {},
) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.features.attribution_groups = enabled;
  config.features.usage_analytics = true;
  config.permissions = [
    ...(config.permissions ?? []),
    "quotas:read",
    ...(role === "admin" ? ["quotas:manage"] : []),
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
      return route.fulfill({
        json: { ...snapshot, version: snapshot.version + 1 },
      });
    }
    let data;
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/attribution-groups") data = snapshot;
    else if (path === "/attribution-groups/versions")
      data = {
        items: [
          {
            version: 2,
            source: "console",
            fingerprint: "a",
            groups: 1,
            rules: 1,
            teams: 1,
            actor: "bootstrap_admin",
            request_id: "r",
            created_at: "2026-11-14T10:00:00Z",
          },
          {
            version: 1,
            source: "yaml",
            fingerprint: "b",
            groups: 1,
            rules: 0,
            teams: 0,
            actor: "gateway_boot",
            request_id: "",
            created_at: "2026-11-13T10:00:00Z",
          },
        ],
      };
    else if (path === "/attribution-groups/report")
      data = {
        from: "2026-10-15T00:00:00Z",
        to: "2026-11-14T00:00:00Z",
        truncated: false,
        coverage: {
          events: 10,
          by_rule: 6,
          team_default: 0,
          unmatched: 1,
          not_evaluated: 3,
          versions: [1, 2],
        },
        groups: [
          {
            team: "platform",
            group: "support-bot",
            source: "rule",
            requests: 6,
            input_tokens: 600,
            output_tokens: 60,
            estimated_usd: "0.0012",
            ...(budget
              ? { budget_charge: { charged_usd: "0.001", charged: 5, held: 1 } }
              : {}),
            valued_known: 5,
            valued_partial: 0,
            valued_unknown: 1,
            not_valued: 0,
            rule_versions: 2,
          },
          {
            team: "platform",
            group: "",
            source: "unmatched",
            requests: 1,
            input_tokens: 10,
            output_tokens: 1,
            estimated_usd: "0",
            valued_known: 0,
            valued_partial: 0,
            valued_unknown: 0,
            not_valued: 1,
            rule_versions: 1,
          },
        ],
      };
    else data = { data: [], items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { writes };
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
    .getByRole("button", { name: "Attribution groups", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Attribution groups",
  );
}

test("attribution groups show coverage, spend and publish a new version with CAS", async ({
  page,
}) => {
  const { writes } = await mockGroups(page);
  await open(page);
  const coverage = page.getByLabel("Attribution coverage");
  await expect(coverage).toContainText("10 events");
  await expect(coverage).toContainText("By rule: 6 (60%)");
  await expect(coverage).toContainText("Not evaluated: 3 (30%)");
  const table = page.getByRole("table", { name: "Spend by attribution group" });
  await expect(table.getByRole("row")).toHaveCount(3);
  await expect(table).toContainText("(unattributed)");
  await page
    .locator("summary")
    .getByText("Version history", { exact: true })
    .click();
  await expect(
    page
      .getByRole("table", { name: "Attribution rule versions" })
      .getByRole("row"),
  ).toHaveCount(3);
  await page
    .locator("summary")
    .getByText("Rules and team defaults", { exact: true })
    .click();
  await expect(page.getByText("Differs from the YAML base")).toBeVisible();
  const rules = page.getByRole("table", { name: "Attribution rules in force" });
  await expect(rules).toContainText("10");
  await expect(rules).toContainText("support-keys");
  await expect(rules).toContainText("k1");
  await expect(rules).toContainText("any model");
  const defaults = page.getByRole("table", {
    name: "Attribution team defaults",
  });
  await expect(defaults).toContainText("default_group");
  await expect(defaults).toContainText("support-bot");
  await page.getByRole("button", { name: "Edit rules" }).click();
  const editor = page.getByRole("textbox", {
    name: "Attribution rules JSON",
    exact: true,
  });
  await editor.fill('{"groups":[],"rules":[],"teams":[]}');
  // Every time the editor turns editable again is recorded: after a publish
  // it must stay locked until the reload has put the saved version in it,
  // or what is typed in between is overwritten (a flake on a slow runner).
  // Each record is one change, even when several land before the observer
  // runs; a record whose old value is set is a removal of "disabled".
  await editor.evaluate((node) => {
    window.__editorUnlocks = 0;
    new MutationObserver((records) => {
      for (const record of records)
        if (record.oldValue !== null) window.__editorUnlocks++;
    }).observe(node, {
      attributes: true,
      attributeFilter: ["disabled"],
      attributeOldValue: true,
    });
  });
  const reloaded = page.waitForResponse((response) =>
    response.url().includes("/attribution-groups/report"),
  );
  await page.getByRole("button", { name: "Publish new version" }).click();
  await expect.poll(() => writes.length).toBe(1);
  await reloaded;
  await expect(editor).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Edit rules" })).toBeEnabled();
  expect(await page.evaluate(() => window.__editorUnlocks)).toBe(0);
  expect(writes[0]).toEqual({
    method: "PUT",
    path: "/attribution-groups",
    body: { version: 2, policy: { groups: [], rules: [], teams: [] } },
  });
  await page.getByRole("button", { name: "Edit rules" }).click();
  await editor.fill("not json");
  await page.getByRole("button", { name: "Publish new version" }).click();
  await expect(page.getByRole("alert")).toContainText(
    "groups, rules and teams",
  );
  expect(writes.length).toBe(1);
});

test("viewers read attribution groups without publishing, and the page is hidden when disabled", async ({
  page,
}) => {
  await mockGroups(page, { role: "viewer" });
  await open(page);
  await expect(page.getByRole("button", { name: "Edit rules" })).toHaveCount(0);
  await page
    .locator("summary")
    .getByText("Rules and team defaults", { exact: true })
    .click();
  await page
    .locator("summary")
    .getByText("Effective rules JSON", { exact: true })
    .click();
  await expect(
    page.getByLabel("Effective attribution rules JSON"),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Publish new version" }),
  ).toHaveCount(0);
  await expect(
    page.getByText("Publishing requires a global administrator."),
  ).toBeVisible();
});

test("attribution groups menu is absent when the flag is off", async ({
  page,
}) => {
  await mockGroups(page, { enabled: false });
  await page.locator(".app-shell").waitFor();
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Attribution groups", exact: true }),
  ).toHaveCount(0);
});

test("attribution groups show the budget charge beside the estimate", async ({
  page,
}) => {
  await mockGroups(page, { budget: true });
  await open(page);
  const table = page.getByRole("table", { name: "Spend by attribution group" });
  await expect(
    table.getByRole("columnheader", { name: "Charged against budget" }),
  ).toBeVisible();
  await expect(table).toContainText("0.001 (+1 held)");
  const heading = page.getByRole("heading", {
    name: "Spend by group (last 30 days)",
  });
  await heading.getByRole("button", { name: "More information" }).click();
  await expect(
    heading
      .getByRole("tooltip")
      .filter({ hasText: "known price book valuations" }),
  ).toBeVisible();
});

test("attribution groups have no budget column without budget_charge_reports", async ({
  page,
}) => {
  await mockGroups(page);
  await open(page);
  const table = page.getByRole("table", { name: "Spend by attribution group" });
  await expect(table.getByRole("row")).toHaveCount(3);
  await expect(
    table.getByRole("columnheader", { name: "Charged against budget" }),
  ).toHaveCount(0);
});
