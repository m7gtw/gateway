import {
  fillKeyPrincipal,
  newKeyDialog,
  openKeyAccess,
} from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

// The key editor grants evals:read and evals:write only with the
// flag on, and API runs are marked as such in the experiments list and the
// comparison.

const team = fixtures.teams[0];
const runs = [
  {
    id: "run_api",
    team_id: team.id,
    name: "ci-prompt-b",
    dataset_id: "ds_1",
    model: "gpt-4o-mini",
    origin: "api",
    status: "completed",
    total: 2,
    done: 2,
    failed: 0,
    created_at: "2026-10-26T05:00:00Z",
    input_tokens: 80,
    output_tokens: 20,
    average_latency_ms: 700,
    score_aggregates: { correct: { avg: 0.5, count: 2 } },
  },
  {
    id: "run_console",
    team_id: team.id,
    name: "nightly",
    dataset_id: "ds_1",
    model: "chat-default",
    origin: "gateway",
    status: "completed",
    total: 2,
    done: 2,
    failed: 0,
    created_at: "2026-10-26T04:00:00Z",
    input_tokens: 100,
    output_tokens: 40,
    average_latency_ms: 500,
    score_aggregates: { correct: { avg: 1, count: 2 } },
  },
];

async function mock(page, { publicApi }) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.evals = true;
  config.features.evals_public_api = publicApi;
  config.permissions = [
    ...(config.permissions || []),
    "evals:read",
    "evals:manage",
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      if (path === "/keys")
        return route.fulfill({
          status: 201,
          json: {
            key: { ...fixtures.keys[0], id: "key_ci", alias: "ci" },
            secret: "gw_synthetic_secret_shown_once",
          },
        });
      return route.fulfill({ status: 405, json: { error: { message: "x" } } });
    }
    let data = { data: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/keys") data = { data: fixtures.keys };
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/evals/runs") data = { data: runs };
    else if (path === "/evals/datasets")
      data = {
        data: [
          {
            id: "ds_1",
            team_id: team.id,
            name: "capitals",
            item_count: 2,
            created_at: "2026-10-26T02:00:00Z",
          },
        ],
      };
    else if (path === "/evals/compare")
      data = {
        dataset_id: "ds_1",
        baseline: "run_console",
        same_items: true,
        score_names: ["correct"],
        total_items: 0,
        runs: [
          { ...runs[1], completed: 2, pending: 0, scores: {} },
          { ...runs[0], completed: 2, pending: 0, scores: {} },
        ],
        items: [],
      };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  return writes;
}

async function open(page, label) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
}

test("key editor grants the public evals scopes only with the flag", async ({
  page,
}) => {
  const writes = await mock(page, { publicApi: true });
  await open(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await newKeyDialog(page)
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("ci-evals");
  await fillKeyPrincipal(newKeyDialog(page), "ci");
  await page.getByRole("combobox", { name: /^Team/ }).selectOption(team.id);
  await openFold(page, "Access");
  await (await openKeyAccess(newKeyDialog(page))).selectOption("custom");
  const checks = page.locator(".identity-checks");
  for (const scope of ["evals:read", "evals:write"]) {
    const row = checks.locator("label", {
      has: page.getByText(scope, { exact: true }),
    });
    await expect(row).toBeVisible();
    await row.getByRole("checkbox").check();
  }
  await expect(
    checks.locator("label", { has: page.getByText("evals:read") }),
  ).toContainText("/v1/datasets/{name}/items");
  await checks.getByRole("checkbox", { name: "chat-default" }).check();
  await newKeyDialog(page)
    .getByRole("button", { name: "Create key", exact: true })
    .click();
  await expect(
    page.getByText("gw_synthetic_secret_shown_once", { exact: true }),
  ).toBeVisible();
  const created = writes.find((w) => w.path === "/keys");
  expect(created.body.scopes).toEqual(
    expect.arrayContaining(["evals:read", "evals:write"]),
  );
});

test("without the flag the scopes are not offered", async ({ page }) => {
  await mock(page, { publicApi: false });
  await open(page, "Virtual keys");
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await openFold(page, "Access");
  await (await openKeyAccess(newKeyDialog(page))).selectOption("custom");
  await expect(
    newKeyDialog(page).getByRole("checkbox", {
      name: /^List accessible models/,
    }),
  ).toBeVisible();
  for (const scope of ["evals:read", "evals:write"])
    await expect(page.getByText(scope, { exact: true })).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`API runs are marked in the list and the comparison, with the hint at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await mock(page, { publicApi: true });
    await open(page, "Evals");
    await expect(page.locator(".content h1")).toHaveAccessibleName("Evals");
    const list = page.getByLabel("Experiment results");
    await expect(list).toContainText("capitals · API · gpt-4o-mini");
    await expect(list).toContainText("capitals · chat-default");
    await page.getByRole("button", { name: "Experiments API" }).click();
    await expect(
      page.getByRole("tooltip").filter({ hasText: "Code and CI open runs" }),
    ).toContainText("POST /v1/dataset-run-items");
    await page.getByLabel("Select run ci-prompt-b for comparison").check();
    await page.getByLabel("Select run nightly for comparison").check();
    await page.getByRole("button", { name: "Compare runs (2)" }).click();
    // The configuration (first) and the run summary both mark the API run.
    await expect(page.locator(".evals-cmp-scroll").first()).toContainText(
      "API · gpt-4o-mini",
    );
    await expect(page.getByLabel("Run summary")).toContainText(
      "API · gpt-4o-mini",
    );
  });

test("the hint stays hidden without the flag", async ({ page }) => {
  await mock(page, { publicApi: false });
  await open(page, "Evals");
  await expect(page.getByLabel("Experiment results")).toBeVisible();
  await expect(page.getByLabel("Experiments API")).toHaveCount(0);
});
