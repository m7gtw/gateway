import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { useEffect, useRef, useState } from "react";
import { api, type Config } from "./api";
import "./recycleBin.css";

type Tombstone = {
  kind: "key" | "team" | "workload" | "user";
  id: string;
  name: string;
  team_id?: string;
  deleted_at: string;
  deleted_by?: string;
  request_id?: string;
  // Trash_restore: the end of the restore window, when restorable.
  restorable_until?: string;
};
type Page = {
  items: Tombstone[];
  has_more: boolean;
  next_offset: number;
  restore: boolean;
  // The trash block under its own name.
  trash?: { retention_days: number };
};

export function RecycleBinPage({
  config,
  csrf = "",
}: {
  config: Config;
  csrf?: string;
}) {
  const teamNames = useTeamNames();
  const [kind, setKind] = useState("");
  const [items, setItems] = useState<Tombstone[]>([]);
  const [more, setMore] = useState(false);
  const [offset, setOffset] = useState(0);
  const [message, setMessage] = useState("");
  const [restoreError, setRestoreError] = useState<{
    id: string;
    kind: Tombstone["kind"];
    text: string;
  }>();
  const [restorable, setRestorable] = useState(false);
  const [retentionDays, setRetentionDays] = useState(0);
  const [secret, setSecret] = useState<{ id: string; value: string } | null>(
    null,
  );
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  async function restore(v: Tombstone) {
    if (
      !window.confirm(
        v.kind === "key"
          ? `Restore key ${v.id}? It gets a new secret; the old one never works again.`
          : `Restore ${v.kind} ${v.id}?`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    setRestoreError(undefined);
    try {
      const out = await api<{ secret?: string } | undefined>(
        `/recycle-bin/${v.kind}/${encodeURIComponent(v.id)}/restore`,
        { method: "POST" },
        csrf,
      );
      if (out?.secret) setSecret({ id: v.id, value: out.secret });
      setMessage(`${v.kind} ${v.id} restored.`);
      await load(0);
    } catch (e) {
      setRestoreError({ id: v.id, kind: v.kind, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  }
  async function load(nextOffset: number) {
    const id = ++request.current;
    try {
      const page = await api<Page>(
        `/recycle-bin?limit=50&offset=${nextOffset}${kind ? `&kind=${kind}` : ""}`,
      );
      if (id !== request.current) return;
      setItems((prev) => (nextOffset ? [...prev, ...page.items] : page.items));
      setMore(page.has_more);
      setOffset(page.next_offset);
      setRestorable(page.restore);
      setRetentionDays(page.trash?.retention_days ?? 0);
    } catch (e) {
      if (id === request.current) setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load(0);
  }, [kind, config.version]);
  return (
    <div className="recycle-bin-page">
      <div className="page-heading compact">
        <div>
          <PageTitle title="Recycle bin">
            Deleted keys, teams and workloads and disabled console users, with
            who did it and the request ID to follow in the audit.{" "}
            {restorable
              ? "Inside the restore window an administrator can restore a key, team or user; a restored key always gets a new secret."
              : "Read-only: restoring would silently re-grant access, so recreate instead."}
            {retentionDays
              ? ` Tombstones are kept ${retentionDays} days (trash.retention_days).`
              : ""}
          </PageTitle>
        </div>
      </div>
      <div
        className="list-toolbar recycle-filters"
        role="search"
        aria-label="Deleted item filters"
      >
        <select
          aria-label="Deleted kind"
          className="recycle-filter"
          value={kind}
          onChange={(e) => setKind(e.target.value)}
        >
          <option value="">All kinds</option>
          <option value="key">Keys</option>
          <option value="team">Teams</option>
          <option value="workload">Workloads</option>
          <option value="user">Console users</option>
        </select>
      </div>
      {message && <div className="identity-message">{message}</div>}
      {secret && (
        <div className="identity-message" role="status">
          New secret for {secret.id}, shown once: <code>{secret.value}</code>
        </div>
      )}
      {!items.length ? (
        <p data-records>Nothing deleted.</p>
      ) : (
        <div
          className="panel identity-list"
          aria-label="Deleted items"
          data-records
        >
          <div className="identity-list-head">
            <span>ITEM</span>
            <span>DELETED</span>
            <span>REQUEST</span>
            <span>STATUS</span>
            <span>ACTIONS</span>
          </div>
          {items.map((v) => (
            <div className="identity-row" key={v.kind + v.id}>
              <div>
                <strong title={v.id}>{v.name}</strong>
                <small>
                  {v.kind}
                  {v.team_id && (
                    <>
                      {" "}
                      ·{" "}
                      <span title={v.team_id}>
                        {teamNames[v.team_id] ?? v.team_id}
                      </span>
                    </>
                  )}
                </small>
                {restoreError?.id === v.id && restoreError.kind === v.kind && (
                  <small role="alert">{restoreError.text}</small>
                )}
              </div>
              <div>
                {new Date(v.deleted_at).toLocaleString()}
                <small>{v.deleted_by || "Unknown"}</small>
              </div>
              <span className="identity-scopes">
                <code>{v.request_id || "—"}</code>
              </span>
              <span
                className={
                  restorable && v.restorable_until ? "status-on" : "status-off"
                }
              >
                {restorable && v.restorable_until ? "Restorable" : "Deleted"}
              </span>
              <RowMenu label={`Manage ${v.name}`}>
                {restorable && v.restorable_until && (
                  <button
                    className="identity-button"
                    disabled={busy}
                    aria-label={`Restore ${v.kind} ${v.id}`}
                    title={`Restorable until ${new Date(v.restorable_until).toLocaleString()}`}
                    onClick={() => void restore(v)}
                  >
                    Restore
                  </button>
                )}
              </RowMenu>
            </div>
          ))}
        </div>
      )}
      {more && (
        <div className="identity-actions">
          <button className="identity-button" onClick={() => void load(offset)}>
            Load more
          </button>
        </div>
      )}
    </div>
  );
}
