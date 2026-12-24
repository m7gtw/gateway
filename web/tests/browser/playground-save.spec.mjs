import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  noHorizontalScroll,
  openPlayground,
} from "./playground-helpers.mjs";

// Save a session as a prompt revision or an eval item.
const features = {
  playground_save_session: true,
  prompt_registry: true,
  prompt_management: true,
  evals: true,
};
const admin = ({ path, req }) => {
  if (path === "/prompts" && req.method() === "GET")
    return {
      json: {
        items: [
          { id: "greet", name: "Greeting", actions: { write: true } },
          { id: "ro", name: "Read only", actions: { write: false } },
        ],
      },
    };
  if (path === "/prompts/greet" && req.method() === "GET")
    return {
      json: {
        entry: { id: "greet", version: 4, base_fingerprint: "fp1" },
        prompt: {
          id: "greet",
          team: "team-a",
          name: "Greeting",
          schema_profile: "flat_strings_v1",
          messages: [{ role: "user", content: "old" }],
          variables: {},
        },
      },
    };
  if (req.method() === "PUT" && path.startsWith("/prompts/"))
    return { json: { version: 5, current_revision: 7 } };
  if (path === "/evals/datasets")
    return { json: { data: [{ id: "ds1", name: "Support" }] } };
  if (req.method() === "PUT" && path.startsWith("/evals/datasets/"))
    return { json: { id: "x" } };
};

async function converse(page) {
  await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
  await page.getByLabel("System prompt").fill("Be kind.");
  await page.getByLabel("Message", { exact: true }).fill("Hello");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(
    page.getByRole("log", { name: "Playground conversation" }),
  ).toContainText("Hi there");
}

for (const width of [1440, 390])
  test(`a session saves as a new draft revision of a writable prompt at ${width}px`, async ({
    page,
  }) => {
    const { adminCalls } = await openPlayground(page, {
      width,
      features,
      admin,
      permissions: ["prompts:manage", "evals:manage"],
      configPatch: { admin_role: "admin" },
      bearer: ({ path }) =>
        path === "/v1/chat/completions" ? chatAnswer("Hi there") : undefined,
    });
    await converse(page);
    await page.getByText("Save session").click();
    await page.getByRole("button", { name: "Load prompts" }).click();
    await expect(
      page.getByLabel("Prompt", { exact: true }).locator("option"),
    ).toHaveText(["Greeting (greet)", "Read only (ro)"]);
    // A global administrator may write every prompt; the first is chosen.
    await page.getByRole("button", { name: "Save", exact: true }).click();
    await expect(
      page.getByText("Saved as draft revision 7 of greet"),
    ).toBeVisible();
    const put = adminCalls.find((c) => c.method === "PUT");
    expect(put.path).toBe("/prompts/greet");
    expect(put.headers["x-csrf-token"]).toBe("synthetic-csrf");
    expect(put.body).toEqual({
      version: 4,
      expected_base_fingerprint: "fp1",
      prompt: {
        id: "greet",
        team: "team-a",
        name: "Greeting",
        schema_profile: "flat_strings_v1",
        variables: {},
        messages: [
          { role: "system", content: "Be kind." },
          { role: "user", content: "Hello" },
          { role: "assistant", content: "Hi there" },
        ],
      },
    });
    await noHorizontalScroll(page);
  });

test("a session saves as an eval item with the last answer as expected output", async ({
  page,
}) => {
  const { adminCalls } = await openPlayground(page, {
    features,
    admin,
    permissions: ["evals:manage"],
    removePermissions: ["prompts:manage"],
    configPatch: { admin_role: "team_admin" },
    bearer: ({ path }) =>
      path === "/v1/chat/completions" ? chatAnswer("Hi there") : undefined,
  });
  await converse(page);
  await page.getByText("Save session").click();
  // Without prompt rights only the eval target is offered.
  await expect(
    page.getByLabel("Save as", { exact: true }).locator("option"),
  ).toHaveText(["Eval dataset item"]);
  await page.getByRole("button", { name: "Load datasets" }).click();
  await page.getByLabel("Item ID").fill("case-1");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Saved as item case-1 of ds1.")).toBeVisible();
  const put = adminCalls.find((c) => c.method === "PUT");
  expect(put.path).toBe("/evals/datasets/ds1/items/case-1");
  expect(put.body).toEqual({
    input: {
      messages: [
        { role: "system", content: "Be kind." },
        { role: "user", content: "Hello" },
      ],
    },
    expected_output: { content: "Hi there" },
    metadata: { source: "playground", model: "chat-a" },
  });
});

test("a refused save says so and a role without rights sees no save", async ({
  page,
}) => {
  await openPlayground(page, {
    features,
    admin: (ctx) =>
      ctx.req.method() === "PUT" ? { status: 403, json: {} } : admin(ctx),
    permissions: ["evals:manage"],
    bearer: ({ path }) =>
      path === "/v1/chat/completions" ? chatAnswer("Hi there") : undefined,
  });
  await converse(page);
  await page.getByText("Save session").click();
  await page.getByLabel("Save as", { exact: true }).selectOption("eval");
  await page.getByRole("button", { name: "Load datasets" }).click();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText(
    "Your console role may not write there.",
  );
  await page.goto("about:blank");
  await openPlayground(page, {
    features,
    admin,
    removePermissions: ["evals:manage", "prompts:manage"],
    bearer: ({ path }) =>
      path === "/v1/chat/completions" ? chatAnswer("Hi there") : undefined,
  });
  await converse(page);
  await expect(page.getByText("Save session")).toHaveCount(0);
});
