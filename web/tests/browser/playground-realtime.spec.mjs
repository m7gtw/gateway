import { test, expect } from "./audited.mjs";
import {
  openRequestCode,
  choosePlaygroundEndpoint,
  matchingPlaygroundModels,
  playgroundEndpoint,
  requestDetails,
  fakeKey,
  noHorizontalScroll,
  openPlayground,
  openPlaygroundSettings,
  closePlaygroundSettings,
} from "./playground-helpers.mjs";

// Realtime and voice. The WebSocket is a local mock.
test.use({
  launchOptions: {
    args: [
      "--use-fake-ui-for-media-stream",
      "--use-fake-device-for-media-stream",
    ],
  },
  permissions: ["microphone"],
});

const features = {
  playground_realtime: true,
  realtime: true,
  realtime_client_secrets: true,
};
const models = [
  { id: "chat-a", capabilities: ["chat"], targets: [] },
  { id: "voice", capabilities: ["realtime"], targets: [] },
];
const token = "ek_gw1.c3ludGhldGlj.c2lnbmF0dXJl";
const turnRequestID = "realtime:turn-1";
const turnTraceID = "1234567890abcdef".repeat(2);
const secretRoute = ({ path }) =>
  path === "/v1/realtime/client_secrets"
    ? {
        json: {
          value: token,
          expires_at: 1,
          session: { type: "realtime", model: "voice" },
        },
      }
    : undefined;

async function mockSocket(page, events) {
  const seen = { protocols: "", url: "", sent: [] };
  await page.routeWebSocket(/\/v1\/realtime/, (ws) => {
    seen.url = ws.url();
    ws.onMessage((message) => {
      const event = JSON.parse(String(message));
      seen.sent.push(event);
      if (event.type === "response.create") {
        for (const e of events(event)) ws.send(JSON.stringify(e));
      }
    });
  });
  page.on("request", (req) => {
    if (req.url().includes("/v1/realtime?"))
      seen.protocols = req.headers()["sec-websocket-protocol"] ?? "";
  });
  return seen;
}

for (const width of [1440, 390])
  test(`a text turn goes over the realtime socket with only the minted token at ${width}px`, async ({
    page,
  }) => {
    const seen = await mockSocket(page, () => [
      { type: "response.created" },
      { type: "response.output_text.delta", delta: "Hi " },
      { type: "response.output_text.delta", delta: "there" },
      {
        type: "response.done",
        gateway_request_id: turnRequestID,
        gateway_trace_id: turnTraceID,
        response: {
          status: "completed",
          usage: { input_tokens: 12, output_tokens: 4 },
        },
      },
    ]);
    const { calls } = await openPlayground(page, {
      width,
      models,
      features: {
        ...features,
        request_journey: true,
        request_logs: true,
        usage_analytics: true,
      },
      permissions: ["logs:read"],
      bearer: secretRoute,
      admin: ({ path }) =>
        path === `/requests/${encodeURIComponent(turnRequestID)}/journey`
          ? {
              json: {
                request_id: turnRequestID,
                // The inspector must keep the turn visible with a partial journey.
                event: { provider: "test-provider" },
              },
            }
          : undefined,
    });
    await choosePlaygroundEndpoint(page, "realtime");
    await expect(matchingPlaygroundModels(page)).toHaveText(["voice"]);
    await openPlaygroundSettings(page);
    await page.getByLabel("Instructions").fill("Be brief");
    await closePlaygroundSettings(page);
    await page.getByRole("button", { name: "Connect" }).click();
    await expect(page.getByText("Connected to voice.")).toBeVisible();
    const mint = calls.find((c) => c.path === "/v1/realtime/client_secrets");
    expect(mint.headers.authorization).toBe(`Bearer ${fakeKey}`);
    expect(mint.body).toEqual({
      expires_after: { anchor: "created_at", seconds: 600 },
      session: { type: "realtime", model: "voice" },
    });
    expect(seen.url).toContain("/v1/realtime?model=voice");
    await page.getByLabel("Message", { exact: true }).fill("Hello");
    await page.getByRole("button", { name: "Send", exact: true }).click();
    const log = page.getByRole("log", { name: "Realtime conversation" });
    await expect(log).toContainText("Hi there");
    await expect(log).toContainText("completed · input 12 · output 4 tokens");
    await expect(log.getByText(turnRequestID, { exact: true })).toBeVisible();
    const trace = requestDetails(page);
    await expect(trace.getByText(turnRequestID, { exact: true })).toBeVisible();
    await expect(trace.getByText(turnTraceID, { exact: true })).toBeVisible();
    await expect(
      trace.getByText("test-provider", { exact: true }),
    ).toBeVisible();
    await expect(log).toContainText("completed · input 12 · output 4 tokens");
    await expect(
      log.getByRole("link", { name: "Open in logs" }),
    ).toHaveAttribute(
      "href",
      `#/logs/request/${encodeURIComponent(turnRequestID)}`,
    );
    expect(seen.sent[0]).toMatchObject({
      type: "session.update",
      session: {
        type: "realtime",
        instructions: "Be brief",
        output_modalities: ["text"],
        max_output_tokens: 256,
      },
    });
    expect(seen.sent[1]).toEqual({
      type: "conversation.item.create",
      item: {
        type: "message",
        role: "user",
        content: [{ type: "input_text", text: "Hello" }],
      },
    });
    expect(seen.sent[2].type).toBe("response.create");
    expect(seen.sent[2].event_id).toMatch(/^evt_pg_/);
    // The long-lived key never reaches the socket.
    expect(JSON.stringify(seen.sent)).not.toContain(fakeKey);
    await openRequestCode(page);
    await expect(
      page.getByRole("region", { name: "Request code" }),
    ).toContainText("/v1/realtime/client_secrets");
    await expect(
      page.getByRole("region", { name: "Request code" }),
    ).not.toContainText(fakeKey);
    await noHorizontalScroll(page);
    await page.getByRole("button", { name: "Disconnect" }).click();
    await expect(page.getByText("Not connected.")).toBeVisible();
  });

test("a voice turn streams microphone audio and plays the spoken answer", async ({
  page,
}) => {
  const pcm = Buffer.alloc(4800).toString("base64");
  const seen = await mockSocket(page, () => [
    { type: "response.output_audio_transcript.delta", delta: "Spoken reply" },
    { type: "response.output_audio.delta", delta: pcm },
    {
      type: "response.done",
      gateway_request_id: turnRequestID,
      response: {
        status: "completed",
        usage: { input_tokens: 30, output_tokens: 9 },
      },
    },
  ]);
  await openPlayground(page, {
    models,
    features: {
      ...features,
      request_journey: false,
      request_logs: true,
      usage_analytics: true,
    },
    permissions: ["logs:read"],
    bearer: secretRoute,
  });
  await choosePlaygroundEndpoint(page, "realtime");
  await openPlaygroundSettings(page);
  await page.getByLabel("Answer", { exact: true }).selectOption("coral");
  await closePlaygroundSettings(page);
  await page.getByRole("button", { name: "Connect" }).click();
  await expect(page.getByText("Connected to voice.")).toBeVisible();
  await page.getByRole("button", { name: "Record" }).click();
  await expect(
    page.getByRole("button", { name: /Stop and send/ }),
  ).toBeVisible();
  await expect
    .poll(
      () =>
        seen.sent.filter((e) => e.type === "input_audio_buffer.append").length,
    )
    .toBeGreaterThan(0);
  await page.getByRole("button", { name: /Stop and send/ }).click();
  const log = page.getByRole("log", { name: "Realtime conversation" });
  await expect(log).toContainText("Voice message");
  await expect(log).toContainText("Spoken reply");
  await expect(log.getByText(turnRequestID, { exact: true })).toBeVisible();
  await expect(log.getByRole("link", { name: "Open in logs" })).toHaveCount(0);
  await expect(log.getByLabel("Spoken answer")).toHaveAttribute(
    "src",
    /^blob:/,
  );
  const types = seen.sent.map((e) => e.type);
  expect(types).toContain("input_audio_buffer.commit");
  expect(types.indexOf("input_audio_buffer.commit")).toBeLessThan(
    types.indexOf("response.create"),
  );
  expect(seen.sent[0].session.output_modalities).toEqual(["audio"]);
  expect(seen.sent[0].session.audio.output.voice).toBe("coral");
});

test("a gateway refusal shows its code; a key without realtime is refused before any socket", async ({
  page,
}) => {
  const seen = await mockSocket(page, (create) => [
    {
      type: "error",
      error: { code: "budget_exceeded", event_id: create.event_id },
    },
  ]);
  await openPlayground(page, { models, features, bearer: secretRoute });
  await choosePlaygroundEndpoint(page, "realtime");
  await page.getByRole("button", { name: "Connect" }).click();
  await page.getByLabel("Message", { exact: true }).fill("Hi");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText("budget_exceeded");
  // The refused response does not block the next message.
  await expect(page.getByLabel("Message", { exact: true })).toBeEnabled();
  await page.goto("about:blank");
  await openPlayground(page, {
    models,
    features,
    bearer: ({ path }) =>
      path === "/v1/realtime/client_secrets"
        ? { status: 403, json: {} }
        : undefined,
  });
  await choosePlaygroundEndpoint(page, "realtime");
  await page.getByRole("button", { name: "Connect" }).click();
  await expect(page.getByRole("alert")).toContainText(
    "This key may not use realtime.",
  );
  expect(seen.url).toContain("model=voice");
});

test("the Realtime endpoint needs its flag and browser tokens", async ({
  page,
}) => {
  await openPlayground(page, {
    models,
    features: { ...features, realtime_client_secrets: false },
  });
  await expect(
    playgroundEndpoint(page).locator('option[value="realtime"]'),
  ).toHaveCount(0);
});

test("leaving Realtime releases a microphone granted after disconnect", async ({
  page,
}) => {
  await mockSocket(page, () => []);
  await openPlayground(page, { models, features, bearer: secretRoute });
  await choosePlaygroundEndpoint(page, "realtime");
  await page.evaluate(() => {
    window.micRequested = false;
    window.micStopped = false;
    navigator.mediaDevices.getUserMedia = () =>
      new Promise((resolve) => {
        window.micRequested = true;
        window.grantMic = () =>
          resolve({
            getTracks: () => [
              {
                stop: () => {
                  window.micStopped = true;
                },
              },
            ],
          });
      });
  });
  await closePlaygroundSettings(page);
  await page.getByRole("button", { name: "Connect" }).click();
  await expect(page.getByText("Connected to voice.")).toBeVisible();
  await page.getByRole("button", { name: "Record" }).click();
  await expect.poll(() => page.evaluate(() => window.micRequested)).toBe(true);
  await page.getByRole("button", { name: "Disconnect" }).click();
  await choosePlaygroundEndpoint(page, "chat");
  await page.evaluate(() => window.grantMic());
  await expect.poll(() => page.evaluate(() => window.micStopped)).toBe(true);
});
