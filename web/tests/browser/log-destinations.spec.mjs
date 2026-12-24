import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

// Settings shows each destination's delivery and sends a test
// record; read-only roles see status without the action.
const items = [
  {
    id: "gcs-archive",
    type: "gcs",
    target: "gs://logs/m7gtw",
    queued: 0,
    sent: 20,
    batches: 4,
    dropped: 0,
    failed_batches: 0,
    last_flush_at: "2026-10-27T06:30:00Z",
    last_object: "gs://logs/m7gtw/2026/10/27/06/a.jsonl",
    flush_seconds: 5,
    max_batch: 500,
  },
  {
    id: "azure-archive",
    type: "azure_blob",
    target: "https://acct.blob.core.windows.net/logs/m7gtw",
    queued: 0,
    sent: 0,
    batches: 0,
    dropped: 12,
    failed_batches: 2,
    last_error: "denied",
    last_error_at: "2026-10-27T06:29:00Z",
    flush_seconds: 5,
    max_batch: 500,
  },
  {
    id: "s3-archive",
    type: "s3",
    target: "s3://logs/m7gtw",
    queued: 40,
    sent: 0,
    batches: 0,
    dropped: 0,
    failed_batches: 1,
    last_error: "credential_unavailable",
    last_error_at: "2026-10-27T06:31:00Z",
    flush_seconds: 5,
    max_batch: 500,
  },
];

async function open(page, { manage = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.log_destinations = true;
  config.permissions = [...config.permissions, "logs:read"].filter(
    (p) => manage || p !== "alerts:manage",
  );
  if (manage) config.permissions.push("alerts:manage");
  const posts = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() === "POST") {
      posts.push({ path, csrf: req.headers()["x-csrf-token"] });
      if (path.includes("azure"))
        return route.fulfill({
          status: 502,
          json: { ok: false, error: "denied", destination: items[1] },
        });
      return route.fulfill({
        json: {
          ok: true,
          destination: {
            ...items[0],
            last_object: "gs://logs/m7gtw/test.jsonl",
          },
        },
      });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/log-destinations"
            ? { data: items }
            : path === "/cache-backend"
              ? fixtures.cacheBackend
              : path === "/price-book"
                ? { version: config.version, source: "yaml", prices: [] }
                : path === "/analytics"
                  ? fixtures.report
                  : { data: [], items: [] };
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
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Observability");
  return posts;
}

test("status per destination and a test record", async ({ page }) => {
  const posts = await open(page);
  const panel = page.getByRole("region", { name: "Log destinations" });
  await expect(panel).toContainText("gcs-archive · Google Cloud Storage");
  await expect(panel).toContainText("20 sent in 4 batches");
  await expect(panel).toContainText("Last failure: credential refused");
  await panel
    .getByRole("button", { name: "Send a test record to gcs-archive" })
    .click();
  await expect(panel).toContainText("Delivered: gs://logs/m7gtw/test.jsonl");
  await panel
    .getByRole("button", { name: "Send a test record to azure-archive" })
    .click();
  await expect(panel).toContainText("Not delivered: credential refused");
  expect(posts).toEqual([
    { path: "/log-destinations/gcs-archive/test", csrf: "synthetic-csrf" },
    { path: "/log-destinations/azure-archive/test", csrf: "synthetic-csrf" },
  ]);
});

// credential_unavailable is the gateway failing to obtain its own cloud
// credential: transient (the batch is kept and retried), so it shows as a
// warning, never as the destination refusing the credential.
test("credential_unavailable reads as a transient warning", async ({
  page,
}) => {
  await open(page, { manage: false });
  const panel = page.getByRole("region", { name: "Log destinations" });
  const row = panel.locator(".insight-row", { hasText: "s3-archive" });
  const warning = row.locator(".identity-warning");
  await expect(warning).toHaveAttribute("role", "status");
  await expect(warning).toContainText(
    "Gateway cloud credential unavailable — retrying",
  );
  await expect(row.locator(".insight-error")).toHaveCount(0);
  await expect(row).not.toContainText("credential refused");
  await expect(row).not.toContainText("credential_unavailable");
  const denied = panel.locator(".insight-row", { hasText: "azure-archive" });
  await expect(denied.locator(".insight-error")).toContainText(
    "Last failure: credential refused",
  );
  await expect(denied.locator(".identity-warning")).toHaveCount(0);
  // Computed style, not just the class: the warning must not look like the
  // red refusal next to it.
  const border = (l) => l.evaluate((el) => getComputedStyle(el).borderColor);
  expect(await border(warning)).not.toBe(
    await border(denied.locator(".insight-error")),
  );
});

test("read-only roles see status without Send test", async ({ page }) => {
  await open(page, { manage: false });
  const panel = page.getByRole("region", { name: "Log destinations" });
  await expect(panel).toContainText("azure-archive");
  await expect(
    panel.getByRole("button", { name: /Send a test record/ }),
  ).toHaveCount(0);
});
