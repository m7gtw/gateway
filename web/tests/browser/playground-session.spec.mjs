import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  choosePlaygroundEndpoint,
  matchingPlaygroundModels,
  playgroundEndpoint,
  fakeKey,
  noHorizontalScroll,
  openPlayground,
  usePlaygroundKey,
} from "./playground-helpers.mjs";

const conversation = (page) =>
  page.getByRole("log", { name: "Playground conversation" });

for (const width of [1440, 390]) {
  test(`Community Playground sends as the selected team at ${width}px`, async ({
    page,
  }) => {
    const { calls, adminCalls } = await openPlayground(page, {
      width,
      features: { evaluation_tracing: false },
      configPatch: { viewer_team_ids: ["team-a", "team-b"] },
      key: "",
      bearer: () => chatAnswer("Hi from the key"),
      admin: ({ path }) =>
        path === "/playground/v1/chat/completions"
          ? chatAnswer("Hi from the session")
          : undefined,
    });
    await expect(
      page.getByLabel("Gateway inference key", { exact: true }),
    ).toHaveCount(0);
    await page.getByLabel("Team", { exact: true }).selectOption("team-b");
    await expect(page.getByLabel("Model", { exact: true })).toHaveValue(
      "chat-a",
    );
    await page.getByLabel("Message", { exact: true }).fill("Hello");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(conversation(page)).toContainText("Hi from the session");
    const sent = adminCalls.find(
      (call) => call.path === "/playground/v1/chat/completions",
    );
    expect(sent.method).toBe("POST");
    expect(sent.headers["x-gateway-playground-team"]).toBe("team-b");
    expect(sent.headers["x-csrf-token"]).toBe("synthetic-csrf");
    expect(sent.headers.authorization).toBeUndefined();
    expect(sent.body.model).toBe("chat-a");
    expect(calls).toHaveLength(0);
    await noHorizontalScroll(page);

    await usePlaygroundKey(page);
    await page.getByLabel("Message", { exact: true }).fill("Hello with a key");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(conversation(page)).toContainText("Hi from the key");
    expect(
      calls.map((call) => [call.path, call.headers.authorization]),
    ).toEqual([["/v1/chat/completions", `Bearer ${fakeKey}`]]);
  });
}

test("provider and type constrain model choices and keep the upstream names", async ({
  page,
}) => {
  await openPlayground(page, {
    key: "",
    features: { playground_media: true, embed_enabled: true },
    configPatch: {
      viewer_team_ids: ["team-a"],
      inference_capability_flags: {
        chat: "chat_completions",
        embeddings: "embed_enabled",
      },
    },
    models: [
      {
        id: "chat-one",
        capabilities: ["chat"],
        targets: [{ provider: "one", model: "upstream-chat" }],
      },
      {
        id: "chat-two",
        capabilities: ["chat"],
        targets: [{ provider: "two", model: "upstream-chat-two" }],
      },
      {
        id: "embed-two",
        capabilities: ["embeddings"],
        targets: [{ provider: "two", model: "upstream-embed" }],
      },
    ],
  });
  const endpoint = playgroundEndpoint(page);
  const model = page.getByLabel("Model", { exact: true });
  await expect(page.getByLabel("Team", { exact: true })).toHaveCount(0);
  await expect(endpoint.locator("option")).toHaveText([
    "Chat Completions",
    "Embeddings",
  ]);
  await expect(matchingPlaygroundModels(page)).toHaveText(["upstream-chat"]);
  await expect(matchingPlaygroundModels(page)).toHaveAttribute(
    "title",
    "chat-one",
  );

  await page.getByLabel("Provider", { exact: true }).selectOption("two");
  await choosePlaygroundEndpoint(page, "embeddings");
  await expect(matchingPlaygroundModels(page)).toHaveText(["upstream-embed"]);
  await expect(model).toHaveValue("embed-two");
  await expect(page.getByLabel("Temperature", { exact: true })).toHaveCount(0);

  await model.selectOption({ label: "Choose a model from another endpoint…" });
  await model.selectOption("chat-two");
  await expect(endpoint).toHaveValue("chat");
  await expect(matchingPlaygroundModels(page)).toHaveText([
    "upstream-chat-two",
  ]);
});

test("video refresh sends the accepted job version through the session route", async ({
  page,
}) => {
  const id = "a".repeat(32);
  const create = "/playground/v1/videos/generations";
  const refresh = `/playground/v1/video-jobs/${id}/refresh`;
  const { adminCalls } = await openPlayground(page, {
    key: "",
    features: {
      playground_media: true,
      video_generation: true,
      quota_video: true,
    },
    configPatch: {
      inference_capability_flags: { video: "video_generation" },
      providers: [{ id: "video", protocol: "runway" }],
    },
    models: [
      {
        id: "motion",
        capabilities: ["video"],
        targets: [{ provider: "video", model: "gen4.5" }],
      },
    ],
    admin: ({ path }) => {
      if (path === create)
        return { status: 202, json: { id, state: "pending", version: 7 } };
      if (path === refresh)
        return {
          json: {
            id,
            state: "succeeded",
            version: 8,
            outputs: ["https://example.com/video.mp4"],
          },
        };
    },
  });
  await page.getByLabel("Describe the video").fill("A paper boat");
  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(page.getByText("Video job pending")).toBeVisible();
  const generation = adminCalls.find((call) => call.path === create);
  expect(generation.body).toEqual({
    model: "motion",
    promptText: "A paper boat",
    duration: 5,
    ratio: "1280:720",
  });
  expect(generation.headers["idempotency-key"]).toBeTruthy();

  await page.getByRole("button", { name: "Check status" }).click();
  await expect(
    page.getByRole("link", { name: "Open generated video" }),
  ).toHaveAttribute("href", "https://example.com/video.mp4");
  const observation = adminCalls.find((call) => call.path === refresh);
  expect(observation.body).toEqual({ version: 7 });
  expect(observation.headers["x-gateway-playground-team"]).toBe(
    generation.headers["x-gateway-playground-team"],
  );
  expect(observation.headers.authorization).toBeUndefined();
});

test("the typed-key inventory keeps Runway hidden when video jobs are off", async ({
  page,
}) => {
  await openPlayground(page, {
    configPatch: { providers: [{ id: "video", protocol: "runway" }] },
    features: {
      playground_media: true,
      video_generation: true,
      quota_video: false,
    },
    models: [
      { id: "chat-a", capabilities: ["chat"] },
      {
        id: "motion",
        capabilities: ["video"],
        targets: [{ provider: "video", model: "gen4.5" }],
      },
    ],
    admin: ({ path }) =>
      path === "/playground/catalog"
        ? {
            json: {
              team: "team-a",
              teams: [{ id: "team-a", name: "Team A" }],
              models: [
                {
                  alias: "chat-a",
                  model: "chat-a",
                  provider: "test-provider",
                  protocol: "openai",
                  capabilities: ["chat"],
                },
              ],
            },
          }
        : undefined,
  });
  await expect(playgroundEndpoint(page).locator("option")).toHaveText([
    "Chat Completions",
  ]);
});
