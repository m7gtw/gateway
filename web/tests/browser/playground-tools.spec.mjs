import { test, expect } from "./audited.mjs";
import {
  chatAnswer,
  fakeKey,
  noHorizontalScroll,
  openPlayground,
} from "./playground-helpers.mjs";

// Function tools, MCP tools and code mode in the Playground Chat.
const conversation = (page) =>
  page.getByRole("log", { name: "Playground conversation" });

for (const width of [1440, 390])
  test(`a function tool call is answered by hand and sent back at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await openPlayground(page, {
      width,
      features: { playground_tools: true },
      bearer: ({ path, body }) => {
        if (path !== "/v1/chat/completions") return;
        if (body.messages.some((m) => m.role === "tool"))
          return chatAnswer("It is sunny in Lisbon.");
        return chatAnswer(null, {
          tool_calls: [
            {
              id: "call_1",
              type: "function",
              function: {
                name: "get_weather",
                arguments: '{"city":"Lisbon"}',
              },
            },
          ],
        });
      },
    });
    await page.getByLabel("Model alias", { exact: true }).fill("chat-a");
    await page.getByRole("button", { name: "Add function tool" }).click();
    await page.getByLabel("Tool 1 name").fill("get_weather");
    await page.getByLabel("Tool 1 description").fill("Weather by city");
    await page
      .getByLabel("Tool 1 parameters (JSON schema)")
      .fill(
        '{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}',
      );
    await page
      .getByLabel("Message", { exact: true })
      .fill("Weather in Lisbon?");
    await page.getByRole("button", { name: "Send message" }).click();
    const panel = page.getByRole("region", { name: "Tool calls to answer" });
    await expect(panel).toContainText("get_weather");
    await expect(panel.getByLabel("Arguments of call 1")).toContainText(
      '"city": "Lisbon"',
    );
    // No MCP or code-mode run for a plain function.
    await expect(panel.getByRole("button", { name: /Run call/ })).toHaveCount(
      0,
    );
    await expect(page.getByLabel("Message", { exact: true })).toBeDisabled();
    const first = calls[0].body;
    expect(first.tools).toEqual([
      {
        type: "function",
        function: {
          name: "get_weather",
          description: "Weather by city",
          parameters: {
            type: "object",
            properties: { city: { type: "string" } },
            required: ["city"],
          },
        },
      },
    ]);
    expect(first.tool_choice).toBe("auto");
    await noHorizontalScroll(page);
    await panel.getByLabel("Result of call 1").fill('{"sky":"sunny"}');
    await page.getByRole("button", { name: "Send tool results" }).click();
    await expect(conversation(page)).toContainText("It is sunny in Lisbon.");
    await expect(conversation(page)).toContainText("Tool result · get_weather");
    const second = calls[1].body;
    expect(second.messages.slice(-2)).toEqual([
      {
        role: "assistant",
        content: null,
        tool_calls: [
          {
            id: "call_1",
            type: "function",
            function: { name: "get_weather", arguments: '{"city":"Lisbon"}' },
          },
        ],
      },
      { role: "tool", tool_call_id: "call_1", content: '{"sky":"sunny"}' },
    ]);
    await page.getByRole("button", { name: "Get code", exact: true }).click();
    const code = page.getByRole("region", { name: "Request code" });
    await expect(code.locator("pre")).toContainText('"tool_choice": "auto"');
    await expect(code.locator("pre")).toContainText('"get_weather"');
    await expect(code).not.toContainText(fakeKey);
    await noHorizontalScroll(page);
  });

test("MCP tools come only from the servers the key may use and run on click", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    features: {
      playground_tools: true,
      mcp_registry: true,
      mcp_execution: true,
    },
    bearer: ({ path, body }) => {
      if (path === "/v1/mcp/servers")
        return { json: { data: [{ id: "docs", name: "Docs" }] } };
      if (path === "/v1/mcp/servers/docs/tools")
        return {
          json: {
            protocol_version: "2025-11-25",
            data: [
              {
                name: "search",
                description: "Search the docs",
                inputSchema: {
                  type: "object",
                  properties: { q: { type: "string" } },
                },
              },
            ],
          },
        };
      if (path === "/v1/mcp/servers/docs/tools/call")
        return {
          json: {
            protocol_version: "2025-11-25",
            result: { content: [{ type: "text", text: "Found: page 3" }] },
          },
        };
      if (path === "/v1/chat/completions") {
        if (body.messages.some((m) => m.role === "tool"))
          return chatAnswer("Page 3 has it.");
        return chatAnswer(null, {
          tool_calls: [
            {
              id: "call_m",
              type: "function",
              function: {
                name: "mcp_docs_search",
                arguments: '{"q":"limits"}',
              },
            },
          ],
        });
      }
    },
  });
  // Nothing is listed before the explicit click.
  expect(calls).toHaveLength(0);
  await page.getByRole("button", { name: "Load MCP servers" }).click();
  await page.getByRole("button", { name: "Load tools" }).click();
  await page.getByRole("checkbox", { name: "search" }).check();
  await expect(page.getByText("Offered: mcp_docs_search")).toBeVisible();
  await page.getByLabel("Model alias", { exact: true }).fill("chat-a");
  await page.getByLabel("Message", { exact: true }).fill("Where are limits?");
  await page.getByRole("button", { name: "Send message" }).click();
  const panel = page.getByRole("region", { name: "Tool calls to answer" });
  await panel.getByRole("button", { name: "Run call 1 with MCP" }).click();
  await expect(panel.getByLabel("Result of call 1")).toHaveValue(
    /Found: page 3/,
  );
  const run = calls.find((c) => c.path === "/v1/mcp/servers/docs/tools/call");
  expect(run.body).toEqual({ name: "search", arguments: { q: "limits" } });
  expect(run.headers.authorization).toBe(`Bearer ${fakeKey}`);
  await page.getByRole("button", { name: "Send tool results" }).click();
  await expect(conversation(page)).toContainText("Page 3 has it.");
  const chat = calls.filter((c) => c.path === "/v1/chat/completions");
  expect(chat[0].body.tools[0].function.name).toBe("mcp_docs_search");
  expect(chat[0].body.tools[0].function.parameters).toEqual({
    type: "object",
    properties: { q: { type: "string" } },
  });
});

test("code mode sends the model's program to the gateway sandbox on click", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    width: 390,
    features: {
      playground_tools: true,
      mcp_registry: true,
      mcp_execution: true,
      mcp_code_mode: true,
      extensions: true,
      extension_javascript: true,
    },
    bearer: ({ path, body }) => {
      if (path === "/v1/mcp/code/execute")
        return {
          json: {
            run_id: "run-1",
            status: "ok",
            result: { total: 3 },
            steps: [],
          },
        };
      if (path === "/v1/chat/completions") {
        if (body.messages.some((m) => m.role === "tool"))
          return chatAnswer("There are 3.");
        return chatAnswer(null, {
          tool_calls: [
            {
              id: "call_c",
              type: "function",
              function: {
                name: "code_mode",
                arguments: JSON.stringify({ program: "return {total: 3};" }),
              },
            },
          ],
        });
      }
    },
  });
  await page.getByLabel(/Code mode/).check();
  await page.getByLabel("Model alias", { exact: true }).fill("chat-a");
  await page.getByLabel("Message", { exact: true }).fill("Count them");
  await page.getByRole("button", { name: "Send message" }).click();
  const panel = page.getByRole("region", { name: "Tool calls to answer" });
  await panel.getByRole("button", { name: "Run call 1 in code mode" }).click();
  await expect(panel.getByLabel("Result of call 1")).toHaveValue(
    '{"status":"ok","result":{"total":3}}',
  );
  expect(calls.find((c) => c.path === "/v1/mcp/code/execute").body).toEqual({
    program: "return {total: 3};",
  });
  await page.getByRole("button", { name: "Send tool results" }).click();
  await expect(conversation(page)).toContainText("There are 3.");
  await noHorizontalScroll(page);
});

test("a key without MCP access lists nothing, and the flag off hides tools", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    features: {
      playground_tools: true,
      mcp_registry: true,
      mcp_execution: true,
    },
    bearer: ({ path }) =>
      path === "/v1/mcp/servers" ? { status: 403, json: {} } : undefined,
  });
  await page.getByRole("button", { name: "Load MCP servers" }).click();
  await expect(
    page.getByText("This key may not use MCP servers."),
  ).toBeVisible();
  await expect(page.getByLabel("MCP server")).toHaveCount(0);
  await expect(page.getByLabel(/Code mode/)).toHaveCount(0);
  expect(calls.map((c) => c.path)).toEqual(["/v1/mcp/servers"]);
});

test("without playground_tools there is no Tools group and no tools are sent", async ({
  page,
}) => {
  const { calls } = await openPlayground(page, {
    features: {
      playground_tools: false,
      mcp_registry: true,
      mcp_execution: true,
    },
    bearer: ({ path }) =>
      path === "/v1/chat/completions" ? chatAnswer("plain") : undefined,
  });
  await expect(page.getByRole("group", { name: "Tools" })).toHaveCount(0);
  await page.getByLabel("Model alias", { exact: true }).fill("chat-a");
  await page.getByLabel("Message", { exact: true }).fill("Hi");
  await page.getByRole("button", { name: "Send message" }).click();
  await expect(conversation(page)).toContainText("plain");
  expect(calls[0].body).not.toHaveProperty("tools");
});
