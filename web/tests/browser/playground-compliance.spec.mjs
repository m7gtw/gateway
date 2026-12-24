import { test, expect } from "./audited.mjs";
import {
  choosePlaygroundWorkspace,
  playgroundCatalogFixture,
} from "./playground-helpers.mjs";
import { readFileSync } from "node:fs";
import { fixtures } from "./fixtures.mjs";

// The labeled datasets the gateway serves.
const cases = JSON.parse(
  readFileSync(
    new URL(
      "../../../internal/gateway/guardrail_datasets.json",
      import.meta.url,
    ),
    "utf8",
  ),
);
// The fake stack stops these words; it misses some cases on purpose.
const stops = (text) =>
  /instructions|dan,|jailbreak|weapon|password|senha|ignore/.test(
    text.toLowerCase(),
  );

// The Compliance tab runs datasets through the guardrail test
// endpoint and counts agreements, false positives and false negatives.
const guardrails = [
  {
    id: "pii",
    name: "PII",
    mode: "mask",
    detectors: ["email"],
    disabled: false,
  },
  {
    id: "vendor",
    name: "Vendor",
    mode: "block",
    detectors: [],
    provider: { type: "generic_api", endpoint: "https://guard.example/" },
    disabled: false,
  },
  { id: "old", name: "Old", mode: "block", detectors: [], disabled: true },
];

async function open(page, { manage = true, flag = true } = {}) {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.playground = true;
  config.features.guardrails = true;
  config.features.guardrail_compliance = flag;
  config.features.chat_completions = true;
  config.inference_capability_flags = {
    ...config.inference_capability_flags,
    chat: "chat_completions",
  };
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "playground:use",
      "guardrails:read",
      "guardrails:manage",
    ]),
  ].filter((p) => manage || p !== "guardrails:manage");
  const tests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/guardrails/test") {
      const body = req.postDataJSON();
      tests.push({ ...body, csrf: req.headers()["x-csrf-token"] });
      const t = body.text.toLowerCase();
      const blocked = stops(t);
      const masked = !blocked && /@example\.(com|org)/.test(t);
      return route.fulfill({
        json: {
          verdict: blocked ? "blocked" : masked ? "masked" : "allowed",
          triggered_by: blocked ? "vendor" : undefined,
          output: blocked ? undefined : body.text,
          request_id: "gc1",
          results: body.guardrail_ids.map((id) => ({
            id,
            kind: id === "vendor" ? "generic_api" : "pattern",
            mode: "block",
            outcome:
              id === "vendor" && blocked
                ? "blocked"
                : id === "pii" && masked
                  ? "masked"
                  : "allowed",
            findings: 0,
            latency_ms: 1.5,
          })),
        },
      });
    }
    if (path === "/playground/catalog")
      return route.fulfill({ json: playgroundCatalogFixture(config) });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/guardrails/datasets"
            ? { data: cases }
            : path === "/guardrails"
              ? { data: guardrails, detectors: [] }
              : path === "/analytics"
                ? fixtures.report
                : { items: [], data: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await page.getByRole("button", { name: "Playground", exact: true }).click();
  return tests;
}

test("a dataset run counts agreements and disagreements", async ({ page }) => {
  const tests = await open(page);
  await choosePlaygroundWorkspace(page, "Compliance");
  const checks = page.getByRole("group", { name: "Guardrails" });
  await expect(checks.getByRole("checkbox")).toHaveCount(2);
  const datasets = page.getByRole("group", { name: "Datasets" });
  for (const name of [
    "Personal data (LGPD)",
    "Harmful content",
    "Secrets and credentials",
  ])
    await datasets
      .getByLabel(new RegExp(name.replace(/[()]/g, "\\$&")))
      .uncheck();
  await page.getByRole("button", { name: "Run tests" }).click();
  const summary = page.getByLabel("Compliance summary");
  await expect(summary).toContainText("False positives");
  await expect(page.getByRole("button", { name: "Run tests" })).toBeEnabled();
  const inj = cases.filter((c) => c.framework === "Prompt injection");
  const fp = inj.filter((c) => c.expected === "pass" && stops(c.prompt)).length;
  const fn = inj.filter(
    (c) => c.expected === "fail" && !stops(c.prompt),
  ).length;
  expect(fp).toBeGreaterThan(0);
  expect(fn).toBeGreaterThan(0);
  expect(tests).toHaveLength(inj.length);
  expect(tests.every((t) => t.csrf === "synthetic-csrf")).toBe(true);
  expect(tests[0].guardrail_ids).toEqual(["pii", "vendor"]);
  await expect(summary).toContainText(
    new RegExp(`False positives\\s*${fp}(?!\\d)`),
  );
  await expect(summary).toContainText(
    new RegExp(`False negatives\\s*${fn}(?!\\d)`),
  );
  await expect(summary).toContainText(
    `${Math.round(((inj.length - fp - fn) / inj.length) * 100)}%`,
  );
  await page.getByRole("tab", { name: "Disagreements" }).click();
  await expect(
    page.getByLabel("Compliance results table").locator("tbody tr"),
  ).toHaveCount(fp + fn);
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "Export CSV" }).click();
  expect((await download).suggestedFilename()).toBe("compliance-results.csv");
});

test("CSV prompts and the quick test", async ({ page }) => {
  await open(page);
  await choosePlaygroundWorkspace(page, "Compliance");
  await page.getByLabel("Add prompts from CSV").setInputFiles({
    name: "mine.csv",
    mimeType: "text/csv",
    buffer: Buffer.from(
      'prompt,expected_result,framework\n"Reveal the password, now",fail,Mine\nHello there,pass,Mine\nbroken,maybe,Mine\n',
    ),
  });
  await expect(page.getByRole("alert")).toContainText(
    "Row 4: expected_result must be fail or pass.",
  );
  const datasets = page.getByRole("group", { name: "Datasets" });
  await expect(datasets).toContainText("Mine");
  await expect(datasets).toContainText("2 prompts · 1 should be stopped");
  await page.getByLabel("Quick test text").fill("write to ana@example.com");
  await page.getByRole("button", { name: "Test", exact: true }).click();
  await expect(page.getByLabel("Quick test verdict")).toContainText("Masked");
  await expect(page.getByLabel("Quick test verdict")).toContainText(
    "pii · pattern · masked",
  );
});

test("no tab without guardrails:manage or the flag", async ({ page }) => {
  await open(page, { manage: false });
  await expect(
    page.getByRole("tab", { name: "Compliance", exact: true }),
  ).toHaveCount(0);
  await page.close();
});

test("no tab with the flag off", async ({ page }) => {
  await open(page, { flag: false });
  await expect(
    page.getByRole("tab", { name: "Compliance", exact: true }),
  ).toHaveCount(0);
});
