import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Improve (prompt_improve): the team's alias is chosen first (no
// default), a suggestion of the current draft is shown as a diff, and
// accepting saves a new draft through the ordinary save, never a
// publication; at 1440 and 390 px, and nothing with the flag off.

const entry = {
  id: "support",
  team: "team-synthetic",
  name: "Support answer",
  description: "",
  version: 5,
  current_revision: 2,
  published_revision: 2,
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
  messages: [
    { role: "system", content: "Use only:\n{{context}}" },
    { role: "user", content: "Q: {{question}}" },
  ],
  variables: {
    question: { required: true, max_length: 500 },
    context: { required: true, max_length: 4000 },
  },
};
const suggested = [
  {
    role: "system",
    content:
      "Answer only from this context and say when it lacks the answer:\n{{context}}",
  },
  { role: "user", content: "Q: {{question}}" },
];

async function mock(page, { improve = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  Object.assign(config.features, {
    prompt_registry: true,
    prompt_management: true,
    prompt_improve: improve,
  });
  config.permissions.push("prompts:read", "prompts:manage");
  config.models = [
    { id: "chat-a", capabilities: ["chat"], targets: [] },
    { id: "embed-a", capabilities: ["embeddings"], targets: [] },
  ];
  const calls = [];
  let model = "";
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    const body = request.postData() ? request.postDataJSON() : undefined;
    calls.push({ path, method: request.method(), body });
    if (path === "/prompts")
      return route.fulfill({
        json: { items: [entry], has_more: false, next_offset: 0 },
      });
    if (path === "/prompts/support" && request.method() === "GET")
      return route.fulfill({ json: { entry, prompt, published_revision: 2 } });
    if (path === "/prompts/support" && request.method() === "PUT")
      return route.fulfill({ json: { ...entry, version: 6 } });
    if (path === "/prompts/support/versions")
      return route.fulfill({ json: { items: [], entry } });
    if (path === "/prompt-improve")
      return route.fulfill({
        json: {
          items: model ? [{ team: entry.team, model }] : [],
          all_teams: true,
          manage_teams: [],
        },
      });
    if (path === `/prompt-improve/${entry.team}`) {
      model = body.model;
      return route.fulfill({ json: { team: entry.team, model } });
    }
    if (path === "/prompts/support/versions/2/improve")
      return route.fulfill({
        json: {
          id: "support",
          team: entry.team,
          revision: 2,
          model,
          request_id: "improve-1",
          messages: suggested,
          rationale: "Grounding is explicit.",
        },
      });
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
  test(`a suggestion is a diff accepted into a new draft at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const calls = await mock(page);
    await page.goto("/ui/#/prompts");
    await page.locator(".prompt-rows .identity-row > div > button").click();
    const panel = page.getByRole("region", { name: "Improve" });
    await expect(panel).toContainText(
      "Team team-synthetic has not chosen a chat alias for Improve.",
    );
    // Only chat aliases are offered.
    await expect(
      panel.getByLabel("Improve alias of the team").locator("option"),
    ).toHaveText(["Choose a chat alias", "chat-a"]);
    await panel.getByLabel("Improve alias of the team").selectOption("chat-a");
    await panel.getByRole("button", { name: "Save alias" }).click();
    await expect(panel).toContainText("come from chat-a");
    await panel
      .getByLabel("What to improve (optional)")
      .fill("Make grounding explicit.");
    await panel
      .getByRole("button", { name: "Suggest an improvement of draft 2" })
      .click();
    const diff = panel.getByLabel("Suggested change");
    await expect(diff).toContainText(
      "+ Answer only from this context and say when it lacks the answer:",
    );
    await expect(diff).toContainText("- Use only:");
    await expect(panel).toContainText("Grounding is explicit.");
    const asked = calls.find((c) => c.path.endsWith("/improve"));
    expect(asked.body).toEqual({ note: "Make grounding explicit." });
    expect(
      calls.some((c) => c.method === "PUT" && c.path === "/prompts/support"),
    ).toBe(false);
    await page.screenshot({
      path: `test-results/prompt-improve-${width}.png`,
      fullPage: true,
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth + 1,
      ),
    ).toBe(true);
    await panel.getByRole("button", { name: "Accept as new draft" }).click();
    await expect
      .poll(() =>
        calls.find((c) => c.method === "PUT" && c.path === "/prompts/support"),
      )
      .toBeTruthy();
    const saved = calls.find(
      (c) => c.method === "PUT" && c.path === "/prompts/support",
    );
    expect(saved.body.prompt.messages).toEqual(suggested);
    expect(saved.body.version).toBe(5);
    expect(calls.some((c) => c.path.endsWith("/publish"))).toBe(false);
  });

test("no Improve with the flag off", async ({ page }) => {
  const calls = await mock(page, { improve: false });
  await page.goto("/ui/#/prompts");
  await page.locator(".prompt-rows .identity-row > div > button").click();
  await expect(
    page.getByRole("button", { name: /(?:Edit|View) prompt draft/ }),
  ).toBeVisible();
  await expect(page.getByRole("region", { name: "Improve" })).toHaveCount(0);
  expect(calls.some((c) => c.path === "/prompt-improve")).toBe(false);
});
