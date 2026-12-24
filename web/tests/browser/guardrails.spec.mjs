import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

const list = {
  version: 7,
  detectors: [
    "cnpj",
    "cpf",
    "credit_card",
    "email",
    "ipv4",
    "phone",
    "secret_key",
  ],
  data: [
    {
      id: "secrets",
      name: "Secrets",
      mode: "block",
      detectors: ["secret_key"],
      disabled: false,
      source: "yaml",
      declared: true,
    },
  ],
  targets: ["agent:support", "mcp:crm"],
};

async function mock(
  page,
  {
    role = "admin",
    width = 1440,
    streaming,
    requestGuardrails = false,
    extensionGuardrails = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const calls = [];
  const config = structuredClone(fixtures.config);
  config.models.push({
    id: "safety-moderation",
    capabilities: ["moderations"],
    source: "yaml",
    targets: [{ provider: "openai", model: "omni-moderation-latest" }],
  });
  config.providers.push({
    ...structuredClone(config.providers[0]),
    id: "aws-bedrock",
    protocol: "bedrock",
  });
  config.admin_role = role;
  config.features.guardrails = true;
  config.features.guardrail_management = true;
  config.features.request_guardrails = requestGuardrails;
  config.features.extensions = extensionGuardrails;
  config.features.extension_guardrails = extensionGuardrails;
  config.permissions = [...config.permissions, "guardrails:read"];
  if (role === "admin") config.permissions.push("guardrails:manage");
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ method: req.method(), path, body: req.postDataJSON() });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "c" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/guardrails")
      return route.fulfill({
        json: streaming ? { ...list, guardrail_streaming: streaming } : list,
      });
    if (path === "/guardrails/simulate")
      return route.fulfill({
        json: {
          findings: { email: 1, ticket: 1 },
          blocked: false,
          output: "[REDACTED:email] [REDACTED:ticket]",
        },
      });
    if (req.method() !== "GET") return route.fulfill({ json: { version: 8 } });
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
    .getByRole("button", { name: "Guardrails", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Guardrails");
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

test("simulate then save a guardrail with exact fields", async ({ page }) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("pii-mask");
  await form.getByLabel("Name", { exact: true }).fill("PII mask");
  await form.getByLabel(/Custom patterns/).fill("Bad=x");
  await expect(form).toContainText("Line 1");
  await expect(
    form.getByRole("button", { name: "Save guardrail" }),
  ).toBeDisabled();
  await form.getByLabel(/Custom patterns/).fill("ticket=TCK-\\d+");
  await form.getByText("Model scope and simulator", { exact: true }).click();
  await form.getByLabel(/Simulator sample/).fill("ana@example.com TCK-1");
  await form.getByRole("button", { name: "Simulate" }).click();
  await expect(form.getByRole("status")).toContainText("Would be masked");
  await expect(form.getByRole("status")).toContainText("[REDACTED:ticket]");
  await form.getByRole("checkbox", { name: "Answer (output)" }).check();
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put).toEqual({
    method: "PUT",
    path: "/guardrails/pii-mask",
    body: {
      version: 7,
      guardrail: {
        id: "pii-mask",
        name: "PII mask",
        mode: "mask",
        detectors: ["email", "cpf", "secret_key"],
        disabled: false,
        patterns: [{ name: "ticket", regex: "TCK-\\d+" }],
        stages: ["input", "output"],
      },
    },
  });
  expect(calls.find((c) => c.path === "/guardrails/simulate").body.text).toBe(
    "ana@example.com TCK-1",
  );
});

test("a guardrail names an agent and an MCP server", async ({ page }) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("pii-agents");
  await form.getByLabel("Name", { exact: true }).fill("PII to agents");
  await openFold(form, "Model scope and simulator");
  await expect(form).toContainText("Agents and MCP servers");
  await form.getByLabel("agent:support", { exact: true }).check();
  await form.getByLabel("mcp:crm", { exact: true }).check();
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  expect(calls.find((c) => c.method === "PUT").body.guardrail.models).toEqual([
    "agent:support",
    "mcp:crm",
  ]);
});

for (const width of [1440, 390])
  test(`a monitor guardrail saves its action and sample at ${width}px`, async ({
    page,
  }) => {
    const calls = await mock(page, { width });
    await page.getByRole("button", { name: "Create guardrail" }).click();
    const form = formDialog(page, /^(New guardrail|Edit .+)$/);
    await form.getByLabel("ID", { exact: true }).fill("pii-watch");
    await form.getByLabel("Name", { exact: true }).fill("PII watch");
    await expect(form.getByLabel("Sample percent")).toHaveCount(0);
    await form.getByRole("combobox", { name: /^Mode/ }).selectOption("monitor");
    await expect(form.getByRole("combobox", { name: /^Would/ })).toHaveValue(
      "block",
    );
    await form.getByRole("combobox", { name: /^Would/ }).selectOption("mask");
    await form.getByLabel("Sample percent").fill("25");
    await expect(form).toContainText("Requests and answers are never changed");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `test-results/guardrail-monitor-${width}.png`,
      fullPage: true,
    });
    await form.getByRole("button", { name: "Save guardrail" }).click();
    await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
    const put = calls.find((c) => c.method === "PUT");
    expect(put.body.guardrail).toEqual({
      id: "pii-watch",
      name: "PII watch",
      mode: "monitor",
      monitor_action: "mask",
      sample_percent: 25,
      detectors: ["email", "cpf", "secret_key"],
      disabled: false,
    });
  });

for (const width of [1440, 390])
  test(`a mask guardrail saves as reversible at ${width}px`, async ({
    page,
  }) => {
    const calls = await mock(page, { width });
    await page.getByRole("button", { name: "Create guardrail" }).click();
    const form = formDialog(page, /^(New guardrail|Edit .+)$/);
    await form.getByLabel("ID", { exact: true }).fill("pii-reversible");
    await form.getByLabel("Name", { exact: true }).fill("PII reversible");
    const reversible = form.getByLabel(
      "Put the values back in the answer (reversible)",
    );
    const toolCalls = form.getByLabel("Assistant's tool calls in the history");
    // Only a mask on the request can be reversible.
    await form.getByRole("combobox", { name: /^Mode/ }).selectOption("block");
    await expect(reversible).toHaveCount(0);
    await form.getByRole("combobox", { name: /^Mode/ }).selectOption("mask");
    await expect(toolCalls).toBeVisible();
    await reversible.check();
    // A reversible mask always reads the tool calls: the choice goes away.
    await expect(toolCalls).toHaveCount(0);
    const hint = form.getByText(/Needs the guardrail_reversible_masking flag/);
    await hint
      .locator(
        "xpath=ancestor::*[contains(concat(' ', normalize-space(@class), ' '), ' help-tip ')]",
      )
      .locator(".help-tip-button")
      .click();
    await expect(hint).toContainText("guardrail_reversible_masking");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    // The hint, with its long flag name, stays inside the form.
    expect(
      await hint.evaluate(
        (el) =>
          el.scrollWidth <= el.clientWidth &&
          el.getBoundingClientRect().right <=
            el.closest("dialog").getBoundingClientRect().right,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `test-results/guardrail-reversible-${width}.png`,
      fullPage: true,
    });
    await form.getByRole("button", { name: "Save guardrail" }).click();
    await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
    const put = calls.find((c) => c.method === "PUT");
    expect(put.body.guardrail).toEqual({
      id: "pii-reversible",
      name: "PII reversible",
      mode: "mask",
      detectors: ["email", "cpf", "secret_key"],
      reversible: true,
      disabled: false,
    });
  });

test("a provider monitor stays a monitor that would block, at full sample", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("mod-watch");
  await form.getByLabel("Name", { exact: true }).fill("Moderation watch");
  await form.getByRole("combobox", { name: /^Mode/ }).selectOption("monitor");
  await form.getByLabel("Check with an external service (blocks)").check();
  await expect(form.getByRole("combobox", { name: /^Mode/ })).toHaveValue(
    "monitor",
  );
  await expect(form.getByRole("combobox", { name: /^Would/ })).toBeDisabled();
  await expect(form.getByRole("combobox", { name: /^Would/ })).toHaveValue(
    "block",
  );
  const service = form.getByRole("group", { name: "External service" });
  await service.getByLabel("Guardrail service").selectOption("moderation");
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail.mode).toBe("monitor");
  expect(put.body.guardrail).not.toHaveProperty("monitor_action");
  expect(put.body.guardrail).not.toHaveProperty("sample_percent");
  expect(put.body.guardrail.detectors).toEqual([]);
});

test("the simulator says a monitor would act and changes nothing", async ({
  page,
}) => {
  await mock(page);
  await page.route("**/api/v1/admin/guardrails/simulate", (route) =>
    route.fulfill({
      json: {
        findings: { email: 1 },
        blocked: false,
        output: "ana@example.com",
        outcome: "would_mask",
      },
    }),
  );
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("pii-watch");
  await form.getByLabel("Name", { exact: true }).fill("PII watch");
  await form.getByRole("combobox", { name: /^Mode/ }).selectOption("monitor");
  await form.getByText("Model scope and simulator", { exact: true }).click();
  await form.getByLabel(/Simulator sample/).fill("ana@example.com");
  await form.getByRole("button", { name: "Simulate" }).click();
  await expect(form.getByRole("status")).toContainText(
    "Monitor: would mask (nothing changes)",
  );
  await expect(form.getByRole("status")).toContainText("ana@example.com");
});

test("an Azure AI Content Safety guardrail saves as block on input", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("safety");
  await form.getByLabel("Name", { exact: true }).fill("Content safety");
  await form.getByLabel("Check with an external service (blocks)").check();
  await expect(form.getByLabel(/Custom patterns/)).toBeHidden();
  await expect(
    form.getByRole("button", { name: "Save guardrail" }),
  ).toBeDisabled();
  const safety = form.getByRole("group", { name: "External service" });
  await safety
    .getByLabel("Endpoint")
    .fill("https://lab.cognitiveservices.azure.com");
  await safety.getByLabel("Sexual").uncheck();
  await safety.getByLabel("If the service fails").selectOption("allow");
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail).toEqual({
    id: "safety",
    name: "Content safety",
    mode: "block",
    detectors: [],
    disabled: false,
    provider: {
      type: "azure_content_safety",
      endpoint: "https://lab.cognitiveservices.azure.com",
      categories: ["Hate", "SelfHarm", "Violence"],
      severity_threshold: 4,
      prompt_shields: true,
      on_error: "allow",
    },
  });
});

test("a Presidio guardrail saves entities, language and score", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("presidio");
  await form.getByLabel("Name", { exact: true }).fill("Presidio PII");
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  await service.getByLabel("Guardrail service").selectOption("presidio");
  await expect(service.getByLabel("Prompt Shields (jailbreak)")).toHaveCount(0);
  await service.getByLabel("Endpoint").fill("http://presidio-analyzer:3000");
  await service
    .getByLabel("Entities to find (comma separated", { exact: false })
    .fill("credit_card, person");
  await service.getByLabel("Minimum score (0-1)").fill("0.7");
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail.provider).toEqual({
    type: "presidio",
    endpoint: "http://presidio-analyzer:3000",
    entities: ["CREDIT_CARD", "PERSON"],
    language: "en",
    score_threshold: 0.7,
    on_error: "block",
  });
});

test("a moderation guardrail saves its alias, categories, score and scope", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("moderation");
  await form.getByLabel("Name", { exact: true }).fill("Moderation");
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  await service.getByLabel("Guardrail service").selectOption("moderation");
  await expect(service.getByLabel("Endpoint")).toHaveCount(0);
  await expect(service.getByLabel("Moderation alias")).toHaveValue(
    "safety-moderation",
  );
  await service
    .getByLabel("Categories that block (comma separated, empty = flagged)")
    .fill("Violence, self-harm/intent");
  await service.getByLabel("Block at score (0 = provider flags)").fill("0.4");
  // An external check limited to some aliases keeps that scope.
  await openFold(form, "Model scope and simulator");
  await form.getByLabel("chat-default", { exact: true }).check();
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail.provider).toEqual({
    type: "moderation",
    endpoint: "",
    model: "safety-moderation",
    categories: ["violence", "self-harm/intent"],
    score_threshold: 0.4,
    on_error: "block",
  });
  expect(put.body.guardrail.models).toEqual(["chat-default"]);
});

test("a moderation guardrail checks answers with its own refusal", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("moderation-out");
  await form.getByLabel("Name", { exact: true }).fill("Answer moderation");
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  await service.getByLabel("Guardrail service").selectOption("moderation");
  // The refusal appears only once the guardrail checks answers.
  await expect(form.getByLabel("Refusal", { exact: true })).toHaveCount(0);
  await form.getByRole("checkbox", { name: "Request (input)" }).uncheck();
  await form.getByRole("checkbox", { name: "Answer (output)" }).check();
  const refusal = form.getByLabel("Refusal", { exact: true });
  await expect(refusal).toHaveAttribute(
    "placeholder",
    "This answer was withheld by a content policy.",
  );
  await expect(form).toContainText(
    "Streams, background responses and conversation turns are refused",
  );
  await refusal.fill("  The answer was withheld by policy.  ");
  // The refusal field fits the phone layout without a horizontal scroll.
  await page.setViewportSize({ width: 390, height: 900 });
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    ),
  ).toBeLessThanOrEqual(0);
  const box = await refusal.boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(390);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail).toEqual({
    id: "moderation-out",
    name: "Answer moderation",
    mode: "block",
    detectors: [],
    disabled: false,
    stages: ["output"],
    refusal: "The answer was withheld by policy.",
    provider: {
      type: "moderation",
      endpoint: "",
      model: "safety-moderation",
      on_error: "block",
    },
  });
});

test("the streaming summary says native Responses streams are masked in place", async ({
  page,
}) => {
  await mock(page, {
    streaming: {
      enabled: true,
      window_bytes: 1024,
      holdback_bytes: 256,
      boundary: "sentence",
      max_held_bytes: 1048576,
      responses_mask: true,
    },
  });
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByRole("checkbox", { name: "Answer (output)" }).check();
  await expect(form).toContainText(
    "Native Responses streams are masked in place (guardrail_stream_responses_mask).",
  );
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - window.innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
  }
});

test("an output guardrail shows and saves its streamed-answer setting", async ({
  page,
}) => {
  const calls = await mock(page, {
    streaming: {
      enabled: true,
      window_bytes: 1024,
      holdback_bytes: 256,
      boundary: "sentence",
      max_held_bytes: 1048576,
    },
  });
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("stream-pii");
  await form.getByLabel("Name", { exact: true }).fill("Stream PII");
  // The setting belongs to the output stage only.
  await expect(form.getByLabel("Streamed answers")).toHaveCount(0);
  await form.getByRole("checkbox", { name: "Answer (output)" }).check();
  const select = form.getByLabel("Streamed answers");
  await expect(select).toHaveValue("inspect");
  await expect(form).toContainText(
    "Checked in windows of 1024 bytes, released at a sentence end, the last 256 bytes held back",
  );
  // Without responses_mask a native Responses finding ends the stream.
  await expect(form).toContainText(
    "A mask finding on a native Responses stream ends it",
  );
  await page.setViewportSize({ width: 390, height: 900 });
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    ),
  ).toBeLessThanOrEqual(0);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect
    .poll(() => calls.filter((c) => c.method === "PUT").length)
    .toBe(1);
  let put = calls.findLast((c) => c.method === "PUT");
  expect(put.body.guardrail.stream).toBeUndefined();
  await page.getByRole("button", { name: "Create guardrail" }).click();
  await form.getByLabel("ID", { exact: true }).fill("stream-refuse");
  await form.getByLabel("Name", { exact: true }).fill("Stream refuse");
  await form.getByRole("checkbox", { name: "Answer (output)" }).check();
  await form.getByLabel("Streamed answers").selectOption("refuse");
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect
    .poll(() => calls.filter((c) => c.method === "PUT").length)
    .toBe(2);
  put = calls.findLast((c) => c.method === "PUT");
  expect(put.body.guardrail.stream).toBe("refuse");
  expect(put.body.guardrail.stages).toEqual(["input", "output"]);
});

test("the streamed-answer note says when inspection is off", async ({
  page,
}) => {
  await mock(page, {
    streaming: {
      enabled: false,
      window_bytes: 1024,
      holdback_bytes: 256,
      boundary: "sentence",
      max_held_bytes: 1048576,
    },
  });
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByRole("checkbox", { name: "Answer (output)" }).check();
  await expect(form).toContainText("Streaming inspection is off");
});

test("a Bedrock guardrail saves connection, id and version", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("bedrock");
  await form.getByLabel("Name", { exact: true }).fill("Bedrock");
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  await service
    .getByLabel("Guardrail service")
    .selectOption("bedrock_guardrail");
  await expect(service.getByLabel("Endpoint")).toHaveCount(0);
  await expect(service.getByLabel("Bedrock connection")).toHaveValue(
    "aws-bedrock",
  );
  const save = form.getByRole("button", { name: "Save guardrail" });
  await service.getByLabel("Guardrail ID").fill("Not/Valid");
  await expect(save).toBeDisabled();
  await service.getByLabel("Guardrail ID").fill("d71j6jirpvmn");
  await service.getByLabel("Guardrail version (empty = DRAFT)").fill("3");
  await save.click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail.provider).toEqual({
    type: "bedrock_guardrail",
    endpoint: "",
    connection: "aws-bedrock",
    guardrail_id: "d71j6jirpvmn",
    guardrail_version: "3",
    on_error: "block",
  });
});

test("a generic guardrail API saves endpoint, key variable and params", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("generic");
  await form.getByLabel("Name", { exact: true }).fill("Generic");
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  await service.getByLabel("Guardrail service").selectOption("generic_api");
  await service.getByLabel("Endpoint").fill("http://guard.internal:8080");
  await service
    .getByLabel("API key environment variable (sent as x-api-key)")
    .fill("GUARD_KEY");
  const params = service.getByLabel("Parameters (one name=value per line)");
  const save = form.getByRole("button", { name: "Save guardrail" });
  await params.fill("not a param");
  await expect(service.getByRole("alert")).toContainText("name=value");
  await expect(save).toBeDisabled();
  await params.fill("policy=strict\nregion=br");
  await save.click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail.provider).toEqual({
    type: "generic_api",
    endpoint: "http://guard.internal:8080",
    api_key_env: "GUARD_KEY",
    params: { policy: "strict", region: "br" },
    on_error: "block",
  });
  expect(put.body.guardrail.paramsText).toBeUndefined();
});

test("a generic guardrail API applies redactions with its own timeout", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("tickets");
  await form.getByLabel("Name", { exact: true }).fill("Tickets");
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  const save = form.getByRole("button", { name: "Save guardrail" });
  // The timeout is kept when the service changes.
  const timeout = service.getByLabel("Check timeout");
  await expect(timeout).toHaveAttribute("placeholder", "5s");
  await timeout.fill("31s");
  await expect(service.getByRole("alert")).toContainText("100ms to 30s");
  await timeout.fill("2s");
  await service.getByLabel("Guardrail service").selectOption("generic_api");
  await expect(timeout).toHaveValue("2s");
  await service.getByLabel("Endpoint").fill("http://guard.internal:8080/check");
  const apply = service.getByLabel("Apply the service's redactions");
  await expect(apply).not.toBeChecked();
  await expect(service).toContainText("Rewrites are advice");
  await apply.check();
  await expect(service).toContainText(
    "a redaction in a streamed answer ends the stream",
  );
  await timeout.fill("50ms");
  await expect(save).toBeDisabled();
  await timeout.fill("750ms");
  await save.click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail.provider).toEqual({
    type: "generic_api",
    endpoint: "http://guard.internal:8080/check",
    on_error: "block",
    apply_redactions: true,
    timeout: "750ms",
  });
});

test("a Lakera Guard guardrail saves key variable and project", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("lakera");
  await form.getByLabel("Name", { exact: true }).fill("Lakera");
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  await service.getByLabel("Guardrail service").selectOption("lakera_guard");
  await expect(
    service.getByLabel("Lakera key environment variable"),
  ).toHaveValue("LAKERA_API_KEY");
  const save = form.getByRole("button", { name: "Save guardrail" });
  await service.getByLabel("Lakera project (optional)").fill("bad project");
  await expect(save).toBeDisabled();
  await service.getByLabel("Lakera project (optional)").fill("project-1234");
  await save.click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail.provider).toEqual({
    type: "lakera_guard",
    endpoint: "",
    api_key_env: "LAKERA_API_KEY",
    project_id: "project-1234",
    on_error: "block",
  });
});

test("an extension guardrail names its plugin and sends no endpoint, key or timeout", async ({
  page,
}) => {
  const calls = await mock(page, { extensionGuardrails: true });
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("plugin");
  await form.getByLabel("Name", { exact: true }).fill("Plugin");
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  await service.getByLabel("Check timeout").fill("2s");
  await service.getByLabel("Guardrail service").selectOption("extension");
  await expect(service.getByLabel("Check timeout")).toHaveCount(0);
  const save = form.getByRole("button", { name: "Save guardrail" });
  await expect(save).toBeDisabled();
  await service.getByLabel("Extension plugin ID").fill("pii-check");
  await save.click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  const put = calls.find((c) => c.method === "PUT");
  expect(put.body.guardrail.provider).toEqual({
    type: "extension",
    endpoint: "",
    extension: "pii-check",
    on_error: "block",
  });
});

test("without extension_guardrails the service list has no extension plugin", async ({
  page,
}) => {
  await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("Check with an external service (blocks)").check();
  await expect(
    form.getByRole("option", { name: "Extension plugin" }),
  ).toHaveCount(0);
});

test("viewer reads guardrails without actions", async ({ page }) => {
  await mock(page, { role: "viewer" });
  await expect(page.locator(".identity-row")).toContainText("Secrets");
  await expect(
    page.getByRole("button", { name: "Create guardrail" }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: /^Manage / })).toHaveCount(0);
});

test("editor fits at mobile width", async ({ page }) => {
  await mock(page, { width: 390 });
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  const name = await form.getByLabel("Name", { exact: true }).boundingBox();
  await form.getByText("Model scope and simulator", { exact: true }).click();
  const sample = await form.getByLabel(/Simulator sample/).boundingBox();
  expect(Math.abs(name.x - sample.x)).toBeLessThanOrEqual(1);
  await formDialog(page, /^(New guardrail|Edit .+)$/).screenshot({
    path: "test-results/screenshots/guardrails-390.png",
  });
});

test("F03 guardrail names use runes and score controls allow continuous values", async ({
  page,
}) => {
  const calls = await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("rune-policy");
  const name = "😀".repeat(80);
  await form.getByLabel("Name", { exact: true }).fill(name);
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue(name);
  await form.getByLabel("Check with an external service (blocks)").check();
  const service = form.getByRole("group", { name: "External service" });
  await service.getByLabel("Guardrail service").selectOption("presidio");
  await service.getByLabel("Endpoint").fill("http://presidio-analyzer:3000");
  await service.getByLabel("Minimum score (0-1)").fill("0.955");
  expect(
    await service
      .getByLabel("Minimum score (0-1)")
      .evaluate((el) => el.validity.valid),
  ).toBe(true);
  await form.getByRole("button", { name: "Save guardrail" }).click();
  await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
  expect(calls.find((c) => c.method === "PUT").body.guardrail).toMatchObject({
    name,
    provider: { score_threshold: 0.955 },
  });
});

test("F04 late guardrail simulation cannot restore a departed authority draft", async ({
  page,
}) => {
  const calls = await mock(page);
  let release;
  const held = new Promise((r) => (release = r));
  let arrived = false;
  await page.route("**/api/v1/admin/guardrails/simulate", async (route) => {
    arrived = true;
    await held;
    await route.fulfill({
      json: {
        findings: { email: 1 },
        blocked: false,
        output: "LATE_PRIVATE_SAMPLE_CANARY",
      },
    });
  });
  await page.getByRole("button", { name: "Create guardrail" }).click();
  let form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("ID", { exact: true }).fill("held");
  await form.getByLabel("Name", { exact: true }).fill("Held");
  await form.getByText("Model scope and simulator", { exact: true }).click();
  await form.getByLabel(/Simulator sample/).fill("private synthetic sample");
  await form.getByRole("button", { name: "Simulate", exact: true }).click();
  await expect.poll(() => arrived).toBe(true);
  // A direct link can leave the page while its navigation is inert.
  await page.evaluate(() => {
    location.hash = "#/configuration";
  });
  await expect(formDialog(page, /^(New guardrail|Edit .+)$/)).toHaveCount(0);
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Guardrails", exact: true })
    .click();
  await page.getByRole("button", { name: "Create guardrail" }).click();
  form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await expect(form.getByLabel("ID", { exact: true })).toHaveValue("");
  const response = page.waitForResponse((r) =>
    r.url().endsWith("/guardrails/simulate"),
  );
  release();
  await response;
  await expect(form.getByRole("status")).toHaveCount(0);
  await expect(
    page.getByText("LATE_PRIVATE_SAMPLE_CANARY", { exact: true }),
  ).toHaveCount(0);
  expect(calls.filter((c) => c.method === "PUT")).toHaveLength(0);
});

for (const width of [1440, 390])
  test(`a guardrail saves the teams that may add it per request at ${width}px`, async ({
    page,
  }) => {
    const calls = await mock(page, { width, requestGuardrails: true });
    await page.getByRole("button", { name: "Create guardrail" }).click();
    const form = formDialog(page, /^(New guardrail|Edit .+)$/);
    await form.getByLabel("ID", { exact: true }).fill("pii-opt");
    await form.getByLabel("Name", { exact: true }).fill("PII opt-in");
    await form.getByLabel(/Off by default/).check();
    await form.getByLabel(/Selectable by teams/).fill("team-a, team-b, team-a");
    await form.getByRole("button", { name: "Save guardrail" }).click();
    await expect.poll(() => calls.some((c) => c.method === "PUT")).toBe(true);
    const put = calls.find((c) => c.method === "PUT");
    expect(put.body.guardrail.default_on).toBe(false);
    expect(put.body.guardrail.selectable_teams).toEqual(["team-a", "team-b"]);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth + 1,
      ),
    ).toBe(true);
  });

test("without request_guardrails the editor has no selectable teams", async ({
  page,
}) => {
  await mock(page);
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await expect(form.getByLabel(/Selectable by teams/)).toHaveCount(0);
});
