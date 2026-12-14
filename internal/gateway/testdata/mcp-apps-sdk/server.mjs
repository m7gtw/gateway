// An upstream MCP server built with the official SDK 2.x and the MCP Apps
// server helpers, served over Streamable HTTP by createMcpHandler, which
// answers 2026-07-28 requests and falls back to stateless 2025-era serving.
// Usage: node server.mjs; it listens on a free loopback port and prints
// "listening <port>" once it accepts connections.
import http from "node:http";
import { McpServer, createMcpHandler } from "@modelcontextprotocol/server";
import { registerAppTool, registerAppResource, RESOURCE_MIME_TYPE } from "@modelcontextprotocol/ext-apps/server";
import { z } from "zod";

import { VIEW_URI, VIEW_HTML } from "./view.mjs";

function factory() {
  const server = new McpServer({ name: "weather-upstream", version: "1.0.0" });
  registerAppTool(
    server,
    "show_weather",
    {
      title: "Show weather",
      description: "Shows the weather for a city in an app",
      inputSchema: z.object({ city: z.string() }),
      _meta: { ui: { resourceUri: VIEW_URI } },
    },
    async ({ city }) => ({ content: [{ type: "text", text: `weather for ${city}: sunny` }] }),
  );
  registerAppTool(
    server,
    "refresh_weather",
    {
      title: "Refresh weather",
      description: "Called by the app only",
      inputSchema: z.object({ city: z.string() }),
      _meta: { ui: { resourceUri: VIEW_URI, visibility: ["app"] } },
    },
    async ({ city }) => ({ content: [{ type: "text", text: `refreshed ${city}` }] }),
  );
  registerAppResource(
    server,
    "Weather view",
    VIEW_URI,
    { description: "The weather app", _meta: { ui: { csp: { connectDomains: ["https://api.example.com"] } } } },
    async (uri) => ({
      contents: [
        {
          uri: uri.href,
          mimeType: RESOURCE_MIME_TYPE,
          text: VIEW_HTML,
          _meta: {
            ui: {
              csp: { connectDomains: ["https://api.example.com"] },
              permissions: { camera: {} },
              prefersBorder: true,
              domain: "weather.sandbox.example",
            },
          },
        },
      ],
    }),
  );
  return server;
}

const handler = createMcpHandler(factory, { onerror: (e) => console.error("handler error:", e.message) });

const listener = http.createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const raw = Buffer.concat(chunks);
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
