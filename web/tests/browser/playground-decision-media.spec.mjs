import { test, expect } from "./audited.mjs";
import { noHorizontalScroll, openPlayground } from "./playground-helpers.mjs";

// The Decisions tab accepts what the decision routes accept.
const png = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
  "base64",
);
const models = [
  { id: "jev", capabilities: ["systemone"], targets: [] },
  { id: "decide", capabilities: ["gemini_decisions"], targets: [] },
  { id: "luna", capabilities: ["decisions"], targets: [] },
];
const configPatch = {
  inference_capability_flags: {
    chat: "chat_completions",
    systemone: "systemone_decisions",
    gemini_decisions: "gemini_decisions",
    decisions: "openai_decisions",
  },
};
const features = {
  playground_decisions: true,
  playground_decision_media: true,
  systemone_decisions: true,
  gemini_decisions: true,
  openai_decisions: true,
};
function bearer({ path }) {
  if (path === "/v1/decisions")
    return {
      json: {
        answers: [
          { name: "q1", type: "predicate", probability: 0.8, confidence: 0.8 },
        ],
        usage: { input_tokens: 40, output_tokens: 0 },
      },
      headers: { "X-Request-Id": "req-openai" },
    };
  if (path === "/v1beta/decisions")
    return {
      json: {
        answers: { q1: { type: "noul", noul: 0.2, confidence: 0.9 } },
        usage: { total_input_tokens: 50, total_output_tokens: 0 },
      },
    };
  if (path === "/v1/systemone")
    return {
      json: {
        answers: {
          where: {
            type: "box",
            box: { top: 0.1, bottom: 0.6, left: 0.2, right: 0.9 },
            confidence: 0.7,
          },
        },
        usage: { input_tokens: 12, output_tokens: 0 },
      },
    };
}

async function open(page, width = 1440, more = {}) {
  const r = await openPlayground(page, {
    width,
    models,
    configPatch,
    features: { ...features, ...more },
    bearer,
  });
  await page.getByRole("tab", { name: "Decisions", exact: true }).click();
  return r;
}

for (const width of [1440, 390])
  test(`openai decisions send several images as input_image parts at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await open(page, width);
    await page
      .getByLabel("Decision alias", { exact: true })
      .selectOption("luna");
    await page
      .getByLabel("Shared input", { exact: true })
      .fill("Is this damaged?");
    await page.getByLabel("Question 1 instructions").fill("Damaged?");
    await page.getByLabel(/Attach files/).setInputFiles([
      { name: "a.png", mimeType: "image/png", buffer: png },
      { name: "b.png", mimeType: "image/png", buffer: png },
    ]);
    await expect(page.getByRole("img", { name: "Attachment 2" })).toBeVisible();
    await page.getByRole("button", { name: "Decide", exact: true }).click();
    await expect(
      page.getByRole("listitem", { name: "Answer q1" }),
    ).toContainText("yes");
    const sent = calls.find((c) => c.path === "/v1/decisions").body;
    expect(sent.input).toHaveLength(1);
    expect(sent.input[0].role).toBe("user");
    expect(sent.input[0].content.map((p) => p.type)).toEqual([
      "input_text",
      "input_image",
      "input_image",
    ]);
    expect(sent.input[0].content[1].image_url).toMatch(
      /^data:image\/png;base64,/,
    );
    await page.getByRole("button", { name: "Get code", exact: true }).click();
    await expect(
      page.getByRole("region", { name: "Request code" }),
    ).toContainText("data:image/png;base64,<base64 file>");
    await noHorizontalScroll(page);
  });

test("gemini decisions send audio and PDF blocks", async ({ page }) => {
  const { calls } = await open(page);
  await page
    .getByLabel("Decision alias", { exact: true })
    .selectOption("decide");
  await page
    .getByLabel("Shared input", { exact: true })
    .fill("Call and contract");
  await page.getByLabel("Question 1 instructions").fill("Does it match?");
  await page.getByLabel(/Attach files/).setInputFiles([
    {
      name: "call.wav",
      mimeType: "audio/wav",
      buffer: Buffer.from("RIFF0000WAVE"),
    },
    {
      name: "contract.pdf",
      mimeType: "application/pdf",
      buffer: Buffer.from("%PDF-1.4"),
    },
  ]);
  await expect(page.getByText("contract.pdf (application/pdf")).toBeVisible();
  await page.getByRole("button", { name: "Decide", exact: true }).click();
  await expect(page.getByRole("listitem", { name: "Answer q1" })).toContainText(
    "no",
  );
  const sent = calls.find((c) => c.path === "/v1beta/decisions").body;
  expect(sent.input.map((b) => [b.type, b.mime_type])).toEqual([
    ["text", undefined],
    ["audio", "audio/wav"],
    ["document", "application/pdf"],
  ]);
});

for (const width of [1440, 390])
  test(`a System One box question shows the returned box on the image at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await open(page, width);
    await page
      .getByLabel("Shared input", { exact: true })
      .fill("Find the crack");
    await page.getByLabel("Question 1 name").fill("where");
    await page.getByLabel("Question 1 type").selectOption("box");
    await expect(page.getByLabel("Question 1 options")).toHaveCount(0);
    await page.getByLabel("Question 1 instructions").fill("Locate the crack");
    await page
      .getByLabel(/Attach files/)
      .setInputFiles([{ name: "mug.png", mimeType: "image/png", buffer: png }]);
    await page.getByRole("button", { name: "Decide", exact: true }).click();
    const answer = page.getByRole("listitem", { name: "Answer where" });
    await expect(answer).toContainText(
      "top 0.10 · bottom 0.60 · left 0.20 · right 0.90",
    );
    await expect(
      answer.getByLabel("Box of where on attachment 1"),
    ).toBeVisible();
    const sent = calls.find((c) => c.path === "/v1/systemone");
    expect(sent.headers["typesafe-danger-zone-images"]).toBe("true");
    expect(sent.body.questions.where).toEqual({
      type: "box",
      instructions: "Locate the crack",
    });
    expect(Object.keys(sent.body.assets)).toEqual(["{img1}"]);
    await noHorizontalScroll(page);
  });

test("without the flag: one image, no box, and OpenAI Decisions text only", async ({
  page,
}) => {
  await open(page, 1440, { playground_decision_media: false });
  const type = page.getByLabel("Question 1 type");
  await expect(type.locator("option")).toHaveText([
    "Yes / no",
    "Choice",
    "Score",
  ]);
  await expect(page.getByLabel(/Attach image/)).toBeVisible();
  await expect(page.getByLabel(/Attach files/)).toHaveCount(0);
  await page.getByLabel("Decision alias", { exact: true }).selectOption("luna");
  await expect(page.getByLabel(/Attach/)).toHaveCount(0);
});
