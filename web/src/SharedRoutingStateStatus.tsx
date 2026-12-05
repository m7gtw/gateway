export type SharedRoutingState = {
  enabled: boolean;
  mode: "off" | "shared" | "local_fallback";
  reason?: string;
  replicas: number;
  last_sync_at: string | null;
  last_failure_at: string | null;
  consecutive_failures: number;
  pending_pins: number;
  sync_interval_ms: number;
  timeout_ms: number;
  replica_ttl_ms: number;
  syncs: number;
  failures: number;
  pins_written: number;
  pins_read: number;
  pins_dropped: number;
};

const reasons: Record<string, string> = {
  starting: "first cycle not finished",
  storage_unavailable: "no PostgreSQL store",
  store_error: "the store refused or was unreachable",
  store_timeout: "the store answered too slowly",
  stale: "last shared read is older than the replica lifetime",
};

/** Shared routing state of the answering replica. */
export function SharedRoutingStateStatus({
  state,
}: {
  state: SharedRoutingState | undefined;
}) {
  if (!state || typeof state.mode !== "string") return null;
  const shared = state.mode === "shared";
  return (
    <section aria-label="Shared routing state">
      <h4>Shared routing state</h4>
      <div className="setting-row">
        <div>
          <strong>
            {shared
              ? `Shared · ${state.replicas} other ${state.replicas === 1 ? "replica" : "replicas"}`
              : state.mode === "local_fallback"
                ? `Local fallback · ${reasons[state.reason || ""] || state.reason || "unknown"}`
                : "Off"}
          </strong>
          <small>
            Sync every {state.sync_interval_ms}ms · timeout {state.timeout_ms}ms
            · replicas count for {state.replica_ttl_ms / 1000}s
          </small>
          <small>
            Last sync {state.last_sync_at || "never"}
            {state.last_failure_at
              ? ` · last failure ${state.last_failure_at} (${state.consecutive_failures} in a row)`
              : ""}
          </small>
          <small>
            {state.syncs} syncs · {state.failures} failed · pins{" "}
            {state.pins_written} written, {state.pins_read} read,{" "}
            {state.pending_pins} pending, {state.pins_dropped} dropped
          </small>
        </div>
      </div>
    </section>
  );
}
