import { test } from "node:test";
import assert from "node:assert/strict";
import { mcpOperation } from "../src/mcpExecutionClient.ts";
const input = () => ({
  serverID: "knowledge",
  key: "synthetic-gateway-mcp-key",
  signal: new AbortController().signal,
});
test("MCP client uses explicit same-origin bearer without cookies, redirects or automatic tool calls", async () => {
  let calls = 0;
  const listed = await mcpOperation(input(), async (path, options) => {
    calls++;
    assert.equal(path, "/v1/mcp/servers/knowledge/tools");
    assert.equal(options.method, "GET");
    assert.equal(options.credentials, "omit");
    assert.equal(options.cache, "no-store");
    assert.equal(options.redirect, "error");
    assert.equal(options.body, undefined);
    assert.equal(
      options.headers.Authorization,
      "Bearer synthetic-gateway-mcp-key",
    );
    return Response.json({
      protocol_version: "2025-11-25",
      data: [{ name: "lookup", inputSchema: { type: "object" } }],
    });
  });
  assert.equal(calls, 1);
  assert.equal(listed.tools[0].name, "lookup");
  await mcpOperation(
    { ...input(), tool: "lookup", arguments: '{"city":"SP"}' },
    async (path, options) => {
      calls++;
      assert.equal(path, "/v1/mcp/servers/knowledge/tools/call");
      assert.deepEqual(JSON.parse(options.body), {
        name: "lookup",
        arguments: { city: "SP" },
      });
      return Response.json({
        protocol_version: "2025-11-25",
        result: { content: [] },
      });
    },
  );
  assert.equal(calls, 2);
});
test("MCP client rejects invalid arguments and aborted input before network", async () => {
  let calls = 0;
  const fetcher = async () => {
    calls++;
    return Response.json({});
  };
  for (const args of [
    "[]",
    "null",
    "false",
    "invalid",
    '"scalar"',
    '{"x":"' + "x".repeat(65536) + '"}',
  ])
    await assert.rejects(
      mcpOperation({ ...input(), tool: "lookup", arguments: args }, fetcher),
    );
  for (const override of [
    { serverID: "../../secrets" },
    { key: "short" },
    { key: "valid-length-key\r\nInjected:1" },
  ])
    await assert.rejects(mcpOperation({ ...input(), ...override }, fetcher));
  const controller = new AbortController();
  controller.abort();
  await assert.rejects(
    mcpOperation({ ...input(), signal: controller.signal }, fetcher),
  );
  assert.equal(calls, 0);
});
test("MCP errors never display upstream diagnostics and malformed/oversized responses are refused", async () => {
  await assert.rejects(
    mcpOperation(
      input(),
      async () =>
        new Response("secret-internal-provider-trace", { status: 500 }),
    ),
    (error) => !error.message.includes("secret-internal-provider-trace"),
  );
  for (const data of [
    { protocol_version: "2026-07-28", data: [] },
    {
      protocol_version: "2025-11-25",
      data: [{ name: "<script>", inputSchema: {} }],
    },
  ])
    await assert.rejects(
      mcpOperation(input(), async () => Response.json(data)),
    );
  await assert.rejects(
    mcpOperation(
      input(),
      async () =>
        new Response(" ".repeat((2 << 20) + 1), {
          headers: { "Content-Type": "application/json" },
        }),
    ),
    /display limit/,
  );
});
