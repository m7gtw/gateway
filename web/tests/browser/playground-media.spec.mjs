import { openFold } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import {
  requestDetails,
  playgroundCatalogFixture,
  usePlaygroundKey,
  choosePlaygroundEndpoint,
  playgroundEndpoint,
  openRequestCode,
  openPlayground,
  openPlaygroundSettings,
  closePlaygroundSettings,
  playgroundAttachment,
} from "./playground-helpers.mjs";
import { fixtures } from "./fixtures.mjs";

// Media endpoints call the gateway's own routes with the session key,
// list only aliases with the capability and never render provider errors.
const fakeKey = "synthetic-gateway-key-for-browser-test";
const png =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";

async function open(
  page,
  { media = true, width = 1440, off = [], on = [] } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.playground = true;
  config.features.playground_media = media;
  for (const f of [
    "chat_completions",
    "image_generation",
    "audio_speech",
    "audio_transcriptions",
    "embeddings",
  ])
    config.features[f] = !off.includes(f);
  for (const f of on) config.features[f] = true;
  config.permissions = [...new Set([...config.permissions, "playground:use"])];
  config.inference_capability_flags = {
    ...config.inference_capability_flags,
    chat: "chat_completions",
    images: "image_generation",
    audio_speech: "audio_speech",
    audio_transcriptions: "audio_transcriptions",
    embeddings: "embeddings",
  };
  config.models = [
    { id: "chat-model", capabilities: ["chat"] },
    { id: "image-model", capabilities: ["images"] },
    { id: "tts-model", capabilities: ["audio_speech"] },
    { id: "stt-model", capabilities: ["audio_transcriptions"] },
    { id: "embed-model", capabilities: ["embeddings"] },
  ];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/playground/catalog")
      return route.fulfill({ json: playgroundCatalogFixture(config) });
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : { items: [], data: [], has_more: false };
    await route.fulfill({ json: data });
  });
  await page.route("**/v1/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname;
    if (path.startsWith("/api/")) return route.fallback();
    calls.push({
      path,
      auth: req.headers()["authorization"],
      type: req.headers()["content-type"] || "",
      body: path.includes("transcriptions") ? null : req.postDataJSON(),
    });
    if (path === "/v1/images/generations")
      return route.fulfill({
        json: { data: [{ b64_json: png, revised_prompt: "a tiny square" }] },
        headers: { "X-Request-Id": "req-image" },
      });
    if (path === "/v1/audio/voices")
      return route.fulfill({
        json: {
          object: "list",
          data: [
            {
              id: "Joanna",
              name: "Joanna",
              model: "tts-model",
              provider: "polly",
              provider_model: "neural",
              languages: ["en-US"],
              gender: "female",
              source: "provider",
            },
            {
              id: "Camila",
              name: "Camila",
              model: "tts-model",
              provider: "polly",
              provider_model: "neural",
              languages: ["pt-BR"],
              source: "provider",
            },
          ],
          unavailable: [],
        },
      });
    if (path === "/v1/audio/speech")
      return route.fulfill({
        body: Buffer.from("ID3fakeaudio"),
        headers: { "Content-Type": "audio/mpeg" },
      });
    if (path === "/v1/audio/transcriptions")
      return route.fulfill({ json: { text: "olá, mundo" } });
    if (path === "/v1/embeddings") {
      const n = req.postDataJSON().input.length;
      if (n > 3)
        return route.fulfill({
          status: 400,
          json: {
            error: { message: "provider secret diagnostics sk-live-123" },
          },
        });
      return route.fulfill({
        json: {
          model: "embed-model",
          data: Array.from({ length: n }, (_, i) => ({
            index: i,
            embedding: i === 0 ? [2, 0, 0] : i === 1 ? [3, 0, 0] : [0, 4, 0],
          })),
          usage: { prompt_tokens: 7 },
        },
      });
    }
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
  return calls;
}

test("media endpoints send through the selected routes with the typed key", async ({
  page,
}) => {
  const calls = await open(page);
  await usePlaygroundKey(page, fakeKey);

  await choosePlaygroundEndpoint(page, "images");
  await expect(page.getByLabel("Model", { exact: true })).toHaveValue(
    "image-model",
  );
  await page.getByLabel("Describe the image").fill("a tiny square");
  await page.getByRole("button", { name: "Run" }).click();
  const img = page.getByRole("img", { name: "Generated image 1" });
  await expect(img).toBeVisible();
  expect(await img.getAttribute("src")).toMatch(/^data:image\/png;base64,/);
  await expect(requestDetails(page)).toContainText("req-image");

  await choosePlaygroundEndpoint(page, "audio_speech");
  await expect(page.getByLabel("Model", { exact: true })).toHaveValue(
    "tts-model",
  );
  await openPlaygroundSettings(page);
  await page.getByLabel("Voice", { exact: true }).fill("nova");
  await closePlaygroundSettings(page);
  await page.getByLabel("Text to speak").fill("Olá");
  await page.getByRole("button", { name: "Run" }).click();
  await expect(page.getByLabel("Generated speech")).toHaveAttribute(
    "src",
    /^blob:/,
  );

  await choosePlaygroundEndpoint(page, "audio_transcriptions");
  await playgroundAttachment(page, "Audio file").setInputFiles({
    name: "sample.mp3",
    mimeType: "audio/mpeg",
    buffer: Buffer.from("ID3fakeaudio"),
  });
  await openPlaygroundSettings(page);
  await openFold(
    page.locator(".playground-controls > .playground-extra"),
    "More",
  );
  await page.getByLabel("Language", { exact: true }).fill("pt");
  await closePlaygroundSettings(page);
  await page.getByRole("button", { name: "Run" }).click();
  await expect(page.getByLabel("Transcript", { exact: true })).toHaveText(
    "olá, mundo",
  );

  await choosePlaygroundEndpoint(page, "embeddings");
  await page
    .getByLabel("Texts to embed, one per line (up to 8)")
    .fill("gato\nfelino\ncarro");
  await page.getByRole("button", { name: "Run" }).click();
  const table = page.getByRole("table", { name: "Cosine similarity" });
  await expect(table.locator("tbody tr").nth(0)).toContainText("1.000");
  await expect(
    table.locator("tbody tr").nth(0).locator("td").nth(2),
  ).toHaveText("0.000");
  await expect(requestDetails(page)).toContainText("7");
  const code = await openRequestCode(page);
  await expect(code).toContainText("/v1/embeddings");
  await expect(code).toContainText('"model": "embed-model"');
  await expect(code).not.toContainText(fakeKey);

  expect(calls.map((c) => c.path)).toEqual([
    "/v1/images/generations",
    "/v1/audio/speech",
    "/v1/audio/transcriptions",
    "/v1/embeddings",
  ]);
  expect(calls.every((c) => c.auth === `Bearer ${fakeKey}`)).toBe(true);
  expect(calls[0].body).toEqual({
    model: "image-model",
    prompt: "a tiny square",
    n: 1,
  });
  expect(calls[1].body).toMatchObject({
    model: "tts-model",
    voice: "nova",
    input: "Olá",
  });
  expect(calls[2].type).toContain("multipart/form-data");
  expect(calls[3].body).toEqual({
    model: "embed-model",
    input: ["gato", "felino", "carro"],
  });
});

test("provider error bodies are not shown", async ({ page }) => {
  await open(page);
  await usePlaygroundKey(page, fakeKey);
  await choosePlaygroundEndpoint(page, "embeddings");
  await page
    .getByLabel("Texts to embed, one per line (up to 8)")
    .fill("a\nb\nc\nd");
  await page.getByRole("button", { name: "Run" }).click();
  await expect(page.getByRole("alert")).toContainText(
    "The provider rejected the request",
  );
  await expect(page.locator("body")).not.toContainText("sk-live-123");
});

test("without the flag only chat and compare remain", async ({ page }) => {
  await open(page, { media: false });
  await expect(playgroundEndpoint(page).locator("option")).toHaveText([
    "Chat Completions",
  ]);
  await page.close();
});

test("an endpoint follows its route flag", async ({ page }) => {
  await open(page, { off: ["image_generation", "audio_speech"] });
  await expect(playgroundEndpoint(page).locator("option")).toHaveText([
    "Chat Completions",
    "Embeddings",
    "Transcription",
  ]);
});

test("media form fits a phone screen", async ({ page }) => {
  await open(page, { width: 390 });
  await choosePlaygroundEndpoint(page, "embeddings");
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
});

// Voice discovery (speech_voices): with a typed key the Speech tab
// suggests the alias's own voices, and any provider voice can be typed.
for (const width of [1440, 390])
  test(`the speech tab lists the alias's voices at ${width}px`, async ({
    page,
  }) => {
    const calls = await open(page, { width, on: ["speech_voices"] });
    await usePlaygroundKey(page, fakeKey);
    await choosePlaygroundEndpoint(page, "audio_speech");
    await expect(page.locator("#media-voice-list option")).toHaveCount(2);
    expect(
      await page.locator("#media-voice-list option").first().textContent(),
    ).toBe("Joanna · en-US · female");
    const listing = calls.find((c) => c.path === "/v1/audio/voices");
    expect(listing.auth).toBe(`Bearer ${fakeKey}`);
    await openPlaygroundSettings(page);
    const voice = page.getByLabel("Voice", { exact: true });
    await voice.fill("Camila");
    await closePlaygroundSettings(page);
    await page.getByLabel("Text to speak").fill("Olá");
    await page.getByRole("button", { name: "Run" }).click();
    await expect(page.getByLabel("Generated speech")).toBeVisible();
    expect(calls.find((c) => c.path === "/v1/audio/speech").body.voice).toBe(
      "Camila",
    );
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth <=
          document.documentElement.clientWidth,
      ),
    ).toBe(true);
  });

test("without voice discovery the speech tab keeps its built-in suggestions", async ({
  page,
}) => {
  const calls = await open(page);
  await usePlaygroundKey(page, fakeKey);
  await choosePlaygroundEndpoint(page, "audio_speech");
  await expect(page.locator("#media-voice-list option")).toHaveCount(9);
  expect(calls.some((c) => c.path === "/v1/audio/voices")).toBe(false);
});

test("moderation and rerank use their own text-list payloads and results", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    models: [
      { id: "chat-a", capabilities: ["chat"] },
      { id: "moderate-a", capabilities: ["moderations"] },
      { id: "rank-a", capabilities: ["rerank"] },
    ],
    features: { playground_media: true, moderations: true, rerank: true },
    bearer: ({ path }) =>
      path === "/v1/moderations"
        ? { json: { results: [{ flagged: false }, { flagged: true }] } }
        : { json: { results: [{ index: 1, relevance_score: 0.95 }] } },
  });

  await choosePlaygroundEndpoint(page, "moderations");
  await page
    .getByLabel("Texts to moderate, one per line")
    .fill("first\nsecond");
  await page.getByRole("button", { name: "Run", exact: true }).click();
  const result = page.getByLabel("Playground result", { exact: true });
  await expect(result).toContainText('"flagged": true');
  expect(calls[0]).toMatchObject({
    path: "/v1/moderations",
    body: { model: "moderate-a", input: ["first", "second"] },
  });

  await choosePlaygroundEndpoint(page, "rerank");
  await page.getByLabel("Query", { exact: true }).fill("Find the best match");
  await page.getByLabel("Documents, one per line").fill("first\nsecond");
  await page.getByRole("button", { name: "Run", exact: true }).click();
  await expect(result).toContainText('"relevance_score": 0.95');
  expect(calls[1]).toMatchObject({
    path: "/v1/rerank",
    body: {
      model: "rank-a",
      query: "Find the best match",
      documents: ["first", "second"],
    },
  });
});
