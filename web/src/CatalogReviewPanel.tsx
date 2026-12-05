import { useEffect, useState } from "react";
import { api, can, getConfig, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import "./controlLifecycle.css";

// Catalog review (catalog_review): imported catalog data is a draft
// with a diff; nothing takes effect until an administrator approves it.

type Entry = {
  entry: number;
  kind: "price" | "model";
  change: "new" | "changed" | "removed";
  provider_id: string;
  model_id: string;
  input_per_million?: string;
  output_per_million?: string;
  previous_input_per_million?: string;
  previous_output_per_million?: string;
  decision: "pending" | "approved" | "rejected" | "superseded";
  decided_by?: string;
};
type Draft = {
  id: string;
  source: string;
  source_url: string;
  fetched_at?: string;
  status: "open" | "closed" | "superseded";
  entries: number;
  pending: number;
  created_at: string;
  created_by: string;
  items?: Entry[];
};
type ArchiveRow = {
  id: number;
  kind: string;
  provider_id: string;
  model_id: string;
  input_per_million?: string;
  output_per_million?: string;
  effective_from: string;
  effective_to?: string;
  state: "current" | "scheduled" | "archived";
  source: string;
  approved_by: string;
};

const sources = [
  ["modelsdev", "models.dev"],
  ["cost_map", "Community cost map"],
  ["openrouter", "OpenRouter"],
  ["deepinfra", "DeepInfra"],
];

function rate(input?: string, output?: string) {
  if (!input && !output) return "—";
  return `${input ?? "?"} / ${output ?? "?"}`;
}

export function CatalogReviewPanel({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: (c: Config) => void;
}) {
  const writable = can(config, "prices:manage");
  const [drafts, setDrafts] = useState<Draft[]>([]);
  const [open, setOpen] = useState<Draft | null>(null);
  const [selected, setSelected] = useState<Set<number>>(new Set());
  const [archive, setArchive] = useState<ArchiveRow[] | null>(null);
  const [source, setSource] = useState("modelsdev");
  const [effective, setEffective] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [refresh, setRefresh] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    setBusy(true);
    setError("");
    void api<{ data: Draft[] }>("/catalog/drafts?limit=20", {
      signal: controller.signal,
    })
      .then((r) => setDrafts(r.data))
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      })
      .finally(() => {
        if (!controller.signal.aborted) setBusy(false);
      });
    return () => controller.abort();
  }, [refresh, config.version]);
  async function run<T>(work: () => Promise<T>) {
    setBusy(true);
    setError("");
    try {
      return await work();
    } catch (e) {
      setError((e as Error).message);
      return undefined;
    } finally {
      setBusy(false);
    }
  }
  async function show(id: string) {
    const draft = await run(() => api<Draft>(`/catalog/drafts/${id}`));
    if (draft) {
      setOpen(draft);
      setSelected(new Set());
    }
  }
  async function importDraft() {
    const draft = await run(() =>
      api<Draft>(
        "/catalog/drafts",
        { method: "POST", body: JSON.stringify({ source }) },
        csrf,
      ),
    );
    if (draft) {
      setOpen(draft);
      setSelected(new Set());
      setRefresh((n) => n + 1);
    }
  }
  async function decide(kind: "approve" | "reject", all: boolean) {
    if (!open) return;
    const body: Record<string, unknown> = all
      ? { [`${kind}_all`]: true }
      : { [kind]: [...selected] };
    if (kind === "approve" && effective) {
      body.effective_from = new Date(effective).toISOString();
    }
    const r = await run(() =>
      api<{ draft: Draft }>(
        `/catalog/drafts/${open.id}/decisions`,
        { method: "POST", body: JSON.stringify(body) },
        csrf,
      ),
    );
    if (r) {
      setOpen(r.draft);
      setSelected(new Set());
      setRefresh((n) => n + 1);
      if (kind === "approve") onChanged(await getConfig());
    }
  }
  async function loadArchive() {
    const r = await run(() =>
      api<{ data: ArchiveRow[] }>("/catalog/archive?limit=50"),
    );
    if (r) setArchive(r.data);
  }
  const pending = open?.items?.filter((e) => e.decision === "pending") ?? [];
  return (
    <InsightPanel
      title="Catalog review"
      description="Catalog prices and wildcard models take effect only after you approve them. Import a catalog or a connection's model list as a draft, review the diff and approve entries into the append-only archive, now or from a future date."
      action="Reload"
      loading={busy}
      onRefresh={() => setRefresh((n) => n + 1)}
    >
      {error && (
        <p role="alert" className="insight-error">
          {error}
        </p>
      )}
      {writable && (
        <div className="lifecycle-actions">
          <label>
            Source
            <select
              value={source}
              onChange={(e) => setSource(e.target.value)}
              aria-label="Catalog source"
            >
              {sources.map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
              {config.providers.map((p) => (
                <option key={p.id} value={`provider:${p.id}`}>
                  Model list of {p.id}
                </option>
              ))}
            </select>
          </label>
          <button
            className="identity-button"
            disabled={busy}
            onClick={() => void importDraft()}
          >
            Import as draft
          </button>
          <button
            className="identity-button"
            disabled={busy}
            onClick={() => void loadArchive()}
          >
            Price archive
          </button>
        </div>
      )}
      {!writable && (
        <div className="lifecycle-actions">
          <button
            className="identity-button"
            disabled={busy}
            onClick={() => void loadArchive()}
          >
            Price archive
          </button>
        </div>
      )}
      {drafts.length === 0 && !busy && (
        <p className="insight-meta">No drafts yet.</p>
      )}
      {drafts.length > 0 && (
        <div className="lifecycle-scroll">
          <table className="lifecycle-table">
            <caption className="lifecycle-hidden">Catalog drafts</caption>
            <thead>
              <tr>
                <th>Source</th>
                <th>Status</th>
                <th>Changes</th>
                <th>Imported</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {drafts.map((d) => (
                <tr key={d.id}>
                  <td>{d.source}</td>
                  <td>{d.status}</td>
                  <td>
                    {d.entries} ({d.pending} pending)
                  </td>
                  <td>{new Date(d.created_at).toLocaleString()}</td>
                  <td>
                    <button
                      className="identity-button"
                      disabled={busy}
                      onClick={() => void show(d.id)}
                    >
                      Review
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {open && (
        <section aria-label="Draft diff" className="lifecycle-section">
          <p className="insight-meta">
            Draft {open.id} · {open.source} · {open.status}
            {open.fetched_at &&
              ` · fetched ${new Date(open.fetched_at).toLocaleString()}`}
          </p>
          {!open.items?.length && (
            <p className="insight-meta">Nothing changed since the archive.</p>
          )}
          {!!open.items?.length && (
            <div className="lifecycle-scroll">
              <table className="lifecycle-table">
                <caption className="lifecycle-hidden">Draft entries</caption>
                <thead>
                  <tr>
                    <th />
                    <th>Change</th>
                    <th>Connection</th>
                    <th>Model</th>
                    <th>Previous (USD/1M in / out)</th>
                    <th>New (USD/1M in / out)</th>
                    <th>Decision</th>
                  </tr>
                </thead>
                <tbody>
                  {open.items.map((e) => (
                    <tr key={e.entry} data-change={e.change}>
                      <td>
                        {writable && e.decision === "pending" && (
                          <input
                            type="checkbox"
                            aria-label={`Select entry ${e.entry}`}
                            checked={selected.has(e.entry)}
                            onChange={(ev) => {
                              const next = new Set(selected);
                              if (ev.target.checked) next.add(e.entry);
                              else next.delete(e.entry);
                              setSelected(next);
                            }}
                          />
                        )}
                      </td>
                      <td>
                        {e.change} {e.kind}
                      </td>
                      <td>{e.provider_id}</td>
                      <td>{e.model_id}</td>
                      <td>
                        {e.kind === "price"
                          ? rate(
                              e.previous_input_per_million,
                              e.previous_output_per_million,
                            )
                          : e.change === "removed"
                            ? "routable"
                            : "—"}
                      </td>
                      <td>
                        {e.kind === "price"
                          ? e.change === "removed"
                            ? "unpriced"
                            : rate(e.input_per_million, e.output_per_million)
                          : e.change === "removed"
                            ? "not routable"
                            : "routable"}
                      </td>
                      <td>{e.decision}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {writable && open.status === "open" && pending.length > 0 && (
            <div className="lifecycle-actions">
              <label>
                Effective from (optional)
                <input
                  type="datetime-local"
                  value={effective}
                  onChange={(e) => setEffective(e.target.value)}
                />
              </label>
              <button
                className="identity-button"
                disabled={busy || selected.size === 0}
                onClick={() => void decide("approve", false)}
              >
                Approve selected
              </button>
              <button
                className="identity-button"
                disabled={busy || selected.size === 0}
                onClick={() => void decide("reject", false)}
              >
                Reject selected
              </button>
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => void decide("approve", true)}
              >
                Approve all
              </button>
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => void decide("reject", true)}
              >
                Reject all
              </button>
            </div>
          )}
        </section>
      )}
      {archive && (
        <section aria-label="Price archive" className="lifecycle-section">
          {archive.length === 0 && (
            <p className="insight-meta">The archive is empty.</p>
          )}
          {archive.length > 0 && (
            <div className="lifecycle-scroll">
              <table className="lifecycle-table">
                <caption className="lifecycle-hidden">Price archive</caption>
                <thead>
                  <tr>
                    <th>Connection</th>
                    <th>Model</th>
                    <th>Kind</th>
                    <th>USD/1M in / out</th>
                    <th>Effective</th>
                    <th>State</th>
                  </tr>
                </thead>
                <tbody>
                  {archive.map((row) => (
                    <tr key={row.id}>
                      <td>{row.provider_id}</td>
                      <td>{row.model_id}</td>
                      <td>{row.kind}</td>
                      <td>
                        {rate(row.input_per_million, row.output_per_million)}
                      </td>
                      <td>
                        {new Date(row.effective_from).toLocaleString()}
                        {row.effective_to
                          ? ` → ${new Date(row.effective_to).toLocaleString()}`
                          : ""}
                      </td>
                      <td>{row.state}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}
    </InsightPanel>
  );
}
