import {
  playgroundAttachment,
  requestDetails,
  openRequestCode,
  choosePlaygroundWorkspace,
  choosePlaygroundDecision,
  playgroundEndpoint,
  playgroundCatalogFixture,
  usePlaygroundKey,
  openPlaygroundSettings,
  openPlaygroundMore,
} from "./playground-helpers.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Decisions tab, request parameters and cost per message. Every
// inference route is a local mock; nothing reaches a provider.
const fakeKey = "synthetic-gateway-key-for-browser-test";

async function open(
  page,
  {
    width = 1440,
    decisions = true,
    parameters = true,
    cost = true,
    valuation = false,
    analytics = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.playground = true;
  config.features.playground_decisions = decisions;
  config.features.playground_parameters = parameters;
  config.features.playground_message_cost = cost;
  config.features.usage_valuation = valuation;
  config.features.chat_completions = true;
  config.features.systemone_decisions = true;
  config.features.gemini_decisions = true;
  config.features.openai_decisions = false;
  config.permissions = [
    ...new Set([
      // Without logs:read the cost falls back to the valuation listing
      // (reads the request record directly with it).
      ...config.permissions.filter(
        (p) => p !== "analytics:read" && p !== "logs:read",
      ),
      "playground:use",
      ...(analytics ? ["analytics:read"] : []),
    ]),
  ];
  config.inference_capability_flags = {
    ...config.inference_capability_flags,
    chat: "chat_completions",
    systemone: "systemone_decisions",
    gemini_decisions: "gemini_decisions",
    decisions: "openai_decisions",
  };
  config.models = [
    { id: "chat-a", capabilities: ["chat"], targets: [] },
    { id: "chat-b", capabilities: ["chat"], targets: [] },
    { id: "jev", capabilities: ["systemone"], targets: [] },
    { id: "decide", capabilities: ["gemini_decisions"], targets: [] },
    { id: "luna", capabilities: ["decisions"], targets: [] },
  ];
  const valuationQueries = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/valuation") {
      valuationQueries.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: {
          items: [
            {
              request_id: "req-chat-unvalued",
              state: "unknown",
              reason: "price_unavailable",
            },
            {
              request_id: "req-gemini",
              state: "known",
              amount_usd: "0.0000100000",
            },
          ],
        },
      });
    }
    if (path === "/playground/catalog")
      return route.fulfill({ json: playgroundCatalogFixture(config) });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : { items: [], data: [], has_more: false, next_offset: 0 };
    await route.fulfill({ json: data });
  });
  const calls = [];
  await page.route("**/v1*/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname;
    if (path.startsWith("/api/") || path.startsWith("/ui/"))
      return route.fallback();
    const body = req.postDataJSON();
    calls.push({ path, headers: req.headers(), body });
    if (path === "/v1/chat/completions")
      return route.fulfill({
        json: {
          model: body.model,
          choices: [
            {
              index: 0,
              finish_reason: "stop",
              message: { role: "assistant", content: `ok from ${body.model}` },
            },
          ],
          usage: { prompt_tokens: 5, completion_tokens: 2 },
        },
        headers: {
          "X-Request-Id":
            body.model === "chat-b" ? "req-chat-unvalued" : "req-chat",
          ...(body.model === "chat-b"
            ? {}
            : { "X-Gateway-Cost-USD": "0.000017" }),
        },
      });
    if (path === "/v1/systemone")
      return route.fulfill({
        json: {
          model: "jev",
          answers: {
            refund: { type: "noul", noul: 0.92, confidence: 0.92 },
            tone: {
              type: "choice",
              choice: "angry",
              probabilities: { angry: 0.75, calm: 0.25 },
              confidence: 0.75,
            },
          },
          usage: { input_tokens: 12, output_tokens: 0 },
        },
        headers: {
          "X-Request-Id": "req-systemone",
          "X-Gateway-Cost-USD": "0.0000005",
        },
      });
    if (path === "/v1beta/decisions")
      return route.fulfill({
        json: {
          answers: {
            refund: { type: "noul", noul: 0.1, confidence: 0.9 },
            tone: {
              type: "choice",
              choice: "calm",
              probabilities: { calm: 0.6, angry: 0.4 },
              confidence: 0.6,
            },
          },
          usage: { total_input_tokens: 30, total_output_tokens: 0 },
        },
        headers: { "X-Request-Id": "req-gemini" },
      });
    return route.fulfill({ status: 404, json: {} });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const navigation = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await navigation.isVisible()) await navigation.click();
  await page.getByRole("button", { name: "Playground", exact: true }).click();
  await usePlaygroundKey(page, fakeKey);
  return { calls, valuationQueries };
}

async function askQuestions(page) {
  await page
    .getByLabel("Shared input", { exact: true })
    .fill("The mug arrived cracked and I want my money back.");
  await page.getByLabel("Question 1 name").fill("refund");
  await page
    .getByLabel("Question 1 instructions")
    .fill("Is the customer asking for a refund?");
  await page.getByRole("button", { name: "Add question" }).click();
  await page.getByLabel("Question 2 name").fill("tone");
  await page.getByLabel("Question 2 type").selectOption("choice");
  await page.getByLabel("Question 2 instructions").fill("What is the tone?");
  await page.getByLabel("Question 2 options").fill("calm\nangry");
}

for (const width of [1440, 390])
  test(`decisions tab lists decision aliases, calls the native route and shows each answer at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await open(page, { width });
    await choosePlaygroundDecision(page, "systemone");
    const alias = page.getByLabel("Model", { exact: true });
    // OpenAI Decisions is switched off: luna is not offered; chat aliases never.
    await expect(alias.locator("option")).toHaveText(["jev"]);
    await askQuestions(page);
    await page.getByRole("button", { name: "Decide", exact: true }).click();
    const refund = page.getByRole("listitem", { name: "Answer refund" });
    await expect(refund).toContainText("yes");
    await expect(refund).toContainText("Confidence 92.0%");
    const tone = page.getByRole("listitem", { name: "Answer tone" });
    await expect(tone).toContainText("angry");
    await expect(tone).toContainText("75.0%");
    await expect(tone).toContainText("25.0%");
    const meta = requestDetails(page);
    await expect(meta).toContainText("req-systemone");
    await expect(meta).toContainText("Input tokens12");
    await expect(meta).toContainText(/\d+ ms/);
    await expect(meta).toContainText("US$0.00000050");
    const sent = calls.find((c) => c.path === "/v1/systemone");
    expect(sent.headers.authorization).toBe(`Bearer ${fakeKey}`);
    expect(sent.body).toEqual({
      model: "jev",
      state: "The mug arrived cracked and I want my money back.",
      questions: {
        refund: {
          type: "noul",
          instructions: "Is the customer asking for a refund?",
        },
        tone: {
          type: "choice",
          instructions: "What is the tone?",
          criteria: { calm: "calm", angry: "angry" },
        },
      },
    });
    // No horizontal page scroll at either width.
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth + 1,
      ),
    ).toBe(true);

    await openRequestCode(page);
    const code = page.getByRole("region", { name: "Request code" });
    await expect(code.locator("pre")).toContainText("/v1/systemone");
    await expect(code.locator("pre")).toContainText('"refund"');
    await code.getByRole("tab", { name: "Python", exact: true }).click();
    await expect(code.locator("pre")).toContainText("import requests");
    await code.getByRole("tab", { name: "JavaScript", exact: true }).click();
    await expect(code.locator("pre")).toContainText("await fetch(");
    await expect(code).not.toContainText(fakeKey);
  });

test("gemini decisions send an image block and value the answer from the valuation record", async ({
  page,
}) => {
  const { calls, valuationQueries } = await open(page, {
    valuation: true,
    analytics: true,
  });
  await choosePlaygroundDecision(page, "systemone");
  await choosePlaygroundDecision(page, "gemini_decisions");
  await askQuestions(page);
  await playgroundAttachment(page, /Attach image/).setInputFiles({
    name: "mug.png",
    mimeType: "image/png",
    buffer: Buffer.from(
      "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
      "base64",
    ),
  });
  await expect(
    page.getByRole("img", { name: "Image to decide about" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Decide", exact: true }).click();
  await expect(
    page.getByRole("listitem", { name: "Answer refund" }),
  ).toContainText("no");
  await expect(requestDetails(page)).toContainText("US$0.000010");
  const sent = calls.find((c) => c.path === "/v1beta/decisions");
  expect(sent.body.input[0]).toEqual({
    type: "text",
    text: "The mug arrived cracked and I want my money back.",
  });
  expect(sent.body.input[1].type).toBe("image");
  expect(sent.body.input[1].mime_type).toBe("image/png");
  expect(sent.body.questions.tone.criteria).toEqual({
    calm: null,
    angry: null,
  });
  expect(valuationQueries).toContainEqual(
    expect.objectContaining({ operation: "gemini_decisions", model: "decide" }),
  );
});

test("decisions tab and request parameters stay hidden without their flags", async ({
  page,
}) => {
  await open(page, { decisions: false, parameters: false, cost: false });
  await expect(playgroundEndpoint(page).locator("option")).toHaveText([
    "Chat Completions",
  ]);
  await expect(page.getByLabel("Top-p")).toHaveCount(0);
  await expect(page.getByText("Request parameters")).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`chat sends only the parameters set, Code shows the basic call and each answer shows its cost at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await open(page, { width });
    await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
    await page.getByLabel("Top-p", { exact: true }).fill("0.8");
    await page.getByLabel(/Stop sequences/).fill("END");
    await page.getByLabel("Seed", { exact: true }).fill("7");
    await page.getByLabel("Reasoning effort").selectOption("low");
    await page.getByLabel("Response format").selectOption("json_schema");
    await page.getByLabel("Schema name").fill("answer");
    await page
      .getByLabel("JSON schema", { exact: true })
      .fill('{"type":"object","properties":{"ok":{"type":"boolean"}}}');
    await page.getByLabel("Message", { exact: true }).fill("Reply in JSON");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(
      page.getByRole("log", { name: "Playground conversation" }),
    ).toContainText("ok from chat-a");
    await expect(
      page.getByRole("log", { name: "Playground conversation" }),
    ).toContainText("Cost: US$0.000017");
    const body = calls.find((c) => c.path === "/v1/chat/completions").body;
    expect(body.top_p).toBe(0.8);
    expect(body.stop).toEqual(["END"]);
    expect(body.seed).toBe(7);
    expect(body.reasoning_effort).toBe("low");
    expect(body.response_format).toEqual({
      type: "json_schema",
      json_schema: {
        name: "answer",
        schema: { type: "object", properties: { ok: { type: "boolean" } } },
        strict: true,
      },
    });
    expect(body).not.toHaveProperty("temperature");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth + 1,
      ),
    ).toBe(true);
    await openRequestCode(page);
    const code = page.getByRole("region", { name: "Request code" });
    await expect(code.locator("pre")).toContainText("/v1/chat/completions");
    await expect(code.locator("pre")).toContainText("Reply in JSON");
    await expect(code.locator("pre")).not.toContainText(
      /top_p|reasoning_effort/,
    );
    await code.getByRole("tab", { name: "Python", exact: true }).click();
    await expect(code.locator("pre")).not.toContainText(/seed=|strict/);
  });

test("an invalid parameter blocks the send; compare carries parameters and shows unknown cost with its reason", async ({
  page,
}) => {
  const { calls } = await open(page, { valuation: true });
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByLabel("Top-p", { exact: true }).fill("3");
  await page.getByLabel("Message", { exact: true }).fill("Hello");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(page.getByRole("alert")).toContainText("Top-p must be");
  expect(calls).toHaveLength(0);
  await openPlaygroundMore(page);
  await page.getByLabel("Top-p", { exact: true }).fill("0.5");
  await choosePlaygroundWorkspace(page, "Compare");
  await page.getByLabel("Model alias 1", { exact: true }).fill("chat-a");
  await page.getByLabel("Model alias 2", { exact: true }).fill("chat-b");
  await page
    .getByLabel("Message for every model", { exact: true })
    .fill("Same");
  await page.getByRole("button", { name: "Compare", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Comparison 1" }),
  ).toContainText("US$0.000017");
  // No header and no analytics:read: unknown, with the reason, never a number.
  await expect(
    page.getByRole("region", { name: "Comparison 2" }),
  ).toContainText("unknown, the answer carried no X-Gateway-Cost-USD header");
  for (const c of calls) expect(c.body.top_p).toBe(0.5);
});

test("clear session empties the decisions form, answer and key", async ({
  page,
}) => {
  await open(page);
  await choosePlaygroundDecision(page, "systemone");
  await askQuestions(page);
  await page.getByRole("button", { name: "Decide", exact: true }).click();
  await expect(
    page.getByRole("listitem", { name: "Answer refund" }),
  ).toBeVisible();
  // Emptying the key by hand keeps the form; New chat clears the draft.
  await openPlaygroundSettings(page);
  await page.getByLabel("Gateway inference key", { exact: true }).fill("");
  await expect(
    page.getByLabel("Shared input", { exact: true }),
  ).not.toHaveValue("");
  await page.getByRole("button", { name: "New chat", exact: true }).click();
  await expect(page.getByLabel("Shared input", { exact: true })).toHaveValue(
    "",
  );
  await expect(page.getByLabel("Question 1 name")).toHaveValue("q1");
  await expect(page.getByLabel("Question 2 name")).toHaveCount(0);
  await expect(
    page.getByRole("list", { name: "Decision answers" }),
  ).toHaveCount(0);
  await openPlaygroundSettings(page);
  await expect(
    page.getByLabel("Gateway inference key", { exact: true }),
  ).toHaveValue("");
});
