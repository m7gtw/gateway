import { type AudioVoice } from "./playgroundAudio.ts";
import { pythonLiteral } from "./playgroundParameters.ts";
import {
  realtimeLimits,
  realtimeURL,
  sessionUpdate,
} from "./playgroundRealtimeSocket.ts";

// Get code for the Realtime endpoint: the token is minted with the
// key server side; only the token reaches the WebSocket.
export function realtimeSnippet(
  language: "curl" | "python" | "typescript",
  origin: string,
  model: string,
  voice: string,
  instructions = "",
) {
  const secret = JSON.stringify({
    expires_after: {
      anchor: "created_at",
      seconds: realtimeLimits.tokenSeconds,
    },
    session: { type: "realtime", model },
  });
  const update = JSON.stringify(
    sessionUpdate({ instructions, voice: voice as AudioVoice | "" }),
  );
  const ws = realtimeURL(origin, model);
  if (language === "curl")
    return [
      "# Mint a 10-minute token for this model; only the token reaches the browser.",
      `curl ${origin}/v1/realtime/client_secrets \\`,
      `  -H "Authorization: Bearer $GATEWAY_KEY" \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -d '${secret.replace(/'/g, "'\\''")}'`,
    ].join("\n");
  if (language === "python")
    return [
      "import json, os",
      "import requests",
      "from websockets.sync.client import connect",
      "",
      `token = requests.post(${JSON.stringify(origin + "/v1/realtime/client_secrets")},`,
      '    headers={"Authorization": "Bearer " + os.environ["GATEWAY_KEY"]},',
      `    json=${pythonLiteral(JSON.parse(secret), 4)}, timeout=30).json()["value"]`,
      `with connect(${JSON.stringify(ws)}, subprotocols=["realtime", "openai-insecure-api-key." + token]) as ws:`,
      `    ws.send(json.dumps(${pythonLiteral(JSON.parse(update), 4)}))`,
      '    ws.send(json.dumps({"type": "conversation.item.create", "item": {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Hello"}]}}))',
      '    ws.send(json.dumps({"type": "response.create"}))',
      "    for message in ws:",
      "        event = json.loads(message)",
      '        if event["type"] == "response.done":',
      "            break",
    ].join("\n");
  return [
    "// In your backend: mint the token with the gateway key.",
    `const { value: token } = await (await fetch(${JSON.stringify(origin + "/v1/realtime/client_secrets")}, {`,
    '  method: "POST",',
    '  headers: { Authorization: `Bearer ${process.env.GATEWAY_KEY}`, "Content-Type": "application/json" },',
    `  body: ${JSON.stringify(secret)},`,
    "})).json();",
    "// In the browser: only the token, in the subprotocol.",
    `const ws = new WebSocket(${JSON.stringify(ws)}, ["realtime", \`openai-insecure-api-key.\${token}\`]);`,
    "ws.onopen = () => {",
    `  ws.send(JSON.stringify(${update}));`,
    '  ws.send(JSON.stringify({ type: "conversation.item.create", item: { type: "message", role: "user", content: [{ type: "input_text", text: "Hello" }] } }));',
    '  ws.send(JSON.stringify({ type: "response.create" }));',
    "};",
    "ws.onmessage = (e) => console.log(JSON.parse(e.data).type);",
  ].join("\n");
}
