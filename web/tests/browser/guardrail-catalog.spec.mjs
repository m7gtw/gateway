import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The catalog shows measured figures and evaluates configured
// guardrails; read-only roles see the figures without the action.
const figures = (p, r, f) => ({
  cases: 23,
  true_positives: 2,
  false_positives: 0,
  true_negatives: 21,
  false_negatives: 0,
  errors: 0,
  precision: p,
  recall: r,
  f1: f,
  p50_ms: 0.004,
  p95_ms: 0.01,
});
const run = (id, f1) => ({
  id: 1,
  guardrail_id: id,
  frameworks: ["Prompt injection"],
  ...figures(100, 91.7, f1),
  cases: 18,
  actor: "admin",
  created_at: "2026-10-27T06:00:00Z",
});

async function open(page, { manage = true } = {}) {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.guardrails = true;
  config.features.guardrail_management = true;
  config.permissions = [...config.permissions, "guardrails:read"];
  if (manage) config.permissions.push("guardrails:manage");
  const posts = [];
  let evals = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() === "POST" && path.endsWith("/evaluate")) {
      posts.push({
        path,
        body: req.postDataJSON(),
        csrf: req.headers()["x-csrf-token"],
      });
      evals = [run("injection", 95.7)];
      return route.fulfill({ json: evals[0] });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/guardrails"
            ? {
                version: 3,
                detectors: ["email", "prompt_injection"],
                data: [
                  {
                    id: "injection",
                    name: "Injection",
                    mode: "block",
                    detectors: ["prompt_injection"],
                    disabled: false,
                    source: "console",
                    declared: false,
                  },
                  {
                    id: "mod",
                    name: "Moderation",
                    mode: "block",
                    detectors: [],
                    provider: {
                      type: "moderation",
                      endpoint: "",
                      model: "omni",
                    },
                    disabled: false,
                    source: "console",
                    declared: false,
                  },
                ],
              }
            : path === "/guardrails/catalog"
              ? {
                  cases: 55,
                  frameworks: ["Prompt injection", "Personal data (LGPD)"],
                  evals,
                  data: [
                    {
                      id: "prompt_injection",
                      kind: "detector",
                      name: "Prompt injection phrasing",
                      description: "Heuristic.",
                      latency: "<1 ms",
                      cost: "Free, in process",
                      measured: figures(100, 91.7, 95.7),
                      evals: [],
                      in_use: ["injection"],
                    },
                    {
                      id: "ipv4",
                      kind: "detector",
                      name: "IPv4 address",
                      description: "Dotted IPv4.",
                      latency: "<1 ms",
                      cost: "Free, in process",
                      measured: {
                        ...figures(50, 100, 66.7),
                        false_positives: 1,
                      },
                      evals: [],
                      in_use: [],
                    },
                    {
                      id: "moderation",
                      kind: "provider",
                      name: "Moderation model",
                      description: "A moderations alias.",
                      latency: "~1 s",
                      cost: "Provider price",
                      needs: "A moderations alias",
                      evals: evals.filter(() => false),
                      in_use: ["mod"],
                    },
                    {
                      id: "lakera_guard",
                      kind: "provider",
                      name: "Lakera Guard",
                      description: "Prompt injection.",
                      latency: "~100 ms",
                      cost: "Lakera plan",
                      needs: "Lakera API key",
                      evals: [],
                      in_use: [],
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
  await page
    .locator(".content summary")
    .filter({ hasText: /^Catalog$/ })
    .click();
  return posts;
}

test("catalog shows measured figures and evaluates a guardrail", async ({
  page,
}) => {
  const posts = await open(page);
  const cards = page.getByLabel("Guardrail catalog");
  const injection = cards.locator("article", {
    hasText: "Prompt injection phrasing",
  });
  await expect(injection).toContainText("Built-in");
  await expect(injection).toContainText("91.7%");
  await expect(injection).toContainText("In use by injection");
  await expect(
    cards.locator("article", { hasText: "IPv4 address" }),
  ).toContainText("1 / 0");
  await expect(
    cards.locator("article", { hasText: "Moderation model" }),
  ).toContainText("Evaluate your guardrail above to measure it.");
  await expect(
    cards.locator("article", { hasText: "Lakera Guard" }),
  ).toContainText("Configure one to measure it on your account.");
  const rows = page.getByLabel("Configured guardrails");
  await expect(rows).toContainText("Not evaluated yet");
  await page
    .getByRole("group", { name: "Evaluation datasets" })
    .getByLabel("Personal data (LGPD)")
    .uncheck();
  await page.getByRole("button", { name: "Evaluate injection" }).click();
  await expect(
    rows.locator(".identity-row", { hasText: "Injection" }),
  ).toContainText("95.7%");
  expect(posts).toEqual([
    {
      path: "/guardrails/injection/evaluate",
      body: { frameworks: ["Prompt injection"] },
      csrf: "synthetic-csrf",
    },
  ]);
});

test("read-only roles see figures without Evaluate", async ({ page }) => {
  await open(page, { manage: false });
  await expect(page.getByLabel("Guardrail catalog")).toContainText(
    "Prompt injection phrasing",
  );
  await expect(page.getByRole("button", { name: /^Evaluate / })).toHaveCount(0);
});
