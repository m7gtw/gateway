import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

// The Settings panel lists names and state, never values; the
// fetch-now action needs providers:manage.
const status = {
  enabled: true,
  kind: "hashicorp_vault",
  address: "https://vault.internal:8200",
  path_prefix: "m7gtw",
  refresh_seconds: 300,
  names: ["ANTHROPIC_API_KEY"],
  paths: { OPENAI_API_KEY: "shared/db#openai" },
  mount: "secret",
  namespace: "team-a",
  field: "key",
  auth: "approle",
  approle_mount: "approle",
  entries: [
    {
      name: "ANTHROPIC_API_KEY",
      resolved: true,
      fetched_at: "2026-10-27T04:40:00Z",
      failed_at: "2026-10-27T04:45:00Z",
      error: "timeout",
    },
    { name: "MISSING_KEY", resolved: false, error: "not_found" },
    {
      name: "AZURE_OPENAI_KEY",
      resolved: true,
      fetched_at: "2026-10-27T04:40:00Z",
      failed_at: "2026-10-27T04:46:00Z",
      error: "credential_unavailable",
    },
    {
      name: "OPENAI_API_KEY",
      resolved: true,
      fetched_at: "2026-10-27T04:40:00Z",
    },
  ],
};

async function open(page, { manage = true, flag = true } = {}) {
  const posts = [];
  const config = structuredClone(fixtures.config);
  config.features.secret_manager = flag;
  if (!manage)
    config.permissions = config.permissions.filter(
      (p) => p !== "providers:manage",
    );
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      posts.push({ path, csrf: req.headers()["x-csrf-token"] });
      const next = structuredClone(status);
      next.entries[0].error = undefined;
      return route.fulfill({ json: next });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/secret-manager") data = status;
    else if (path === "/cache-backend") data = fixtures.cacheBackend;
    else if (path === "/price-book")
      data = { version: config.version, source: "yaml", prices: [] };
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/pricing") data = { items: [] };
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
  await openSettingsGroup(page, "Access control");
  return posts;
}

test("secret manager panel shows names and state, then fetches now", async ({
  page,
}) => {
  const posts = await open(page);
  const panel = page.getByRole("region", { name: "Secret manager" });
  await expect(panel).toContainText("HashiCorp Vault (KV v2)");
  await expect(panel).toContainText("https://vault.internal:8200");
  await expect(panel).toContainText("refresh every 300s");
  // The selectors under their YAML names, read-only.
  const settings = panel.getByLabel("Secret manager settings");
  await expect(settings).toContainText("mount secret");
  await expect(settings).toContainText("namespace team-a");
  await expect(settings).toContainText("auth approle");
  await expect(settings).toContainText("approle_mount approle");
  await expect(settings).toContainText(
    "paths OPENAI_API_KEY → shared/db#openai",
  );
  await expect(panel).toContainText("only ANTHROPIC_API_KEY, OPENAI_API_KEY");
  const names = panel.getByLabel("Secret manager names");
  await expect(names.locator("h3")).toHaveText([
    "ANTHROPIC_API_KEY",
    "MISSING_KEY",
    "AZURE_OPENAI_KEY",
    "OPENAI_API_KEY",
  ]);
  await expect(names).toContainText("serving the last good value");
  await expect(names).toContainText("Not resolved");
  await panel.getByRole("button", { name: "Fetch all now" }).click();
  await expect(names).not.toContainText("timed out");
  expect(posts).toEqual([
    { path: "/secret-manager/refresh", csrf: "synthetic-csrf" },
  ]);
});

// credential_unavailable is the gateway failing to obtain its own cloud
// credential: retried like an outage, so it is a warning, not a refusal.
test("credential_unavailable reads as a transient warning", async ({
  page,
}) => {
  await open(page, { manage: false });
  const names = page
    .getByRole("region", { name: "Secret manager" })
    .getByLabel("Secret manager names");
  const row = names.locator(".insight-row", { hasText: "AZURE_OPENAI_KEY" });
  const warning = row.locator(".identity-warning");
  await expect(warning).toHaveAttribute("role", "status");
  await expect(warning).toContainText(
    "Gateway cloud credential unavailable — retrying",
  );
  await expect(warning).toContainText("serving the last good value");
  await expect(row).not.toContainText("credential refused");
  await expect(row).not.toContainText("credential_unavailable");
  const timedOut = names.locator(".insight-row", {
    hasText: "ANTHROPIC_API_KEY",
  });
  await expect(timedOut).toContainText("last attempt timed out");
  await expect(timedOut.locator(".identity-warning")).toHaveCount(0);
});

test("read-only role sees the panel without the fetch action", async ({
  page,
}) => {
  await open(page, { manage: false });
  const panel = page.getByRole("region", { name: "Secret manager" });
  await expect(panel).toContainText("OPENAI_API_KEY");
  await expect(
    panel.getByRole("button", { name: "Fetch all now" }),
  ).toHaveCount(0);
});

test("no panel without the flag", async ({ page }) => {
  await open(page, { flag: false });
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Settings & sources",
  );
  await expect(
    page.getByRole("region", { name: "Secret manager" }),
  ).toHaveCount(0);
});
