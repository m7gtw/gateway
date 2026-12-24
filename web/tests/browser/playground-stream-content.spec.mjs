import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  chatStream,
  noHorizontalScroll,
  openPlayground,
} from "./playground-helpers.mjs";

// Tool calls, structured output and audio in streams.
const conversation = (page) =>
  page.getByRole("log", { name: "Playground conversation" });
const streamFeatures = {
  playground_streaming: true,
  playground_stream_content: true,
  playground_tools: true,
  playground_parameters: true,
};

for (const width of [1440, 390])
  test(`a streamed tool call is assembled and answered at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await openPlayground(page, {
      width,
      features: streamFeatures,
      bearer: ({ path, body }) => {
        if (path !== "/v1/chat/completions") return;
        if (body.messages.some((m) => m.role === "tool"))
          return chatStream([{ role: "assistant", content: "Done: 4" }]);
        return chatStream(
          [
            {
              role: "assistant",
              tool_calls: [
                {
                  index: 0,
                  id: "call_s",
                  type: "function",
                  function: { name: "add", arguments: '{"a":' },
                },
              ],
            },
            { tool_calls: [{ index: 0, function: { arguments: '2,"b":2}' } }] },
          ],
          "tool_calls",
        );
      },
    });
    await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
    await page.getByRole("button", { name: "Add function tool" }).click();
    await page.getByLabel("Tool 1 name").fill("add");
    await page.getByLabel("Stream text response").check();
    await page.getByLabel("Message", { exact: true }).fill("2+2?");
    await page.getByRole("button", { name: "Send message" }).click();
    const panel = page.getByRole("region", { name: "Tool calls to answer" });
    await expect(panel.getByLabel("Arguments of call 1")).toContainText(
      '"b": 2',
    );
    await panel.getByLabel("Result of call 1").fill("4");
    await page.getByRole("button", { name: "Send tool results" }).click();
    await expect(conversation(page)).toContainText("Done: 4");
    expect(calls[0].body.stream).toBe(true);
    expect(calls[1].body.messages.at(-2).tool_calls[0].function).toEqual({
      name: "add",
      arguments: '{"a":2,"b":2}',
    });
    await noHorizontalScroll(page);
  });

test("a streamed JSON-schema answer shows as structured output with its check", async ({
  page,
}) => {
  let answer = '{"ok": true, "items": [1, 2]}';
  await openPlayground(page, {
    features: streamFeatures,
    bearer: ({ path }) =>
      path === "/v1/chat/completions"
        ? chatStream([
            { role: "assistant", content: answer.slice(0, 10) },
            { content: answer.slice(10) },
          ])
        : undefined,
  });
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByLabel("Response format").selectOption("json_schema");
  await page.getByLabel("Schema name").fill("answer");
  await page
    .getByLabel("JSON schema", { exact: true })
    .fill(
      '{"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"},"items":{"type":"array","items":{"type":"integer"}}}}',
    );
  await page.getByLabel("Stream text response").check();
  await page.getByLabel("Message", { exact: true }).fill("JSON please");
  await page.getByRole("button", { name: "Send message" }).click();
  const view = conversation(page).getByLabel("Structured output");
  await expect(view).toContainText("Structured output · valid JSON");
  await expect(view.locator("pre")).toContainText('"items": [');
  answer = '{"ok": "yes"}';
  await page.getByLabel("Message", { exact: true }).fill("Again");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(
    conversation(page).getByLabel("Structured output").nth(1),
  ).toContainText("Does not match the schema: ok is string, not boolean.");
});

for (const width of [1440, 390])
  test(`a spoken answer streams PCM16 audio and its transcript at ${width}px`, async ({
    page,
  }) => {
    const pcm = Buffer.alloc(4800).toString("base64");
    const { calls } = await openPlayground(page, {
      width,
      features: streamFeatures,
      bearer: ({ path }) =>
        path === "/v1/chat/completions"
          ? chatStream([
              {
                role: "assistant",
                audio: { id: "audio_1", transcript: "Hello " },
              },
              { audio: { data: pcm, transcript: "there" } },
              { audio: { data: pcm } },
            ])
          : undefined,
    });
    await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
    await page.getByLabel("Spoken answer").selectOption("coral");
    await page.getByLabel("Stream text response").check();
    await page.getByLabel("Message", { exact: true }).fill("Say hi");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(conversation(page)).toContainText("Hello there");
    const audio = conversation(page).getByLabel("Spoken answer");
    await expect(audio).toHaveAttribute("src", /^blob:/);
    expect(calls[0].body.modalities).toEqual(["text", "audio"]);
    expect(calls[0].body.audio).toEqual({ voice: "coral", format: "pcm16" });
    await noHorizontalScroll(page);
  });

test("a whole spoken answer is played from WAV and its transcript kept", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    features: streamFeatures,
    bearer: ({ path }) =>
      path === "/v1/chat/completions"
        ? chatAnswer(null, {
            audio: {
              id: "audio_2",
              data: Buffer.from("RIFF0000WAVE").toString("base64"),
              transcript: "Spoken text",
            },
          })
        : undefined,
  });
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByLabel("Spoken answer").selectOption("alloy");
  await page.getByLabel("Message", { exact: true }).fill("Speak");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(conversation(page)).toContainText("Spoken text");
  await expect(conversation(page).getByLabel("Spoken answer")).toBeVisible();
  expect(calls[0].body.audio).toEqual({ voice: "alloy", format: "wav" });
});

test("without playground_stream_content a streamed tool call is refused and no voice is offered", async ({
  page,
}) => {
  await openPlayground(page, {
    features: { ...streamFeatures, playground_stream_content: false },
  });
  await expect(page.getByLabel("Spoken answer")).toHaveCount(0);
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByRole("button", { name: "Add function tool" }).click();
  await page.getByLabel("Tool 1 name").fill("add");
  await page.getByLabel("Stream text response").check();
  await page.getByLabel("Message", { exact: true }).fill("2+2?");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(page.getByRole("alert")).toContainText("Tools are not streamed");
});
