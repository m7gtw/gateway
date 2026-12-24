import { formDialog, saveNewProvider } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { chooseRowAction, openFold, fixtures } from "./fixtures.mjs";

const presets = [
  {
    id: "groq",
    name: "Groq",
    protocol: "openai",
    base_url: "https://api.groq.com/openai/v1",
    api_key_env: "GROQ_API_KEY",
    embeddings: false,
    models_endpoint: true,
  },
  {
    id: "azure_openai_entra",
    name: "Azure OpenAI (v1 API, Entra ID)",
    protocol: "openai",
    base_url: "https://{resource}.openai.azure.com/openai/v1",
    auth: { type: "azure_entra" },
    embeddings: true,
    models_endpoint: true,
    template: true,
  },
];

async function open(page, { add = true, configure = () => {} } = {}) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  configure(config);
  config.features.provider_management = true;
  config.permissions = [...(config.permissions || []), "providers:manage"];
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
    else if (path === "/provider-presets") data = { data: presets };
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
  if (add)
    await page
      .getByRole("button", { name: "Add provider", exact: true })
      .click();
  if (add)
    await openFold(formDialog(page, /^(Add provider|Edit .+)$/), "Connection");
  return writes;
}

test("a preset fills the endpoint and explicit cloud Save sends no API key", async ({
  page,
}) => {
  const writes = await open(page);
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await form.getByLabel("Provider preset").selectOption("groq");
  await openFold(form, "Connection");
  await expect(form.getByLabel("Base URL")).toHaveValue(
    "https://api.groq.com/openai/v1",
  );
  await expect(form.getByLabel("API key")).toBeVisible();
  await form.getByLabel("API key").fill("synthetic-preset-key-to-discard");
  await form.getByLabel("Provider preset").selectOption("azure_openai_entra");
  await openFold(form, "Connection");
  await expect(form.getByLabel("Authentication")).toHaveValue("azure_entra");
  await expect(form.getByLabel("API key")).toHaveCount(0);
  await expect(form.getByRole("alert")).toContainText(
    "The typed API key was cleared when the preset changed.",
  );
  expect(writes).toEqual([]);
  await form.getByLabel("Provider ID").fill("azure");
  await form
    .getByLabel("Base URL")
    .fill("https://contoso.openai.azure.com/openai/v1");
  await saveNewProvider(page, form, "azure");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].path).toBe("/providers/azure");
  expect(writes[0].body.secret).toBe("");
  expect(writes[0].body.provider).toMatchObject({
    preset: "azure_openai_entra",
    protocol: "openai",
    base_url: "https://contoso.openai.azure.com/openai/v1",
    auth: { type: "azure_entra" },
  });
});

test("fixed headers are sent as a map and blank lines are ignored", async ({
  page,
}) => {
  const writes = await open(page);
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await form.getByLabel("Provider preset").selectOption("groq");
  await openFold(form, "Connection");
  await form.getByLabel("Provider ID").fill("groq");
  await form.getByLabel("API key").fill("synthetic-key");
  await openFold(form, "Headers");
  await form
    .getByLabel("Fixed headers (optional, one per line)")
    .fill("OpenAI-Project: proj_123\n\nx-route:  eu-west \n");
  await saveNewProvider(page, form, "groq");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider.headers).toEqual({
    "OpenAI-Project": "proj_123",
    "x-route": "eu-west",
  });
});

test("forwarded client headers are sent as a list of names", async ({
  page,
}) => {
  const writes = await open(page);
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await form.getByLabel("Provider preset").selectOption("groq");
  await openFold(form, "Connection");
  await form.getByLabel("Provider ID").fill("groq");
  await form.getByLabel("API key").fill("synthetic-key");
  await openFold(form, "Headers");
  const field = form.getByLabel(
    "Forwarded client headers (optional, one name per line)",
  );
  await field.fill("OpenAI-Beta\n\n x-tenant-route , Idempotency-Key\n");
  await saveNewProvider(page, form, "groq");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider.forward_client_headers).toEqual([
    "OpenAI-Beta",
    "x-tenant-route",
    "Idempotency-Key",
  ]);
});

test("blank forwarded client headers are omitted", async ({ page }) => {
  const writes = await open(page);
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await form.getByLabel("Provider preset").selectOption("groq");
  await openFold(form, "Connection");
  await form.getByLabel("Provider ID").fill("groq");
  await form.getByLabel("API key").fill("synthetic-key");
  await openFold(form, "Headers");
  await form
    .getByLabel("Forwarded client headers (optional, one name per line)")
    .fill("  \n ,\n");
  await saveNewProvider(page, form, "groq");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider).not.toHaveProperty("forward_client_headers");
});

test("editing a provider loads and keeps its forwarded client headers", async ({
  page,
}) => {
  const writes = await open(page, {
    add: false,
    configure: (config) => {
      config.providers[0].forward_client_headers = ["OpenAI-Beta", "x-route"];
    },
  });
  await chooseRowAction(page, page.locator(".provider-item").first(), "Edit");
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await expect(
    form.getByLabel("Forwarded client headers (optional, one name per line)"),
  ).toHaveValue("OpenAI-Beta\nx-route");
  await saveNewProvider(page, form, "groq");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider.forward_client_headers).toEqual([
    "OpenAI-Beta",
    "x-route",
  ]);
});

test("fixed headers textarea uses the same themed field style as the inputs", async ({
  page,
}) => {
  await open(page);
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  const style = (locator) =>
    locator.evaluate((el) => {
      const s = getComputedStyle(el);
      return [s.backgroundColor, s.color, s.borderTopColor, s.borderRadius];
    });
  await openFold(form, "Headers");
  const textarea = form.getByLabel("Fixed headers (optional, one per line)");
  const input = form.getByLabel("Provider ID");
  expect(await style(textarea)).toEqual(await style(input));
  expect((await style(textarea))[0]).not.toBe("rgb(255, 255, 255)");
});

test("HTTP version is sent only when chosen", async ({ page }) => {
  const writes = await open(page);
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await form.getByLabel("Provider preset").selectOption("groq");
  await openFold(form, "Connection");
  await form.getByLabel("Provider ID").fill("groq");
  await form.getByLabel("API key").fill("synthetic-key");
  await form.getByLabel("HTTP version").selectOption("http1");
  await saveNewProvider(page, form, "groq");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider.http_version).toBe("http1");
});

test("integrations list every preset by group and a card opens the filled form", async ({
  page,
}) => {
  await open(page, { add: false });
  await page.getByRole("tab", { name: "Integrations", exact: true }).click();
  const hosted = page.getByRole("region", { name: "OpenAI-compatible APIs" });
  const cloud = page.getByRole("region", { name: "Cloud platforms" });
  await expect(hosted.getByRole("button")).toHaveText([/Groq/]);
  await expect(cloud).toContainText("fill in your URL");
  await page.getByLabel("Search integrations").fill("azure");
  await expect(hosted).toHaveCount(0);
  await expect(cloud.getByRole("button")).toHaveCount(1);
  await page.getByLabel("Search integrations").fill("");
  await page.getByRole("button", { name: "Connect Groq", exact: true }).click();
  // The card leads to the filled-in form, on the connections tab.
  await expect(
    page.getByRole("tab", { name: "Connections", exact: true }),
  ).toHaveAttribute("aria-selected", "true");
  await expect(formDialog(page, "Add provider")).toBeVisible();
  await expect(page.getByLabel("Provider preset")).toHaveValue("groq");
  await expect(page.getByLabel("Provider ID")).toHaveValue("groq");
});
