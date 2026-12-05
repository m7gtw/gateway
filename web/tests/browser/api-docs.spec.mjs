import { test, expect } from "./audited.mjs";

test("Swagger UI renders the real contract under a strict policy", async ({
  page,
}) => {
  const violations = [];
  page.on("console", (m) => {
    if (/Content Security Policy|Refused to/i.test(m.text()))
      violations.push(m.text());
  });
  const response = await page.goto("/docs/swagger/");
  expect(response.headers()["content-security-policy"]).toContain(
    "script-src 'self'",
  );
  await expect(page.locator(".swagger-ui .info .title")).toContainText(
    /m7gtw/i,
  );
  await expect(page.locator(".servers select")).toHaveValue("/");
  const operations = page.locator(".opblock");
  // Swagger UI renders tag sections as they scroll in; the filter shows that
  // every resource group is present.
  for (const [filter, path] of [
    ["Vector stores", "/v1/vector_stores/{id}/search"],
    ["Keys", "/api/v1/admin/keys/{id}/rotate"],
    ["Text generation", "/v1/chat/completions"],
    ["MCP administration", "/api/v1/admin/mcp/managed-servers"],
  ]) {
    await page.locator(".operation-filter-input").fill(filter);
    await expect(
      page.locator(".opblock-summary-path", { hasText: path }).first(),
    ).toBeVisible();
  }
  await page.locator(".operation-filter-input").fill("Vector stores");
  await expect.poll(() => operations.count()).toBe(22);
  expect(violations).toEqual([]);
});
