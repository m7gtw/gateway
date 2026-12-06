import { formatSeconds, readControlSync } from "./controlSync";

// One replica's configuration sync, in the infrastructure view. Each
// console request reaches one replica: this shows that one, named by its
// process id, so reloading may show another.
export function ControlSyncStatus({ value }: { value: unknown }) {
  const sync = readControlSync(value);
  if (!sync) return null;
  return (
    <div className="setting-row" aria-label="Configuration sync">
      <div>
        <strong>
          Configuration sync ·{" "}
          {sync.stale
            ? "Stale, refusing requests"
            : sync.refreshRejected
              ? "Last refresh refused"
              : "Current"}
        </strong>
        <small>
          Replica <code>{sync.processInstanceId}</code> · configuration age{" "}
          {formatSeconds(sync.ageSeconds)} · checked every {sync.interval} ·
          requests refused after {sync.staleAfter} without the database · failed{" "}
          {sync.failures} · over bound {sync.trips}
        </small>
        <small>
          Emergency stop checked {formatSeconds(sync.stopCheckAgeSeconds)} ago;
          a stop engaged on another replica now reaches this one within{" "}
          {formatSeconds(sync.propagationBoundSeconds)}.
          {sync.lastStop
            ? ` The last stop took ${formatSeconds(sync.lastStop.delaySeconds)} to arrive.`
            : ""}
        </small>
        {sync.stale ? (
          <p className="mfa-warning" role="note">
            This replica has not heard from the database for over{" "}
            {sync.staleAfter}: it keeps the last configuration it applied and
            answers inference, MCP and agent requests with 503 stale_config
            until one refresh succeeds. It stays ready, so clients get that 503
            with Retry-After. Check that it reaches the database
            (gateway_database_up).
          </p>
        ) : sync.refreshRejected ? (
          <p className="mfa-warning" role="note">
            The database answered, but this replica refused the configuration it
            read (configuration_refresh_rejected in its log; a value saved by a
            newer release, say). It keeps serving the last valid configuration
            and still hears the emergency stop.
          </p>
        ) : null}
      </div>
    </div>
  );
}
