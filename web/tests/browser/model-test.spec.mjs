import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, chooseRowAction, modelRow } from "./fixtures.mjs";

// Test on each configured model card, with the result in place.
async function mock(
  page,
  { permissions, multi = false, listing = false } = {},
) {
  const posts = [];
  const config = structuredClone(fixtures.config);
  if (permissions) config.permissions = permissions;
  if (listing) config.providers[0].model_listing = true;
  if (multi) {
    config.features.inference_retries = true;
    config.models[0].targets = [
      { provider: "openai", model: "broken-model" },
      { provider: "deepinfra", model: "working-model" },
    ];
  }
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (req.method() === "POST" && path.endsWith("/test")) {
      posts.push({ path, csrf: req.headers()["x-csrf-token"] });
      if (url.searchParams.has("target_index")) {
        const index = Number(url.searchParams.get("target_index"));
        posts.at(-1).index = index;
        const target = config.models[0].targets[index];
        return route.fulfill({
          json: {
            ok: index === 1,
            status: index === 1 ? 200 : 503,
            latency_ms: 11,
            provider: target.provider,
            upstream_model: target.model,
            target_index: index,
            error: index === 0 ? "Target unavailable" : undefined,
            request_id: "mt-target",
          },
        });
      }
      return route.fulfill({
        json: path.includes("research-embedding")
          ? {
              ok: false,
              status: 401,
              latency_ms: 90,
              provider: "openai",
              error_code: "upstream_401",
              error: "Incorrect API key provided: [redacted].",
              request_id: "mt2",
            }
          : multi
            ? {
                ok: true,
                status: 200,
                latency_ms: 14,
                provider: "deepinfra",
                upstream_model: "working-model-version",
                request_id: "mt-fallback",
                attempts: [
                  {
                    number: 1,
                    provider: "openai",
                    upstream_model: "broken-model",
                    status: 503,
                    failed: true,
                  },
                  {
                    number: 2,
                    provider: "deepinfra",
                    upstream_model: "working-model",
                    status: 200,
                    failed: false,
                  },
                ],
              }
            : {
                ok: true,
                status: 200,
                latency_ms: 812,
                provider: "openai",
                upstream_model: "gpt-4o-mini-2024-07-18",
                request_id: "mt1",
              },
      });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/pricing") data = { items: [] };
    else if (
      path === "/catalog/models" &&
      url.searchParams.get("source") === "connection"
    ) {
      data = {
        source: "connection",
        source_url: "https://example.com/v1/models",
        fetched_at: "2026-12-15T00:00:00Z",
        stale: false,
        models: [],
      };
    }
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
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  return posts;
}

for (const width of [1440, 390])
  test(`each model row tests its connection at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const posts = await mock(page);
    await chooseRowAction(
      page,
      modelRow(page, "chat-default"),
      "Test chat-default",
    );
    const ok = modelRow(page, "chat-default").locator(".model-test");
    await expect(ok).toHaveText(
      "Connected · 812 ms · openai · gpt-4o-mini-2024-07-18",
    );
    await chooseRowAction(
      page,
      modelRow(page, "research-embedding"),
      "Test research-embedding",
    );
    await expect(
      modelRow(page, "research-embedding").locator(".model-test.bad"),
    ).toContainText("Failed · 401 upstream_401");
    expect(posts).toEqual([
      { path: "/models/chat-default/test", csrf: "synthetic-csrf" },
      { path: "/models/research-embedding/test", csrf: "synthetic-csrf" },
    ]);
    // A disabled model is not offered.
    await expect(
      page.getByRole("button", { name: "Test disabled-chat" }),
    ).toHaveCount(0);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth > window.innerWidth + 1,
    );
    expect(overflow).toBe(false);
  });

test("read-only roles are not offered the test", async ({ page }) => {
  await mock(page, {
    permissions: ["models:read", "session:read", "config:read"],
  });
  await expect(page.getByRole("button", { name: /^Test / })).toHaveCount(0);
});

test("bulk probes report both targets and retest failed aliases", async ({
  page,
}) => {
  const posts = await mock(page, { multi: true });
  await page
    .getByRole("checkbox", { name: "Select chat-default for target checks" })
    .check();
  await page.getByLabel("Test scope").selectOption("selected");
  const testTargets = page.getByRole("button", {
    name: "Test targets",
    exact: true,
  });
  await testTargets.click();
  const table = page.getByRole("table", { name: "Target results" });
  await expect(table.getByRole("row", { name: /broken-model/ })).toContainText(
    "Failed · 503",
  );
  await expect(table.getByRole("row", { name: /working-model/ })).toContainText(
    "Passed · 200",
  );
  await page.getByLabel("Probe status").selectOption("Failed");
  await expect(table.getByRole("row", { name: /working-model/ })).toHaveCount(
    0,
  );
  await page.getByLabel("Test scope").selectOption("failed");
  await testTargets.click();
  await expect(testTargets).toBeEnabled();
  expect(posts.map(({ index }) => index)).toEqual([0, 1, 0, 1]);
  await page.getByRole("button", { name: "Providers", exact: true }).click();
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await expect(table.getByRole("row", { name: /broken-model/ })).toContainText(
    "Target unavailable",
  );
  await expect(table.getByRole("row", { name: /working-model/ })).toBeVisible();
  await page.reload();
  await expect(table.getByRole("row", { name: /broken-model/ })).toContainText(
    "Target unavailable",
  );
  await expect(table.getByRole("row", { name: /working-model/ })).toBeVisible();
});

test("provider bulk checks report listing and inference separately", async ({
  page,
}) => {
  const posts = await mock(page, { multi: true, listing: true });
  await page.getByRole("button", { name: "Providers", exact: true }).click();
  await page
    .getByRole("checkbox", { name: "Select openai for target checks" })
    .check();
  await page.getByLabel("Test scope").selectOption("selected");
  await page.getByRole("button", { name: "Test targets", exact: true }).click();
  const table = page.getByRole("table", { name: "Target results" });
  await expect(table.getByRole("row", { name: /broken-model/ })).toContainText(
    "Failed · 503",
  );
  await expect(
    table.getByRole("row", { name: /Model listing openai/ }),
  ).toContainText("Passed · 200");
  await expect(table.getByRole("row", { name: /working-model/ })).toHaveCount(
    0,
  );
  expect(posts.map(({ index }) => index)).toEqual([0]);
});

test("alias routing reflects probes, fallback attempts and preset payloads", async ({
  page,
}) => {
  await mock(page, { multi: true });
  const card = modelRow(page, "chat-default");
  await card
    .getByRole("checkbox", { name: "Select chat-default for target checks" })
    .check();
  await page.getByLabel("Test scope").selectOption("selected");
  await page.getByRole("button", { name: "Test targets", exact: true }).click();
  await expect(
    page.getByRole("table", { name: "Target results" }),
  ).toContainText("Passed");
  await chooseRowAction(page, card, "Test chat-default");
  await expect(card.locator(".model-test")).toContainText("Connected");
  await chooseRowAction(page, card, "Edit routing");
  const editor = formDialog(page, /^(Create model|Edit .+)$/);
  const tree = editor.getByRole("region", { name: "Routing path" });
  await expect(
    tree.getByRole("listitem").filter({ hasText: "broken-model" }),
  ).toContainText("Target probe failed");
  await expect(tree.getByText("Failed · attempt 1 · 503")).toBeVisible();
  await expect(tree.getByText("Answered · attempt 2 · 200")).toBeVisible();
  await editor
    .getByLabel("Routing", { exact: true })
    .selectOption("Load balance");
  await editor.getByRole("button", { name: "Apply preset" }).click();
  await expect(
    tree.getByText("Weighted routing", { exact: false }),
  ).toBeVisible();
  await expect(tree.getByText("Answered · attempt 2 · 200")).toHaveCount(0);
  await editor.getByRole("button", { name: /preview/i }).click();
  const body = editor.locator('pre[aria-label="API request body"]');
  const yaml = editor.locator('pre[aria-label="YAML configuration"]');
  await expect(body).toContainText('"weight": 1');
  await expect(yaml).toContainText('attempt_timeout: "20s"');
  await editor
    .getByLabel("Routing", { exact: true })
    .selectOption("Fallback + retries");
  await editor.getByRole("button", { name: "Apply preset" }).click();
  await expect(body).toContainText('"max_attempts": 2');
  await expect(yaml).toContainText("max_attempts: 2");
  await expect(body).not.toContainText('"weight"');
  await editor.getByLabel("Routing", { exact: true }).selectOption("Fallback");
  await editor.getByRole("button", { name: "Apply preset" }).click();
  await expect(body).toContainText("working-model");
  await expect(body).not.toContainText('"retry"');
  await editor
    .getByLabel("Routing", { exact: true })
    .selectOption("Single target");
  await editor.getByRole("button", { name: "Apply preset" }).click();
  await expect(body).not.toContainText("working-model");
  await expect(body).not.toContainText('"retry"');
});
