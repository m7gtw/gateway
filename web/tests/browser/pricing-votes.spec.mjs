import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

const items = [
  {
    alias: "chat-default",
    provider_id: "openai",
    model_id: "gpt-4o-mini",
    status: "available",
    source: "cost_map",
    confidence: "corroborated",
    stale: false,
    manual_fallback: false,
    input_per_million: "0.15",
    output_per_million: "0.6",
    votes: [
      {
        source: "cost_map",
        input_per_million: "0.15",
        output_per_million: "0.6",
      },
      {
        source: "modelsdev",
        input_per_million: "0.15",
        output_per_million: "0.6",
      },
    ],
  },
  {
    alias: "deepseek",
    provider_id: "deepseek",
    model_id: "deepseek-chat",
    status: "available",
    source: "modelsdev",
    confidence: "higher_of_disagreeing",
    sources_disagree: true,
    input_per_million: "0.56",
    output_per_million: "0.84",
    stale: false,
    manual_fallback: false,
    votes: [
      {
        source: "cost_map",
        input_per_million: "0.28",
        output_per_million: "0.42",
      },
      {
        source: "modelsdev",
        input_per_million: "0.56",
        output_per_million: "0.84",
      },
    ],
  },
  {
    alias: "groq",
    provider_id: "groq",
    model_id: "llama-3.3-70b-versatile",
    status: "available",
    source: "modelsdev",
    confidence: "single_source",
    stale: false,
    manual_fallback: false,
    input_per_million: "0.59",
    output_per_million: "0.79",
    votes: [
      {
        source: "modelsdev",
        input_per_million: "0.59",
        output_per_million: "0.79",
      },
    ],
  },
];

test("pricing shows confidence, every vote and higher disagreeing rates", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.automatic_price_catalog = true;
  config.features.external_model_catalog = true;
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/pricing")
      data = {
        generated_at: new Date().toISOString(),
        currency: "USD",
        unit: "per_million_text_tokens",
        items,
      };
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await openFold(
    page.locator("details.catalog-fold"),
    "Automatic model pricing",
  );
  const main = page.getByRole("region", { name: "Automatic model pricing" });
  await expect(main).toContainText("Confirmed by two catalogs");
  await expect(main).toContainText("One catalog only");
  await expect(main).toContainText("Catalogs disagree; using the higher price");
  await expect(page.getByLabel("Price votes for deepseek")).toContainText(
    "modelsdev: 0.56 / 0.84",
  );
  await page.getByLabel("Price availability").selectOption("disagreement");
  await expect(main.locator(".insight-row")).toHaveCount(1);
  await expect(main.locator(".insight-row")).toContainText(
    "$0.56 input · $0.84 output",
  );
});
