import { PageTitle } from "./PageTitle";
import { useEffect, useState } from "react";
import { Clock3, Download, RefreshCw, Search } from "lucide-react";
import { FilterPanel } from "./FilterPanel";
import { api, type AuditPage } from "./api";
import { Empty } from "./components";
import {
  buildAuditQuery,
  defaultAuditFilters,
  type AuditFilters,
} from "./auditQuery";

export function AuditExplorerPage({ canExport }: { canExport: boolean }) {
  const [draft, setDraft] = useState<AuditFilters>(defaultAuditFilters);
  const [active, setActive] = useState<AuditFilters>(defaultAuditFilters);
  const [offset, setOffset] = useState(0);
  const [anchor, setAnchor] = useState(() => new Date());
  const [refresh, setRefresh] = useState(0);
  const [page, setPage] = useState<AuditPage | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [exporting, setExporting] = useState(false);
  const [exportNotice, setExportNotice] = useState("");
  function set<K extends keyof AuditFilters>(key: K, value: AuditFilters[K]) {
    setDraft((current) => ({ ...current, [key]: value }));
  }
  function apply() {
    setOffset(0);
    setAnchor(new Date());
    setActive({ ...draft });
    setRefresh((n) => n + 1);
  }
  async function exportCSV() {
    setExporting(true);
    setExportNotice("");
    try {
      const query = new URLSearchParams(buildAuditQuery(active, 0, anchor));
      query.delete("limit");
      query.delete("offset");
      const response = await fetch(`/api/v1/admin/audit/export?${query}`, {
        credentials: "same-origin",
      });
      if (!response.ok)
        throw new Error(`Export unavailable (${response.status})`);
      const url = URL.createObjectURL(await response.blob());
      const link = document.createElement("a");
      link.href = url;
      link.download = "m7gtw-audit.csv";
      document.body.appendChild(link);
      link.click();
      link.remove();
      window.setTimeout(() => URL.revokeObjectURL(url), 30_000);
      setExportNotice(
        response.headers.get("X-Export-Truncated") === "true"
          ? "Export limited to the first 10,000 matching changes."
          : "Filtered audit exported.",
      );
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setExporting(false);
    }
  }
  useEffect(() => {
    const controller = new AbortController();
    try {
      const query = buildAuditQuery(active, offset, anchor);
      setLoading(true);
      api<AuditPage>("/audit?" + query, { signal: controller.signal })
        .then((result) => {
          setPage(result);
          setError("");
        })
        .catch((cause) => {
          if (!controller.signal.aborted) setError((cause as Error).message);
        })
        .finally(() => {
          if (!controller.signal.aborted) setLoading(false);
        });
    } catch (cause) {
      setPage(null);
      setError((cause as Error).message);
    }
    return () => controller.abort();
  }, [active, offset, anchor, refresh]);
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / HISTORY</div>
          <PageTitle title="Administrative audit">
            Trace committed changes to keys, teams, users and routing by request
            ID.
          </PageTitle>
        </div>
        <div className="log-header-actions">
          {canExport && (
            <button
              className="secondary"
              disabled={exporting}
              onClick={() => void exportCSV()}
            >
              <Download size={15} /> {exporting ? "Exporting…" : "Export CSV"}
            </button>
          )}
          <button
            className="icon-button"
            title="Refresh audit"
            onClick={() => {
              setAnchor(new Date());
              setRefresh((n) => n + 1);
            }}
          >
            <RefreshCw size={18} className={loading ? "spinning" : ""} />
          </button>
        </div>
      </div>
      <FilterPanel
        className="log-filters audit-filters"
        label="Audit filters"
        active={
          (["request_id", "actor", "action", "target_id"] as const).filter(
            (key) => active[key],
          ).length
        }
        summary="Exact filters on committed audit events"
        onSubmit={apply}
      >
        <div className="log-filter-grid">
          <label>
            Time range
            <select
              aria-label="Audit time range"
              value={draft.range}
              onChange={(event) =>
                set("range", event.target.value as AuditFilters["range"])
              }
            >
              <option value="1h">Last hour</option>
              <option value="24h">Last 24 hours</option>
              <option value="7d">Last 7 days</option>
              <option value="30d">Last 30 days</option>
              <option value="custom">Custom range</option>
            </select>
          </label>
          {draft.range === "custom" && (
            <>
              <label>
                From
                <input
                  aria-label="Audit from"
                  type="datetime-local"
                  value={draft.from}
                  onChange={(event) => set("from", event.target.value)}
                />
              </label>
              <label>
                To
                <input
                  aria-label="Audit to"
                  type="datetime-local"
                  value={draft.to}
                  onChange={(event) => set("to", event.target.value)}
                />
              </label>
            </>
          )}
          {(["request_id", "actor", "action", "target_id"] as const).map(
            (name) => (
              <label key={name}>
                {
                  {
                    request_id: "Request ID",
                    actor: "Actor",
                    action: "Action",
                    target_id: "Target ID",
                  }[name]
                }
                <input
                  aria-label={
                    {
                      request_id: "Request ID",
                      actor: "Actor",
                      action: "Action",
                      target_id: "Target ID",
                    }[name]
                  }
                  value={draft[name]}
                  onChange={(event) => set(name, event.target.value)}
                  placeholder={`Any ${name.replace("_", " ")}`}
                />
              </label>
            ),
          )}
        </div>
        <div className="log-filter-actions">
          <button
            type="button"
            className="secondary"
            onClick={() => {
              setDraft(defaultAuditFilters);
              setActive(defaultAuditFilters);
              setOffset(0);
              setAnchor(new Date());
              setRefresh((n) => n + 1);
            }}
          >
            Reset
          </button>
          <button type="submit" className="primary">
            <Search size={15} /> Apply filters
          </button>
        </div>
      </FilterPanel>
      {error && (
        <div className="error-banner" role="alert">
          {error}
        </div>
      )}
      {exportNotice && (
        <p className="form-hint" role="status">
          {exportNotice}
        </p>
      )}
      <div className="panel activity-panel" data-records>
        <div className="panel-head">
          <div>
            <div className="eyebrow">RESULTS</div>
            <h3>Committed changes</h3>
          </div>
          <span className="subtle">
            {loading ? "Loading…" : `${page?.items.length || 0} on this page`}
          </span>
        </div>
        {page?.items.length ? (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>TIME</th>
                  <th>SOURCE</th>
                  <th>ACTION</th>
                  <th>TARGET</th>
                  <th>ACTOR</th>
                  <th>VERSION</th>
                  <th>REQUEST ID</th>
                </tr>
              </thead>
              <tbody>
                {page.items.map((item) => (
                  <tr
                    key={`${item.source}-${item.at}-${item.request_id}-${item.action}`}
                  >
                    <td title={item.at}>
                      {new Date(item.at).toLocaleString()}
                    </td>
                    <td>
                      <span className="model-tag">{item.source}</span>
                    </td>
                    <td className="strong-cell">{item.action}</td>
                    <td>
                      <code>{item.target_id}</code>
                    </td>
                    <td>{item.actor}</td>
                    <td>{item.version ?? "—"}</td>
                    <td>
                      <code title={item.request_id}>{item.request_id}</code>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty label="No administrative changes match this range" />
        )}
      </div>
      <div className="log-pagination">
        <span>
          <Clock3 size={14} /> Change metadata only · no credentials or payloads
        </span>
        <div>
          <button
            className="secondary"
            disabled={offset === 0 || loading}
            onClick={() => setOffset(Math.max(0, offset - 50))}
          >
            Previous
          </button>
          <span>Page {Math.floor(offset / 50) + 1}</span>
          <button
            className="secondary"
            disabled={!page?.has_more || loading}
            onClick={() => setOffset(page?.next_offset || 0)}
          >
            Next
          </button>
        </div>
      </div>
    </>
  );
}
