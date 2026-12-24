import { formDialog, saveNewProvider } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { providerRow, openFold, fixtures } from "./fixtures.mjs";

// A self-hosted model server's own metrics. With
// provider_metrics_scrape on, the provider card says what the last scrape
// found and the form sets the path and the credential choice; with the flag
// off neither shows.

async function open(page, viewport, { enabled = true } = {}) {
  await page.setViewportSize(viewport);
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.provider_management = true;
  config.features.provider_metrics_scrape = enabled;
  config.permissions = [...(config.permissions || []), "providers:manage"];
  config.provider_metrics = {
    enabled,
    interval: "15s",
    timeout: "2s",
    max_series: 500,
    allow: ["vllm:", "llamacpp:"],
    max_body_bytes: 1048576,
    max_providers: 64,
    source: "yaml",
    restart_required: false,
  };
  config.providers = [
    {
      id: "replica-one",
      protocol: "openai",
      base_url: "http://10.0.0.5:8001/v1",
      source: "yaml",
      declared: true,
      credential_configured: true,
      metrics_path: "/metrics",
      metrics_scrape: {
        up: true,
        series: 349,
        dropped_series_total: 0,
        scrapes_total: 12,
        failed_scrapes_total: 0,
      },
    },
    {
      id: "replica-two",
      protocol: "openai",
      base_url: "http://10.0.0.5:8002/v1",
      source: "yaml",
      declared: true,
      credential_configured: true,
      metrics_path: "/metrics",
      metrics_scrape: {
        up: false,
        reason: "transport",
        series: 0,
        dropped_series_total: 0,
        scrapes_total: 12,
        failed_scrapes_total: 3,
      },
    },
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      return route.fulfill({ json: { version: config.version + 1 } });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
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
    .getByRole("button", { name: "Providers", exact: true })
    .click();
  return writes;
}

for (const viewport of [
  { width: 1440, height: 1000 },
  { width: 390, height: 844 },
]) {
  test(`model server metrics show on the card and save from the form at ${viewport.width}px`, async ({
    page,
  }) => {
    const writes = await open(page, viewport);
    await providerRow(page, "replica-one")
      .locator(".provider-item-title .help-tip-button")
      .click();
    await expect(
      page.getByText("Metrics /metrics · 349 series", { exact: true }),
    ).toBeVisible();
    await page.keyboard.press("Escape");
    const settings = await openFold(
      page,
      "Provider metrics and request labels",
    );
    await expect(
      settings.getByText(
        /Model server metrics: scraped every 15s \(timeout 2s\), up to 500 series per connection, names starting with vllm:, llamacpp:/,
      ),
    ).toBeVisible();
    await providerRow(page, "replica-two")
      .locator(".provider-item-title .help-tip-button")
      .click();
    await expect(
      page.getByText(
        "Metrics /metrics · scrape failing: the server did not answer",
        { exact: true },
      ),
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await page
      .getByRole("button", { name: "Add provider", exact: true })
      .click();
    const form = formDialog(page, /^(Add provider|Edit .+)$/);
    await openFold(form, "Metrics, labels and batches");
    const path = form.getByLabel("Model server metrics path (optional)");
    const credential = form.getByLabel(/Send this connection's bearer secret/);
    await expect(path).toHaveValue("");
    await expect(credential).toBeDisabled();
    await form.getByLabel("Provider ID").fill("replica-three");
    await form.getByLabel("Base URL").fill("http://10.0.0.5:8003/v1");
    await form.getByLabel("API key").fill("synthetic-key");
    await path.fill("/metrics");
    await credential.check();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await saveNewProvider(page, form, "replica-three");
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].path).toBe("/providers/replica-three");
    expect(writes[0].body.provider).toMatchObject({
      metrics_path: "/metrics",
      metrics_credential: true,
    });
  });
}

test("with the flag off the card and the form say nothing about metrics", async ({
  page,
}) => {
  await open(page, { width: 1440, height: 1000 }, { enabled: false });
  await expect(page.getByText(/Metrics \/metrics/)).toHaveCount(0);
  await expect(page.getByText(/Model server metrics: scraped/)).toHaveCount(0);
  await page.getByRole("button", { name: "Add provider", exact: true }).click();
  await expect(
    formDialog(page, /^(Add provider|Edit .+)$/).getByLabel(
      "Model server metrics path (optional)",
    ),
  ).toHaveCount(0);
});
