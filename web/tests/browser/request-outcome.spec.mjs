import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// A stream the provider cut after it started keeps the 200 the
// client received. The request log shows it as a failure and says why; a
// complete request beside it stays a plain 200.

const cut = {
  ...fixtures.event,
  request_id: "request_cut_0123456789abcdef0123456789",
  error_code: "stream_interrupted",
  output_tokens: undefined,
};

async function setup(page, viewport) {
  await page.setViewportSize(viewport);
  const config = structuredClone(fixtures.config);
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: { items: [cut, fixtures.event], has_more: false, next_offset: 0 },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/#/logs");
}

for (const viewport of [
  { width: 1440, height: 1000 },
  { width: 390, height: 844 },
]) {
  test(`a cut stream reads as a failure in the request log at ${viewport.width}px`, async ({
    page,
  }) => {
    await setup(page, viewport);
    const interrupted = page.locator(".status.bad", {
      hasText: "200 · interrupted",
    });
    await expect(interrupted).toHaveCount(1);
    await expect(interrupted).toHaveAttribute(
      "title",
      /provider cut the answer/,
    );
    const complete = page.locator(".status.ok");
    await expect(complete).toHaveCount(1);
    await expect(complete).toHaveText("200");
    // The note stays on one line with its status, inside the page.
    const box = await interrupted.boundingBox();
    expect(box.height).toBeLessThan(40);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
}
