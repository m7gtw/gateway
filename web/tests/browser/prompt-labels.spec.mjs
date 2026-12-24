import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Prompt labels and Deploy to (prompt_labels): the labels with
// their revisions, pills in the revision history, Deploy to from a
// revision or from another label (staging to production) with the label's
// revision expected, Remove; at 1440 and 390 px; nothing with the flag
// off; and a session without the publish right only reads.

const entry = {
  id: "support",
  team: "team-synthetic",
  name: "Support answer",
  description: "",
  version: 5,
  current_revision: 2,
  published_revision: 1,
  revision_count: 2,
  source: "console",
  declared: false,
  base_changed: false,
  base_fingerprint: "",
  disabled: false,
  deleted: false,
  owner_active: true,
};
const prompt = {
  id: entry.id,
  team: entry.team,
  name: entry.name,
  description: "",
  disabled: false,
  schema_profile: "flat_strings_v1",
  messages: [{ role: "user", content: "Q: {{question}}" }],
  variables: { question: { required: true, max_length: 500 } },
};
const revision = (rev) => ({
  revision: rev,
  content_hash: String(rev).repeat(64),
  base_fingerprint: "",
  source: "console",
  created_at: "2026-11-25T12:00:00Z",
  actor: "synthetic-admin",
  request_id: "synthetic-request",
});

async function mock(page, { labels = true, canDeploy = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  Object.assign(config.features, {
    prompt_registry: true,
    prompt_management: true,
    prompt_labels: labels,
  });
  config.permissions.push("prompts:read", "prompts:manage");
  const calls = [];
  const state = { staging: 2 };
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    const body = request.postData() ? request.postDataJSON() : undefined;
    calls.push({ path, method: request.method(), body });
    const label = (name, rev, version = 1) => ({
      label: name,
      revision: rev,
      version,
      updated_at: "2026-11-26T10:00:00Z",
      updated_by: "synthetic-admin",
    });
    if (path === "/prompts")
      return route.fulfill({
        json: { items: [entry], has_more: false, next_offset: 0 },
      });
    if (path === "/prompts/support")
      return route.fulfill({ json: { entry, prompt, published_revision: 1 } });
    if (path === "/prompts/support/versions")
      return route.fulfill({
        json: { items: [revision(2), revision(1)], entry },
      });
    if (path === "/prompts/support/labels")
      return route.fulfill({
        json: {
          prompt_id: "support",
          team: entry.team,
          can_deploy: canDeploy,
          labels: Object.entries(state)
            .sort()
            .map(([name, rev]) => label(name, rev)),
        },
      });
    const m = /^\/prompts\/support\/labels\/([a-z-]+)$/.exec(path);
    if (m && request.method() === "PUT") {
      const previous = state[m[1]] ?? 0;
      state[m[1]] = body.from_label ? state[body.from_label] : body.revision;
      return route.fulfill({
        json: {
          prompt_id: "support",
          team: entry.team,
          label: label(m[1], state[m[1]], previous ? 2 : 1),
          previous_revision: previous,
        },
      });
    }
    if (m && request.method() === "DELETE") {
      delete state[m[1]];
      return route.fulfill({ status: 204, body: "" });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : { items: [], data: [] };
    return route.fulfill({ json: data });
  });
  return calls;
}

for (const width of [1440, 390])
  test(`labels, pills and Deploy to at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    page.on("dialog", (d) => d.accept());
    const calls = await mock(page);
    await page.goto("/ui/#/prompts");
    await page.locator(".prompt-rows .identity-row > div > button").click();
    const panel = page.getByRole("region", { name: "Labels" });
    await expect(panel.locator(".prompt-label-list li")).toHaveCount(1);
    await expect(panel).toContainText("staging");
    await expect(panel).toContainText("revision 2");
    // Deploy revision 1 to a new production label.
    await panel.getByLabel("What").selectOption("revision:1");
    await panel.getByLabel("Label", { exact: true }).fill("production");
    await expect(panel).toContainText("production is a new label.");
    await panel.getByRole("button", { name: "Deploy to production" }).click();
    await expect(panel).toContainText("production now points at revision 1.");
    let put = calls.filter((c) => c.method === "PUT").at(-1);
    expect(put.path).toBe("/prompts/support/labels/production");
    expect(put.body).toEqual({ revision: 1, expected_revision: 0 });
    // The history shows the pills.
    const history = page.getByRole("region", { name: "Prompt history" });
    await expect(history.locator(".prompt-label-pill")).toHaveText([
      "staging",
      "production",
    ]);
    // Promote staging to production.
    await panel.getByLabel("What").selectOption("label:staging");
    await expect(panel).toContainText("production points at revision 1 now.");
    await panel.getByRole("button", { name: "Deploy to production" }).click();
    await expect(panel).toContainText(
      "production moved from revision 1 to revision 2.",
    );
    put = calls.filter((c) => c.method === "PUT").at(-1);
    expect(put.body).toEqual({ from_label: "staging", expected_revision: 1 });
    // An invalid name cannot be deployed.
    await panel.getByLabel("Label", { exact: true }).fill("Prod uction");
    await expect(
      panel.getByRole("button", { name: "Deploy to label" }),
    ).toBeDisabled();
    await page.screenshot({
      path: `test-results/prompt-labels-${width}.png`,
      fullPage: true,
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth + 1,
      ),
    ).toBe(true);
    // Remove staging.
    await panel.getByRole("button", { name: "Remove label staging" }).click();
    await expect(panel).toContainText("staging removed.");
    expect(
      calls.some(
        (c) =>
          c.method === "DELETE" && c.path === "/prompts/support/labels/staging",
      ),
    ).toBe(true);
  });

test("without the publish right the labels are read only", async ({ page }) => {
  await mock(page, { canDeploy: false });
  await page.goto("/ui/#/prompts");
  await page.locator(".prompt-rows .identity-row > div > button").click();
  const panel = page.getByRole("region", { name: "Labels" });
  await expect(panel).toContainText("staging");
  await expect(panel).toContainText(
    "Moving a label needs the right to publish this prompt.",
  );
  await expect(panel.getByRole("button", { name: /Deploy to/ })).toHaveCount(0);
  await expect(panel.getByRole("button", { name: /Remove label/ })).toHaveCount(
    0,
  );
});

test("no labels with the flag off", async ({ page }) => {
  const calls = await mock(page, { labels: false });
  await page.goto("/ui/#/prompts");
  await page.locator(".prompt-rows .identity-row > div > button").click();
  await expect(
    page.getByRole("button", { name: /(?:Edit|View) prompt draft/ }),
  ).toBeVisible();
  await expect(page.getByRole("region", { name: "Labels" })).toHaveCount(0);
  expect(calls.some((c) => c.path.endsWith("/labels"))).toBe(false);
});
