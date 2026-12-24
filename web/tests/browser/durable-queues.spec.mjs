import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const profile = {
  max_depth: 1000,
  max_attempts: 8,
  max_payload_bytes: 1048576,
  visibility_timeout_seconds: 60,
  heartbeat_seconds: 15,
  job_timeout_seconds: 30,
  backoff_base_seconds: 5,
  backoff_max_seconds: 900,
  concurrency: 2,
  completed_retention_hours: 24,
  dead_letter_retention_hours: 168,
};
const letter = (over) => ({
  id: "qj_0123456789abcdef0123456789abcdef",
  queue: "log_delivery",
  subject: "siem",
  state: "dead",
  attempts: 8,
  max_attempts: 8,
  last_error_class: "timeout",
  payload_bytes: 120,
  payload_sha256: "ab".repeat(32),
  reprocessed: 0,
  idempotent: true,
  enqueued_at: "2026-11-15T01:00:00Z",
  available_at: "2026-11-15T01:00:00Z",
  dead_at: "2026-11-15T02:00:00Z",
  ...over,
});

async function open(
  page,
  { width = 1440, enabled = true, manage = true } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.durable_queues = enabled;
  config.durable_queues = {
    poll_interval_ms: 1000,
    log_delivery: profile,
    alert_delivery: { ...profile, max_depth: 500 },
    fx_refresh: { ...profile, concurrency: 1 },
  };
  const base = (config.permissions || []).filter(
    (p) => !p.startsWith("queues:"),
  );
  config.permissions = [
    ...base,
    "queues:read",
    ...(manage ? ["queues:manage"] : []),
  ];
  const calls = [];
  let dead = [
    letter({}),
    letter({
      id: "qj_1123456789abcdef0123456789abcdef",
      last_error_class: "rejected",
      attempts: 1,
    }),
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const u = new URL(req.url());
    const path = u.pathname.replace("/api/v1/admin", "");
    if (path.startsWith("/queues")) {
      calls.push({
        method: req.method(),
        path,
        query: Object.fromEntries(u.searchParams),
        body: req.postData() ? JSON.parse(req.postData()) : undefined,
        csrf: req.headers()["x-csrf-token"],
      });
    }
    if (path === "/queues") {
      await route.fulfill({
        json: {
          poll_interval_ms: 1000,
          data: [
            {
              name: "log_delivery",
              description:
                "Log-destination batches that exhausted their in-memory retries",
              workload_ready: true,
              profile,
              stats: {
                ready: 3,
                delayed: 1,
                leased: 2,
                dead_letters: dead.length,
                done: 7,
              },
            },
          ],
        },
      });
      return;
    }
    if (path === "/queues/log_delivery/dead-letters") {
      await route.fulfill({ json: { data: dead } });
      return;
    }
    if (
      path === `/queues/log_delivery/dead-letters/${dead[0]?.id}` &&
      req.method() === "GET"
    ) {
      await route.fulfill({
        json: {
          ...dead[0],
          payload_preview: '{"request_id":"req-42"}',
          payload_truncated: false,
          payload_binary: false,
        },
      });
      return;
    }
    if (path.endsWith("/reprocess")) {
      const id = path.split("/")[4];
      dead = dead.filter((d) => d.id !== id);
      await route.fulfill({ json: { reprocessed: [id], count: 1 } });
      return;
    }
    if (path === "/queues/log_delivery/dead-letters/purge") {
      const n = dead.length;
      dead = [];
      await route.fulfill({ json: { purged: [], count: n } });
      return;
    }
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
  return {
    calls,
    nav: page.getByRole("button", { name: "Durable queues", exact: true }),
  };
}

for (const width of [1440, 390])
  test(`durable queues show counts, inspect, reprocess and purge dead letters at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { calls, nav } = await open(page, { width });
    await nav.click();
    const counts = page.getByRole("table", { name: "Queue counts" });
    await expect(counts).toContainText("log_delivery");
    await expect(counts).toContainText("3 ready");
    await expect(counts).toContainText("depth 1000");
    await page
      .locator("summary")
      .filter({ hasText: /^Queue profiles$/ })
      .click();
    const profiles = page.getByRole("table", { name: "Queue profile bounds" });
    await expect(profiles).toContainText("alert_delivery");
    await expect(profiles).toContainText("fx_refresh");
    await expect(profiles).toContainText("1048576 B");
    await expect(profiles).toContainText("168 h");
    await expect(
      profiles.getByRole("row", { name: /Jobs per replica/ }),
    ).toContainText("1");
    const letters = page.getByRole("table", { name: "Dead letters" });
    await expect(letters).toContainText("timeout");
    await expect(letters).toContainText("8/8 attempts");
    await page
      .getByRole("button", {
        name: "Manage qj_0123456789abcdef0123456789abcdef",
      })
      .click();
    await page
      .getByRole("button", {
        name: "Inspect qj_0123456789abcdef0123456789abcdef",
      })
      .click();
    await expect(page.locator("pre")).toContainText("req-42");
    await page
      .getByRole("button", {
        name: "Manage qj_0123456789abcdef0123456789abcdef",
      })
      .click();
    await page
      .getByRole("button", {
        name: "Reprocess qj_0123456789abcdef0123456789abcdef",
      })
      .click();
    await expect(page.getByRole("status")).toContainText(
      "sent back to the queue",
    );
    await expect(letters).not.toContainText(
      "qj_0123456789abcdef0123456789abcdef",
    );
    await page.getByRole("button", { name: "Dead letter actions" }).click();
    page.once("dialog", (d) => d.accept());
    await page.getByRole("button", { name: "Purge all" }).click();
    await expect(page.getByRole("status")).toContainText("Dead letters purged");
    await expect(page.getByText("No dead letters")).toBeVisible();
    const reprocess = calls.find((c) => c.path.endsWith("/reprocess"));
    expect(reprocess.method).toBe("POST");
    expect(reprocess.csrf).toBe("synthetic-csrf");
    const purge = calls.find((c) => c.path.endsWith("/purge"));
    expect(purge.body).toEqual({ all: true, confirm: true });
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("durable queues: read-only role sees no actions; flag off hides the page", async ({
  page,
}) => {
  const { nav } = await open(page, { manage: false });
  await nav.click();
  await expect(page.getByRole("table", { name: "Dead letters" })).toContainText(
    "timeout",
  );
  await expect(page.getByRole("button", { name: /^Manage qj_/ })).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("button", { name: "Dead letter actions" }),
  ).toHaveCount(0);
  const off = await open(page, { enabled: false });
  await expect(off.nav).toHaveCount(0);
});
