// The gateway's own management tools against a gateway endpoint, with the
// official client SDK 2.x and ext-apps 2.x.
// Usage: node management.mjs <legacy|2026-07-28> <server|composed>
// GATEWAY_URL is the endpoint, GATEWAY_KEY a key bound to a team
// administrator, GATEWAY_UNOWNED_KEY a key bound to no user and
// GATEWAY_TARGET_KEY the ID of a key the administrator may revoke. Keys are
// never printed. The last line is a JSON report; the exit status is 1 when a
// check failed.
import { Client, StreamableHTTPClientTransport } from "@modelcontextprotocol/client";
import { getToolUiResourceUri, RESOURCE_MIME_TYPE } from "@modelcontextprotocol/ext-apps/app-bridge";
import { EXTENSION_ID } from "@modelcontextprotocol/ext-apps/server";

const [mode, endpoint] = process.argv.slice(2);
const url = new URL(process.env.GATEWAY_URL);
const prefix = endpoint === "composed" ? "m7gtw__" : "";
const appURI = endpoint === "composed" ? "ui://m7gtw/management/usage-report.html" : "ui://management/usage-report.html";
const label = `${mode}/${endpoint}`;
const results = [];
function check(name, ok, detail = "") {
  results.push({ name, ok });
  console.log(`${ok ? "PASS" : "FAIL"} [${label}] ${name}${detail ? " -- " + detail : ""}`);
}

async function connect(key, declaring) {
  const client = new Client(
    { name: "management-client", version: "1.0.0" },
    {
      ...(declaring ? { extensions: [{ id: EXTENSION_ID, setup: (ctx) => ctx.capability({ mimeTypes: [RESOURCE_MIME_TYPE] }) }] } : {}),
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

const client = await connect(process.env.GATEWAY_KEY, true);
const version = client.getNegotiatedProtocolVersion?.();
check("negotiated protocol revision", mode === "legacy" ? version === "2025-11-25" : version === mode, `negotiated ${version}`);
const { tools } = await client.listTools();
const byName = Object.fromEntries(tools.map((t) => [t.name, t]));
const whoami = byName[prefix + "whoami"];
check("tools/list: whoami is listed, read only", whoami?.annotations?.readOnlyHint === true && whoami?.annotations?.destructiveHint === false, JSON.stringify(whoami?.annotations));
check("tools/list: a team administrator gets the key tools", !!byName[prefix + "list_keys"] && !!byName[prefix + "list_teams"]);
check("tools/list: the proposal tool is offered and marked destructive", byName[prefix + "propose_revoke_key"]?.annotations?.destructiveHint === true);
check("tools/list: the usage report names its app", getToolUiResourceUri(byName[prefix + "usage_report"] ?? {}) === appURI, JSON.stringify(byName[prefix + "usage_report"]?._meta));

const who = await call(client, "whoami", {});
check("tools/call whoami: the key acts as its user", !who.isError && who.structuredContent?.data?.role === "team_admin", JSON.stringify(who.structuredContent ?? who.error));
const teams = await call(client, "list_teams", {});
check("tools/call list_teams: structured content", !teams.isError && Array.isArray(teams.structuredContent?.data?.data), JSON.stringify(teams.error ?? "").slice(0, 200));
const bad = await call(client, "list_teams", { unexpected: true });
check("tools/call with an argument outside the schema is refused", !!bad.error || bad.isError === true, JSON.stringify(bad.error ?? bad.structuredContent));

const first = await call(client, "propose_revoke_key", { key_id: process.env.GATEWAY_TARGET_KEY });
const again = await call(client, "propose_revoke_key", { key_id: process.env.GATEWAY_TARGET_KEY });
check(
  "a retried proposal returns the proposal already waiting",
  !first.isError && first.structuredContent?.status === "awaiting_confirmation" && again.structuredContent?.proposal_id === first.structuredContent?.proposal_id && again.structuredContent?.reused === true,
  JSON.stringify([first.structuredContent?.proposal_id, again.structuredContent?.reused, first.error]),
);

const { resources } = await client.listResources();
check("resources/list: the usage app", resources.some((r) => r.uri === appURI), JSON.stringify(resources.map((r) => r.uri)));
try {
  const doc = await client.readResource({ uri: appURI });
  const item = doc.contents?.[0];
  check("resources/read: the gateway's own app document", item?.mimeType === RESOURCE_MIME_TYPE && item?.text?.includes("ui/initialize"), `bytes ${item?.text?.length}`);
} catch (e) {
  check("resources/read: the gateway's own app document", false, JSON.stringify(errorOf(e)));
}
await finish(client);

if (endpoint === "server") {
  let refused;
  try {
    const unowned = await connect(process.env.GATEWAY_UNOWNED_KEY, false);
    refused = { listed: (await unowned.listTools()).tools.length };
    await finish(unowned);
  } catch (e) {
    refused = { error: errorOf(e) };
  }
  check("a key bound to no user gets no tools", refused.error !== undefined || refused.listed === 0, JSON.stringify(refused));
}

const failed = results.filter((r) => !r.ok).length;
console.log(JSON.stringify({ label, passed: results.length - failed, failed }));
process.exit(failed ? 1 : 0);
