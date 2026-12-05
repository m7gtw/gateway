import { test } from "node:test";
import assert from "node:assert/strict";
import {
  chatToolFields,
  functionTool,
  mcpToolName,
  parseToolCalls,
  runCodeMode,
  toolSet,
  codeModeTool,
} from "../src/playgroundToolSpec.ts";
import {
  sendPlaygroundChat,
  validTurns,
  wireMessages,
} from "../src/playgroundClient.ts";

const key = "synthetic-gateway-key-for-unit-test";

test("function tools: names, schema object and bounds", () => {
  assert.equal(
    functionTool({ name: "bad name", description: "", schema: "{}" }).ok,
    false,
  );
  assert.equal(
    functionTool({ name: "a", description: "", schema: "[1]" }).ok,
    false,
  );
  assert.equal(
    functionTool({ name: "a", description: "", schema: "{" }).ok,
    false,
  );
  assert.equal(
    functionTool({
      name: "a",
      description: "",
      schema: JSON.stringify({ x: "y".repeat(17000) }),
    }).ok,
    false,
  );
  const ok = functionTool({
    name: "get_weather",
    description: " Weather ",
    schema: '{"type":"object"}',
  });
  assert.deepEqual(ok, {
    ok: true,
    tool: {
      name: "get_weather",
      description: "Weather",
      parameters: { type: "object" },
      origin: { kind: "function" },
    },
  });
  const dup = toolSet(
    [{ name: "code_mode", description: "", schema: "{}" }],
    [codeModeTool],
  );
  assert.deepEqual(dup, { ok: false, error: "Two tools are named code_mode." });
  assert.equal(
    toolSet(
      Array.from({ length: 9 }, (_, i) => ({
        name: `t${i}`,
        description: "",
        schema: "{}",
      })),
      [],
    ).ok,
    false,
  );
  assert.deepEqual(chatToolFields([], "auto"), {});
});

test("mcp tool names are model-safe and unique", () => {
  const taken = new Set(["mcp_docs_search"]);
  assert.equal(mcpToolName("docs", "search", taken), "mcp_docs_search_2");
  assert.equal(mcpToolName("docs", "a.b", new Set()), "mcp_docs_a_b");
  assert.equal(mcpToolName("d", "x".repeat(100), new Set()).length, 64);
});

test("tool calls parse bounded and refuse malformed calls", () => {
  assert.equal(parseToolCalls(undefined), undefined);
  assert.deepEqual(
    parseToolCalls([
      {
        id: "call_1",
        type: "function",
        function: { name: "f", arguments: "{}" },
      },
    ]),
    [{ id: "call_1", name: "f", arguments: "{}" }],
  );
  assert.throws(() =>
    parseToolCalls([{ id: "x", type: "function", function: { name: "<b>" } }]),
  );
  assert.throws(() =>
    parseToolCalls(
      Array.from({ length: 9 }, (_, i) => ({
        id: `c${i}`,
        type: "function",
        function: { name: "f", arguments: "{}" },
      })),
    ),
  );
});

test("tool turns must answer the calls of the assistant turn before them", () => {
  const assistant = {
    role: "assistant",
    content: "",
    toolCalls: [{ id: "c1", name: "f", arguments: "{}" }],
  };
  assert.equal(
    validTurns([
      { role: "user", content: "hi" },
      assistant,
      { role: "tool", content: "r", toolCallID: "c1" },
    ]),
    true,
  );
  // A call left unanswered cannot be followed by a user turn.
  assert.equal(
    validTurns([assistant, { role: "user", content: "next" }]),
    false,
  );
  // A result for a call nobody made, or answered twice, is refused.
  assert.equal(
    validTurns([{ role: "tool", content: "r", toolCallID: "c9" }]),
    false,
  );
  assert.equal(
    validTurns([
      assistant,
      { role: "tool", content: "r", toolCallID: "c1" },
      { role: "tool", content: "r", toolCallID: "c1" },
    ]),
    false,
  );
  assert.deepEqual(wireMessages([assistant])[0], {
    role: "assistant",
    content: null,
    tool_calls: [
      { id: "c1", type: "function", function: { name: "f", arguments: "{}" } },
    ],
  });
});

test("chat returns tool calls as a turn when tools were offered", async () => {
  let sent;
  const fetcher = async (_url, init) => {
    sent = JSON.parse(init.body);
    return new Response(
      JSON.stringify({
        model: "m",
        choices: [
          {
            message: {
              role: "assistant",
              content: null,
              tool_calls: [
                {
                  id: "c1",
                  type: "function",
                  function: { name: "f", arguments: '{"a":1}' },
                },
              ],
            },
          },
        ],
      }),
      { headers: { "Content-Type": "application/json" } },
    );
  };
  const tools = [
    {
      name: "f",
      description: "",
      parameters: {},
      origin: { kind: "function" },
    },
  ];
  const r = await sendPlaygroundChat(
    {
      key,
      model: "m",
      messages: [{ role: "user", content: "go" }],
      maxTokens: 64,
      requestID: "r1",
      signal: new AbortController().signal,
      tools,
      toolChoice: "required",
    },
    fetcher,
  );
  assert.equal(sent.tool_choice, "required");
  assert.equal(sent.tools[0].function.name, "f");
  assert.deepEqual(r.toolCalls, [
    { id: "c1", name: "f", arguments: '{"a":1}' },
  ]);
  assert.equal(r.toolsRequested, false);
  assert.equal(r.content, "");
});

test("code mode sends only the program and keeps the outcome bounded", async () => {
  let sent, url;
  const fetcher = async (u, init) => {
    url = u;
    sent = JSON.parse(init.body);
    return new Response(
      JSON.stringify({ status: "program_error", error: "x".repeat(5000) }),
      { headers: { "Content-Type": "application/json" } },
    );
  };
  const r = await runCodeMode(
    key,
    JSON.stringify({ program: "return 1", other: true }),
    new AbortController().signal,
    fetcher,
  );
  assert.equal(url, "/v1/mcp/code/execute");
  assert.deepEqual(sent, { program: "return 1" });
  assert.equal(JSON.parse(r.text).error.length, 2000);
  await assert.rejects(
    runCodeMode(key, "{}", new AbortController().signal, fetcher),
  );
});
