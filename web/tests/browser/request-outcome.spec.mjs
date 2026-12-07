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

// A request for a model the key may not call serves no model. The log shows
// the name the client asked for, so the operator sees which alias to grant
// or which name the client picked on its own.
const refused = {
  ...fixtures.event,
  request_id: "request_refused_0123456789abcdef01234567",
  status: 403,
  error_code: "model_forbidden",
  model: "",
  provider: "",
  requested_model: "claude-sonnet-5-5",
  input_tokens: undefined,
  output_tokens: undefined,
};

for (const viewport of [
  { width: 1440, height: 1000 },
  { width: 390, height: 844 },
]) {
  test(`a refused model shows the name asked for at ${viewport.width}px`, async ({
    page,
  }) => {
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
      if (path === "/analytics")
        return route.fulfill({ json: fixtures.report });
      if (path === "/logs")
        return route.fulfill({
          json: {
            items: [refused, fixtures.event],
            has_more: false,
            next_offset: 0,
          },
        });
      return route.fulfill({ json: { data: [], items: [] } });
    });
    await page.goto("/ui/#/logs");
    const asked = page.locator(".log-refused-model");
    await expect(asked).toHaveCount(1);
    await expect(asked).toHaveText("Asked for claude-sonnet-5-5");
    await expect(asked).toHaveAttribute("title", /refused before any model/);
    // The served request beside it has no such note (one note, two rows),
    // and the refusal keeps its status.
    await expect(page.locator(".status.bad")).toContainText("403");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
}
