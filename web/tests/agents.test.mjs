import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState } from "../src/endpointReference.ts";
import {
  agentBlocker,
  agentClientSnippet,
  agentDraftOf,
  agentDraftValid,
  agentGatewayURL,
  agentPayload,
  agentSaveBody,
  agentTestLabel,
  agentTestSummary,
  agentsAvailable,
  availableAgentProtocols,
  blankAgentDraft,
  protocolOf,
} from "../src/agents.ts";

const config = (features, extra = {}) => ({
  features: { ...features },
  admin_role: "admin",
  feature_access: {},
  ...extra,
});
const agui = {
  id: "assistant",
  name: "Assistant",
  protocol: "ag_ui",
  protocol_enabled: true,
  url: "https://agents.internal.example/agui",
  teams: ["platform"],
  disabled: false,
};
const a2a = { ...agui, id: "helper", protocol: "a2a" };

test("an agent without a protocol is an A2A agent", () => {
  assert.equal(protocolOf({}).id, "a2a");
  assert.equal(protocolOf({ protocol: "unknown" }).id, "a2a");
  assert.equal(protocolOf(agui).label, "AG-UI");
  assert.equal(agentDraftOf({ ...a2a, protocol: undefined }).protocol, "a2a");
});

test("the Agents menu is served by either protocol's flag", () => {
  assert.equal(agentsAvailable(config({})), false);
  assert.equal(agentsAvailable(null), false);
  assert.equal(agentsAvailable(config({ a2a_agents: true })), true);
  assert.equal(agentsAvailable(config({ ag_ui_agents: true })), true);
  assert.deepEqual(
    availableAgentProtocols(config({ ag_ui_agents: true })).map((p) => p.id),
    ["ag_ui"],
  );
  assert.deepEqual(
    availableAgentProtocols(
      config({ a2a_agents: true, ag_ui_agents: true }),
    ).map((p) => p.id),
    ["a2a", "ag_ui"],
  );
});

test("under plan entitlements a scoped role sees only its plan's protocols", () => {
  const scoped = config(
    { a2a_agents: true, ag_ui_agents: true, feature_plan_entitlements: true },
    { admin_role: "team_admin", feature_access: { ag_ui_agents: true } },
  );
  assert.deepEqual(
    availableAgentProtocols(scoped).map((p) => p.id),
    ["ag_ui"],
  );
  scoped.feature_access = {};
  assert.equal(agentsAvailable(scoped), false);
});

test("clients are sent to this gateway on the protocol's path", () => {
  assert.equal(
    agentGatewayURL("https://gateway.example/", agui),
    "https://gateway.example/ag-ui/assistant",
  );
  assert.equal(
    agentGatewayURL("https://gateway.example", a2a),
    "https://gateway.example/a2a/helper",
  );
});

test("the client setup names the gateway, never the agent or a key", () => {
  for (const agent of [agui, a2a]) {
    const snippet = agentClientSnippet("https://gateway.example", agent);
    assert.ok(
      snippet.includes(agentGatewayURL("https://gateway.example", agent)),
    );
    assert.ok(!snippet.includes("agents.internal.example"));
    assert.ok(snippet.includes("GATEWAY_KEY"));
  }
  assert.ok(
    agentClientSnippet("https://gateway.example", agui).includes(
      '"@ag-ui/client"',
    ),
  );
  assert.ok(
    agentClientSnippet("https://gateway.example", a2a).includes("a2a.client"),
  );
});

test("the payload carries the protocol and no card for an AG-UI agent", () => {
  const draft = {
    ...blankAgentDraft("ag_ui"),
    id: "assistant",
    name: " Assistant ",
    url: " https://agents.internal.example/agui ",
    card_url: "https://agents.internal.example/.well-known/agent-card.json",
    secret_env: " ASSISTANT_TOKEN ",
    teamsText: "platform, , research",
  };
  assert.deepEqual(agentPayload(draft), {
    id: "assistant",
    name: "Assistant",
    description: "",
    protocol: "ag_ui",
    url: "https://agents.internal.example/agui",
    card_url: "",
    auth_header: "Authorization",
    secret_env: "ASSISTANT_TOKEN",
    teams: ["platform", "research"],
    disabled: false,
  });
  assert.equal(
    agentPayload({ ...draft, auth_header: " X-Api-Key " }).auth_header,
    "X-Api-Key",
  );
  const asA2A = agentPayload({ ...draft, protocol: "a2a", secret_env: "" });
  assert.equal(
    asA2A.card_url,
    "https://agents.internal.example/.well-known/agent-card.json",
  );
  assert.equal(asA2A.auth_header, "");
  assert.equal(asA2A.protocol, "a2a");
});

test("a save keeps the URL's hidden part unless asked to replace it", () => {
  const draft = {
    ...blankAgentDraft("a2a"),
    id: "helper",
    name: "Helper",
    url: "https://agents.internal.example/rpc",
    url_redacted: true,
  };
  const kept = agentSaveBody(7, draft, false);
  assert.deepEqual(Object.keys(kept), ["version", "agent"]);
  assert.equal(kept.version, 7);
  assert.equal(kept.agent.url, "https://agents.internal.example/rpc");
  assert.equal("url_redacted" in kept.agent, false);
  assert.equal(agentSaveBody(7, draft, true).replace_hidden_url, true);
});

test("a draft needs an id, a name and an http(s) URL", () => {
  const draft = {
    ...blankAgentDraft("ag_ui"),
    id: "assistant",
    name: "Assistant",
    url: "https://a.example/agui",
  };
  assert.equal(agentDraftValid(draft), true);
  assert.equal(agentDraftValid(null), false);
  assert.equal(agentDraftValid({ ...draft, id: "Assistant" }), false);
  assert.equal(agentDraftValid({ ...draft, name: "  " }), false);
  assert.equal(
    agentDraftValid({ ...draft, url: "agents.example/agui" }),
    false,
  );
});

test("an agent that cannot answer says why and what to do", () => {
  assert.equal(agentBlocker(agui), "");
  assert.match(
    agentBlocker({ ...agui, protocol_enabled: false }),
    /AG-UI is off: turn on ag_ui_agents/,
  );
  assert.match(
    agentBlocker({ ...a2a, protocol_enabled: false }),
    /A2A is off: turn on a2a_agents/,
  );
  assert.match(agentBlocker({ ...agui, disabled: true }), /Disabled/);
  assert.match(agentBlocker({ ...agui, teams: [] }), /add a team/);
});

test("the test action and its result follow the protocol", () => {
  assert.equal(agentTestLabel(agui), "Test connection");
  assert.equal(agentTestLabel(a2a), "Read agent card");
  assert.equal(
    agentTestSummary({ ok: true, protocol: "ag_ui", status: 405 }),
    "Endpoint reachable (HTTP 405); no run was started",
  );
  assert.equal(
    agentTestSummary({
      ok: false,
      protocol: "ag_ui",
      status: 401,
      error: "agent refused the credential",
    }),
    "agent refused the credential (HTTP 401)",
  );
  assert.equal(
    agentTestSummary({ ok: false, error: "agent card unavailable" }),
    "agent card unavailable",
  );
  assert.equal(
    agentTestSummary({
      ok: true,
      protocol: "a2a",
      name: "Echo",
      version: "1.0",
      protocol_version: "0.3.0",
      skills: [{ id: "echo", name: "Echo" }, { id: "plain" }],
    }),
    "Echo 1.0 · protocol 0.3.0 · Echo, plain",
  );
});

test("the endpoint catalog lists the AG-UI route under its flag", () => {
  const run = endpoints.find((e) => e.path === "/ag-ui/{agent_id}");
  assert.ok(run, "POST /ag-ui/{agent_id} is missing from the catalog");
  assert.equal(run.method, "POST");
  assert.equal(run.feature, "ag_ui_agents");
});

test("the shared registry routes are served by either protocol's flag", () => {
  const shared = endpoints.filter(
    (e) => e.path === "/v1/agents" || e.path.startsWith("/api/v1/admin/agents"),
  );
  assert.equal(shared.length, 6);
  const state = (features) =>
    shared.map((e) =>
      endpointState(e, {
        features,
        models: [],
        permissions: ["providers:read", "providers:manage"],
        admin_role: "admin",
        inference_capability_flags: {},
      }),
    );
  assert.ok(state({}).every((s) => s === "Disabled by flag"));
  for (const features of [{ a2a_agents: true }, { ag_ui_agents: true }])
    assert.ok(
      state(features).every((s) => s !== "Disabled by flag"),
      JSON.stringify(features) + ": " + state(features).join(", "),
    );
});
