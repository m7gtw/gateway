// The configuration sync of the replica that answered the console's request
// (infrastructure.control_sync): how old the configuration it applies is,
// whether it refuses its data plane for that (stale), whether the last
// refresh was refused here, and how long an emergency stop engaged
// elsewhere takes to reach it.
export type ControlSyncView = {
  processInstanceId: string;
  interval: string;
  staleAfter: string;
  ageSeconds: number | null;
  stale: boolean;
  refreshRejected: boolean;
  failures: number;
  trips: number;
  stopCheckAgeSeconds: number | null;
  propagationBoundSeconds: number | null;
  lastStop: { delaySeconds: number; appliedAt: string } | null;
};

const seconds = (v: unknown): number | null =>
  typeof v === "number" && Number.isFinite(v) && v >= 0 ? v : null;
const count = (v: unknown): number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= 0 ? v : 0;

// Strict: anything else than the documented shape reads as unavailable.
export function readControlSync(value: unknown): ControlSyncView | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  const v = value as Record<string, unknown>;
  if (
    v.shared !== true ||
    typeof v.process_instance_id !== "string" ||
    !/^[a-f0-9]{32}$/.test(v.process_instance_id) ||
    typeof v.interval !== "string" ||
    typeof v.stale_after !== "string"
  )
    return null;
  let lastStop: ControlSyncView["lastStop"] = null;
  const stop = v.emergency_stop;
  if (stop && typeof stop === "object" && !Array.isArray(stop)) {
    const s = stop as Record<string, unknown>;
    const delay = seconds(s.delay_seconds);
    if (delay !== null && typeof s.applied_at === "string")
      lastStop = { delaySeconds: delay, appliedAt: s.applied_at };
  }
  return {
    processInstanceId: v.process_instance_id,
    interval: v.interval,
    staleAfter: v.stale_after,
    ageSeconds: seconds(v.age_seconds),
    stale: v.stale === true,
    refreshRejected: v.refresh_rejected === true,
    failures: count(v.failures),
    trips: count(v.trips),
    stopCheckAgeSeconds: seconds(v.stop_check_age_seconds),
    propagationBoundSeconds: seconds(v.propagation_bound_seconds),
    lastStop,
  };
}

export function formatSeconds(value: number | null): string {
  if (value === null) return "unknown";
  if (value < 10) return `${value.toFixed(1)} s`;
  if (value < 120) return `${Math.round(value)} s`;
  return `${Math.round(value / 60)} min`;
}
