import { useState } from "react";
import { api } from "./api";

// Discovery history of a boot (YAML) MCP server
// (mcp_boot_discovery_history): read-only evidence recorded by health checks.
// Trust and grants stay in YAML; nothing here approves anything. Opening the
// disclosure reads storage only and never contacts the server.

type Snapshot = {
  id: number;
  captured_at: string;
  source: "test" | "scheduled";
  parent_id?: number;
  protocol_version?: string;
  tools: number;
  unsupported: number;
};

type Change = { name: string; change: string };

type Diff = {
  from?: number;
  to: number;
  changes: Change[];
  unchanged: number;
  missing_grants: string[];
};

const changeLabels: Record<string, string> = {
  added: "added",
  removed: "removed",
  schema_changed: "schema changed",
  support_changed: "support changed",
  description_changed: "description changed",
  findings_changed: "scan findings changed",
};

export function MCPBootHistory({ serverID }: { serverID: string }) {
  const [snapshots, setSnapshots] = useState<Snapshot[] | null>(null);
  const [diff, setDiff] = useState<Diff | null>(null);
  const [error, setError] = useState("");
  async function load() {
    if (snapshots) return;
    setError("");
    const base = `/mcp/boot-servers/${encodeURIComponent(serverID)}/snapshots`;
    try {
      const list = await api<{ data: Snapshot[] }>(`${base}?limit=10`);
      setSnapshots(list.data);
      if (list.data.length) setDiff(await api<Diff>(`${base}/diff`));
    } catch (e) {
      setError((e as Error).message);
      setSnapshots([]);
    }
  }
  return (
    <details
      className="mcp-boot-history"
      onToggle={(e) => (e.currentTarget as HTMLDetailsElement).open && load()}
    >
      <summary>Discovery history</summary>
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      {snapshots && !snapshots.length && !error && (
        <p className="mcp-execution-note">
          No snapshot yet: a health check records one.
        </p>
      )}
      {diff && (
        <p className="mcp-execution-note" aria-label="Latest changes">
          {diff.from
            ? `Snapshot ${diff.to} against ${diff.from}: `
            : `First snapshot ${diff.to}: `}
          {diff.changes.length
            ? diff.changes
                .map((c) => `${c.name} ${changeLabels[c.change] || c.change}`)
                .join(", ")
            : "no change"}
          {diff.missing_grants.length
            ? ` · granted but not offered: ${diff.missing_grants.join(", ")}`
            : ""}
        </p>
      )}
      {snapshots && snapshots.length > 0 && (
        <ul aria-label="Snapshots">
          {snapshots.map((s) => (
            <li key={s.id}>
              #{s.id} · {new Date(s.captured_at).toLocaleString()} ·{" "}
              {s.source === "scheduled" ? "scheduled check" : "manual check"} ·{" "}
              {s.tools} tools
              {s.unsupported ? ` (+${s.unsupported} unsupported)` : ""}
              {s.protocol_version ? ` · MCP ${s.protocol_version}` : ""}
            </li>
          ))}
        </ul>
      )}
      <p className="mcp-execution-note">
        Read-only: trust and grants of this server are reviewed in YAML.
      </p>
    </details>
  );
}
