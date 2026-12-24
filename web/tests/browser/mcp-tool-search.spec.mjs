import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const fakeKey = "synthetic-tool-search-key-for-browser";

async function openMCP(
  page,
  { width = 1440, enabled = true, mode = "embedding" } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.mcp_execution = true;
  config.features.mcp_registry = true;
  config.features.mcp_tool_search = enabled;
  config.mcp_execution = {
    ...fixtures.mcpExecution,
    tool_search: {
      mode,
      embedding_model: mode === "embedding" ? "embed-small" : "",
      max_results: 10,
      max_query_chars: 64,
      max_embedding_inputs: 32,
      cache_entries: 4096,
    },
  };
  config.mcp_servers = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    await route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page.getByRole("button", { name: "MCP registry", exact: true }).click();
}

for (const width of [1440, 390])
  test(`MCP tool search sends only the query with an in-memory key at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const requests = [];
    await page.route("**/v1/mcp/tools/search", async (route) => {
      requests.push({
        body: route.request().postDataJSON(),
        headers: route.request().headers(),
      });
      await route.fulfill({
        json: {
          data: [
            {
              server_id: "weather",
              server_name: "Weather",
              tool: "rain_alerts",
              description: "Rain and storm alerts <img src=x>",
              source: "managed",
              approved_snapshot_id: 7,
              score: 0.91234,
              embedded: true,
            },
            {
              server_id: "weather",
              server_name: "Weather",
              tool: "forecast",
              description: "",
              source: "boot",
              score: 1.2,
              embedded: false,
            },
          ],
          ranking: {
            method: "embedding",
            embedding_model: "embed-small",
            candidates: 2,
            embedded_inputs: 2,
            cached_vectors: 0,
            unembedded_candidates: 1,
          },
        },
      });
    });
    await openMCP(page, { width });
    await page
      .locator("details.feature-group > summary")
      .filter({ hasText: /^Tool search$/ })
      .click();
    const panel = page.getByRole("region", { name: "MCP tool search" });
    await expect(panel).toContainText(
      "Embeddings alias embed-small, charged to this key",
    );
    await panel.getByLabel("Search inference key").fill(fakeKey);
    await panel.getByLabel("Tool search query").fill("will it rain");
    await panel
      .getByRole("button", { name: "Search authorized tools" })
      .click();
    const results = panel.getByRole("table", { name: "Tool search results" });
    await expect(results).toContainText("rain_alerts");
    await expect(results).toContainText("Approved snapshot 7");
    await expect(results).toContainText("Boot grant");
    await expect(results).toContainText("(lexical)");
    await expect(panel).toContainText("1 not embedded (budget)");
    // Descriptions are text, never markup.
    await expect(panel.locator("img")).toHaveCount(0);
    expect(requests).toHaveLength(1);
    expect(requests[0].body).toEqual({ query: "will it rain" });
    expect(requests[0].headers.authorization).toBe(`Bearer ${fakeKey}`);
    expect(requests[0].headers.cookie).toBeUndefined();
    expect(
      await page.evaluate(
        () => JSON.stringify(localStorage) + JSON.stringify(sessionStorage),
      ),
    ).not.toContain(fakeKey);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("MCP tool search explains refusals and hides when disabled", async ({
  page,
}) => {
  await page.route("**/v1/mcp/tools/search", (route) =>
    route.fulfill({
      status: 429,
      json: { error: { code: "tool_search_embedding_limited" } },
    }),
  );
  await openMCP(page);
  await page
    .locator("details.feature-group > summary")
    .filter({ hasText: /^Tool search$/ })
    .click();
  const panel = page.getByRole("region", { name: "MCP tool search" });
  await panel.getByLabel("Search inference key").fill(fakeKey);
  await panel.getByLabel("Tool search query").fill("rain");
  await panel.getByRole("button", { name: "Search authorized tools" }).click();
  await expect(panel.getByRole("status")).toContainText(
    "refused by its limits or budget",
  );
  await page.unrouteAll({ behavior: "ignoreErrors" });
  await openMCP(page, { enabled: false });
  await expect(page.getByText("Tool execution", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("region", { name: "MCP tool search", includeHidden: true }),
  ).toHaveCount(0);
});
