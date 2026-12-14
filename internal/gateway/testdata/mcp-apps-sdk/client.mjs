// The MCP Apps host side against a gateway endpoint, with the official
// client SDK 2.x and ext-apps 2.x.
// Usage: node client.mjs <legacy|2026-07-28> <refuse|allow> <server|composed> <refuse|allow>
// The arguments are the client's protocol revision, the gateway's
// allowed_domains policy (empty, or api.example.com), the endpoint kind and,
// on the composed endpoint, composed_app_only_tools. GATEWAY_URL is the
// endpoint and GATEWAY_KEY the key, which is never printed. The last line
// is a JSON report; the exit status is 1 when a check failed.
import { Client, StreamableHTTPClientTransport, InMemoryTransport } from "@modelcontextprotocol/client";
import { App } from "@modelcontextprotocol/ext-apps";
import { getToolUiResourceUri, isToolVisibilityAppOnly, buildAllowAttribute, AppBridge, RESOURCE_MIME_TYPE } from "@modelcontextprotocol/ext-apps/app-bridge";
import { EXTENSION_ID } from "@modelcontextprotocol/ext-apps/server";
import { VIEW_HTML } from "./view.mjs";

const [mode, domains, endpoint, appOnly] = process.argv.slice(2);
const url = new URL(process.env.GATEWAY_URL);
const key = process.env.GATEWAY_KEY;
const composed = endpoint === "composed";
const prefix = composed ? "weather__" : "";
const viewURI = composed ? "ui://weather/weather/view.html" : "ui://weather/view.html";
// App-only tools reach a declaring client on their own server's endpoint,
// and on the composed one only with composed_app_only_tools: allow.
const appOnlyServed = !composed || appOnly === "allow";
const label = `${mode}/${domains}/${endpoint}${composed ? "/" + appOnly : ""}`;
const results = [];
function check(name, ok, detail = "") {
  results.push({ name, ok });
  console.log(`${ok ? "PASS" : "FAIL"} [${label}] ${name}${detail ? " -- " + detail : ""}`);
}

const uiExtension = {
  id: EXTENSION_ID,
  setup(ctx) {
    ctx.capability({ mimeTypes: [RESOURCE_MIME_TYPE] });
  },
};

async function connect(declaring) {
  const client = new Client(
    { name: declaring ? "app-host" : "plain-client", version: "1.0.0" },
    {
      ...(declaring ? { extensions: [uiExtension] } : {}),
      versionNegotiation: mode === "legacy" ? { mode: "legacy" } : { mode: { pin: mode } },
    },
  );
  const transport = new StreamableHTTPClientTransport(url, { requestInit: { headers: { Authorization: `Bearer ${key}` } } });
  await client.connect(transport);
  client.sessionTransport = transport;
  return client;
}

// A 2025-11-25 session is the key's until it is deleted: end it, as a host
// does, so repeated runs stay under the key's session limit.
async function finish(client) {
  if (mode === "legacy") await client.sessionTransport.terminateSession();
  await client.close();
}

function errorOf(e) {
  return { code: e?.code, data: e?.data, message: String(e?.message ?? e).slice(0, 200) };
}

async function callText(client, name) {
  try {
    const r = await client.callTool({ name, arguments: { city: "Lisbon" } });
    return { text: r.content?.[0]?.text };
  } catch (e) {
    return { error: errorOf(e) };
  }
}

const app = await connect(true);
const version = app.getNegotiatedProtocolVersion?.();
check("negotiated protocol revision", mode === "legacy" ? version === "2025-11-25" : version === mode, `negotiated ${version}`);
const caps = app.getServerCapabilities();
check("server advertises the MCP Apps extension and resources", !!caps?.extensions?.[EXTENSION_ID] && !!caps?.resources);

const { tools } = await app.listTools();
const show = tools.find((t) => t.name === `${prefix}show_weather`);
const refresh = tools.find((t) => t.name === `${prefix}refresh_weather`);
check("tools/list: show_weather names its app resource", getToolUiResourceUri(show ?? {}) === viewURI, JSON.stringify(show?._meta));
check("tools/list: the deprecated flat key names it too", show?._meta?.["ui/resourceUri"] === viewURI);
check(
  `tools/list: app-only refresh_weather ${appOnlyServed ? "listed" : "not listed"} to the declaring client`,
  appOnlyServed ? !!refresh && isToolVisibilityAppOnly(refresh) : !refresh,
  JSON.stringify(refresh?._meta),
);

const { resources } = await app.listResources();
const listed = resources.find((r) => r.uri === viewURI);
check(`resources/list ${domains === "allow" ? "lists" : "leaves out"} the resource`, domains === "allow" ? !!listed : !listed, JSON.stringify(resources.map((r) => r.uri)));

let read;
try {
  read = await app.readResource({ uri: viewURI });
} catch (e) {
  read = { error: errorOf(e) };
}
if (domains === "refuse") {
  const expected = mode === "legacy" ? -32001 : -31001;
  check("resources/read refused without allowed_domains", read.error?.code === expected && read.error?.data?.code === "mcp_app_domain_refused", JSON.stringify(read.error ?? read));
} else {
  const item = read.contents?.[0];
  check("resources/read returns the upstream HTML unchanged", item?.text === VIEW_HTML, `bytes ${item?.text?.length}`);
  check("resources/read: uri is the address asked for, mimeType the app profile", item?.uri === viewURI && item?.mimeType === RESOURCE_MIME_TYPE);
  check("resources/read: declared csp kept", JSON.stringify(item?._meta?.ui?.csp) === JSON.stringify({ connectDomains: ["https://api.example.com"] }), JSON.stringify(item?._meta));
  check(
    `resources/read: domain ${composed ? "removed on the composed endpoint" : "kept on the server's endpoint"}`,
    composed ? item?._meta?.ui?.domain === undefined : item?._meta?.ui?.domain === "weather.sandbox.example",
    JSON.stringify(item?._meta?.ui),
  );
  const allow = buildAllowAttribute(item?._meta?.ui?.permissions);
  check("permissions stripped (default): the iframe allow attribute is empty", item?._meta?.ui?.permissions === undefined && allow === "", `allow="${allow}"`);
  // The host side of ext-apps: an AppBridge bound to this gateway client,
  // and the view side (App) connected to it over an in-memory pair in place
  // of the iframe's postMessage channel. The view calls the app-only tool
  // by its server's own name, as the HTML would once rendered, and reads its
  // document through the bridge, which forwards both to the gateway.
  const bridge = new AppBridge(app, { name: "gateway-host", version: "1.0.0" }, { openLinks: {}, serverTools: {}, serverResources: {} });
  const [hostSide, viewSide] = InMemoryTransport.createLinkedPair();
  await bridge.connect(hostSide);
  const view = new App({ name: "weather-view", version: "1.0.0" }, {}, { autoResize: false });
  await view.connect(viewSide);
  check("AppBridge handshake with the view", view.getHostVersion()?.name === "gateway-host" && bridge.getAppVersion()?.name === "weather-view");
  let viaBridge;
  try {
    viaBridge = { text: (await view.callServerTool({ name: "refresh_weather", arguments: { city: "Coimbra" } })).content?.[0]?.text };
  } catch (e) {
    viaBridge = { error: errorOf(e) };
  }
  check(
    `view -> AppBridge -> gateway: app-only tool by its own name ${appOnlyServed ? "runs" : "refused"}`,
    appOnlyServed ? viaBridge.text === "refreshed Coimbra" : viaBridge.error?.code === -32602 || viaBridge.text === undefined,
    JSON.stringify(viaBridge),
  );
  try {
    const doc = await view.readServerResource({ uri: viewURI });
    check("view -> AppBridge -> gateway: the document reads back", doc.contents?.[0]?.text === VIEW_HTML);
  } catch (e) {
    check("view -> AppBridge -> gateway: the document reads back", false, JSON.stringify(errorOf(e)));
  }
  await view.close();
  await bridge.close();
}

for (const name of composed ? [`${prefix}refresh_weather`, "refresh_weather"] : ["refresh_weather"]) {
  const r = await callText(app, name);
  check(
    `declaring client: app-only ${name} ${appOnlyServed ? "callable" : "refused"}`,
    appOnlyServed ? r.text === "refreshed Lisbon" : r.error?.code === -32602,
    JSON.stringify(r),
  );
}
const shown = await callText(app, `${prefix}show_weather`);
check("model-visible app tool callable", shown.text === "weather for Lisbon: sunny", JSON.stringify(shown));
await finish(app);

const plain = await connect(false);
const plainTools = (await plain.listTools()).tools;
check(
  "non-declaring client: app-only tool hidden, model tool listed",
  !plainTools.some((t) => t.name === `${prefix}refresh_weather`) && plainTools.some((t) => t.name === `${prefix}show_weather`),
  plainTools.map((t) => t.name).join(","),
);
for (const name of composed ? [`${prefix}refresh_weather`, "refresh_weather"] : ["refresh_weather"]) {
  const r = await callText(plain, name);
  check(`non-declaring client: call to ${name} refused`, r.error?.code === -32602, JSON.stringify(r));
}
await finish(plain);

const failed = results.filter((r) => !r.ok).length;
console.log(JSON.stringify({ label, passed: results.length - failed, failed }));
process.exit(failed ? 1 : 0);
