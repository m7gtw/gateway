import { test, expect } from "./audited.mjs";
import {
  openRequestCode,
  chatAnswer,
  fakeKey,
  noHorizontalScroll,
  openPlayground,
  choosePlaygroundWorkspace,
  openPlaygroundSettings,
} from "./playground-helpers.mjs";

// Prompt registry revisions and variables in the Playground.
const features = {
  playground_prompts: true,
  prompt_registry: true,
  prompt_api_render: true,
  prompt_scoped_read: true,
};
const admin = ({ path }) => {
  if (path === "/prompts")
    return {
      json: {
        items: [
          {
            id: "greet",
            name: "Greeting",
            team: "team-a",
            current_revision: 3,
            published_revision: 2,
          },
          { id: "gone", name: "Gone", deleted: true },
        ],
        has_more: false,
      },
    };
  if (path === "/prompts/greet/versions")
    return {
      json: {
        items: [{ revision: 1 }, { revision: 2 }, { revision: 3 }],
      },
    };
  const m = /^\/prompts\/greet\/versions\/(\d)$/.exec(path);
  if (m)
    return {
      json: {
        revision: Number(m[1]),
        prompt: {
          id: "greet",
          messages: [
            { role: "system", content: "You greet people." },
            { role: "user", content: "Say hi to {{name}} in {{tone}}" },
          ],
          variables: {
            name: { required: true, max_length: 40 },
            tone: { required: false, enum: ["formal", "casual"] },
          },
        },
      },
    };
};

for (const width of [1440, 390])
  test(`a published revision renders with the key, loads into Chat and shows the basic call at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await openPlayground(page, {
      width,
      features,
      admin,
      permissions: ["prompts:read"],
      bearer: ({ path, body }) => {
        if (path === "/v1/prompts/greet/render")
          return {
            json: {
              id: "greet",
              revision: 2,
              content_hash: "abc",
              messages: [
                { role: "system", content: "You greet people." },
                { role: "user", content: `Say hi to ${body.variables.name}` },
              ],
            },
          };
        if (path === "/v1/chat/completions") return chatAnswer("Hi Ana!");
      },
    });
    await choosePlaygroundWorkspace(page, "Prompts");
    await page.getByRole("button", { name: "Load prompts" }).click();
    await expect(
      page.getByLabel("Prompt", { exact: true }).locator("option"),
    ).toHaveText(["Greeting (greet)"]);
    const revision = page.getByLabel("Revision", { exact: true });
    await expect(revision).toHaveValue("2");
    await expect(revision.locator("option")).toHaveText([
      "Revision 3",
      "Revision 2 (published)",
      "Revision 1",
    ]);
    await page.getByLabel("name (required)").fill("Ana");
    await page.getByLabel("tone").selectOption("casual");
    await page.getByRole("button", { name: "Render and load" }).click();
    await expect(page.getByText("Loaded greet revision 2.")).toBeVisible();
    await openPlaygroundSettings(page);
    await expect(page.getByLabel("System prompt")).toHaveValue(
      "You greet people.",
    );
    await expect(page.getByLabel("Message", { exact: true })).toHaveValue(
      "Say hi to Ana",
    );
    const render = calls.find((c) => c.path === "/v1/prompts/greet/render");
    expect(render.body).toEqual({
      revision: 2,
      variables: { name: "Ana", tone: "casual" },
    });
    expect(render.headers.authorization).toBe(`Bearer ${fakeKey}`);
    await page.getByLabel("Model", { exact: true }).selectOption("chat-a");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(
      page.getByRole("log", { name: "Playground conversation" }),
    ).toContainText("Hi Ana!");
    const chat = calls.find((c) => c.path === "/v1/chat/completions");
    expect(chat.body.messages).toEqual([
      { role: "system", content: "You greet people." },
      { role: "user", content: "Say hi to Ana" },
    ]);
    await openRequestCode(page);
    const code = page.getByRole("region", { name: "Request code" });
    await expect(code.locator("pre")).toContainText("/v1/chat/completions");
    await expect(code.locator("pre")).toContainText("Say hi to Ana");
    await expect(code.locator("pre")).not.toContainText(
      "/v1/prompts/greet/render",
    );
    await code.getByRole("tab", { name: "Python", exact: true }).click();
    await expect(code.locator("pre")).toContainText(
      "client.chat.completions.create(",
    );
    await expect(code).not.toContainText(fakeKey);
    await noHorizontalScroll(page);
  });

test("an unpublished revision is read-only and a key without render scope is refused", async ({
  page,
}) => {
  await openPlayground(page, {
    features,
    admin,
    permissions: ["prompts:read"],
    bearer: ({ path }) =>
      path === "/v1/prompts/greet/render"
        ? { status: 403, json: {} }
        : undefined,
  });
  await choosePlaygroundWorkspace(page, "Prompts");
  await page.getByRole("button", { name: "Load prompts" }).click();
  await page.getByLabel("Revision", { exact: true }).selectOption("3");
  await expect(
    page.getByText("Only the published revision (2) renders through the API."),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Render and load" }),
  ).toHaveCount(0);
  await page.getByLabel("Revision", { exact: true }).selectOption("2");
  await page.getByLabel("name (required)").fill("Ana");
  await page.getByRole("button", { name: "Render and load" }).click();
  await expect(
    page.getByText("This key may not use prompt rendering."),
  ).toBeVisible();
  await openPlaygroundSettings(page);
  await expect(page.getByLabel("System prompt")).toHaveValue("");
});

test("a required variable blocks the render", async ({ page }) => {
  const { calls } = await openPlayground(page, {
    features,
    admin,
    permissions: ["prompts:read"],
  });
  await choosePlaygroundWorkspace(page, "Prompts");
  await page.getByRole("button", { name: "Load prompts" }).click();
  await page.getByRole("button", { name: "Render and load" }).click();
  await expect(page.getByText("Fill the variable name.")).toBeVisible();
  expect(calls).toHaveLength(0);
});

test("a role without prompts:read or the flag off sees no prompt picker", async ({
  page,
}) => {
  await openPlayground(page, {
    features,
    admin,
    removePermissions: ["prompts:read"],
  });
  await expect(page.getByRole("group", { name: "Prompt" })).toHaveCount(0);
  await page.goto("about:blank");
  await openPlayground(page, {
    features: { ...features, playground_prompts: false },
    admin,
    permissions: ["prompts:read"],
  });
  await expect(page.getByRole("group", { name: "Prompt" })).toHaveCount(0);
});
