import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  choosePlaygroundEndpoint,
  choosePlaygroundWorkspace,
  openPlayground,
  openRequestCode,
} from "./playground-helpers.mjs";

const png =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";
const catalogTeam = {
  team: "team-a",
  teams: [{ id: "team-a", name: "Team A" }],
};

function correlated(call) {
  expect(call.headers["x-gateway-playground-team"]).toBe("team-a");
  expect(call.headers["x-csrf-token"]).toBe("synthetic-csrf");
  expect(call.headers.authorization).toBeUndefined();
  expect(call.headers["x-request-id"]).toMatch(/^playground-/);
  expect(call.headers.traceparent).toMatch(/^00-[0-9a-f]{32}-[0-9a-f]{16}-01$/);
}

test("Image edits sends repeated files and a mask with the session and offers a download", async ({
  page,
}) => {
  const path = "/playground/v1/images/edits";
  const { adminCalls } = await openPlayground(page, {
    key: "",
    features: { playground_media: true, image_generation: true },
    configPatch: {
      inference_capability_flags: { image_edits: "image_generation" },
    },
    admin: ({ path: request }) => {
      if (request === "/playground/catalog")
        return {
          json: {
            ...catalogTeam,
            models: [
              {
                alias: "edit",
                provider: "frames",
                model: "upstream",
                protocol: "openai",
                capabilities: ["image_edits"],
                image_edit_bytes: 1 << 20,
                image_edit_mask: true,
              },
            ],
          },
        };
      if (request === path) return { json: { data: [{ b64_json: png }] } };
    },
  });
  await choosePlaygroundEndpoint(page, "image_edits");
  await page.getByLabel("Describe the edit").fill("Add a red kite");
  await page.getByLabel("Images", { exact: true }).setInputFiles([
    {
      name: "large.png",
      mimeType: "image/png",
      buffer: Buffer.alloc(1 << 20),
    },
  ]);
  const edit = page.getByRole("button", { name: "Edit images" });
  await expect(edit).toBeDisabled();
  const upload = {
    name: "square.png",
    mimeType: "image/png",
    buffer: Buffer.from(png, "base64"),
  };
  await page
    .getByLabel("Images", { exact: true })
    .setInputFiles([upload, { ...upload, name: "other.png" }]);
  await page.getByLabel("Mask (optional PNG)").setInputFiles(upload);
  await edit.click();
  await expect(
    page.getByRole("link", { name: "Download image" }),
  ).toHaveAttribute("download", "edited-image-1.png");
  const sent = adminCalls.find((call) => call.path === path);
  correlated(sent);
  expect(sent.body.match(/name="image\[\]"/g)).toHaveLength(2);
  expect(sent.body).toContain('name="mask"; filename="3.png"');
  expect(sent.body).toContain('name="model"\r\n\r\nedit');
  expect(sent.body).toContain('name="prompt"\r\n\r\nAdd a red kite');
  await expect(await openRequestCode(page)).toContainText(
    "image[]=@image-2.png",
  );
});

for (const streaming of [false, true]) {
  test(`A2A uses the card to select ${streaming ? "message/stream" : "message/send"}`, async ({
    page,
  }) => {
    const path = "/playground/a2a/reviewer";
    const card = path + "/.well-known/agent-card.json";
    const { adminCalls } = await openPlayground(page, {
      key: "",
      features: { a2a_agents: true },
      admin: ({ path: request, req }) => {
        if (request === "/playground/catalog")
          return {
            json: {
              ...catalogTeam,
              models: [],
              agents: [{ id: "reviewer", name: "Reviewer" }],
            },
          };
        if (request === card)
          return {
            json: {
              name: "Reviewer",
              description: "Reviews text",
              protocolVersion: "0.3.0",
              capabilities: { streaming },
            },
          };
        if (request === path) {
          const rpc = {
            jsonrpc: "2.0",
            id: req.postDataJSON().id,
            result: {
              kind: "task",
              id: "task-1",
              status: { state: "completed" },
              artifacts: [
                { parts: [{ kind: "text", text: "Review accepted" }] },
              ],
            },
          };
          return streaming
            ? {
                contentType: "text/event-stream",
                body: `data: ${JSON.stringify(rpc)}\n\n`,
              }
            : { json: rpc };
        }
      },
    });
    await choosePlaygroundEndpoint(page, "a2a");
    await expect(page.getByLabel("Agent", { exact: true })).toContainText(
      "Reviewer",
    );
    await expect(page.getByLabel("Provider", { exact: true })).toHaveCount(0);
    await page.getByRole("button", { name: "Load agent card" }).click();
    await expect(
      page.getByText("Reviews text", { exact: false }),
    ).toBeVisible();
    await page.getByLabel("Agent message").fill("Review this text");
    await page.getByRole("button", { name: "Send message" }).click();
    await expect(
      page.getByRole("region", { name: "Agent task, messages and artifacts" }),
    ).toContainText("Review accepted");
    const listed = adminCalls.find((call) => call.path === card);
    const sent = adminCalls.find((call) => call.path === path);
    correlated(listed);
    correlated(sent);
    expect(listed.method).toBe("GET");
    expect(sent.body).toMatchObject({
      jsonrpc: "2.0",
      method: streaming ? "message/stream" : "message/send",
      params: {
        message: {
          role: "user",
          parts: [{ kind: "text", text: "Review this text" }],
        },
      },
    });
    expect(sent.headers["a2a-version"]).toBe("0.3.0");
    await expect(await openRequestCode(page)).toContainText("/a2a/reviewer");
  });
}

test("MCP lists an authorized server, sends schema-typed arguments and handles BYO credentials", async ({
  page,
}) => {
  const list = "/playground/v1/mcp/servers/library/tools";
  const call = list + "/call";
  const { adminCalls } = await openPlayground(page, {
    key: "",
    features: {
      playground_tools: true,
      mcp_registry: true,
      mcp_execution: true,
    },
    admin: ({ path, req }) => {
      if (path === "/playground/catalog")
        return {
          json: {
            ...catalogTeam,
            models: [],
            mcp_servers: [{ id: "library", name: "Library" }],
          },
        };
      if (path === list)
        return {
          json: {
            protocol_version: "2025-11-25",
            data: [
              {
                name: "search",
                inputSchema: {
                  type: "object",
                  required: ["query", "filters"],
                  properties: {
                    query: { type: "string" },
                    filters: { type: "object" },
                    count: { enum: [1, 2] },
                    active: { type: "boolean" },
                  },
                },
              },
            ],
          },
        };
      if (path === call && req.postDataJSON().arguments.query === "connect")
        return {
          status: 401,
          json: {
            error: {
              code: "mcp_auth_required",
              connect_url: "https://unsafe.invalid/",
            },
          },
        };
      if (path === call)
        return {
          json: {
            protocol_version: "2025-11-25",
            result: {
              content: [
                { type: "text", text: "Search completed" },
                { type: "image", mimeType: "image/png", data: png },
              ],
              structuredContent: { matched: 2 },
            },
          },
        };
    },
  });
  await choosePlaygroundEndpoint(page, "mcp_call");
  await expect(page.getByLabel("MCP server", { exact: true })).toContainText(
    "Library",
  );
  await page.getByRole("button", { name: "List tools" }).click();
  await page.getByLabel("query (required)", { exact: true }).fill("gateway");
  await page
    .getByLabel("filters (required)", { exact: true })
    .fill('{"tag":["docs"]}');
  await page.getByLabel("count", { exact: true }).selectOption({ label: "2" });
  const active = page.getByRole("combobox", { name: "active", exact: true });
  await expect(active.getByRole("option")).toHaveText([
    "Unset",
    "True",
    "False",
  ]);
  await expect(active).toHaveValue("");
  await active.selectOption("false");
  await page.getByRole("button", { name: "Call tool" }).click();
  await expect(
    page.getByRole("region", { name: "Tool result", exact: true }),
  ).toContainText("Search completed");
  await expect(page.getByRole("img", { name: "Tool image 2" })).toBeVisible();
  const sent = adminCalls.find((entry) => entry.path === call);
  expect(sent.body).toEqual({
    name: "search",
    arguments: {
      query: "gateway",
      filters: { tag: ["docs"] },
      count: 2,
      active: false,
    },
  });
  correlated(adminCalls.find((entry) => entry.path === list));
  correlated(sent);
  await expect(await openRequestCode(page)).toContainText(
    "/v1/mcp/servers/library/tools/call",
  );
  await page.getByLabel("query (required)", { exact: true }).fill("connect");
  await active.selectOption("");
  await page.getByRole("button", { name: "Call tool" }).click();
  await expect(
    page.getByRole("link", { name: "Open MCP connections" }),
  ).toHaveAttribute("href", "#mcp-connect=library");
  const connectRequest = adminCalls
    .filter((entry) => entry.path === call)
    .at(-1);
  expect(connectRequest.body.arguments).not.toHaveProperty("active");
});

test("Gemini Interactions submits, gets, cancels and continues a background interaction", async ({
  page,
}) => {
  const path = "/playground/v1beta/interactions";
  const id = "int_gw1.fixture.signature";
  const { adminCalls } = await openPlayground(page, {
    key: "",
    features: { playground_dialects: true, gemini_interactions: true },
    configPatch: {
      inference_capability_flags: { interactions: "gemini_interactions" },
    },
    admin: ({ path: request, req }) => {
      if (request === "/playground/catalog")
        return {
          json: {
            ...catalogTeam,
            models: [
              {
                alias: "gem",
                provider: "google",
                model: "upstream",
                protocol: "gemini",
                capabilities: ["interactions"],
                interaction_background: true,
              },
            ],
          },
        };
      if (request === path)
        return {
          json: {
            id,
            status: req.postDataJSON().background ? "in_progress" : "completed",
          },
        };
      if (request === `${path}/${id}`)
        return {
          json: {
            id,
            status: "in_progress",
            outputs: [{ type: "text", text: "Working" }],
          },
        };
      if (request === `${path}/${id}/cancel`)
        return { json: { id, status: "cancelled" } };
    },
  });
  await choosePlaygroundEndpoint(page, "interactions");
  await page.getByLabel("Interaction input").fill("First question");
  await page.getByLabel("Run in background").check();
  await page.getByRole("button", { name: "Create interaction" }).click();
  await page.getByRole("button", { name: "Get interaction" }).click();
  await expect(
    page.getByRole("region", { name: "Interaction result" }),
  ).toContainText("Working");
  await page.getByRole("button", { name: "Cancel interaction" }).click();
  await expect(
    page.getByRole("region", { name: "Interaction result" }),
  ).toContainText("cancelled");
  await page.getByRole("button", { name: "Continue this interaction" }).click();
  await page.getByLabel("Run in background").uncheck();
  await page.getByLabel("Interaction input").fill("Follow up");
  await page.getByRole("button", { name: "Create interaction" }).click();
  await expect(
    page.getByRole("region", { name: "Interaction result" }),
  ).toContainText("completed");
  const requests = adminCalls.filter((entry) => entry.path.startsWith(path));
  expect(requests.map(({ method, body }) => [method, body])).toEqual([
    ["POST", { model: "gem", input: "First question", background: true }],
    ["GET", undefined],
    ["POST", undefined],
    ["POST", { model: "gem", input: "Follow up", previous_interaction_id: id }],
  ]);
  for (const request of requests) correlated(request);
  await expect(await openRequestCode(page)).toContainText(
    "previous_interaction_id",
  );
});

test("Agent builder publishes, binds, connects and batch-tests with existing product endpoints", async ({
  page,
}) => {
  const flags = {
    playground_agent_builder: true,
    admin_model_editor: true,
    system_prompt: true,
    prompt_registry: true,
    prompt_management: true,
    identity_management: true,
    guardrails: true,
    guardrail_compliance: true,
    playground_tools: true,
    mcp_registry: true,
    mcp_execution: true,
  };
  let saved;
  const { adminCalls, config } = await openPlayground(page, {
    key: "",
    features: flags,
    configPatch: { admin_role: "admin" },
    permissions: [
      "models:manage",
      "prompts:manage",
      "keys:manage",
      "guardrails:manage",
    ],
    models: [{ id: "chat-base", capabilities: ["chat"] }],
    admin: ({ path, req }) => {
      if (path === "/playground/catalog")
        return {
          json: {
            ...catalogTeam,
            models: ["chat-base", ...(saved ? [saved.id] : [])].map(
              (alias) => ({
                alias,
                provider: "test-provider",
                model: alias,
                protocol: "openai",
                capabilities: ["chat"],
              }),
            ),
            mcp_servers: [{ id: "library", name: "Library" }],
          },
        };
      if (path.endsWith("/publish"))
        return {
          json: { current_revision: 1, published_revision: 1, version: 2 },
        };
      if (path.startsWith("/prompts/"))
        return { json: { current_revision: 1, version: 1 } };
      if (path.startsWith("/models/agent-")) {
        saved = req.postDataJSON().model;
        config.models.push(saved);
        return { json: { version: 2 } };
      }
      if (path === "/keys" && req.method() === "POST")
        return {
          json: {
            key: { id: "agent-key" },
            secret: ["one-time", "agent", "fixture"].join("-"),
          },
        };
      if (path === "/guardrails/datasets")
        return {
          json: {
            data: [
              {
                id: "case",
                framework: "Example",
                category: "Benign",
                prompt: "Hello",
                expected: "pass",
              },
            ],
          },
        };
      if (path === "/playground/v1/mcp/servers/library/tools")
        return {
          json: {
            protocol_version: "2025-11-25",
            data: [{ name: "read", inputSchema: { type: "object" } }],
          },
        };
      if (path === "/playground/v1/chat/completions")
        return chatAnswer("Hello from the agent");
    },
  });
  await choosePlaygroundWorkspace(page, "Agent builder");
  await page.getByLabel("Agent name").fill("Doc reviewer");
  await page
    .getByLabel("System prompt", { exact: true })
    .fill("Review documentation.");
  await page.getByText("MCP tools (optional)", { exact: true }).click();
  await page.getByLabel("Library", { exact: true }).check();
  await page.getByRole("button", { name: "Save agent" }).click();
  await expect(
    page.getByText("is bound to its published prompt.", { exact: false }),
  ).toBeVisible();
  expect(saved.system_prompt).toEqual({
    prompt_id: saved.id,
    owner_team: "team-a",
    revision: 1,
    playground_mcp_servers: ["library"],
  });
  const prompt = adminCalls.find(
    (entry) => entry.path === `/prompts/${saved.id}`,
  );
  expect(prompt.body.prompt.messages).toEqual([
    { role: "system", content: "Review documentation." },
  ]);
  expect(
    adminCalls.find((entry) => entry.path.endsWith("/publish")).body.revision,
  ).toBe(1);
  await page.getByRole("button", { name: "Connect · Create key" }).click();
  await expect(page.getByLabel("New agent inference key")).toBeVisible();
  const key = adminCalls.find(
    (entry) => entry.path === "/keys" && entry.method === "POST",
  );
  expect(key.body).toMatchObject({
    team: "team-a",
    allowed_models: [saved.id],
    scopes: ["route:chat"],
  });
  await page.getByRole("button", { name: "Batch test in Compliance" }).click();
  await page.getByRole("button", { name: "Run tests" }).click();
  await expect(page.getByLabel("Compliance summary")).toContainText("100%");
  const sent = adminCalls.find(
    (entry) => entry.path === "/playground/v1/chat/completions",
  );
  correlated(sent);
  expect(sent.body).toEqual({
    model: saved.id,
    messages: [{ role: "user", content: "Hello" }],
    stream: false,
  });

  await page.goto("/ui/#/playground");
  await page.reload();
  await choosePlaygroundWorkspace(page, "Agent builder");
  await page.getByLabel("Saved agents").selectOption(saved.id);
  await page.getByRole("button", { name: "Test in Chat" }).click();
  await expect(page.getByLabel("Model", { exact: true })).toHaveValue(saved.id);
  await page.getByLabel("Message", { exact: true }).fill("Review this");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(
    page.getByRole("log", { name: "Playground conversation" }),
  ).toContainText("Hello from the agent");
  const sentChat = adminCalls
    .filter((entry) => entry.path === "/playground/v1/chat/completions")
    .at(-1);
  expect(sentChat.body.model).toBe(saved.id);
  expect(sentChat.body.tools[0].function.name).toBe("mcp_library_read");
  expect(sentChat.body.messages).toEqual([
    { role: "user", content: "Review this" },
  ]);
});
