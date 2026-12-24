import { openFormDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

// Policies list, template apply, policy editor and simulator.
const templates = [
  {
    id: "lgpd-pii",
    name: "LGPD personal data",
    description: "Masks.",
    guardrails: [{ id: "tpl-pii-mask", name: "PII mask (LGPD)" }],
    available: true,
  },
  {
    id: "content-safety",
    name: "Content safety",
    description: "Moderation.",
    guardrails: [
      { id: "tpl-content-safety", name: "Content safety (moderation)" },
    ],
    available: false,
    needs: "A moderations alias",
  },
];

async function open(page, { manage = true } = {}) {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.guardrails = true;
  config.features.guardrail_management = true;
  config.features.guardrail_policies = true;
  config.permissions = [...config.permissions, "guardrails:read"];
  if (manage) config.permissions.push("guardrails:manage");
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        method: req.method(),
        path,
        body: req.postDataJSON(),
        csrf: req.headers()["x-csrf-token"],
      });
      if (path === "/guardrail-policies/simulate")
        return route.fulfill({
          json: {
            policies: ["base"],
            steps: [
              {
                guardrail: "secrets",
                active: true,
                reason: "added by policy",
                policy: "base",
              },
              {
                guardrail: "pii",
                active: false,
                reason: "removed by policy",
                policy: "base",
              },
            ],
            run: { verdict: "blocked", triggered_by: "secrets", results: [] },
          },
        });
      return route.fulfill({ json: { version: 4 } });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/guardrails"
            ? {
                version: 3,
                detectors: ["email"],
                data: [
                  {
                    id: "pii",
                    name: "PII",
                    mode: "mask",
                    detectors: ["email"],
                    disabled: false,
                    source: "yaml",
                    declared: true,
                  },
                  {
                    id: "secrets",
                    name: "Secrets",
                    mode: "block",
                    detectors: ["secret_key"],
                    disabled: false,
                    default_on: false,
                    source: "console",
                    declared: false,
                  },
                ],
              }
            : path === "/guardrail-policies"
              ? {
                  version: 3,
                  templates,
                  data: [
                    {
                      id: "base",
                      name: "Base",
                      guardrails: ["secrets"],
                      remove: ["pii"],
                      teams: ["blue"],
                      source: "console",
                    },
                  ],
                }
              : path === "/analytics"
                ? fixtures.report
                : { data: [], items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await page.getByRole("button", { name: "Guardrails", exact: true }).click();
  await openFold(page.locator(".content"), "Policies");
  return writes;
}

test("policies, templates, editor and simulator", async ({ page }) => {
  const writes = await open(page);
  const policies = page.getByRole("region", { name: "Policies" });
  await expect(policies).toContainText("Adds Secrets · removes PII");
  await expect(policies).toContainText("Attached to team blue");
  const cards = page.getByLabel("Policy templates");
  await expect(
    cards.locator("article", { hasText: "Content safety" }),
  ).toContainText("Needs A moderations alias");
  await expect(
    page.getByRole("button", { name: "Apply Content safety" }),
  ).toHaveCount(0);
  const lgpd = cards.locator("article", { hasText: "LGPD personal data" });
  await lgpd.getByLabel("Attach to teams", { exact: true }).fill("blue, green");
  await lgpd.getByRole("button", { name: "Apply LGPD personal data" }).click();
  await expect(
    page.getByRole("status").filter({ hasText: "applied" }),
  ).toBeVisible();
  const editor = await openFormDialog(
    page,
    policies.getByRole("button", { name: "New policy", exact: true }),
    "New policy",
  );
  await editor.getByLabel("ID", { exact: true }).fill("strict");
  await editor.getByLabel("Name", { exact: true }).fill("Strict");
  await editor.getByLabel("Inherits").selectOption("base");
  await editor.getByRole("group", { name: "Adds" }).getByLabel("PII").check();
  await editor.getByLabel(/Attach to keys/).pressSequentially("key-1, *");
  await editor.getByRole("button", { name: "Save policy" }).click();
  await expect(editor).toHaveCount(0);
  const simulator = page.getByRole("region", { name: "Simulate", exact: true });
  await simulator.getByLabel("Team", { exact: true }).fill("blue");
  await simulator.getByLabel("Model", { exact: true }).fill("public");
  await simulator.getByRole("button", { name: "Simulate" }).click();
  const result = simulator.getByLabel("Simulation result");
  await expect(result).toContainText("Secrets: runs · added by policy (base)");
  await expect(result).toContainText("PII: skipped · removed by policy (base)");
  await expect(result).toContainText("Verdict: blocked by secrets");
  expect(writes.map((w) => [w.method, w.path])).toEqual([
    ["POST", "/guardrail-policies/templates/lgpd-pii/apply"],
    ["PUT", "/guardrail-policies/strict"],
    ["POST", "/guardrail-policies/simulate"],
  ]);
  expect(writes[0].body).toEqual({ version: 3, teams: ["blue", "green"] });
  expect(writes[1].body.policy).toMatchObject({
    id: "strict",
    name: "Strict",
    inherit: "base",
    guardrails: ["pii"],
    keys: ["key-1", "*"],
  });
  expect(writes.every((w) => w.csrf === "synthetic-csrf")).toBe(true);
});

test("read-only roles see policies without actions", async ({ page }) => {
  await open(page, { manage: false });
  await expect(page.getByRole("region", { name: "Policies" })).toContainText(
    "Base",
  );
  await expect(page.getByRole("button", { name: "New policy" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^Apply / })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Simulate" })).toBeDisabled();
});
