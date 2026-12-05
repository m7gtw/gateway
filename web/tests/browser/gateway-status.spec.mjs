import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

async function open(page, readiness, { panic = false } = {}) {
  const config = structuredClone(fixtures.config);
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/panic")
      data = {
        engaged: panic,
        reason: panic ? "drill" : "",
        actor: "",
        at: "",
      };
    else if (path === "/config") data = config;
    return route.fulfill({ json: data });
  });
  let calls = 0;
  await page.route("**/health/ready", (route) => {
    calls++;
    return readiness(route);
  });
  await page.goto("/ui");
  return () => calls;
}

for (const [name, readiness, label, short] of [
  [
    "ready",
    (r) => r.fulfill({ status: 200, body: "" }),
    "Gateway ready",
    "READY",
  ],
  [
    "draining",
    (r) => r.fulfill({ status: 503, body: "" }),
    "Gateway draining",
    "DRAINING",
  ],
  [
    "unavailable",
    (r) => r.abort("connectionrefused"),
    "Gateway unavailable",
    "UNAVAILABLE",
  ],
])
  test(`status indicators report a ${name} gateway, never a fixed online label`, async ({
    page,
  }) => {
    const calls = await open(page, readiness);
    const card = page.locator(".system-card");
    await expect(card).toContainText(label);
    await expect(card).toHaveAttribute("data-state", name);
    await expect(page.locator(".live-indicator")).toHaveText(short);
    await expect(page.locator(".live-indicator")).toHaveAttribute(
      "title",
      /last checked .* does not check PostgreSQL/,
    );
    await expect(page.getByText("Gateway online")).toHaveCount(0);
    await expect(page.getByText("LIVE DATA")).toHaveCount(0);
    expect(calls()).toBeGreaterThan(0);
  });

test("the status recovers on the next check after the gateway comes back", async ({
  page,
}) => {
  await page.clock.install();
  let up = false;
  await open(page, (r) =>
    up ? r.fulfill({ status: 200, body: "" }) : r.abort("connectionrefused"),
  );
  await expect(page.locator(".system-card")).toContainText(
    "Gateway unavailable",
  );
  up = true;
  await page.clock.runFor(30_000);
  await expect(page.locator(".system-card")).toContainText("Gateway ready");
});

test("an engaged emergency stop is never shown as ready", async ({ page }) => {
  await open(page, (r) => r.fulfill({ status: 200, body: "" }), {
    panic: true,
  });
  await expect(page.locator(".system-card")).toContainText("Traffic stopped");
  await expect(page.locator(".live-indicator")).toHaveText("STOPPED");
});

test("returning to a hidden tab shows checking until a fresh answer, never stale", async ({
  page,
}) => {
  await page.clock.install();
  let calls = 0,
    release = null;
  await open(page, async (r) => {
    calls++;
    // Hold the check made on return until the label has been observed.
    if (calls > 1) await new Promise((resolve) => (release = resolve));
    return r.fulfill({ status: 200, body: "" });
  });
  const card = page.locator(".system-card");
  await expect(card).toContainText("Gateway ready");
  const setVisibility = (state) =>
    page.evaluate((value) => {
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        get: () => value,
      });
      document.dispatchEvent(new Event("visibilitychange"));
    }, state);
  await setVisibility("hidden");
  // Jump the clock: running every animation frame for two minutes is slow.
  await page.clock.fastForward(120_000);
  expect(calls).toBe(1);
  await setVisibility("visible");
  await expect(card).toContainText("Checking gateway");
  await expect(card).not.toContainText("stale");
  await expect.poll(() => calls).toBe(2);
  release();
  await expect(card).toContainText("Gateway ready");
});
