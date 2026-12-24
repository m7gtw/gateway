import { dialogOverflow, formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const channels = [
  {
    id: "ops",
    name: "Ops Slack",
    kind: "slack",
    events: ["quota_budget_threshold"],
    disabled: false,
    source: "yaml",
    declared: true,
    url_env: "OPS_SLACK_URL",
    url_configured: true,
    url_origin: "https://hooks.slack.com",
    signing_secret_configured: false,
    stats: { pending: 1, delivered: 4, failed: 0 },
  },
  {
    id: "finance",
    name: "Finance hook",
    kind: "webhook",
    events: ["quota_budget_threshold"],
    disabled: false,
    source: "console",
    declared: false,
    url_configured: true,
    url_origin: "https://hooks.example.com",
    signing_secret_configured: true,
    stats: { pending: 0, delivered: 2, failed: 1 },
  },
];
const deliveries = [
  {
    channel_id: "finance",
    alert_id: "qalert_1",
    event: "quota_budget_threshold",
    status: "failed",
    attempts: 1,
    next_attempt_at: "2026-10-25T10:00:00Z",
    last_http_status: 400,
    last_error_class: "upstream_rejected",
    created_at: "2026-10-25T09:59:00Z",
  },
];

async function mock(
  page,
  {
    role = "admin",
    width = 1440,
    digests = false,
    configured = false,
    digestDelivery = false,
    rotation = false,
    overlap = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const calls = [];
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.features.alert_channels = true;
  config.features.alert_channel_management = true;
  config.features.alert_digests = digests;
  config.features.alert_signing_rotation = rotation;
  config.permissions = [...config.permissions, "alerts:read"];
  if (role === "admin") config.permissions.push("alerts:manage");
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    calls.push({
      method: req.method(),
      path,
      query: url.search,
      csrf: req.headers()["x-csrf-token"],
      body: req.postDataJSON(),
    });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "c" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/alert-channels" && req.method() === "GET")
      return route.fulfill({
        json: {
          version: 9,
          data: channels.map((ch) => ({
            ...ch,
            ...(configured
              ? { digest: { enabled: true, interval: "", max_alerts: 0 } }
              : {}),
            ...(overlap && ch.id === "finance"
              ? {
                  previous_signing_secret_configured: true,
                  previous_signing_secret_until: "2026-11-17T10:00:00Z",
                }
              : {}),
          })),
          alerting: { signing_overlap: "24h0m0s" },
          events: ["quota_budget_threshold"],
          kinds: ["webhook", "slack", "teams"],
          max_attempts: 8,
        },
      });
    if (path === "/alert-deliveries")
      return route.fulfill({
        json: {
          items: digestDelivery
            ? [
                ...deliveries,
                {
                  channel_id: "finance",
                  alert_id: "adigest_test",
                  event: "alert_digest",
                  status: "failed",
                  attempts: 2,
                  next_attempt_at: "2026-10-25T10:00:00Z",
                  created_at: "2026-10-25T09:59:00Z",
                  digest: {
                    id: "adigest_test",
                    window_start: "2026-10-24T09:59:00Z",
                    window_end: "2026-10-25T09:59:00Z",
                    alert_count: 12,
                    group_type: "team",
                    group_id: "team-finance",
                  },
                },
              ]
            : deliveries,
          has_more: false,
          next_offset: digestDelivery ? 2 : 1,
        },
      });
    if (path.endsWith("/test"))
      return route.fulfill({
        json: {
          delivered: false,
          http_status: 503,
          error_class: "upstream_retryable",
          latency_ms: 40,
        },
      });
    // A slow retry lets the filter change while the action is in flight.
    if (path.endsWith("/retry"))
      await new Promise((resolve) => setTimeout(resolve, 400));
    if (req.method() !== "GET") return route.fulfill({ json: { version: 10 } });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/price-book")
      return route.fulfill({
        json: { version: 1, source: "yaml", prices: config.price_book },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Alert channels", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Alert channels",
  );
  if (await toggle.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  return calls;
}

test("lists channels without URLs and creates a webhook with exact fields", async ({
  page,
}) => {
  const calls = await mock(page);
  const list = page
    .getByRole("region", { name: "Alert channel results" })
    .or(page.getByLabel("Alert channel results"));
  await expect(list).toContainText("https://hooks.slack.com");
  await expect(list).toContainText("Signed");
  await expect(page.getByText("YAML", { exact: false }).first()).toBeVisible();
  // YAML channels can be tested but not edited.
  const yamlRow = page
    .locator(".identity-row")
    .filter({ hasText: "Ops Slack" });
  await yamlRow.getByRole("button", { name: "Manage Ops Slack" }).click();
  await expect(
    page.getByRole("button", { name: "Test", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Edit", exact: true }),
  ).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Add channel" }).click();
  const form = formDialog(page, /^(New alert channel|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("Audit-Hook");
  await form.getByLabel("Name").fill("Audit hook");
  await form.getByLabel("Kind").selectOption("webhook");
  await form.getByLabel("Kind").selectOption("email");
  await form.getByLabel("Webhook URL").fill("https://hooks.example.com/x");
  await expect(form).toContainText("Use smtps://host:465");
  await form.getByLabel("Kind").selectOption("webhook");
  await form.getByLabel("Webhook URL").fill("http://hooks.example.com/x");
  await expect(form).toContainText("URL must use https");
  await expect(
    form.getByRole("button", { name: "Save channel" }),
  ).toBeDisabled();
  await form
    .getByLabel("Webhook URL")
    .fill("https://hooks.example.com/private/path?sig=abc");
  await form
    .locator("summary")
    .filter({ hasText: "Signing, headers and channel state" })
    .click();
  await form.getByLabel(/Signing secret/).fill("whsec_0123456789abcdef");
  await form.getByRole("button", { name: "Save channel" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put).toEqual({
    method: "PUT",
    path: "/alert-channels/audit-hook",
    query: "",
    csrf: "c",
    body: {
      version: 9,
      channel: {
        id: "audit-hook",
        name: "Audit hook",
        kind: "webhook",
        events: ["quota_budget_threshold"],
        disabled: false,
      },
      url: "https://hooks.example.com/private/path?sig=abc",
      signing_secret: "whsec_0123456789abcdef",
    },
  });
});

test("test send and failed delivery retry are explicit", async ({ page }) => {
  const calls = await mock(page);
  const row = page
    .getByLabel("Alert channel results")
    .locator(".identity-row")
    .filter({ hasText: "Finance hook" });
  await page.getByRole("button", { name: "Manage Finance hook" }).click();
  await page.getByRole("button", { name: "Test" }).click();
  await expect(row).toContainText("test upstream_retryable (503)");
  await page
    .locator("summary")
    .filter({ hasText: /^Recent deliveries$/ })
    .click();
  const delivery = page.getByLabel("Alert deliveries");
  await expect(delivery).toContainText("HTTP 400 · upstream_rejected");
  await delivery
    .getByRole("button", { name: "Manage delivery qalert_1" })
    .click();
  await page.getByRole("button", { name: "Retry", exact: true }).click();
  await expect
    .poll(() => calls.filter((c) => c.method === "POST").length)
    .toBe(2);
  expect(calls.filter((c) => c.method === "POST").map((c) => c.path)).toEqual([
    "/alert-channels/finance/test",
    "/alert-deliveries/finance/qalert_1/retry",
  ]);
  const lists = () => calls.filter((c) => c.path === "/alert-deliveries");
  const before = lists().length;
  await delivery.getByLabel("Delivery status").selectOption("failed");
  await expect
    .poll(
      () => calls.filter((c) => c.path === "/alert-deliveries").at(-1)?.query,
    )
    .toContain("status=failed");
  // The retry's own reload, sent after the filter changed, keeps it.
  await expect.poll(() => lists().length).toBe(before + 2);
  expect(lists().map((c) => c.query)).toEqual([
    ...lists()
      .slice(0, before)
      .map((c) => c.query),
    "?limit=50&status=failed",
    "?limit=50&status=failed",
  ]);
});

test("viewer reads channels and deliveries without actions", async ({
  page,
}) => {
  await mock(page, { role: "viewer" });
  await expect(page.getByRole("button", { name: "Add channel" })).toHaveCount(
    0,
  );
  await expect(
    page
      .getByLabel("Alert channel results")
      .getByRole("button", { name: /^Manage / }),
  ).toHaveCount(0);
  await expect(
    page.getByLabel("Alert deliveries").locator(".row-menu-toggle"),
  ).toHaveCount(0);
});

test("page fits at mobile width", async ({ page }) => {
  await mock(page, { width: 390 });
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
  await page
    .locator("summary")
    .filter({ hasText: /^Recent deliveries$/ })
    .click();
  const select = page.getByLabel("Delivery status");
  expect(
    await select.evaluate((el) => getComputedStyle(el).backgroundColor),
  ).not.toBe("rgb(255, 255, 255)");
  const lists = page.locator(".identity-list");
  const first = await lists.nth(0).boundingBox();
  const second = await lists.nth(1).boundingBox();
  expect(second.y - (first.y + first.height)).toBeGreaterThanOrEqual(12);
  await page.screenshot({
    path: "test-results/screenshots/alert-channels-390.png",
    fullPage: true,
  });
});

test("alert names preserve 80 Unicode runes and server rejects 81 without losing draft", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Add channel", exact: true }).click();
  const form = formDialog(page, /^(New alert channel|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("unicode");
  const name = "😀".repeat(80);
  await form.getByLabel("Name", { exact: true }).fill(name);
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue(name);
  await form
    .getByLabel("Webhook URL", { exact: true })
    .fill("https://hooks.example.com");
  await form.getByRole("button", { name: "Save channel", exact: true }).click();
  await expect(form).toHaveCount(0);
  expect(calls.filter((c) => c.method === "PUT").at(-1).body.channel.name).toBe(
    name,
  );
  await page.getByRole("button", { name: "Add channel", exact: true }).click();
  await form.getByLabel("ID", { exact: true }).fill("unicode-denied");
  await form.getByLabel("Name", { exact: true }).fill(name + "😀");
  await form
    .getByLabel("Webhook URL", { exact: true })
    .fill("https://hooks.example.com");
  await page.route(
    "**/api/v1/admin/alert-channels/unicode-denied",
    async (route) => {
      if (route.request().method() === "PUT")
        return route.fulfill({
          status: 400,
          json: {
            error: { message: "name must contain at most 80 characters" },
          },
        });
      await route.fallback();
    },
  );
  await form.getByRole("button", { name: "Save channel", exact: true }).click();
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue(
    name + "😀",
  );
  await expect(
    page.getByText("name must contain at most 80 characters", { exact: true }),
  ).toBeVisible();
});

test("digest policy stages with flag off, validates bounds and preserves omitted secrets", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Manage Finance hook" }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const form = formDialog(page, /^(New alert channel|Edit .+)$/);
  await form
    .locator("summary")
    .filter({ hasText: "Digest and routing" })
    .click();
  await expect(form.getByTestId("digest-feature-state")).toContainText(
    "Feature disabled",
  );
  await form.getByLabel("Enable periodic digest for this channel").check();
  await expect(form.getByLabel("Digest interval", { exact: true })).toHaveValue(
    "24h",
  );
  await expect(form.getByLabel("Maximum alerts per digest")).toHaveValue("100");
  await form.getByLabel("Digest interval", { exact: true }).fill("59s");
  await expect(form.getByRole("alert")).toContainText("1m through 168h");
  await expect(
    form.getByRole("button", { name: "Save channel" }),
  ).toBeDisabled();
  await form.getByLabel("Digest interval", { exact: true }).fill("1m0.5s");
  await expect(form.getByRole("alert")).toContainText("1m through 168h");
  await expect(
    form.getByRole("button", { name: "Save channel" }),
  ).toBeDisabled();
  await form.getByLabel("Digest interval", { exact: true }).fill("1h30m");
  await form.getByLabel("Maximum alerts per digest").fill("501");
  await expect(form.getByRole("alert")).toContainText("1 through 500");
  await form.getByLabel("Maximum alerts per digest").fill("250");
  await form.getByRole("button", { name: "Save channel" }).click();
  await expect(form).toHaveCount(0);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.channel.digest).toEqual({
    enabled: true,
    interval: "1h30m",
    max_alerts: 250,
  });
  expect(put.body.url).toBeUndefined();
  expect(put.body.signing_secret).toBeUndefined();
  expect(put.csrf).toBe("c");
});

test("configured digest defaults and immutable delivery summaries are distinct from individual alerts", async ({
  page,
}) => {
  const calls = await mock(page, { configured: true, digestDelivery: true });
  const row = page
    .getByLabel("Alert channel results")
    .locator(".identity-row")
    .filter({ hasText: "Finance hook" });
  await expect(row).toContainText(
    "Configured digest paused · next-window policy: every 24h · up to 100 alerts · feature disabled",
  );
  await page
    .locator("summary")
    .filter({ hasText: /^Recent deliveries$/ })
    .click();
  const digest = page
    .locator(".alert-delivery")
    .filter({ hasText: "adigest_test" });
  await expect(digest).toContainText("Periodic digest");
  await expect(digest).toContainText("12 alerts · team: team-finance");
  await expect(digest).toContainText("Observation window:");
  await expect(digest).toContainText(
    "Digest dispatch paused: feature disabled.",
  );
  await expect(
    page.locator(".alert-delivery").filter({ hasText: "qalert_1" }),
  ).toContainText("quota_budget_threshold");
  await digest
    .getByRole("button", { name: "Manage delivery adigest_test" })
    .click();
  await page.getByRole("button", { name: "Retry", exact: true }).click();
  await expect
    .poll(() => calls.filter((c) => c.method === "POST").at(-1)?.path)
    .toBe("/alert-deliveries/finance/adigest_test/retry");
  await page.getByRole("button", { name: "Manage Finance hook" }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const form = formDialog(page, /^(New alert channel|Edit .+)$/);
  await form.getByRole("button", { name: "Save channel" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  expect(
    calls.filter((c) => c.method === "PUT").at(-1).body.channel.digest,
  ).toEqual({ enabled: true, interval: "", max_alerts: 0 });
});

test("observed write denial clears private digest draft and stops stale write controls", async ({
  page,
}) => {
  await mock(page, { digests: true, configured: true });
  await page.getByRole("button", { name: "Manage Finance hook" }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const form = formDialog(page, /^(New alert channel|Edit .+)$/);
  await form
    .getByLabel("Webhook URL (leave empty to keep)")
    .fill("https://hooks.example.com/private-test-digest");
  await form
    .locator("summary")
    .filter({ hasText: "Signing, headers and channel state" })
    .click();
  await form.getByLabel(/Signing secret/).fill("PRIVATE_DIGEST_SECRET_1234");
  await page.route("**/api/v1/admin/alert-channels/finance", async (route) => {
    if (route.request().method() === "PUT")
      return route.fulfill({
        status: 403,
        json: { error: { message: "Access changed" } },
      });
    return route.fallback();
  });
  await form.getByRole("button", { name: "Save channel" }).click();
  await expect(form).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Add channel" })).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("button", { name: "Edit", exact: true }),
  ).toHaveCount(0);
  await expect(page.locator('input[type="password"]')).toHaveCount(0);
  expect(
    await page.evaluate(
      () => JSON.stringify(localStorage) + JSON.stringify(sessionStorage),
    ),
  ).not.toContain("PRIVATE_DIGEST");
});

for (const width of [1440, 390]) {
  test(`digest policy and delivery layout remain bounded at ${width}`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await mock(page, {
      width,
      digests: true,
      configured: true,
      digestDelivery: true,
    });
    const results = page.getByLabel("Alert channel results");
    const resultsBox = await results.boundingBox();
    await page.getByRole("button", { name: "Manage Finance hook" }).click();
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    const form = formDialog(page, /^(New alert channel|Edit .+)$/);
    await form
      .locator("summary")
      .filter({ hasText: "Digest and routing" })
      .click();
    await expect(form.getByTestId("digest-feature-state")).toContainText(
      "Feature enabled",
    );
    const interval = form.getByLabel("Digest interval", { exact: true });
    expect(
      await interval.evaluate((el) => getComputedStyle(el).backgroundColor),
    ).not.toBe("rgb(255, 255, 255)");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
    await expect(form).toHaveAttribute("aria-modal", "true");
    expect(await dialogOverflow(form)).toBeLessThanOrEqual(1);
    expect(await results.boundingBox()).toEqual(resultsBox);
    await form.getByRole("button", { name: "Close", exact: true }).click();
    await page
      .locator("summary")
      .filter({ hasText: /^Recent deliveries$/ })
      .click();
    await expect(
      page.locator(".alert-delivery").filter({ hasText: "adigest_test" }),
    ).toContainText("12 alerts");
    await page.screenshot({
      path: `test-results/alert-digests-${width}.png`,
      fullPage: true,
    });
    expect(errors).toEqual([]);
  });
}

test("a read denial aborts an in-flight test and its late result cannot restore private state", async ({
  page,
}) => {
  await mock(page, { digests: true, configured: true });
  let release;
  const gate = new Promise((resolve) => {
    release = resolve;
  });
  let completed;
  const complete = new Promise((resolve) => {
    completed = resolve;
  });
  await page.route(
    "**/api/v1/admin/alert-channels/finance/test",
    async (route) => {
      await gate;
      try {
        await route.fulfill({
          json: { delivered: true, http_status: 200, latency_ms: 1 },
        });
      } catch {
        /* The component deliberately aborted this request after denial. */
      } finally {
        completed();
      }
    },
  );
  const start = page.waitForRequest((req) =>
    req.url().endsWith("/finance/test"),
  );
  await page.getByRole("button", { name: "Manage Finance hook" }).click();
  await page.getByRole("button", { name: "Test", exact: true }).click();
  await start;
  await page.route("**/api/v1/admin/alert-channels", async (route) =>
    route.fulfill({
      status: 403,
      json: { error: { message: "Access changed" } },
    }),
  );
  const aborted = page.waitForEvent("requestfailed", {
    predicate: (req) => req.url().endsWith("/finance/test"),
  });
  await page
    .locator("summary")
    .filter({ hasText: /^Recent deliveries$/ })
    .click();
  await page.getByLabel("Delivery status").selectOption("failed");
  await expect(page.getByRole("status")).toHaveText("Access changed");
  await aborted;
  release();
  await complete;
  await expect(formDialog(page, /^(New alert channel|Edit .+)$/)).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("button", { name: "Test", exact: true }),
  ).toHaveCount(0);
  await expect(page.getByText(/Test message sent/)).toHaveCount(0);
  await expect(page.getByText(/test delivered/)).toHaveCount(0);
});

test("rotates a webhook secret with an overlap and ends the overlap", async ({
  page,
}) => {
  const calls = await mock(page, { rotation: true, overlap: true });
  const row = page
    .getByLabel("Alert channel results")
    .locator(".identity-row")
    .filter({ hasText: "Finance hook" });
  await expect(row).toContainText("Rotating · previous secret also signs");
  await page.getByRole("button", { name: "Manage Finance hook" }).click();
  await page.getByRole("button", { name: "Edit" }).click();
  const form = formDialog(page, /^(New alert channel|Edit .+)$/);
  await form
    .locator("summary")
    .filter({ hasText: "Signing, headers and channel state" })
    .click();
  const rotate = form.getByLabel("Rotate with an overlap");
  await expect(rotate).toBeDisabled();
  await expect(form).toContainText("for the overlap (24h0m0s)");
  await form.getByLabel(/Signing secret/).fill("whsec_next_0123456789");
  await expect(rotate).toBeEnabled();
  // Typing a new secret makes ending the old overlap meaningless.
  await expect(form.getByLabel("End the overlap now")).toBeDisabled();
  await rotate.check();
  await form.getByRole("button", { name: "Save channel" }).click();
  await expect
    .poll(() => calls.filter((c) => c.method === "PUT").length)
    .toBe(1);
  expect(calls.find((c) => c.method === "PUT").body).toEqual({
    version: 9,
    channel: {
      id: "finance",
      name: "Finance hook",
      kind: "webhook",
      events: ["quota_budget_threshold"],
      disabled: false,
    },
    signing_secret: "whsec_next_0123456789",
    rotate_signing_secret: true,
  });
  await page.getByRole("button", { name: "Manage Finance hook" }).click();
  await page.getByRole("button", { name: "Edit" }).click();
  await form
    .locator("summary")
    .filter({ hasText: "Signing, headers and channel state" })
    .click();
  await form.getByLabel("End the overlap now").check();
  await form.getByRole("button", { name: "Save channel" }).click();
  await expect
    .poll(() => calls.filter((c) => c.method === "PUT").length)
    .toBe(2);
  const end = calls.filter((c) => c.method === "PUT")[1].body;
  expect(end.end_signing_overlap).toBe(true);
  expect(end).not.toHaveProperty("signing_secret");
  expect(end).not.toHaveProperty("rotate_signing_secret");
});

test("rotation stays off without its feature flag", async ({ page }) => {
  const calls = await mock(page, { overlap: true });
  const row = page
    .getByLabel("Alert channel results")
    .locator(".identity-row")
    .filter({ hasText: "Finance hook" });
  await expect(row).toContainText("not signing (alert_signing_rotation off)");
  await page.getByRole("button", { name: "Manage Finance hook" }).click();
  await page.getByRole("button", { name: "Edit" }).click();
  const form = formDialog(page, /^(New alert channel|Edit .+)$/);
  await form
    .locator("summary")
    .filter({ hasText: "Signing, headers and channel state" })
    .click();
  await expect(form.getByLabel("Rotate with an overlap")).toHaveCount(0);
  await expect(form).toContainText("Signing rotation off");
  await form.getByLabel(/Signing secret/).fill("whsec_next_0123456789");
  await form.getByRole("button", { name: "Save channel" }).click();
  await expect
    .poll(() => calls.filter((c) => c.method === "PUT").length)
    .toBe(1);
  expect(calls.find((c) => c.method === "PUT").body).not.toHaveProperty(
    "rotate_signing_secret",
  );
});
