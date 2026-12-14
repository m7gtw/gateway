// An upstream MCP server built with the official server SDK 2.x for the
// replay test: tools that declare themselves read-only, writing or
// destructive through MCP tool annotations, and a counter of the calls each
// one ran. Served over Streamable HTTP by createMcpHandler, which answers
// 2026-07-28 requests and falls back to stateless 2025-era serving.
// Usage: node replay-server.mjs; it listens on a free loopback port and
// prints "listening <port>" once it accepts connections.
// Beside /mcp, two control routes of the test: GET /control/calls answers
// the calls each tool ran, and POST /control/annotations with
// {"tool":"<name>","annotations":{...}} changes what a tool declares from
// the next listing on.
import http from "node:http";
import { McpServer, createMcpHandler } from "@modelcontextprotocol/server";
import { z } from "zod";

const annotations = {
  forecast: { title: "Forecast", readOnlyHint: true, openWorldHint: false },
  log_visit: {},
  save_note: { readOnlyHint: false, destructiveHint: false, idempotentHint: true },
  delete_city: { readOnlyHint: false, destructiveHint: true },
  flip: { readOnlyHint: true },
};
const calls = Object.fromEntries(Object.keys(annotations).map((name) => [name, 0]));

function factory() {
  const server = new McpServer({ name: "replay-upstream", version: "1.0.0" });
  for (const name of Object.keys(annotations)) {
    server.registerTool(
      name,
      { description: `The ${name} tool`, inputSchema: z.object({ city: z.string() }), annotations: { ...annotations[name] } },
      async ({ city }) => {
        calls[name] += 1;
        return { content: [{ type: "text", text: `${name} ran for ${city}` }] };
      },
    );
  }
  return server;
}

const handler = createMcpHandler(factory, { onerror: (e) => console.error("handler error:", e.message) });

const listener = http.createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const raw = Buffer.concat(chunks);
  if (req.url === "/control/calls") {
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify(calls));
    return;
  }
  if (req.url === "/control/annotations") {
    const { tool, annotations: next } = JSON.parse(raw.toString("utf8"));
    annotations[tool] = next;
    res.writeHead(204);
    res.end();
    return;
  }
  let body;
  try {
    body = raw.length ? JSON.parse(raw.toString("utf8")) : undefined;
  } catch {}
  const headers = new Headers();
  for (const [k, v] of Object.entries(req.headers)) if (v !== undefined) headers.set(k, Array.isArray(v) ? v.join(", ") : v);
  const request = new Request(`http://${req.headers.host}${req.url}`, {
    method: req.method,
    headers,
    body: raw.length && req.method !== "GET" && req.method !== "HEAD" ? raw : undefined,
  });
  const response = await handler.fetch(request, body !== undefined ? { parsedBody: body } : undefined);
  res.writeHead(response.status, Object.fromEntries(response.headers));
  if (response.body) for await (const chunk of response.body) res.write(chunk);
  res.end();
});
listener.listen(0, "127.0.0.1", () => console.log(`listening ${listener.address().port}`));
