import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";
import { quotaCatalog, quotaLedger, quotaStatus } from "./quota-fixture.mjs";
const job = () => ({
  id: "a".repeat(32),
  model: "video-synthetic",
  team_id: "platform",
  state: "queued",
  seconds: 5,
  variant: "runway_gen45_mp4",
  version: 2,
  request_id: "synthetic-video-journey",
  trace_id: "b".repeat(32),
  reservation_id: "c".repeat(32),
  created_at: "2026-10-24T06:00:00Z",
  updated_at: "2026-10-24T06:00:00Z",
  owner_kind: "workload",
  owner_id: "creator",
});
async function setup(page, { enabled = true, delayed = false } = {}) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    quota_management: true,
    budget_limits: true,
    quota_media: true,
    quota_video: enabled,
  });
  config.permissions.push("quotas:read", "quotas:manage");
  config.providers.push({
    id: "runway-synthetic",
    protocol: "runway",
    base_url: "https://api.dev.runwayml.com/v1",
    api_version: "2024-11-06",
  });
  config.models.push({
    id: "video-synthetic",
    capabilities: ["video"],
    targets: [
      {
        provider: "runway-synthetic",
        model: "gen4.5",
        paths: { video: "/text_to_video" },
      },
    ],
  });
  const requests = [];
  let complete;
  let current = job();
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/quota-policies"
              ? quotaCatalog()
              : path === "/quota-policies/status"
                ? quotaStatus()
                : path === "/quota-policies/ledger"
                  ? quotaLedger()
                  : path === "/analytics"
                    ? fixtures.report
                    : { items: [] },
    });
  });
  await page.route("**/v1/video**", async (route) => {
    const req = route.request();
    requests.push({
      method: req.method(),
      path: new URL(req.url()).pathname,
      body: req.postDataJSON(),
      headers: req.headers(),
    });
    if (delayed && req.method() === "GET")
      await new Promise((resolve) => (complete = resolve));
    if (req.method() === "GET")
      return route.fulfill({
        json: { items: [current], limit: 25, offset: 0 },
      });
    if (req.url().endsWith("/refresh"))
      current = {
        ...current,
        version: 3,
        state: "succeeded",
        outputs: ["https://synthetic.example/video.mp4?token=temporary"],
      };
    return route.fulfill({
      status: req.url().endsWith("/generations") ? 202 : 200,
      json: current,
    });
  });
  await page.goto("/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Budget & TPM", exact: true })
    .click();
  if (await toggle.isVisible())
    await page.waitForFunction(
      () =>
        document.querySelector(".sidebar").getBoundingClientRect().right <= 0,
    );
  if (enabled) {
    await page.getByRole("tab", { name: "Video jobs", exact: true }).click();
    await openFold(page, "Submit a paid generation");
  }
  return { requests, release: () => complete?.() };
}
test("video creation is explicit, bearer-only and idempotent; leaving discards credentials", async ({
  page,
}) => {
  const { requests } = await setup(page);
  expect(requests).toHaveLength(0);
  await page
    .getByLabel("Inference key", { exact: true })
    .fill("synthetic-video-key-123");
  await page
    .getByRole("combobox", { name: "Model alias", exact: true })
    .selectOption("video-synthetic");
  await page.getByLabel("Prompt", { exact: true }).fill("Synthetic landscape");
  expect(requests).toHaveLength(0);
  await page
    .getByRole("button", { name: "Submit generation", exact: true })
    .click();
  await expect(
    page.getByText("synthetic-video-journey", { exact: true }),
  ).toBeVisible();
  // The owner the job was created with is shown.
  await expect(
    page.getByText("Owner at creation: workload creator", { exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Submit generation", exact: true })
    .click();
  await expect.poll(() => requests.length).toBe(2);
  expect(requests[0].headers.authorization).toBe(
    "Bearer synthetic-video-key-123",
  );
  expect(requests[0].headers["idempotency-key"]).toBe(
    requests[1].headers["idempotency-key"],
  );
  expect(requests[0].headers["x-csrf-token"]).toBeUndefined();
  expect(requests[0].body.duration).toBe(5);
  await page
    .getByRole("button", { name: "Refresh status", exact: true })
    .click();
  await expect(page.getByText("succeeded", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Open generated video", exact: true }),
  ).toHaveAttribute("rel", "noopener noreferrer");
  await page
    .getByRole("tab", { name: "Limits & reservations", exact: true })
    .click();
  await page.getByRole("tab", { name: "Video jobs", exact: true }).click();
  await expect(page.getByLabel("Inference key", { exact: true })).toHaveValue(
    "",
  );
  expect(
    await page.evaluate(() =>
      JSON.stringify({ ...localStorage, ...sessionStorage }),
    ),
  ).not.toContain("synthetic-video-key-123");
});
test("changing a key discards pending inventory; disabled flag exposes no job controls", async ({
  page,
}) => {
  const { requests, release } = await setup(page, { delayed: true });
  await page
    .getByLabel("Inference key", { exact: true })
    .fill("synthetic-original-key");
  await page.getByRole("button", { name: "Load my jobs", exact: true }).click();
  await expect.poll(() => requests.length).toBe(1);
  await page
    .getByLabel("Inference key", { exact: true })
    .fill("synthetic-new-key");
  release();
  await expect(
    page.getByText("synthetic-video-journey", { exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Load my jobs", exact: true }),
  ).toBeEnabled();
  await setup(page, { enabled: false });
  await expect(
    page.getByRole("tab", { name: "Video jobs", exact: true }),
  ).toHaveCount(0);
});
test("video controls and job metadata do not overlap on mobile", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setup(page);
  await page
    .getByLabel("Inference key", { exact: true })
    .fill("synthetic-video-key");
  await page.getByRole("button", { name: "Load my jobs", exact: true }).click();
  await expect(
    page.getByText("synthetic-video-journey", { exact: true }),
  ).toBeVisible();
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true);
  const boxes = await page
    .locator(".quota-video-fields label")
    .evaluateAll((nodes) =>
      nodes.map((n) => {
        const r = n.getBoundingClientRect();
        return { y: r.y, height: r.height };
      }),
    );
  expect(boxes[1].y).toBeGreaterThan(boxes[0].y + boxes[0].height);
});
