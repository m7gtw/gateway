import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  choosePlaygroundEndpoint,
  choosePlaygroundWorkspace,
  noHorizontalScroll,
  openPlayground,
  openRequestCode,
} from "./playground-helpers.mjs";

// Multi-turn Compare.
function bearer({ path, body }) {
  if (path !== "/v1/chat/completions") return;
  const turn = body.messages.filter((m) => m.role === "user").length;
  if (body.model === "chat-b" && turn === 2) return { status: 429, json: {} };
  return chatAnswer(
    `${body.model} answer ${turn}`,
    {},
    {
      "X-Request-Id": `req-${body.model}-${turn}`,
      "X-Gateway-Cost-USD": "0.0001",
    },
  );
}

for (const width of [1440, 390])
  test(`each column keeps its own conversation for the follow-up at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await openPlayground(page, {
      width,
      features: {
        playground_compare_turns: true,
        playground_message_cost: true,
      },
      bearer,
    });
    await choosePlaygroundWorkspace(page, "Compare");
    await page.getByLabel("Model alias 1", { exact: true }).fill("chat-a");
    await page.getByLabel("Model alias 2", { exact: true }).fill("chat-b");
    const message = page.getByLabel("Message for every model", { exact: true });
    await message.fill("First question");
    await page.getByRole("button", { name: "Compare", exact: true }).click();
    const one = page.getByRole("region", { name: "Comparison 1" });
    const two = page.getByRole("region", { name: "Comparison 2" });
    await expect(one).toContainText("chat-a answer 1");
    await expect(two).toContainText("chat-b answer 1");
    await expect(message).toHaveValue("");
    await expect(page.getByText("1 turn per model")).toBeVisible();
    await expect(await openRequestCode(page)).toContainText("First question");
    await message.fill("Follow-up");
    await page.getByRole("button", { name: "Compare", exact: true }).click();
    await expect(one).toContainText("chat-a answer 2");
    // A failed column keeps its earlier turns and is not given this one.
    await expect(two).toContainText("A request limit was reached");
    await expect(two).toContainText("chat-b answer 1");
    const second = calls.filter((c) => c.body.messages.length > 1);
    const a = second.find((c) => c.body.model === "chat-a");
    expect(a.body.messages).toEqual([
      { role: "user", content: "First question" },
      { role: "assistant", content: "chat-a answer 1" },
      { role: "user", content: "Follow-up" },
    ]);
    const b = second.find((c) => c.body.model === "chat-b");
    expect(b.body.messages[1]).toEqual({
      role: "assistant",
      content: "chat-b answer 1",
    });
    await expect(one).toContainText("US$0.00010");
    await noHorizontalScroll(page);
    // Another model in a column starts its conversation over.
    await page.getByLabel("Model alias 2", { exact: true }).fill("chat-c");
    await expect(two).not.toContainText("chat-b answer 1");
    await page.getByRole("button", { name: "New comparison" }).click();
    await expect(one).not.toContainText("chat-a answer");
  });

test("without the flag Compare stays single-turn", async ({ page }) => {
  const { calls } = await openPlayground(page, {
    bearer,
    features: { playground_media: true, embeddings: true },
    models: [
      { id: "chat-a", capabilities: ["chat"] },
      { id: "embed-a", capabilities: ["embeddings"] },
    ],
  });
  await choosePlaygroundEndpoint(page, "embeddings");
  await choosePlaygroundWorkspace(page, "Compare");
  await expect(
    page.getByRole("tab", { name: "Compare", exact: true }),
  ).toHaveAttribute("aria-selected", "true");
  const model = page.getByLabel("Model alias 1", { exact: true });
  expect(
    await model.evaluate((input) =>
      Array.from(input.list?.options ?? [], (option) => option.value),
    ),
  ).toEqual(["chat-a"]);
  await model.fill("chat-a");
  await page.getByLabel("Model alias 2", { exact: true }).fill("chat-a");
  const message = page.getByLabel("Message for every model", { exact: true });
  await message.fill("One");
  await page.getByRole("button", { name: "Compare", exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Comparison 1" }),
  ).toContainText("chat-a answer 1");
  await expect(message).toHaveValue("One");
  await page.getByRole("button", { name: "Compare", exact: true }).click();
  await expect.poll(() => calls.length).toBe(4);
  for (const c of calls) expect(c.body.messages).toHaveLength(1);
  await expect(
    page.getByRole("button", { name: "New comparison" }),
  ).toHaveCount(0);
});
