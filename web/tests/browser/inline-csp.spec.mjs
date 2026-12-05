import { test, expect } from "./audited.mjs";

test("production UI boots with hash-only CSP and no cross-pod JS/CSS fetch", async ({
  page,
}) => {
  const assets = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname.startsWith("/ui/assets/"))
      assets.push(request.url());
  });
  await page.route("**/ui/assets/**", (route) =>
    route.fulfill({
      status: 503,
      body: "Other image does not have this asset",
    }),
  );
  await page.route("**/api/v1/admin/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    return path.endsWith("/auth/providers")
      ? route.fulfill({ json: { providers: [] } })
      : route.fulfill({
          status: 401,
          json: { error: { message: "Synthetic session required" } },
        });
  });
  const response = await page.goto("/ui/");
  const policy = response.headers()["content-security-policy"];
  expect(policy).toContain("script-src 'sha256-");
  expect(policy).toContain("style-src 'sha256-");
  expect(policy).not.toContain("unsafe-inline");
  expect(policy).not.toContain("unsafe-eval");
  await expect(
    page.getByRole("heading", { name: "See the whole journey.", exact: true }),
  ).toBeVisible();
  expect(assets).toEqual([]);
  const result = await page.evaluate(async () => {
    const script = document.createElement("script");
    script.textContent = "window.__untrustedInlineExecuted=true";
    document.body.appendChild(script);
    const style = document.createElement("style");
    style.textContent = "body{display:none !important}";
    document.head.appendChild(style);
    await new Promise((resolve) => setTimeout(resolve, 25));
    return {
      executed: window.__untrustedInlineExecuted === true,
      display: getComputedStyle(document.body).display,
    };
  });
  expect(result.executed).toBe(false);
  expect(result.display).not.toBe("none");
});
