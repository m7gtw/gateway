// The gateway's artifact tools against a gateway endpoint, with the
// official client SDK 2.x and ext-apps 2.x.
// Usage: node artifacts.mjs <legacy|2026-07-28> <server|composed>
// GATEWAY_URL is the endpoint, GATEWAY_KEY a key with mcp:artifacts bound to
// a member of one organization, GATEWAY_OTHER_KEY one bound to a member of
// another organization, GATEWAY_PLAIN_KEY a key of the first member without
// mcp:artifacts. Keys are never printed. The last line is a JSON report; the
// exit status is 1 when a check failed.
import { Client, StreamableHTTPClientTransport } from "@modelcontextprotocol/client";
import { RESOURCE_MIME_TYPE } from "@modelcontextprotocol/ext-apps/app-bridge";
import { EXTENSION_ID } from "@modelcontextprotocol/ext-apps/server";

const [mode, endpoint] = process.argv.slice(2);
const url = new URL(process.env.GATEWAY_URL);
const prefix = endpoint === "composed" ? "m7gtw__" : "";
const label = `${mode}/${endpoint}`;
const results = [];
function check(name, ok, detail = "") {
  results.push({ name, ok });
  console.log(`${ok ? "PASS" : "FAIL"} [${label}] ${name}${detail ? " -- " + detail : ""}`);
}

async function connect(key) {
  const client = new Client(
    { name: "artifacts-client", version: "1.0.0" },
    {
      extensions: [{ id: EXTENSION_ID, setup: (ctx) => ctx.capability({ mimeTypes: [RESOURCE_MIME_TYPE] }) }],
      versionNegotiation: mode === "legacy" ? { mode: "legacy" } : { mode: { pin: mode } },
    },
  );
  const transport = new StreamableHTTPClientTransport(url, { requestInit: { headers: { Authorization: `Bearer ${key}` } } });
  await client.connect(transport);
  client.sessionTransport = transport;
  return client;
}

async function finish(client) {
  if (mode === "legacy") await client.sessionTransport.terminateSession();
  await client.close();
}

function errorOf(e) {
  return { code: e?.code, data: e?.data, message: String(e?.message ?? e).slice(0, 200) };
}

async function call(client, name, args) {
  try {
    return await client.callTool({ name: prefix + name, arguments: args });
  } catch (e) {
    return { error: errorOf(e) };
  }
}

const client = await connect(process.env.GATEWAY_KEY);
const version = client.getNegotiatedProtocolVersion?.();
check("negotiated protocol revision", mode === "legacy" ? version === "2025-11-25" : version === mode, `negotiated ${version}`);
const { tools } = await client.listTools();
const byName = Object.fromEntries(tools.map((t) => [t.name, t]));
for (const name of ["artifact_publish", "artifact_list", "artifact_find", "artifact_share", "artifact_delete"])
  check(`tools/list: ${name}`, !!byName[prefix + name]);
check("tools/list: delete is destructive, list read only", byName[prefix + "artifact_delete"]?.annotations?.destructiveHint === true && byName[prefix + "artifact_list"]?.annotations?.readOnlyHint === true);

const key = `sdk-${label}-${process.pid}`;
const page = `<!doctype html><title>${label}</title><p>published by the official SDK</p>`;
const first = await call(client, "artifact_publish", { title: `SDK ${label}`, format: "html", content: page, idempotency_key: key });
const id = first.structuredContent?.id;
check("artifact_publish: a page and its link", !first.isError && /^art_[0-9a-f]{24}$/.test(id ?? "") && first.structuredContent?.link?.endsWith(`/artifacts/view/${id}`), JSON.stringify(first.structuredContent ?? first.error).slice(0, 200));
const retry = await call(client, "artifact_publish", { title: `SDK ${label}`, format: "html", content: page, idempotency_key: key });
check("artifact_publish: a retry returns the same page", retry.structuredContent?.id === id && retry.structuredContent?.reused === true);
const update = await call(client, "artifact_publish", { artifact_id: id, title: `SDK ${label} v2`, format: "markdown", content: "# v2" });
check("artifact_publish: an update keeps the ID", update.structuredContent?.id === id && update.structuredContent?.version === 2, JSON.stringify(update.structuredContent ?? update.error).slice(0, 200));
const found = await call(client, "artifact_find", { query: `SDK ${label} v2` });
check("artifact_find: by title", (found.structuredContent?.artifacts ?? []).some((a) => a.id === id));
const shared = await call(client, "artifact_share", { artifact_id: id, visibility: "organization" });
check("artifact_share: organization", shared.structuredContent?.visibility === "organization");
const publicRefused = await call(client, "artifact_share", { artifact_id: id, visibility: "public" });
check("artifact_share: public refused while public links are off", publicRefused.isError === true && publicRefused.structuredContent?.error === "public_links_disabled");
const bad = await call(client, "artifact_list", { unexpected: true });
check("an argument outside the schema is refused", !!bad.error || bad.isError === true);

const { resources } = await client.listResources();
const uri = endpoint === "composed" ? `ui://m7gtw/artifacts/${id}` : `ui://artifacts/${id}`;
check("resources/list: the page", resources.some((r) => r.uri === uri), JSON.stringify(resources.map((r) => r.uri)).slice(0, 200));
try {
  const doc = await client.readResource({ uri });
  const item = doc.contents?.[0];
  check("resources/read: the page as an app document", item?.mimeType === RESOURCE_MIME_TYPE && item?.text?.includes("<h1>v2</h1>"), `bytes ${item?.text?.length}`);
} catch (e) {
  check("resources/read: the page as an app document", false, JSON.stringify(errorOf(e)));
}

// Another organization never finds, opens or deletes it.
const other = await connect(process.env.GATEWAY_OTHER_KEY);
const otherFind = await call(other, "artifact_find", { query: `SDK ${label}` });
check("another organization does not find it", !otherFind.isError && !(otherFind.structuredContent?.artifacts ?? []).some((a) => a.id === id));
const otherDelete = await call(other, "artifact_delete", { artifact_id: id });
check("another organization cannot delete it", otherDelete.isError === true && otherDelete.structuredContent?.error === "not_found");
await finish(other);

const deleted = await call(client, "artifact_delete", { artifact_id: id });
check("artifact_delete: the owner", deleted.structuredContent?.deleted === true);
await finish(client);

if (endpoint === "server") {
  let refused;
  try {
    const plain = await connect(process.env.GATEWAY_PLAIN_KEY);
    refused = { listed: (await plain.listTools()).tools.length };
    await finish(plain);
  } catch (e) {
    refused = { error: errorOf(e) };
  }
  check("a key without mcp:artifacts gets no tools", refused.error !== undefined || refused.listed === 0, JSON.stringify(refused));
}

const failed = results.filter((r) => !r.ok).length;
console.log(JSON.stringify({ label, passed: results.length - failed, failed }));
process.exit(failed ? 1 : 0);
