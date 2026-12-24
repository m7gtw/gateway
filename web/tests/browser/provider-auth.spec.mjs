import { formDialog, saveNewProvider } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { writeFile } from "node:fs/promises";
import {
  chooseRowAction,
  providerRow,
  removeProviderInOtherTab,
  openFold,
  fixtures,
} from "./fixtures.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };

// Editing a provider used to rebuild its auth object from type, header and
// region alone, so a save silently dropped the credential source, scope,
// signing service, profile and compartment the YAML or API had set.
const providers = [
  {
    id: "bedrock-east",
    protocol: "bedrock",
    base_url: "https://bedrock-runtime.us-east-1.amazonaws.com",
    source: "yaml",
    declared: true,
    credential_configured: true,
    auth: {
      type: "aws_sigv4",
      region: "us-east-1",
      service: "bedrock",
      credential: "web_identity",
      profile: "lab",
    },
  },
  {
    id: "oci-chicago",
    protocol: "oci",
    base_url: "https://inference.generativeai.us-chicago-1.oci.oraclecloud.com",
    source: "yaml",
    declared: true,
    credential_configured: true,
    auth: {
      type: "oci_api_key",
      profile: "TENANT",
      region: "us-chicago-1",
      compartment:
        "ocid1.compartment.oc1..aaaaaaaabbbbbbbbccccccccddddddddeeeeeeee",
    },
  },
  {
    id: "azure",
    protocol: "openai",
    base_url: "https://contoso.openai.azure.com/openai/v1",
    source: "yaml",
    declared: true,
    credential_configured: true,
    auth: {
      type: "azure_entra",
      credential: "managed_identity",
      scope: "https://ai.azure.com/.default",
    },
  },
];

providers.push(
  {
    id: "header-relay",
    protocol: "openai",
    base_url: "https://relay.example.test/v1",
    source: "yaml",
    declared: true,
    credential_configured: true,
    auth: { type: "header", header: "api-key" },
  },
  {
    id: "gcp",
    protocol: "gemini",
    base_url: "https://aiplatform.googleapis.com",
    source: "yaml",
    declared: true,
    credential_configured: true,
    auth: {
      type: "gcp_adc",
      credential: "auto",
      scope: "https://www.googleapis.com/auth/cloud-platform",
    },
  },
  {
    id: "aws-derived",
    protocol: "bedrock",
    base_url: "https://bedrock-runtime.us-east-1.amazonaws.com",
    source: "yaml",
    declared: true,
    credential_configured: true,
    auth: { type: "aws_sigv4", credential: "cli", profile: "default" },
  },
  {
    id: "sagemaker",
    protocol: "sagemaker",
    base_url: "https://runtime.sagemaker.us-east-1.amazonaws.com",
    source: "yaml",
    declared: true,
    credential_configured: true,
    auth: { type: "aws_sigv4", service: "sagemaker", credential: "auto" },
  },
  {
    id: "custom-bedrock",
    protocol: "bedrock",
    base_url: "https://operator.example.test",
    source: "yaml",
    declared: true,
    credential_configured: true,
    custom_endpoint: true,
    auth: { type: "aws_sigv4", region: "us-east-1" },
  },
  {
    id: "keyless",
    protocol: "openai",
    base_url: "https://local.example.test/v1",
    source: "yaml",
    declared: true,
    credential_configured: false,
    auth: { type: "none" },
  },
);

async function open(
  page,
  {
    conflict = false,
    cloudPresetIntent = false,
    concurrentTargetChange = false,
    initialVersion,
    denied = false,
    protocolFlagsOff = false,
    viewer = false,
    disabled = false,
    badAuth,
    authTypeMismatch = false,
    explicitAuto = false,
    schemaPoisonAfterRemove = false,
  } = {},
) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  if (initialVersion !== undefined) config.version = initialVersion;
  if (concurrentTargetChange) config.version = 41;
  let presetEffectiveAuthType = "bearer",
    presetKeySelected = true;
  const presetSequence = [];
  writes.presetState = () => ({
    version: config.version,
    effectiveAuthType: presetEffectiveAuthType,
    keySelected: presetKeySelected,
    sequence: [...presetSequence],
  });
  const sequence = [];
  let removedSpare = false,
    externalApplied = false,
    targetKeySelected = false;
  writes.fixtureState = () => ({
    version: config.version,
    targetKeySelected,
    sequence: [...sequence],
  });
  config.features.provider_management = !disabled;
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  }
  if (!viewer)
    config.permissions = [...(config.permissions || []), "providers:manage"];
  if (protocolFlagsOff)
    for (const flag of [
      "anthropic_messages",
      "gemini_generate_content",
      "systemone_decisions",
      "quota_video",
    ])
      config.features[flag] = false;
  config.providers = structuredClone(providers);
  if (explicitAuto)
    config.providers.find((p) => p.id === "header-relay").http_version = "auto";
  if (schemaPoisonAfterRemove)
    config.infrastructure = {
      ...(config.infrastructure || {}),
      parameter_catalog: structuredClone(parameterCatalog),
    };
  if (concurrentTargetChange)
    config.providers.push({
      id: "spare",
      protocol: "openai",
      base_url: "https://spare.example.test/v1",
      source: "console",
      declared: false,
      credential_configured: false,
      auth: { type: "none" },
    });
  if (cloudPresetIntent)
    config.providers.push({
      id: "azure-static-preset",
      protocol: "openai",
      base_url: "https://resource.openai.azure.com/openai/v1",
      preset: "azure_openai_entra",
      source: "yaml",
      declared: true,
      credential_configured: true,
      auth: { type: "bearer" },
      auth_type: "bearer",
    });
  if (badAuth !== undefined) config.providers[0].auth = badAuth;
  if (authTypeMismatch) config.providers[0].auth_type = "bearer";
  const routes = concurrentTargetChange ? page.context() : page;
  await routes.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        method: req.method(),
        path,
        body: req.postDataJSON(),
        csrf: req.headers()["x-csrf-token"],
      });
      if (cloudPresetIntent && req.method() === "PUT") {
        const body = req.postDataJSON();
        if (body.version !== config.version)
          return route.fulfill({
            status: 409,
            json: { error: { message: "Configuration changed" } },
          });
        const auth =
          body.provider.auth ??
          (body.provider.preset === "azure_openai_entra"
            ? { type: "azure_entra" }
            : { type: "bearer" });
        if (!["bearer", "header"].includes(auth.type) && body.secret)
          return route.fulfill({
            status: 422,
            json: {
              error: { message: "This authentication type takes no secret" },
            },
          });
        presetEffectiveAuthType = auth.type;
        if (!["bearer", "header"].includes(auth.type))
          presetKeySelected = false;
        else if (body.secret) presetKeySelected = true;
        presetSequence.push(`save ${body.provider.id} as ${auth.type}`);
        const current = config.providers.find((p) => p.id === body.provider.id);
        const updated = {
          ...body.provider,
          auth,
          auth_type: auth.type,
          credential_configured: presetKeySelected,
          source: "console",
          declared: !!current,
        };
        if (current) Object.assign(current, updated);
        else config.providers.push(updated);
        config.version++;
        return route.fulfill({ json: { version: config.version } });
      }
      if (concurrentTargetChange) {
        const body = req.postDataJSON();
        if (body.version !== config.version) {
          sequence.push(`denied ${body.version} at ${config.version}`);
          return route.fulfill({
            status: 409,
            json: { error: { message: "Configuration changed" } },
          });
        }
        if (req.method() === "DELETE" && path === "/providers/spare") {
          config.version++;
          removedSpare = true;
          config.providers = config.providers.filter((p) => p.id !== "spare");
          sequence.push(`delete spare ${body.version}->${config.version}`);
        } else if (
          req.method() === "PUT" &&
          path === "/providers/bedrock-east"
        ) {
          const type = body.provider.auth?.type || "bearer";
          if (type !== "bearer" && type !== "header") targetKeySelected = false;
          Object.assign(
            config.providers.find((p) => p.id === "bedrock-east"),
            body.provider,
            { auth_type: type },
          );
          config.version++;
          sequence.push(`save target ${body.version}->${config.version}`);
        }
        return route.fulfill({ json: { version: config.version } });
      }
      if (denied)
        return route.fulfill({
          status: 403,
          json: { error: { message: "Access withdrawn" } },
        });
      if (conflict)
        return route.fulfill({
          status: 409,
          json: { error: { message: "Configuration changed" } },
        });
      return route.fulfill({ json: { version: config.version + 1 } });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") {
      if (concurrentTargetChange && removedSpare && !externalApplied) {
        externalApplied = true;
        config.version++;
        targetKeySelected = true;
        Object.assign(
          config.providers.find((p) => p.id === "bedrock-east"),
          {
            auth: { type: "bearer" },
            auth_type: "bearer",
            credential_configured: true,
          },
        );
        sequence.push(`external target static ${config.version}`);
      }
      if (schemaPoisonAfterRemove && removedSpare)
        config.infrastructure.parameter_catalog.parameters[84].contexts[0].options.push(
          "PRIVATE_SCHEMA_CANARY",
        );
      data = config;
    } else if (path === "/provider-presets" && cloudPresetIntent)
      data = {
        data: [
          {
            id: "azure_openai_entra",
            name: "Azure Entra",
            protocol: "openai",
            base_url: "https://resource.openai.azure.com/openai/v1",
            auth: { type: "azure_entra" },
          },
        ],
      };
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
  if (page.viewportSize().width < 768)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  return writes;
}

async function edit(page, id) {
  await chooseRowAction(page, providerRow(page, id), "Edit");
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await form.waitFor();
  if (
    await form
      .locator("summary")
      .filter({ hasText: /^Connection$/ })
      .count()
  )
    await openFold(form, "Connection");
  return form;
}

for (const provider of providers) {
  test(`saving ${provider.id} unchanged keeps every auth option`, async ({
    page,
  }) => {
    const writes = await open(page);
    const form = await edit(page, provider.id);
    await expect(form.getByLabel("Authentication")).toHaveValue(
      provider.auth.type,
    );
    await form.getByRole("button", { name: "Save provider" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].path).toBe(`/providers/${provider.id}`);
    expect(writes[0].body.provider.protocol).toBe(provider.protocol);
    expect(writes[0].body.provider.auth).toEqual(provider.auth);
  });
}

test("the OCI options are shown and edited", async ({ page }) => {
  const writes = await open(page);
  const form = await edit(page, "oci-chicago");
  await expect(form.getByLabel("Protocol")).toHaveValue("oci");
  await expect(form.getByLabel("OCI config profile")).toHaveValue("TENANT");
  await form.getByLabel("OCI config profile").fill("DEFAULT");
  await form.getByRole("button", { name: "Save provider" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider.auth).toEqual({
    ...providers[1].auth,
    profile: "DEFAULT",
  });
});

test("switching type sends only the options the new type accepts", async ({
  page,
}) => {
  const writes = await open(page);
  const form = await edit(page, "azure");
  await expect(form.getByLabel("Credential source")).toHaveValue(
    "managed_identity",
  );
  await expect(form.getByLabel("Token scope")).toHaveValue(
    "https://ai.azure.com/.default",
  );
  await form.getByLabel("Authentication").selectOption("header");
  await form.getByLabel("Header name").fill("api-key");
  const key = ["preview", "fixture", "value"].join("-");
  await form.getByLabel("API key").fill(key);
  await form.getByRole("button", { name: "Preview", exact: true }).click();
  const json = form.locator('pre[aria-label="API request body"]');
  const yaml = form.locator('pre[aria-label="YAML configuration"]');
  await expect(json).toContainText('"secret": "••••"');
  await expect(json).not.toContainText(key);
  await expect(yaml).toContainText('api_key_env: "••••"');
  await expect(yaml).not.toContainText(key);
  const preview = JSON.parse(await json.innerText());
  await form.getByRole("button", { name: "Save provider" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(preview).toEqual({ ...writes[0].body, secret: "••••" });
  expect(writes[0].body.secret).toBe(key);
  expect(writes[0].body.provider.auth).toEqual({
    type: "header",
    header: "api-key",
  });
});

test("a new type starts without the options of the old one", async ({
  page,
}) => {
  const writes = await open(page);
  const form = await edit(page, "azure");
  await form.getByLabel("Authentication").selectOption("gcp_adc");
  await expect(form.getByLabel("Credential source")).toHaveValue("");
  await expect(form.getByLabel("Token scope")).toHaveValue("");
  await form.getByRole("button", { name: "Save provider" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider.auth).toEqual({ type: "gcp_adc" });
  expect(writes[0].body.secret).toBe("");
});

test("leaving the oci protocol leaves its signing type", async ({ page }) => {
  const writes = await open(page);
  await page.getByRole("button", { name: "Add provider", exact: true }).click();
  await openFold(formDialog(page, /^(Add provider|Edit .+)$/), "Connection");
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await form.getByLabel("Provider ID").fill("relay");
  await form.getByLabel("API key").fill("synthetic-key");
  await form.getByLabel("Protocol").selectOption("oci");
  await expect(form.getByLabel("API key")).toHaveCount(0);
  await form.getByLabel("Protocol").selectOption("openai");
  await expect(form.getByLabel("Authentication")).toHaveValue("bearer");
  // SageMaker signs with SigV4, which cohere refuses.
  await form.getByLabel("Protocol").selectOption("sagemaker");
  await expect(form.getByLabel("Authentication")).toHaveValue("aws_sigv4");
  await form.getByLabel("Protocol").selectOption("cohere");
  await expect(form.getByLabel("Authentication")).toHaveValue("bearer");
  await form.getByLabel("Protocol").selectOption("openai");
  await form.getByLabel("API key").fill("synthetic-key");
  // A typed key is discarded when the destination changes, so it is entered
  // again for the new base URL.
  await form.getByLabel("Base URL").fill("https://relay.example.test/v1");
  await expect(form.getByLabel("API key")).toHaveValue("");
  await form.getByLabel("API key").fill("synthetic-key");
  await saveNewProvider(page, form, "relay");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider.auth).toEqual({ type: "bearer" });
  expect(writes[0].body.secret).toBe("synthetic-key");
});

test("the protocol picker offers every protocol the API accepts", async ({
  page,
}) => {
  await open(page);
  await page.getByRole("button", { name: "Add provider", exact: true }).click();
  await openFold(formDialog(page, /^(Add provider|Edit .+)$/), "Connection");
  const picker = formDialog(page, /^(Add provider|Edit .+)$/).getByLabel(
    "Protocol",
  );
  for (const value of [
    "openai",
    "bedrock",
    "sagemaker",
    "oci",
    "cohere",
    "elevenlabs",
    "deepgram",
    "stability",
    "replicate",
    "fal",
    "bfl",
  ])
    await expect(picker.locator(`option[value="${value}"]`)).toHaveCount(1);
  await picker.selectOption("oci");
  await expect(
    formDialog(page, /^(Add provider|Edit .+)$/).getByLabel("Authentication"),
  ).toHaveValue("oci_api_key");
});

for (const width of [1440, 390])
  test(`complete auth controls are themed and responsive at ${width}`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1600 });
    await open(page);
    const form = await edit(page, "bedrock-east");
    for (const label of [
      "Credential source",
      "AWS region",
      "Signing service",
      "AWS profile",
    ]) {
      const field = form.getByLabel(label, { exact: true });
      await expect(field).toBeVisible();
      const style = await field.evaluate((el) => {
        const s = getComputedStyle(el);
        return {
          radius: parseFloat(s.borderRadius),
          border: s.borderStyle,
          bg: s.backgroundColor,
          color: s.color,
        };
      });
      expect(style.radius).toBeGreaterThanOrEqual(8);
      expect(style.border).toBe("solid");
      expect(style.bg).not.toBe("rgba(0, 0, 0, 0)");
      expect(style.bg).not.toBe(style.color);
    }
    await form.getByLabel("AWS profile", { exact: true }).focus();
    expect(
      await form
        .getByLabel("AWS profile", { exact: true })
        .evaluate((el) => getComputedStyle(el).outlineStyle),
    ).not.toBe("none");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await form.screenshot({
      path: testInfo.outputPath(`provider-auth-${width}.png`),
    });
    await page.getByRole("button", { name: "Cancel", exact: true }).click();
    const oci = await edit(page, "oci-chicago");
    await expect(oci.getByLabel("OCI config profile")).toHaveValue("TENANT");
    await oci.screenshot({
      path: testInfo.outputPath(`provider-oci-${width}.png`),
    });
  });

test("cloud to static requires a new key even when credential presence was true", async ({
  page,
}) => {
  const writes = await open(page);
  const form = await edit(page, "azure");
  await form
    .getByLabel("Authentication", { exact: true })
    .selectOption("bearer");
  const key = form.getByLabel("API key", { exact: true });
  await expect(key).toHaveAttribute("required", "");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  expect(writes).toHaveLength(0);
  await key.fill("synthetic-fresh");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.secret).toBe("synthetic-fresh");
  expect(writes[0].csrf).toBe("synthetic-csrf");
});

test("explicit authentication changes erase typed secrets and warn before removing a static key", async ({
  page,
}) => {
  const writes = await open(page);
  await page.getByRole("button", { name: "Add provider", exact: true }).click();
  await openFold(formDialog(page, /^(Add provider|Edit .+)$/), "Connection");
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  await form
    .getByLabel("API key", { exact: true })
    .fill("synthetic-do-not-reuse");
  await form.getByLabel("Authentication", { exact: true }).selectOption("none");
  await form
    .getByLabel("Authentication", { exact: true })
    .selectOption("bearer");
  await expect(form.getByLabel("API key", { exact: true })).toHaveValue("");
  await page.getByRole("button", { name: "Cancel", exact: true }).click();
  expect(writes).toHaveLength(0);
});

for (const badAuth of [
  { type: "future" },
  { type: "aws_sigv4", scope: "PRIVATE" },
  ["PRIVATE"],
  { type: "aws_sigv4", credential: {} },
])
  test(`unsupported auth snapshot ${JSON.stringify(badAuth)} stays read-only`, async ({
    page,
  }) => {
    const writes = await open(page, { badAuth });
    const form = await edit(page, "bedrock-east");
    await expect(form.getByRole("alert")).toContainText("read-only");
    await expect(form.locator("input,select,textarea")).toHaveCount(0);
    await expect(
      form.getByRole("button", { name: "Save provider", exact: true }),
    ).toBeDisabled();
    await expect(form).not.toContainText("PRIVATE");
    expect(writes).toHaveLength(0);
  });

test("inconsistent auth_type summary is not coerced to the default", async ({
  page,
}) => {
  await open(page, { authTypeMismatch: true });
  const form = await edit(page, "bedrock-east");
  await expect(form.getByRole("alert")).toContainText("read-only");
  await expect(
    form.getByRole("button", { name: "Save provider", exact: true }),
  ).toBeDisabled();
});

test("a conflict preserves every draft option and captured version", async ({
  page,
}) => {
  const writes = await open(page, { conflict: true });
  const form = await edit(page, "bedrock-east");
  await form.getByLabel("AWS profile", { exact: true }).fill("next");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("Configuration changed");
  await expect(form.getByLabel("AWS profile", { exact: true })).toHaveValue(
    "next",
  );
  expect(writes[0].body.version).toBe(fixtures.config.version);
  expect(writes[0].body.provider.auth.credential).toBe("web_identity");
});

test("viewer and disabled provider management never mount auth controls", async ({
  page,
}) => {
  for (const options of [{ viewer: true }, { disabled: true }]) {
    await page.unrouteAll();
    await open(page, options);
    await expect(
      page.getByRole("button", { name: "Add provider", exact: true }),
    ).toHaveCount(0);
    await expect(
      page
        .locator(".provider-item")
        .getByRole("button", { name: "Edit", exact: true }),
    ).toHaveCount(0);
  }
});

test("theme detector catches the inverse unstyled auth field", async ({
  page,
}) => {
  await open(page);
  const form = await edit(page, "bedrock-east");
  const input = form.getByLabel("AWS profile", { exact: true });
  const themed = () =>
    input.evaluate(
      (el) =>
        parseFloat(getComputedStyle(el).borderRadius) >= 8 &&
        getComputedStyle(el).borderStyle === "solid",
    );
  expect(await themed()).toBe(true);
  await page.evaluate(() => {
    const sheet = [...document.styleSheets].find((s) => {
      try {
        return !!s.cssRules;
      } catch {
        return false;
      }
    });
    sheet.insertRule(
      ".identity-form input {border-radius:0!important;border-style:inset!important}",
      sheet.cssRules.length,
    );
  });
  expect(await themed()).toBe(false);
});

test("ordinary static editing keeps the opaque key while a deliberate keyless switch warns and sends none", async ({
  page,
}) => {
  const writes = await open(page);
  let form = await edit(page, "header-relay");
  const key = form.getByLabel("API key", { exact: true });
  await expect(key).toHaveValue("");
  await expect(key).not.toHaveAttribute("required");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.secret).toBe("");
  expect(writes[0].body.provider.auth).toEqual({
    type: "header",
    header: "api-key",
  });
  form = await edit(page, "header-relay");
  await form
    .getByLabel("API key", { exact: true })
    .fill("synthetic-not-retained");
  await form.getByLabel("Authentication", { exact: true }).selectOption("none");
  await expect(form.getByRole("status")).toContainText(
    "Returning to an API-key type requires a fresh key",
  );
  await expect(form.getByLabel("API key", { exact: true })).toHaveCount(0);
  await expect(form).toContainText(
    "No upstream authentication is sent. Saving removes any old static API key.",
  );
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body.secret).toBe("");
  expect(writes[1].body.provider.auth).toEqual({ type: "none" });
});

test("only the unchanged YAML custom endpoint requires an explicit AWS region", async ({
  page,
}) => {
  const writes = await open(page);
  const form = await edit(page, "custom-bedrock");
  const region = form.getByLabel("AWS region", { exact: true });
  await expect(region).toHaveAttribute("required", "");
  await form
    .getByLabel("Base URL", { exact: true })
    .fill("https://bedrock-runtime.us-east-1.amazonaws.com");
  await expect(region).not.toHaveAttribute("required");
  await region.fill("");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.provider.auth).toEqual({ type: "aws_sigv4" });
  expect(writes[0].body.provider).not.toHaveProperty("custom_endpoint");
});

test("disabled protocol flags hide new choices while retaining the current inactive protocol", async ({
  page,
}) => {
  await open(page, { protocolFlagsOff: true });
  await page.getByRole("button", { name: "Add provider", exact: true }).click();
  await openFold(formDialog(page, /^(Add provider|Edit .+)$/), "Connection");
  let form = formDialog(page, /^(Add provider|Edit .+)$/);
  const picker = form.getByRole("combobox", { name: "Protocol", exact: true });
  await expect(picker).toBeVisible();
  for (const protocol of [
    "anthropic",
    "gemini",
    "systemone",
    "cloudflare_ai",
    "runway",
  ])
    await expect(picker.locator(`option[value="${protocol}"]`)).toHaveCount(0);
  await form.getByRole("button", { name: "Cancel", exact: true }).click();
  form = await edit(page, "gcp");
  await expect(
    form.getByRole("combobox", { name: "Protocol", exact: true }),
  ).toHaveValue("gemini");
  await expect(form.getByLabel("Authentication", { exact: true })).toHaveValue(
    "gcp_adc",
  );
});

test("permission denial discards a typed key and the editing draft", async ({
  page,
}) => {
  const writes = await open(page, { denied: true });
  const form = await edit(page, "header-relay");
  await form.getByLabel("API key", { exact: true }).fill("synthetic-discard");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("Access withdrawn");
  await expect(formDialog(page, /^(Add provider|Edit .+)$/)).toHaveCount(0);
  await expect(page.getByLabel("API key", { exact: true })).toHaveCount(0);
  expect(writes).toHaveLength(1);
});

test("F09 an auth draft keeps its reviewed version through another mutation and concurrent key change", async ({
  page,
}, testInfo) => {
  const writes = await open(page, { concurrentTargetChange: true });
  const form = await edit(page, "bedrock-east");
  await form.getByLabel("AWS profile", { exact: true }).fill("reviewed-at-41");
  await removeProviderInOtherTab(page, "spare");
  await expect(form.getByRole("status")).toHaveText(
    "Configuration v43 · draft v41",
  );
  await expect(form.getByLabel("Authentication", { exact: true })).toHaveValue(
    "aws_sigv4",
  );
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect
    .poll(() => writes.filter((w) => w.method === "PUT").length)
    .toBe(1);
  await testInfo.attach("draft-version-sequence", {
    body: JSON.stringify({
      writes: writes.map((w) => ({
        method: w.method,
        path: w.path,
        version: w.body.version,
      })),
      fixture: writes.fixtureState(),
    }),
    contentType: "application/json",
  });
  expect(writes[0].body.version).toBe(41);
  expect(writes.find((w) => w.method === "PUT").body.version).toBe(41);
  expect(writes.fixtureState()).toEqual({
    version: 43,
    targetKeySelected: true,
    sequence: [
      "delete spare 41->42",
      "external target static 43",
      "denied 41 at 43",
    ],
  });
  await expect(page.getByRole("alert")).toContainText("Configuration changed");
  await expect(form.getByLabel("AWS profile", { exact: true })).toHaveValue(
    "reviewed-at-41",
  );
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect
    .poll(() => writes.filter((w) => w.method === "PUT").length)
    .toBe(2);
  expect(
    writes
      .filter((w) => w.method === "PUT")
      .every((w) => w.body.version === 41),
  ).toBe(true);
  expect(writes.fixtureState().targetKeySelected).toBe(true);
  await form.getByRole("button", { name: "Close", exact: true }).click();
  const reopened = await edit(page, "bedrock-east");
  await expect(
    reopened.getByLabel("Authentication", { exact: true }),
  ).toHaveValue("bearer");
  await reopened
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect
    .poll(() => writes.filter((w) => w.method === "PUT").length)
    .toBe(3);
  expect(writes.filter((w) => w.method === "PUT").at(-1).body.version).toBe(43);
  expect(writes.fixtureState().targetKeySelected).toBe(true);
  await writeFile(
    testInfo.outputPath("f09-after.json"),
    JSON.stringify(
      {
        writes: writes.map((w) => ({
          method: w.method,
          path: w.path,
          version: w.body.version,
        })),
        fixture: writes.fixtureState(),
      },
      null,
      2,
    ),
  );
});

test("a valid zero control version is captured and submitted", async ({
  page,
}) => {
  const writes = await open(page, { initialVersion: 0 });
  const form = await edit(page, "header-relay");
  await expect(form).toContainText("Draft of configuration version 0:");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.version).toBe(0);
});

test("unavailable or malformed control versions cannot open a writable credential draft", async ({
  page,
}) => {
  for (const initialVersion of [-1, 1.5, "41", null]) {
    await page.unrouteAll();
    const writes = await open(page, { initialVersion });
    const form = await edit(page, "header-relay");
    await expect(form.getByRole("alert")).toContainText(
      "Configuration version is unavailable",
    );
    await expect(form.locator("input,select,textarea")).toHaveCount(0);
    await expect(
      form.getByRole("button", { name: "Save provider", exact: true }),
    ).toBeDisabled();
    expect(writes).toHaveLength(0);
  }
});

test("cloud signing help describes explicit Save cleanup without claiming legacy bytes are already absent", async ({
  page,
}) => {
  await open(page);
  const form = await edit(page, "bedrock-east");
  await expect(form).toContainText("Saving removes any old static API key");
  await expect(form).not.toContainText(
    "No API key is stored for this authentication type",
  );
});

test("F10 unchanged explicit bearer auth overrides a cloud preset without clearing its opaque key", async ({
  page,
}, testInfo) => {
  const writes = await open(page, { cloudPresetIntent: true });
  const form = await edit(page, "azure-static-preset");
  await expect(form.getByLabel("Authentication", { exact: true })).toHaveValue(
    "bearer",
  );
  await expect(form.getByLabel("API key", { exact: true })).toHaveValue("");
  await expect(form.getByRole("status")).toHaveCount(0);
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  await testInfo.attach("preset-bearer-intent", {
    body: JSON.stringify({
      submittedAuth: writes[0].body.provider.auth ?? null,
      preset: writes[0].body.provider.preset,
      result: writes.presetState(),
    }),
    contentType: "application/json",
  });
  expect(writes.presetState().effectiveAuthType).toBe("bearer");
  expect(writes.presetState().keySelected).toBe(true);
  expect(writes[0].body.secret).toBe("");
  expect(writes[0].body.provider.preset).toBe("azure_openai_entra");
  await writeFile(
    testInfo.outputPath("f10-after.json"),
    JSON.stringify(
      {
        submittedAuth: writes[0].body.provider.auth,
        preset: writes[0].body.provider.preset,
        result: writes.presetState(),
      },
      null,
      2,
    ),
  );
});

test("F10 choosing bearer after applying a cloud preset preserves the selected new connection intent", async ({
  page,
}) => {
  const writes = await open(page, { cloudPresetIntent: true });
  await page.getByRole("button", { name: "Add provider", exact: true }).click();
  await openFold(formDialog(page, /^(Add provider|Edit .+)$/), "Connection");
  const form = formDialog(page, /^(Add provider|Edit .+)$/);
  const preset = form.getByRole("combobox", {
    name: "Provider preset",
    exact: true,
  });
  await expect(
    preset.locator('option[value="azure_openai_entra"]'),
  ).toHaveCount(1);
  await preset.selectOption("azure_openai_entra");
  await openFold(form, "Connection");
  await expect(form.getByLabel("Authentication", { exact: true })).toHaveValue(
    "azure_entra",
  );
  await form
    .getByLabel("Provider ID", { exact: true })
    .fill("new-preset-static");
  await form
    .getByLabel("Base URL")
    .fill("https://relay.example.test/openai/v1");
  await form
    .getByLabel("Authentication", { exact: true })
    .selectOption("bearer");
  await form
    .getByLabel("API key", { exact: true })
    .fill("synthetic-fresh-preset");
  await saveNewProvider(page, form, "new-preset-static");
  await expect.poll(() => writes.length).toBe(1);
  expect(writes.presetState().effectiveAuthType).toBe("bearer");
  expect(writes.presetState().keySelected).toBe(true);
  await expect(formDialog(page, /^(Add provider|Edit .+)$/)).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`V9 explicit automatic HTTP policy remains representable at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await open(page, { explicitAuto: true });
    const form = await edit(page, "header-relay");
    await expect(form.getByLabel("HTTP version", { exact: true })).toHaveValue(
      "auto",
    );
    await form
      .getByRole("button", { name: "Save provider", exact: true })
      .click();
    await expect(form).toHaveCount(0);
    expect(writes).toHaveLength(1);
    expect(writes[0].body.provider.http_version).toBe("auto");
    expect(writes[0].body.provider.auth).toEqual({
      type: "header",
      header: "api-key",
    });
    expect(writes[0].csrf).toBe("synthetic-csrf");
  });
test("V9 observed malformed provider schema clears the existing private draft", async ({
  page,
}) => {
  const writes = await open(page, {
    concurrentTargetChange: true,
    schemaPoisonAfterRemove: true,
  });
  const form = await edit(page, "header-relay");
  await form
    .getByLabel("API key", { exact: true })
    .fill("synthetic-private-draft");
  await removeProviderInOtherTab(page, "spare");
  await expect(form).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Add provider", exact: true }),
  ).toHaveCount(0);
  expect(writes.filter((w) => w.method === "PUT")).toHaveLength(0);
  await expect(page.locator("body")).not.toContainText("PRIVATE_SCHEMA_CANARY");
  await expect(page.locator('input[type="password"]')).toHaveCount(0);
});
