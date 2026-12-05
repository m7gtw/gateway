export type AdaptiveTargetStatus = {
  index: number;
  provider_id: string;
  model_id: string;
  outcomes: number;
  failures: number;
  failure_share: number;
  consecutive_failures: number;
  cooling_until: string | null;
  keys_exhausted: boolean;
  in_flight: number;
  header_latency_ms: number | null;
  selected: number;
  recovery_trial_until: string | null;
};
export type AdaptiveDecision = {
  at: string;
  target: number;
  reason: string;
  eligible: number;
  cooling: number;
};
export type AdaptiveAliasStatus = {
  alias: string;
  history: number;
  failure_threshold: number;
  cooldown: string;
  decisions: number;
  targets: AdaptiveTargetStatus[];
  recent_decisions: AdaptiveDecision[];
};

const reasons: Record<string, string> = {
  best_health: "best health",
  all_cooling: "every target cooling",
  recovery_trial: "recovery trial",
  unobserved: "not yet observed",
};

/** Passive provider/key health and recent decisions, per replica. */
export function AdaptiveRoutingStatus({
  items,
}: {
  items: AdaptiveAliasStatus[];
}) {
  return (
    <section aria-label="Adaptive routing observations">
      <h4>Adaptive routing observations</h4>
      {!items.length && (
        <p className="list-empty">
          No adaptive alias observed in this process.
        </p>
      )}
      {items.map((alias) => (
        <div className="setting-row" key={alias.alias}>
          <div>
            <strong>
              {alias.alias} · {alias.decisions} decisions · history{" "}
              {alias.history} · cooldown {alias.cooldown} after{" "}
              {alias.failure_threshold} failures
            </strong>
            {alias.targets.map((t) => (
              <small key={t.index}>
                {t.provider_id} / {t.model_id} · {t.failures}/{t.outcomes}{" "}
                failures
                {t.cooling_until ? ` · cooling until ${t.cooling_until}` : ""}
                {t.recovery_trial_until ? " · recovery trial" : ""}
                {t.keys_exhausted ? " · every key cooling" : ""} · {t.in_flight}{" "}
                in flight ·{" "}
                {t.header_latency_ms === null
                  ? "no latency sample"
                  : `${Math.round(t.header_latency_ms)} ms`}{" "}
                · first choice {t.selected}×
              </small>
            ))}
            {alias.recent_decisions.slice(0, 5).map((d, i) => (
              <small key={i}>
                {d.at}: target {d.target + 1} ({reasons[d.reason] || d.reason}
                ), {d.cooling}/{d.eligible} cooling
              </small>
            ))}
          </div>
        </div>
      ))}
    </section>
  );
}
