// Runs the TypeScript prompt client for the real-gateway certification
// (scripts/certify-prompt-sdk.py): one JSON request per stdin line, one JSON
// answer per stdout line. Keys arrive on stdin, never in argv.
import { createInterface } from "node:readline";
import { PromptClient, PromptError, PromptProtocolError, PromptTransportError } from "../src/index.ts";

async function run(r) {
  let client;
  try {
    client = new PromptClient(r.base, r.key);
  } catch {
    return { ok: false, kind: "invalid" };
  }
  const options = {};
  if (r.revision) options.revision = r.revision;
  if (r.request_id) options.requestId = r.request_id;
  if (r.traceparent) options.traceparent = r.traceparent;
  try {
    const result =
      r.op === "get"
        ? await client.get(r.id, options)
        : r.op === "render"
          ? await client.render(r.id, r.variables ?? {}, options)
          : r.op === "render_json"
            ? await client.renderJson(r.id, r.variables ?? {}, options)
            : null;
    if (!result) return { ok: false, kind: "invalid" };
    const value = { id: result.id, revision: result.revision, content_hash: result.contentHash, messages: result.asMessages() };
    if (result.schemaProfile) value.schema_profile = result.schemaProfile;
    if (result.variables) value.variables = Object.keys(result.variables);
    return { ok: true, value };
  } catch (e) {
    if (e instanceof PromptError) return { ok: false, kind: "prompt", status: e.status, code: e.code };
    if (e instanceof PromptProtocolError) return { ok: false, kind: "protocol" };
    if (e instanceof PromptTransportError) return { ok: false, kind: "transport" };
    return { ok: false, kind: "invalid" };
  }
}

const lines = createInterface({ input: process.stdin });
for await (const line of lines) {
  let request;
  try {
    request = JSON.parse(line);
  } catch {
    process.stdout.write(JSON.stringify({ ok: false, kind: "invalid" }) + "\n");
    continue;
  }
  process.stdout.write(JSON.stringify(await run(request)) + "\n");
}
