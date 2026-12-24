import { test, expect } from "./audited.mjs";
import {
  requestDetails,
  openRequestCode,
  chatAnswer,
  fakeKey,
  noHorizontalScroll,
  openPlayground,
} from "./playground-helpers.mjs";

// Guardrail, tag and vector-store selection per request.
const options = {
  guardrails: [
    {
      id: "pii-mask",
      name: "PII mask",
      mode: "mask",
      stages: ["input"],
      models: [],
    },
    {
      id: "only-b",
      name: "Only for chat-b",
      mode: "block",
      stages: ["input", "output"],
      models: ["chat-b"],
    },
  ],
  tags: { environment: ["prod", "staging"], project: ["alpha"] },
};
const features = {
  playground_request_options: true,
  guardrails: true,
  request_guardrails: true,
  usage_tags: true,
  vector_stores: true,
};

for (const width of [1440, 390])
  test(`chosen guardrails, tags and vector-store passages go out with the request at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await openPlayground(page, {
      width,
      features,
      configPatch: { playground_request_options: options },
      bearer: ({ path }) => {
        if (path === "/v1/vector_stores")
          return {
            json: { object: "list", data: [{ id: "vs_docs", name: "Docs" }] },
          };
        if (path === "/v1/vector_stores/vs_docs/search")
          return {
            json: {
              object: "vector_store.search_results.page",
              data: [
                {
                  file_id: "f1",
                  filename: "limits.md",
                  score: 0.91,
                  content: [
                    { type: "text", text: "The limit is 20 messages." },
                  ],
                },
              ],
            },
          };
        if (path === "/v1/chat/completions") return chatAnswer("Twenty.");
      },
    });
    await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
    // A guardrail scoped to another alias is not offered for chat-a.
    await expect(page.getByLabel(/Only for chat-b/)).toHaveCount(0);
    await page.getByLabel(/PII mask/).check();
    await page.getByLabel("Tag environment").selectOption("staging");
    await page.getByRole("button", { name: "Load vector stores" }).click();
    await page
      .getByLabel("Vector store", { exact: true })
      .selectOption("vs_docs");
    await page.getByLabel("Passages").fill("2");
    await page.getByLabel("System prompt").fill("Answer briefly.");
    await page
      .getByLabel("Message", { exact: true })
      .fill("What is the limit?");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(
      page.getByRole("log", { name: "Playground conversation" }),
    ).toContainText("Twenty.");
    const search = calls.find(
      (c) => c.path === "/v1/vector_stores/vs_docs/search",
    );
    expect(search.body).toEqual({
      query: "What is the limit?",
      max_num_results: 2,
    });
    expect(search.headers.authorization).toBe(`Bearer ${fakeKey}`);
    const chat = calls.find((c) => c.path === "/v1/chat/completions");
    expect(chat.headers["x-gateway-add-guardrails"]).toBe("pii-mask");
    expect(JSON.parse(chat.headers["x-gateway-tags"])).toEqual({
      environment: "staging",
    });
    expect(chat.body.messages[0].role).toBe("system");
    expect(chat.body.messages[0].content).toContain("Answer briefly.");
    expect(chat.body.messages[0].content).toContain(
      "[1] limits.md\nThe limit is 20 messages.",
    );
    await expect(requestDetails(page)).toContainText("1 passages from Docs");
    await openRequestCode(page);
    const code = page.getByRole("region", { name: "Request code" });
    await expect(code.locator("pre")).toContainText("/v1/chat/completions");
    await expect(code.locator("pre")).not.toContainText(
      "X-Gateway-Add-Guardrails",
    );
    await expect(code.locator("pre")).not.toContainText(
      "/v1/vector_stores/vs_docs/search",
    );
    await code.getByRole("tab", { name: "Python", exact: true }).click();
    await expect(code.locator("pre")).not.toContainText("default_headers=");
    await noHorizontalScroll(page);
  });

test("a key without vector-store access lists nothing, and a refused guardrail shows the gateway's answer", async ({
  page,
}) => {
  await openPlayground(page, {
    features,
    configPatch: { playground_request_options: options },
    bearer: ({ path }) => {
      if (path === "/v1/vector_stores") return { status: 403, json: {} };
      if (path === "/v1/chat/completions") return { status: 403, json: {} };
    },
  });
  await page.getByRole("button", { name: "Load vector stores" }).click();
  await expect(
    page.getByText("This key may not use vector stores."),
  ).toBeVisible();
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByLabel(/PII mask/).check();
  await page.getByLabel("Message", { exact: true }).fill("Hi");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(page.getByRole("alert")).toContainText("does not allow");
});

test("a session whose teams may not add any guardrail is offered none", async ({
  page,
}) => {
  await openPlayground(page, {
    features: { ...features, vector_stores: false, usage_tags: false },
    configPatch: { playground_request_options: { guardrails: [], tags: {} } },
  });
  await expect(
    page.getByRole("group", { name: "Request options" }),
  ).toContainText(
    "No guardrail, tag or vector store is available to this session.",
  );
});

test("without the flag no request options are offered or sent", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    features: { ...features, playground_request_options: false },
    configPatch: { playground_request_options: options },
    bearer: ({ path }) =>
      path === "/v1/chat/completions" ? chatAnswer("plain") : undefined,
  });
  await expect(
    page.getByRole("group", { name: "Request options" }),
  ).toHaveCount(0);
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByLabel("Message", { exact: true }).fill("Hi");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(
    page.getByRole("log", { name: "Playground conversation" }),
  ).toContainText("plain");
  expect(calls[0].headers["x-gateway-add-guardrails"]).toBeUndefined();
  expect(calls[0].headers["x-gateway-tags"]).toBeUndefined();
});
