export type AffinityAliasStatus = {
  alias: string;
  mode: "session" | "key";
  header?: string;
  ttl_seconds: number;
  max_entries: number;
  entries: number;
  hits: number;
  misses: number;
  moves: number;
  evictions: number;
  expired: number;
};

function lifetime(seconds: number): string {
  if (seconds % 3600 === 0) return `${seconds / 3600}h`;
  if (seconds % 60 === 0) return `${seconds / 60}m`;
  return `${seconds}s`;
}

/** Routing affinity pins on the answering replica. */
export function AffinityRoutingStatus({
  items,
}: {
  items: AffinityAliasStatus[];
}) {
  return (
    <section aria-label="Routing affinity pins">
      <h4>Routing affinity pins</h4>
      {!items.length && (
        <p className="list-empty">No alias declares an affinity policy.</p>
      )}
      {items.map((alias) => (
        <div className="setting-row" key={alias.alias}>
          <div>
            <strong>
              {alias.alias} · by{" "}
              {alias.mode === "session"
                ? `session header ${alias.header || ""}`
                : "API key"}{" "}
              · {alias.entries}/{alias.max_entries} pins · lifetime{" "}
              {lifetime(alias.ttl_seconds)}
            </strong>
            <small>
              {alias.hits} answered by the pinned target · {alias.misses}{" "}
              without a pin · {alias.moves} moved · {alias.evictions} evicted ·{" "}
              {alias.expired} expired
            </small>
          </div>
        </div>
      ))}
    </section>
  );
}
