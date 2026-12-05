import { test, expect } from "./audited.mjs";
import {
  fakeKey,
  noHorizontalScroll,
  openPlayground,
} from "./playground-helpers.mjs";

// Responses and Messages dialects in the Playground Chat.
const conversation = (page) =>
  page.getByRole("log", { name: "Playground conversation" });
const models = [
  { id: "chat-a", capabilities: ["chat"], targets: [] },
  { id: "resp-a", capabilities: ["responses"], targets: [] },
  { id: "msg-a", capabilities: ["messages"], targets: [] },
];
const features = {
  playground_dialects: true,
  openai_responses: true,
  anthropic_messages: true,
  playground_tools: true,
  playground_streaming: true,
  playground_stream_content: true,
};
const configPatch = (config) => ({
  inference_capability_flags: {
    ...config,
    chat: "chat_completions",
    responses: "openai_responses",
    messages: "anthropic_messages",
  },
});

function responsesAnswer(text, extra = []) {
  return {
    json: {
      id: "resp_1",
      object: "response",
      status: "completed",
      model: "resp-a",
      output: [
        ...(text
          ? [
              {
                type: "message",
                role: "assistant",
                content: [{ type: "output_text", text }],
              },
            ]
          : []),
        ...extra,
      ],
      usage: { input_tokens: 9, output_tokens: 4 },
    },
    headers: { "X-Request-Id": "req-responses" },
  };
}

function sse(events) {
  return {
    status: 200,
    body: events
      .map(
        ([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`,
      )
      .join(""),
    headers: { "Content-Type": "text/event-stream", "X-Request-Id": "req-sse" },
  };
}

for (const width of [1440, 390])
  test(`responses dialect sends input items, lists only responses aliases and shows Get code at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await openPlayground(page, {
      width,
      models,
      features,
      configPatch: configPatch({}),
      bearer: ({ path }) =>
        path === "/v1/responses"
          ? responsesAnswer("Hi from Responses")
          : undefined,
    });
    await page.getByLabel("API", { exact: true }).selectOption("responses");
    await expect(page.getByLabel("Model alias", { exact: true })).toHaveValue(
      "resp-a",
    );
    await expect(page.locator("#playground-aliases option")).toHaveCount(1);
    await expect(page.getByLabel("Spoken answer")).toHaveCount(0);
    await page.getByLabel("System prompt").fill("Be brief");
    await page.getByLabel("Message", { exact: true }).fill("Hello");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(conversation(page)).toContainText("Hi from Responses");
    await expect(page.getByLabel("Last request metadata")).toContainText(
      "Input 9",
    );
    const sent = calls[0];
    expect(sent.path).toBe("/v1/responses");
    expect(sent.headers.authorization).toBe(`Bearer ${fakeKey}`);
    expect(sent.body).toEqual({
      model: "resp-a",
      instructions: "Be brief",
      input: [
        { role: "user", content: [{ type: "input_text", text: "Hello" }] },
      ],
      max_output_tokens: 128,
      store: false,
    });
    await page.getByRole("button", { name: "Get code", exact: true }).click();
    const code = page.getByRole("region", { name: "Request code" });
    await expect(code.locator("pre")).toContainText("/v1/responses");
    await code.getByRole("tab", { name: "Python", exact: true }).click();
    await expect(code.locator("pre")).toContainText("client.responses.create(");
    await code.getByRole("tab", { name: "TypeScript", exact: true }).click();
    await expect(code.locator("pre")).toContainText("client.responses.create(");
    await expect(code).not.toContainText(fakeKey);
    await noHorizontalScroll(page);
  });

test("responses dialect: a function call is answered with function_call_output", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    models,
    features,
    configPatch: configPatch({}),
    bearer: ({ path, body }) => {
      if (path !== "/v1/responses") return;
      if (body.input.some((i) => i.type === "function_call_output"))
        return responsesAnswer("It is 21 C.");
      return responsesAnswer("", [
        {
          type: "function_call",
          call_id: "call_r",
          name: "weather",
          arguments: '{"city":"Porto"}',
        },
      ]);
    },
  });
  await page.getByLabel("API", { exact: true }).selectOption("responses");
  await page.getByRole("button", { name: "Add function tool" }).click();
  await page.getByLabel("Tool 1 name").fill("weather");
  await page.getByLabel("Message", { exact: true }).fill("Weather?");
  await page.getByRole("button", { name: "Send message" }).click();
  const panel = page.getByRole("region", { name: "Tool calls to answer" });
  await panel.getByLabel("Result of call 1").fill("21 C");
  await page.getByRole("button", { name: "Send tool results" }).click();
  await expect(conversation(page)).toContainText("It is 21 C.");
  expect(calls[0].body.tools).toEqual([
    {
      type: "function",
      name: "weather",
      parameters: { type: "object", properties: {} },
    },
  ]);
  expect(calls[1].body.input.slice(-2)).toEqual([
    {
      type: "function_call",
      call_id: "call_r",
      name: "weather",
      arguments: '{"city":"Porto"}',
    },
    { type: "function_call_output", call_id: "call_r", output: "21 C" },
  ]);
});

for (const width of [1440, 390])
  test(`messages dialect streams text and tool use, and returns tool_result at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await openPlayground(page, {
      width,
      models,
      features,
      configPatch: configPatch({}),
      bearer: ({ path, body }) => {
        if (path !== "/v1/messages") return;
        const answered = body.messages.some(
          (m) =>
            Array.isArray(m.content) && m.content[0]?.type === "tool_result",
        );
        const start = [
          "message_start",
          {
            type: "message_start",
            message: { model: "msg-a", usage: { input_tokens: 11 } },
          },
        ];
        if (answered)
          return sse([
            start,
            [
              "content_block_start",
              {
                type: "content_block_start",
                index: 0,
                content_block: { type: "text", text: "" },
              },
            ],
            [
              "content_block_delta",
              {
                type: "content_block_delta",
                index: 0,
                delta: { type: "text_delta", text: "Sum is 5" },
              },
            ],
            ["content_block_stop", { type: "content_block_stop", index: 0 }],
            [
              "message_delta",
              {
                type: "message_delta",
                delta: { stop_reason: "end_turn" },
                usage: { output_tokens: 3 },
              },
            ],
            ["message_stop", { type: "message_stop" }],
          ]);
        return sse([
          start,
          [
            "content_block_start",
            {
              type: "content_block_start",
              index: 0,
              content_block: {
                type: "tool_use",
                id: "toolu_1",
                name: "add",
                input: {},
              },
            },
          ],
          [
            "content_block_delta",
            {
              type: "content_block_delta",
              index: 0,
              delta: { type: "input_json_delta", partial_json: '{"a":2,' },
            },
          ],
          [
            "content_block_delta",
            {
              type: "content_block_delta",
              index: 0,
              delta: { type: "input_json_delta", partial_json: '"b":3}' },
            },
          ],
          ["content_block_stop", { type: "content_block_stop", index: 0 }],
          [
            "message_delta",
            {
              type: "message_delta",
              delta: { stop_reason: "tool_use" },
              usage: { output_tokens: 7 },
            },
          ],
          ["message_stop", { type: "message_stop" }],
        ]);
      },
    });
    await page.getByLabel("API", { exact: true }).selectOption("messages");
    await page.getByRole("button", { name: "Add function tool" }).click();
    await page.getByLabel("Tool 1 name").fill("add");
    await page.getByLabel("Tool choice").selectOption("required");
    await page.getByLabel("Stream text response").check();
    await page.getByLabel("Message", { exact: true }).fill("2+3?");
    await page.getByRole("button", { name: "Send message" }).click();
    const panel = page.getByRole("region", { name: "Tool calls to answer" });
    await expect(panel.getByLabel("Arguments of call 1")).toContainText(
      '"b": 3',
    );
    await panel.getByLabel("Result of call 1").fill("5");
    await page.getByRole("button", { name: "Send tool results" }).click();
    await expect(conversation(page)).toContainText("Sum is 5");
    expect(calls[0].headers["anthropic-version"]).toBe("2023-06-01");
    expect(calls[0].body).toMatchObject({
      model: "msg-a",
      max_tokens: 128,
      stream: true,
      tool_choice: { type: "any" },
      tools: [
        { name: "add", input_schema: { type: "object", properties: {} } },
      ],
    });
    expect(calls[1].body.messages.slice(-2)).toEqual([
      {
        role: "assistant",
        content: [
          {
            type: "tool_use",
            id: "toolu_1",
            name: "add",
            input: { a: 2, b: 3 },
          },
        ],
      },
      {
        role: "user",
        content: [
          { type: "tool_result", tool_use_id: "toolu_1", content: "5" },
        ],
      },
    ]);
    await page.getByRole("button", { name: "Get code", exact: true }).click();
    const code = page.getByRole("region", { name: "Request code" });
    await expect(code.locator("pre")).toContainText(
      "anthropic-version: 2023-06-01",
    );
    await code.getByRole("tab", { name: "Python", exact: true }).click();
    await expect(code.locator("pre")).toContainText("client.messages.create(");
    await noHorizontalScroll(page);
  });

test("a parameter the dialect lacks blocks the send instead of being dropped", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    models,
    features: { ...features, playground_parameters: true },
    configPatch: configPatch({}),
  });
  await page.getByLabel("API", { exact: true }).selectOption("messages");
  await page.getByLabel("Seed", { exact: true }).fill("3");
  await page.getByLabel("Message", { exact: true }).fill("Hi");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(page.getByRole("alert")).toContainText(
    "Seed is not part of the Messages API",
  );
  expect(calls).toHaveLength(0);
});

test("dialects need their flag and their route flag", async ({ page }) => {
  await openPlayground(page, {
    models,
    features: { ...features, anthropic_messages: false },
    configPatch: configPatch({}),
  });
  await expect(
    page.getByLabel("API", { exact: true }).locator("option"),
  ).toHaveText([
    "Chat Completions (/v1/chat/completions)",
    "Responses (/v1/responses)",
  ]);
});

test("without playground_dialects only Chat Completions is offered", async ({
  page,
}) => {
  await openPlayground(page, {
    models,
    features: { ...features, playground_dialects: false },
    configPatch: configPatch({}),
  });
  await expect(page.getByLabel("API", { exact: true })).toHaveCount(0);
});
