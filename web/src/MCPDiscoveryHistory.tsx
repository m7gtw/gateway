import { useEffect, useState } from "react";
import { api, time } from "./api";

// Discovery and grant history of a console-managed MCP server:
// what changed since the approved snapshot, the snapshot lineage and the
// immutable grant revisions. A re-approval sends the approved snapshot as
// its reviewed base; the gateway refuses it if that base moved on.

type Change = {
  name: string;
  change:
    | "added"
    | "removed"
    | "schema_changed"
    | "support_changed"
    | "description_changed"
    | "findings_changed";
  findings?: string[];
};
type Diff = {
  from?: number;
  to: number;
  changes: Change[];
  unchanged: number;
  affected_approvals: string[];
};
type Snapshot = {
  id: number;
  captured_at: string;
  source: string;
  parent_id?: number;
  tools: number;
  unsupported: number;
  approved: boolean;
};
type Revision = {
  revision: number;
  reason: "approve" | "reset" | "delete";
  snapshot_id?: number;
  base_snapshot_id?: number;
  approvals: { name: string; allowed_team_ids: string[] }[];
  previous: { name: string; allowed_team_ids: string[] }[];
  actor: string;
  created_at: string;
};

const changeLabel: Record<Change["change"], string> = {
  added: "Added",
  removed: "Removed",
  schema_changed: "Schema changed",
  support_changed: "Validation support changed",
  description_changed: "Description changed",
  findings_changed: "Scan findings changed",
};

export function MCPDiscoveryHistory({
  serverID,
  latest,
  approved,
}: {
  serverID: string;
  latest?: number;
  approved?: number;
}) {
  const [diff, setDiff] = useState<Diff | null>(null);
  const [snapshots, setSnapshots] = useState<Snapshot[]>([]);
  const [revisions, setRevisions] = useState<Revision[]>([]);
  const [message, setMessage] = useState("");
  useEffect(() => {
    let live = true;
    const base = `/mcp/managed-servers/${encodeURIComponent(serverID)}`;
    Promise.all([
      latest
        ? api<Diff>(
            // Pinned to the snapshots on screen, so the reviewer sees the
            // diff of exactly what Approve sends.
            `${base}/snapshots/diff?to=${latest}${approved ? `&from=${approved}` : ""}`,
          )
        : Promise.resolve(null as Diff | null),
      api<{ data: Snapshot[] }>(`${base}/snapshots?limit=10`),
      api<{ data: Revision[] }>(`${base}/grant-revisions?limit=10`),
    ])
      .then(([d, s, r]) => {
        if (!live) return;
        setDiff(d);
        setSnapshots(s.data);
        setRevisions(r.data);
      })
      .catch((e) => live && setMessage((e as Error).message));
    return () => {
      live = false;
    };
  }, [serverID, latest, approved]);
  return (
    <section className="mcp-history" aria-label="Discovery history">
      <h4>
        {diff?.from
          ? `Changes since approved snapshot #${diff.from}`
          : "First review: no approved snapshot to compare"}
      </h4>
      {message && <small className="status-off">{message}</small>}
      {diff && diff.from !== undefined && (
        <>
          {diff.changes.length === 0 ? (
            <small>No tool changed ({diff.unchanged} unchanged).</small>
          ) : (
            <ul className="mcp-history-changes">
              {diff.changes.map((c) => (
                <li key={c.name}>
                  <code>{c.name}</code> · {changeLabel[c.change]}
                  {c.findings?.length
                    ? ` · scan findings: ${c.findings.join(", ")}`
                    : ""}
                  {diff.affected_approvals.includes(c.name) &&
                    " · approved tool, quarantined until re-approved"}
                </li>
              ))}
            </ul>
          )}
          <small>
            Approving sends snapshot #{diff.from} as the reviewed base; the
            gateway refuses it if the approved snapshot changed meanwhile.
          </small>
        </>
      )}
      {snapshots.length > 0 && (
        <details>
          <summary>Snapshot lineage ({snapshots.length})</summary>
          <ul className="mcp-history-changes">
            {snapshots.map((s) => (
              <li key={s.id}>
                #{s.id} · {time(s.captured_at)} · {s.source}
                {s.parent_id ? ` from #${s.parent_id}` : ""} · {s.tools} tools
                {s.unsupported ? `, ${s.unsupported} not validated` : ""}
                {s.approved ? " · approved" : ""}
              </li>
            ))}
          </ul>
        </details>
      )}
      {revisions.length > 0 && (
        <details>
          <summary>Grant revisions ({revisions.length})</summary>
          <ul className="mcp-history-changes">
            {revisions.map((r) => (
              <li key={r.revision}>
                Revision {r.revision} · {time(r.created_at)} · {r.actor} ·
                {r.reason === "approve"
                  ? ` snapshot #${r.snapshot_id}`
                  : ` ${r.reason}: approvals dropped`}
                {r.base_snapshot_id ? ` (base #${r.base_snapshot_id})` : ""} ·{" "}
                {r.previous.length} → {r.approvals.length} approved tools
              </li>
            ))}
          </ul>
        </details>
      )}
    </section>
  );
}
