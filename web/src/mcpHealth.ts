export type MCPHealthResult = {
  server_id: string;
  reachable: boolean;
  tool_count: number;
  granted_tools: number;
  missing_tools: string[];
  latency_ms: number;
  checked_at: string;
  error_class?: string;
  stale: boolean;
  added_tools?: string[];
  removed_tools?: string[];
  changed_tools?: string[];
  // Negotiated MCP revision and why an auto check fell back.
  protocol_version?: string;
  protocol_fallback?: string;
};

// A server's background check schedule (mcp_scheduled_health).
export type MCPScheduledHealth = {
  server_id: string;
  managed: boolean;
  enabled: boolean;
  enabled_source: "console" | "yaml" | "default";
  checking: boolean;
  next_due_at?: string;
  result?: MCPHealthResult & { source?: string };
};

export type MCPScheduledSettings = {
  default_enabled: boolean;
  interval_seconds: number;
  jitter_seconds: number;
  timeout_seconds: number;
  max_per_tick: number;
};

// newerHealth picks the most recent of a manual and a scheduled result.
export function newerHealth(
  manual?: MCPHealthResult,
  scheduled?: MCPHealthResult,
): MCPHealthResult | undefined {
  if (!manual) return scheduled;
  if (!scheduled) return manual;
  return Date.parse(scheduled.checked_at) > Date.parse(manual.checked_at)
    ? scheduled
    : manual;
}

// mcpScheduleText describes a schedule in one short line.
export function mcpScheduleText(
  item: MCPScheduledHealth | undefined,
  settings?: MCPScheduledSettings,
): string {
  if (!item) return "";
  const from =
    item.enabled_source === "console"
      ? "console"
      : item.enabled_source === "yaml"
        ? "YAML"
        : "gateway default";
  if (!item.enabled) return `Scheduled checks off (${from})`;
  const every = settings ? ` every ${settings.interval_seconds} s` : "";
  const next = item.checking
    ? " · checking now"
    : item.next_due_at
      ? ` · next ${new Date(item.next_due_at).toLocaleTimeString()}`
      : " · due now";
  return `Scheduled${every} (${from})${next}`;
}

// mcpDrift describes tool changes since the previous check, or "".
export function mcpDrift(result?: MCPHealthResult): string {
  if (!result) return "";
  const parts = [
    ["added", result.added_tools],
    ["removed", result.removed_tools],
    ["schema changed", result.changed_tools],
  ]
    .filter(([, list]) => list && list.length)
    .map(([label, list]) => `${label}: ${(list as string[]).join(", ")}`);
  return parts.join(" · ");
}

const errorLabels: Record<string, string> = {
  credentials_unavailable: "Credential unavailable",
  trust_unavailable: "Boot trust unavailable",
  initialize_failed: "Initialization failed",
  protocol_version_unsupported: "Required MCP revision unsupported",
  discovery_failed: "Tool discovery failed",
  timeout: "Timed out",
};

// mcpHealthSummary turns a check result into a badge tone and short text.
export function mcpHealthSummary(result?: MCPHealthResult): {
  tone: "ok" | "warn" | "bad" | "idle";
  text: string;
} {
  if (!result) return { tone: "idle", text: "Not checked" };
  if (!result.reachable)
    return {
      tone: "bad",
      text: errorLabels[result.error_class || ""] || "Unreachable",
    };
  const missing = result.missing_tools.length;
  const drift = mcpDrift(result) !== "";
  const text =
    `${result.tool_count} tools · ${result.latency_ms} ms` +
    (missing ? ` · ${missing} granted missing` : "") +
    (drift ? " · tools changed" : "") +
    (result.protocol_version ? ` · MCP ${result.protocol_version}` : "") +
    (result.protocol_fallback ? " (fallback)" : "") +
    (result.stale ? " · stale" : "");
  return { tone: missing || drift || result.stale ? "warn" : "ok", text };
}
