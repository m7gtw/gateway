import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Prompt revision on traffic: the prompt list's 7-day counts and
// the prompt page's Traffic by revision (cards per revision with the
// sources and the pass rate per evaluator, the comparison with the
// template diff, the links to the requests and Run experiment), at 1440
// and 390 px with an overflow probe; and nothing of it with the flag off.

const entry = {
  id: "support-answer-with-a-long-identifier",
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
  requests_7d: 21,
};
const prompt = (rev) => ({
  id: entry.id,
  team: entry.team,
  name: entry.name,
  description: "",
  disabled: false,
  schema_profile: "flat_strings_v1",
  messages: [
    { role: "system", content: "Use only:\n{{context}}" },
    {
      role: "user",
      content:
        rev === 1 ? "Q: {{question}}" : "Q: {{question}}\nCite the context.",
    },
  ],
  variables: {
    question: { required: true, max_length: 500 },
    context: { required: true, max_length: 4000 },
  },
  variable_roles: { context: "context" },
});
const revision = (rev) => ({
  revision: rev,
  content_hash: String(rev).repeat(64),
  base_fingerprint: "",
  source: "console",
  created_at: "2026-11-22T12:00:00Z",
  actor: "synthetic-admin",
  request_id: "synthetic-request",
});
const metrics = {
  prompt_id: entry.id,
  team: entry.team,
  from: "2026-11-18T12:00:00Z",
  to: "2026-11-25T12:00:00Z",
  cost_visible: true,
  truncated: false,
  revisions: [
    {
      revision: 2,
      requests: 17,
      errors: 1,
      error_rate: 0.0588,
      avg_latency_ms: 900,
      p50_latency_ms: 831,
      p95_latency_ms: 1400,
      input_tokens: 3400,
      output_tokens: 850,
      cost_usd: "0.004210",
      priced_requests: 17,
      unpriced_requests: 0,
      sources: { rendered: 15, declared: 2 },
    },
    {
      revision: 1,
      requests: 4,
      errors: 0,
      error_rate: 0,
      avg_latency_ms: 1200,
      p50_latency_ms: 1148,
      p95_latency_ms: 1900,
      input_tokens: 720,
      output_tokens: 240,
      cost_usd: "0.001100",
      priced_requests: 3,
      unpriced_requests: 1,
      sources: { rendered: 4 },
    },
  ],
  series: [],
  evaluations: [
    {
      revision: 2,
      evaluation: "helpfulness-with-a-long-evaluator-name",
      evaluator_id: "ev_1",
      results: 17,
      pass: 14,
      fail: 3,
      pass_rate: 0.8,
      mean_score: null,
    },
    {
      revision: 1,
      evaluation: "helpfulness-with-a-long-evaluator-name",
      evaluator_id: "ev_1",
      results: 4,
      pass: 3,
      fail: 1,
      pass_rate: 0.75,
      mean_score: null,
    },
  ],
  experiments: [
    {
      id: "run_1",
      name: "Golden set on r2",
      prompt_revision: 2,
      status: "completed",
      total: 6,
      done: 6,
      created_at: "2026-11-24T10:00:00Z",
    },
  ],
};

async function mock(page, { tracking = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(parameterCatalog),
  };
  Object.assign(config.features, {
    prompt_registry: true,
    prompt_management: true,
    prompt_render: true,
    prompt_tracking: tracking,
    usage_analytics: true,
    evals: true,
  });
  config.permissions.push(
    "prompts:read",
    "prompts:manage",
    "prompts:render",
    "analytics:read",
    "evals:read",
    "evals:manage",
  );
  const seen = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    seen.push(path);
    const id = encodeURIComponent(entry.id);
    if (path === "/prompts")
      return route.fulfill({
        json: {
          items: [tracking ? entry : { ...entry, requests_7d: undefined }],
          has_more: false,
          next_offset: 0,
        },
      });
    if (path === `/prompts/${id}`)
      return route.fulfill({
        json: { entry, prompt: prompt(2), published_revision: 2 },
      });
    if (path === `/prompts/${id}/versions`)
      return route.fulfill({
        json: { items: [revision(2), revision(1)], entry },
      });
    if (path === `/prompts/${id}/versions/1`)
      return route.fulfill({ json: { ...revision(1), prompt: prompt(1) } });
    if (path === `/prompts/${id}/versions/2`)
      return route.fulfill({ json: { ...revision(2), prompt: prompt(2) } });
    if (path === `/prompts/${id}/metrics`)
      return route.fulfill({ json: metrics });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/teams"
              ? { data: fixtures.teams }
              : { items: [], data: [] };
    return route.fulfill({ json: data });
  });
  return seen;
}

async function open(page) {
  await page.goto("/ui/#/prompts");
  await expect(
    page.getByRole("heading", { name: "Prompt registry", exact: true }),
  ).toBeVisible();
  await page.locator(".prompt-rows .identity-row > div > button").click();
  await expect(
    page.getByRole("button", { name: /(?:Edit|View) prompt draft/ }),
  ).toBeVisible();
}

async function overflow(page, selectors) {
  return page.evaluate((list) => {
    const out = {
      page: document.documentElement.scrollWidth - window.innerWidth,
    };
    for (const sel of list) {
      for (const el of document.querySelectorAll(sel)) {
        const r = el.getBoundingClientRect();
        out[sel] = Math.max(
          out[sel] ?? 0,
          Math.round(r.right - window.innerWidth),
          Math.round(-r.left),
        );
      }
      if (!(sel in out)) out[sel] = "missing";
    }
    return out;
  }, selectors);
}

for (const width of [1440, 390])
  test(`traffic by revision at ${width}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    await mock(page);
    await open(page);
    await expect(page.locator(".prompt-rows .identity-row")).toContainText(
      "21 requests in 7 days",
    );
    const panel = page.getByRole("region", { name: "Prompt traffic" });
    await expect(panel).toBeVisible();
    const r2 = panel.getByLabel("Revision 2 traffic");
    await expect(r2).toContainText("17 requests");
    await expect(r2).toContainText("rendered (observed): 15");
    await expect(r2).toContainText("declared (client claim): 2");
    await expect(r2).toContainText("80.0%");
    await expect(r2).toContainText("$0.004210");
    await expect(panel.getByLabel("Revision 1 traffic")).toContainText(
      "1 unpriced",
    );
    const view = r2.getByRole("link", { name: "View requests" });
    const href = await view.getAttribute("href");
    const q = new URLSearchParams(href.slice("#/traces?".length));
    expect(q.get("scope")).toBe("spans");
    expect(q.get("q")).toBe(
      `prompt.id:${entry.id} prompt.revision:2 span.kind:request`,
    );
    const run = await r2
      .getByRole("link", { name: "Run experiment" })
      .getAttribute("href");
    expect(run).toContain("prompt_revision=2");
    const compare = panel.getByLabel("Compare revisions");
    await expect(compare).toContainText(
      "helpfulness-with-a-long-evaluator-name pass rate",
    );
    await expect(compare).toContainText("5.0 pt");
    await expect(compare.getByLabel("Template diff")).toContainText(
      "+ Cite the context.",
    );
    await expect(panel).toContainText("Golden set on r2");
    const o = await overflow(page, [
      ".prompt-traffic",
      ".prompt-revision-card",
      ".prompt-compare",
      ".prompt-diff",
      ".prompt-evals",
    ]);
    for (const [name, value] of Object.entries(o))
      expect(value, `overflow of ${name}`).toBeLessThanOrEqual(1);
    if (process.env.S10_SHOTS) {
      await panel.scrollIntoViewIfNeeded();
      await page.screenshot({
        path: `${process.env.S10_SHOTS}/prompt-traffic-${width}.png`,
        fullPage: true,
      });
    }
  });

test("a prompt link opens the prompt at its revision", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await mock(page);
  await page.goto(`/ui/#/prompts?id=${entry.id}&revision=1`);
  const card = page.getByLabel("Revision 1 traffic");
  await expect(card).toBeVisible();
  await expect(card).toHaveClass(/is-focused/);
});

test("nothing of it with prompt_tracking off", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const seen = await mock(page, { tracking: false });
  await open(page);
  await expect(
    page.getByRole("region", { name: "Prompt traffic" }),
  ).toHaveCount(0);
  await expect(page.locator(".prompt-rows .identity-row")).not.toContainText(
    "requests in 7 days",
  );
  expect(seen.some((p) => p.endsWith("/metrics"))).toBe(false);
});
