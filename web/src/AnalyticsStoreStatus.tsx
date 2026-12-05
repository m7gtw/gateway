import { useEffect, useState } from "react";
import { api, number, type Config } from "./api";
import { featureAvailable } from "./featureAccess";

export type AnalyticsStoreReport = {
  configured: boolean;
  // The analytics_store.engine value; absent while the block names
  // none, and from an older replica.
  engine?: string;
  state: string;
  // Read defensively: a partial answer must not break the Usage page.
  purposes?: { analytics: boolean; request_logs: boolean };
  max_lag_seconds: number;
  lag_seconds?: number | null;
  reachable?: boolean;
  error_class?: string;
  copy?: {
    enabled: boolean;
    reset_pending: boolean;
    pending_rows: number;
    pending_rows_capped: boolean;
    open_gaps: number;
    oldest_gap_seconds?: number;
    pending_changes: number;
    copied_total: number;
    resets: number;
    last_error?: string;
    last_pass_at?: string;
  };
  settings?: {
    database: string;
    tls_mode: string;
    // analytics_store.copy.*, effective durations as Go prints them; absent
    // on an older replica.
    copy?: {
      batch_size: number;
      interval: string;
      gap_grace: string;
      max_lag: string;
    };
    // How long the copy keeps spans (analytics_store_spans).
    spans_retention_days?: number;
  };
};

// The store that answered one report: the analytics store, or PostgreSQL and
// why it did not use the analytics store.
export type ReadSource = {
  source: "clickhouse" | "postgresql";
  fallback_reason?: string;
  lag_seconds?: number;
};

const states: Record<string, string> = {
  not_configured: "Not configured",
  off: "Off",
  copying: "Copying (reads use PostgreSQL)",
  unreachable: "Unreachable (reads use PostgreSQL)",
  behind: "Behind (reads use PostgreSQL)",
  current: "Current",
};

const reasons: Record<string, string> = {
  disabled: "the analytics store purpose is off",
  not_configured: "the analytics store is not configured",
  copying: "the copy is still filling",
  behind: "the copy is behind",
  unavailable: "the analytics store did not answer",
  unsupported_filter: "a filter only PostgreSQL answers",
  not_found: "the request is not copied yet",
};

export function lagText(seconds?: number | null): string {
  if (seconds == null || !Number.isFinite(seconds)) return "unknown";
  if (seconds < 1) return "under 1 s";
  if (seconds < 120) return `${Math.round(seconds)} s`;
  if (seconds < 7200) return `${Math.round(seconds / 60)} min`;
  return `${Math.round(seconds / 3600)} h`;
}

// ReadSourceNote names the store a report came from.
export function ReadSourceNote({ source }: { source?: ReadSource }) {
  if (!source) return null;
  const label =
    source.source === "clickhouse"
      ? `Answered by ClickHouse · copy lag ${lagText(source.lag_seconds)}`
      : `Answered by PostgreSQL${source.fallback_reason && reasons[source.fallback_reason] ? ` · ${reasons[source.fallback_reason]}` : ""}`;
  return (
    <small className="read-source" data-source={source.source}>
      {label}
    </small>
  );
}

// AnalyticsStoreStatus shows the analytics store copy: where reads go, its lag
// and, for deployment-wide roles, its backlog and last error.
export function AnalyticsStoreStatus({ config }: { config: Config }) {
  const [report, setReport] = useState<AnalyticsStoreReport | null>(null);
  const [error, setError] = useState("");
  const shown =
    featureAvailable(config, "analytics_store_usage") ||
    featureAvailable(config, "analytics_store_request_logs");
  useEffect(() => {
    if (!shown) return;
    let live = true;
    api<AnalyticsStoreReport>("/analytics-store")
      .then((r) => live && setReport(r))
      .catch((e) => live && setError((e as Error).message));
    return () => {
      live = false;
    };
  }, [shown, config.version]);
  if (!shown) return null;
  if (error)
    return (
      <div className="identity-message" role="alert">
        {error}
      </div>
    );
  if (!report) return null;
  const copy = report.copy;
  // The engine is a value shown beside the function's name; an
  // answer without it (an older replica) still renders.
  const engine = report.engine || "";
  const store = engine || "Analytics store";
  return (
    <section className="panel analytics-store" aria-label="Analytics store">
      <div className="panel-head">
        <h3>Analytics store{engine ? ` · ${engine}` : ""}</h3>
        <small data-state={report.state}>
          {states[report.state] ?? "Unknown"} · lag{" "}
          {lagText(report.lag_seconds)} (reads use PostgreSQL past{" "}
          {lagText(report.max_lag_seconds)})
        </small>
      </div>
      <dl className="analytics-store-facts">
        <dt>Usage analytics</dt>
        <dd>{report.purposes?.analytics ? store : "PostgreSQL"}</dd>
        <dt>Request logs</dt>
        <dd>{report.purposes?.request_logs ? store : "PostgreSQL"}</dd>
        {copy && (
          <>
            <dt>Waiting to copy</dt>
            <dd>
              {number(copy.pending_rows)}
              {copy.pending_rows_capped ? "+" : ""} events ·{" "}
              {number(copy.pending_changes)} changes · {number(copy.open_gaps)}{" "}
              open gaps
              {copy.oldest_gap_seconds != null
                ? ` (oldest ${lagText(copy.oldest_gap_seconds)})`
                : ""}
            </dd>
            <dt>Copied</dt>
            <dd>
              {number(copy.copied_total)} events · {number(copy.resets)} full
              copies
            </dd>
          </>
        )}
        {report.error_class && (
          <>
            <dt>Last error</dt>
            <dd role="status">{report.error_class}</dd>
          </>
        )}
        {copy?.last_error && copy.last_error !== report.error_class && (
          <>
            <dt>Last copy error</dt>
            <dd>{copy.last_error}</dd>
          </>
        )}
        {report.settings && (
          <>
            <dt>Database</dt>
            <dd>
              {report.settings.database} · TLS {report.settings.tls_mode}
            </dd>
            {report.settings.copy && (
              <>
                <dt>Copy settings</dt>
                <dd>
                  Up to {number(report.settings.copy.batch_size)} events per
                  pass, a pause of {report.settings.copy.interval} once caught
                  up, an open gap stuck after {report.settings.copy.gap_grace},
                  reads fall back past {report.settings.copy.max_lag} of lag
                  (analytics_store.copy; restart required to change)
                </dd>
              </>
            )}
            {report.settings.spans_retention_days !== undefined && (
              <>
                <dt>Copied spans kept</dt>
                <dd>
                  {report.settings.spans_retention_days} days
                  (analytics_store.spans_retention_days; restart required to
                  change)
                </dd>
              </>
            )}
          </>
        )}
      </dl>
    </section>
  );
}
