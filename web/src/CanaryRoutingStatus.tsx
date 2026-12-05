export type CanaryAliasStatus = {
  alias: string;
  enabled: boolean;
  target: number;
  percent: number;
  effective_percent: number;
  sticky: "key" | "session" | "request";
  header?: string;
  stable_requests: number;
  stable_failures: number;
  canary_requests: number;
  canary_failures: number;
  window_outcomes: number;
  window_failures: number;
  window_latency_ms: number | null;
  auto_rollback: boolean;
  rolled_back: boolean;
  rolled_back_at?: string;
  rollback_reason?: "error_rate" | "latency";
  rollback_stored?: string;
  shadow?: {
    target: number;
    enabled: boolean;
    percent: number;
    max_concurrency: number;
    in_flight: number;
    sent: number;
    completed: number;
    failed: number;
    dropped: number;
  };
};

const reasons: Record<string, string> = {
  error_rate: "error rate over its threshold",
  latency: "latency over its threshold",
};

/** Canary split, rollback and shadow copies on the answering
 * replica. */
export function CanaryRoutingStatus({ items }: { items: CanaryAliasStatus[] }) {
  return (
    <section aria-label="Canary routing">
      <h4>Canary routing</h4>
      {!items.length && (
        <p className="list-empty">No alias declares a canary policy.</p>
      )}
      {items.map((row) => (
        <div className="setting-row" key={row.alias}>
          <div>
            <strong>
              {row.alias} · target #{row.target} · {row.effective_percent}% of{" "}
              {row.percent}% · sticky by {row.sticky}
              {row.header ? ` ${row.header}` : ""}
            </strong>
            <small>
              Stable {row.stable_requests} ({row.stable_failures} failed) ·
              canary {row.canary_requests} ({row.canary_failures} failed) · in
              window {row.window_outcomes} ({row.window_failures} failed
              {row.window_latency_ms !== null
                ? `, ${Math.round(row.window_latency_ms)}ms mean`
                : ""}
              )
            </small>
            {row.rolled_back && (
              <small role="status">
                Rolled back: {reasons[row.rollback_reason || ""] || "threshold"}
                {row.rollback_stored === "stored"
                  ? " · saved as a routing version"
                  : " · on this replica"}
              </small>
            )}
            {row.shadow && (
              <small>
                Shadow #{row.shadow.target}
                {row.shadow.enabled ? "" : " (disabled)"} · {row.shadow.sent}{" "}
                sent · {row.shadow.completed} answered · {row.shadow.failed}{" "}
                failed · {row.shadow.dropped} dropped · {row.shadow.in_flight}/
                {row.shadow.max_concurrency} in flight
              </small>
            )}
          </div>
        </div>
      ))}
    </section>
  );
}
