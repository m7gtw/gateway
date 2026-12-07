// The Agent evaluation scorecard's model, without a browser: how a
// target's metrics state reads. Only "complete" says the figures are
// final; every other state names why they are not.

export type MetricsState = "complete" | "pending" | "incomplete" | "unverified";

export type TargetMetrics = {
  metrics_state: string;
  pending_calls: number;
  missing: number;
};

/** The state in a few words, for the scorecard's Metrics column. */
export function metricsStateLabel(t: TargetMetrics): string {
  switch (t.metrics_state) {
    case "complete":
      return "Complete";
    case "pending":
      return `Pending: ${t.pending_calls} ${t.pending_calls === 1 ? "call" : "calls"} not in the ledger yet`;
    case "unverified":
      return "Unverified: durable usage is off";
    default:
      return t.missing > 0
        ? `Incomplete: ${t.missing} ${t.missing === 1 ? "trial" : "trials"} missing`
        : "Incomplete";
  }
}

/** What the state means for the figures of the row, as its tooltip. */
export function metricsStateTitle(t: TargetMetrics): string {
  switch (t.metrics_state) {
    case "complete":
      return "Every trial is recorded and every call of every trial is in the ledger";
    case "pending":
      return "The gateway answered these calls and is still writing them to the ledger: the calls, tokens and costs of this row will grow";
    case "unverified":
      return "Nothing is known to be missing, but with durable_usage off the gateway records no call before its ledger row, so it cannot tell that every call is in";
    default:
      return "A trial is missing, a verdict has no call in the ledger, or a cost is unknown or partial";
  }
}
