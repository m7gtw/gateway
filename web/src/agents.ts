import { featureAvailable, type FeatureContext } from "./featureAccess.ts";

// The agent registry of the console: one list for every protocol the
// gateway fronts. Each protocol has its own flag and its own client path.

export type AgentProtocol = "a2a" | "ag_ui";

export const agentProtocols: {
  id: AgentProtocol;
  label: string;
  flag: string;
  path: string;
  urlLabel: string;
  urlPlaceholder: string;
}[] = [
  {
    id: "a2a",
    label: "A2A",
    flag: "a2a_agents",
    path: "/a2a/",
    urlLabel: "JSON-RPC URL",
    urlPlaceholder: "https://agents.example.com/rpc",
  },
  {
    id: "ag_ui",
    label: "AG-UI",
    flag: "ag_ui_agents",
    path: "/ag-ui/",
    urlLabel: "AG-UI endpoint URL",
    urlPlaceholder: "https://agents.example.com/agui",
  },
];

export type Agent = {
  id: string;
  name: string;
  description?: string;
  protocol?: AgentProtocol;
  protocol_enabled?: boolean;
  url: string;
  // The list hides a URL's query string and credentials; true when it did.
  url_redacted?: boolean;
  card_url?: string;
  auth_header?: string;
  secret_env?: string;
  teams: string[];
  disabled: boolean;
  source?: "yaml" | "console";
  declared?: boolean;
  credential_configured?: boolean;
};

export type AgentTestResult = {
  ok: boolean;
  protocol?: AgentProtocol;
  error?: string;
  status?: number;
  name?: string;
  version?: string;
  protocol_version?: string;
  skills?: { id?: string; name?: string }[];
};

export type AgentDraft = Omit<Agent, "teams" | "protocol"> & {
  protocol: AgentProtocol;
  teamsText: string;
};

// An agent stored before the protocol field existed is an A2A agent.
export function protocolOf(agent: { protocol?: string }) {
  return (
    agentProtocols.find((p) => p.id === agent.protocol) ?? agentProtocols[0]
  );
}

// The protocols whose flag is on for this console user.
export function availableAgentProtocols(
  config: FeatureContext | null | undefined,
) {
  return agentProtocols.filter((p) => featureAvailable(config, p.flag));
}

// The Agents menu is served when any agent protocol is on.
export function agentsAvailable(config: FeatureContext | null | undefined) {
  return availableAgentProtocols(config).length > 0;
}

export function blankAgentDraft(protocol: AgentProtocol): AgentDraft {
  return {
    id: "",
    name: "",
    description: "",
    protocol,
    url: "",
    card_url: "",
    auth_header: "",
    secret_env: "",
    teamsText: "",
    disabled: false,
  };
}

export function agentDraftOf(agent: Agent): AgentDraft {
  return {
    ...agent,
    protocol: protocolOf(agent).id,
    teamsText: agent.teams.join(", "),
  };
}

export function agentDraftValid(draft: AgentDraft | null): boolean {
  return (
    !!draft &&
    /^[a-z0-9][a-z0-9_-]{0,62}$/.test(draft.id) &&
    !!draft.name.trim() &&
    /^https?:\/\//.test(draft.url.trim())
  );
}

// The agent as the admin API takes it. An AG-UI agent has no card, so a
// card URL left from an A2A draft is never sent with it.
export function agentPayload(draft: AgentDraft) {
  const secret = draft.secret_env?.trim() || "";
  return {
    id: draft.id,
    name: draft.name.trim(),
    description: draft.description || "",
    protocol: draft.protocol,
    url: draft.url.trim(),
    card_url: draft.protocol === "a2a" ? draft.card_url?.trim() || "" : "",
    auth_header: secret ? draft.auth_header?.trim() || "Authorization" : "",
    secret_env: secret,
    teams: draft.teamsText
      .split(",")
      .map((t) => t.trim())
      .filter(Boolean),
    disabled: draft.disabled,
  };
}

// The body of a save. The server keeps the hidden part of a URL saved as it
// was shown; replaceHidden asks it to store the URL exactly as written.
export function agentSaveBody(
  version: number,
  draft: AgentDraft,
  replaceHidden: boolean,
) {
  return {
    version,
    agent: agentPayload(draft),
    ...(replaceHidden ? { replace_hidden_url: true } : {}),
  };
}

// Where clients reach the agent: this gateway, never the agent's address.
export function agentGatewayURL(origin: string, agent: Agent): string {
  return (
    origin.replace(/\/+$/, "") +
    protocolOf(agent).path +
    encodeURIComponent(agent.id)
  );
}

// A client setup to copy, with this gateway's URL filled in. The key is a
// placeholder: the console never holds a client key.
export function agentClientSnippet(origin: string, agent: Agent): string {
  const url = agentGatewayURL(origin, agent);
  if (protocolOf(agent).id === "ag_ui")
    return [
      'import { HttpAgent } from "@ag-ui/client";',
      "",
      "const agent = new HttpAgent({",
      `  url: ${JSON.stringify(url)},`,
      "  headers: { Authorization: `Bearer ${process.env.GATEWAY_KEY}` },",
      "});",
    ].join("\n");
  return [
    "import os, httpx",
    "from a2a.client import ClientConfig, create_client",
    "",
    'headers = {"Authorization": f"Bearer {os.environ[\'GATEWAY_KEY\']}"}',
    "async with httpx.AsyncClient(headers=headers) as http:",
    `    client = await create_client(${JSON.stringify(url)}, ClientConfig(httpx_client=http))`,
  ].join("\n");
}

// What stops an agent from answering, and the next step, or "" when
// nothing does.
export function agentBlocker(agent: Agent): string {
  const protocol = protocolOf(agent);
  if (agent.protocol_enabled === false)
    return `${protocol.label} is off: turn on ${protocol.flag} in Settings & sources to serve this agent.`;
  if (agent.disabled) return "Disabled: no key can call this agent.";
  if (agent.teams.length === 0)
    return "No team may call this agent yet: edit it and add a team.";
  return "";
}

export function agentTestLabel(agent: Agent): string {
  return protocolOf(agent).id === "ag_ui"
    ? "Test connection"
    : "Read agent card";
}

export function agentTestSummary(result: AgentTestResult): string {
  if (!result.ok) {
    const status = result.status ? ` (HTTP ${result.status})` : "";
    return (result.error || "The test failed") + status;
  }
  if (result.protocol === "ag_ui")
    return `Endpoint reachable (HTTP ${result.status ?? "2xx"}); no run was started`;
  const skills =
    (result.skills || []).map((s) => s.name || s.id).join(", ") || "no skills";
  return `${result.name} ${result.version || ""} · protocol ${result.protocol_version || "1.0"} · ${skills}`;
}
