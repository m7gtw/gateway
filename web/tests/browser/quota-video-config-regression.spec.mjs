import { formDialog, saveNewProvider } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import {
  chooseRowAction,
  providerRow,
  openFold,
  fixtures,
} from "./fixtures.mjs";

async function consoleForVideo(page) {
  const config = structuredClone(fixtures.config);
  config.features.quota_video = true;
  config.features.quota_media = true;
  config.features.external_model_catalog = false;
  config.features.automatic_model_pricing = false;
  config.features.circuit_breaker = false;
  config.providers.push({
    id: "runway-review",
    protocol: "runway",
    base_url: "https://api.dev.runwayml.com/v1",
    api_version: "2024-11-06",
    credential_configured: true,
  });
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ path, body: req.postDataJSON() });
      // Mutation is captured locally and never reaches the real backend.
      return route.fulfill({ json: { version: config.version + 1 } });
    }
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : { items: [] },
    });
  });
  await page.goto("/ui/");
  return writes;
}

test("Runway provider keeps its native API version when created and edited", async ({
  page,
}) => {
  const writes = await consoleForVideo(page);
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Providers", exact: true })
    .click();
  await page.getByRole("button", { name: "Add provider", exact: true }).click();
  const form = formDialog(page, "Add provider");
  await openFold(form, "Connection");
  await form.getByLabel("Provider ID", { exact: true }).fill("runway-new");
  await form
    .getByRole("combobox", { name: "Protocol", exact: true })
    .selectOption("runway");
  await expect(
    form.getByLabel("Native API version", { exact: true }),
  ).toHaveValue("2024-11-06");
  await form
    .getByLabel("Base URL", { exact: true })
    .fill("https://api.dev.runwayml.com/v1");
  await form
    .getByLabel("API key", { exact: true })
    .fill("synthetic-not-real-provider-secret");
  await saveNewProvider(page, form, "runway-new");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider).toEqual({
    id: "runway-new",
    protocol: "runway",
    base_url: "https://api.dev.runwayml.com/v1",
    api_version: "2024-11-06",
    auth: { type: "bearer" },
  });
  await chooseRowAction(page, providerRow(page, "runway-review"), "Edit");
  await openFold(formDialog(page, /^(Add provider|Edit .+)$/), "Connection");
  await expect(
    page.getByLabel("Native API version", { exact: true }),
  ).toHaveValue("2024-11-06");
  await page
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body.provider.api_version).toBe("2024-11-06");
  expect(writes[1].body.provider.auth).toEqual({ type: "bearer" });
  expect(writes[1].body.secret).toBe("");
});

test("Runway model editor publishes the explicit single-target native video contract", async ({
  page,
}) => {
  const writes = await consoleForVideo(page);
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await page.getByRole("button", { name: "Add model", exact: true }).click();
  await page
    .getByPlaceholder("public-model-alias", { exact: true })
    .fill("video-review");
  await formDialog(page, /^(Create model|Edit .+)$/)
    .getByRole("combobox", { name: "Provider", exact: true })
    .selectOption("runway-review");
  await expect(page.getByLabel("Capabilities", { exact: false })).toHaveValue(
    "video",
  );
  await page.getByLabel("Upstream model", { exact: true }).fill("gen4.5");
  await openFold(formDialog(page, /^Create model$/), "Request and streaming");
  await page.getByLabel("video path", { exact: true }).fill("/text_to_video");
  await page.getByRole("button", { name: "Save model", exact: true }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.model.capabilities).toEqual(["video"]);
  expect(writes[0].body.model.targets).toEqual([
    {
      provider: "runway-review",
      model: "gen4.5",
      paths: { video: "/text_to_video" },
    },
  ]);
});
