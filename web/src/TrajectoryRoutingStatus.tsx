export type TrajectoryAliasStatus = {
  alias: string;
  header: string;
  ttl_seconds: number;
  max_entries: number;
  escalation_turns: number;
  min_cheaper_turns: number;
  sessions: number;
  holds_active: number;
  stateless_requests: number;
  evictions: number;
  expired: number;
  tiers: string[];
  sessions_by_tier: number[];
};

function lifetime(seconds: number) {
  if (seconds % 3600 === 0) return `${seconds / 3600}h`;
  if (seconds % 60 === 0) return `${seconds / 60}m`;
  return `${seconds}s`;
}

/** Sessions of trajectory routing on the answering replica. */
export function TrajectoryRoutingStatus({
  items,
}: {
  items: TrajectoryAliasStatus[];
}) {
  return (
    <section aria-label="Tool-aware routing sessions">
      <h4>Tool-aware routing sessions</h4>
      {!items.length && (
        <p className="list-empty">No alias uses the trajectory strategy.</p>
      )}
      {items.map((alias) => (
        <div className="setting-row" key={alias.alias}>
          <div>
            <strong>
              {alias.alias} · session header {alias.header} · {alias.sessions}/
              {alias.max_entries} sessions · {alias.holds_active} held ·
              lifetime {lifetime(alias.ttl_seconds)}
            </strong>
            <small>
              {alias.tiers
                .map((tier, i) => `${tier} ${alias.sessions_by_tier[i] ?? 0}`)
                .join(" · ")}{" "}
              · hold {alias.escalation_turns} turns after moving up,{" "}
              {alias.min_cheaper_turns} on a cheaper tier ·{" "}
              {alias.stateless_requests} requests without a session (not held) ·{" "}
              {alias.evictions} evicted · {alias.expired} expired
            </small>
          </div>
        </div>
      ))}
    </section>
  );
}
