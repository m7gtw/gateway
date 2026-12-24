import { Help } from "./Help";
import { validManagedInteger } from "./managedPolicy.ts";
export type LatencyAliasStatus = {
  alias: string;
  capability: string;
  max_age: string;
  probe_every: number;
  selections: number;
  targets: {
    index: number;
    provider_id: string;
    model_id: string;
    known: boolean;
    header_latency_ms: number | null;
    observed_at: string | null;
    samples: number;
    selected: number;
  }[];
};
const count = (n: unknown) =>
  typeof n === "number" && Number.isSafeInteger(n) && n >= 0;
export function validLatencyStatus(
  value: unknown,
): value is LatencyAliasStatus[] | undefined {
  if (value === undefined) return true;
  if (!Array.isArray(value) || value.length > 4096) return false;
  let targets = 0;
  return value.every((row) => {
    if (
      !row ||
      typeof row.alias !== "string" ||
      typeof row.capability !== "string" ||
      typeof row.max_age !== "string" ||
      !count(row.selections) ||
      !count(row.probe_every) ||
      !validManagedInteger(
        "models[].latency_routing.probe_every",
        row.probe_every,
      ) ||
      !Array.isArray(row.targets)
    )
      return false;
    targets += row.targets.length;
    if (targets > 16384) return false;
    return row.targets.every(
      (t: LatencyAliasStatus["targets"][number]) =>
        t &&
        count(t.index) &&
        typeof t.provider_id === "string" &&
        typeof t.model_id === "string" &&
        count(t.samples) &&
        count(t.selected) &&
        typeof t.known === "boolean" &&
        (t.known
          ? typeof t.header_latency_ms === "number" &&
            Number.isFinite(t.header_latency_ms) &&
            t.header_latency_ms >= 0 &&
            typeof t.observed_at === "string" &&
            Number.isFinite(Date.parse(t.observed_at))
          : t.header_latency_ms === null && t.observed_at === null),
    );
  });
}
export function LatencyRoutingStatus({
  items,
}: {
  items: LatencyAliasStatus[];
}) {
  return (
    <section
      aria-label="Passive latency observations"
      className="latency-status"
    >
      <h3 aria-label="Passive latency observations">
        Passive latency observations
        <Help>
          EWMA of time to response headers; excludes gateway queues, body
          duration and TTFT. Unknown or expired samples are not zero. Failed
          sends include a 30s penalty. Each replica learns independently.
        </Help>
      </h3>

      {!items.length ? (
        <p className="list-empty">
          No latency policy configured for an eligible alias.
        </p>
      ) : (
        <div className="settings-list">
          {items.map((row) => (
            <div className="setting-row" key={row.alias + ":" + row.capability}>
              <div>
                <strong>
                  {row.alias} · {row.capability}
                </strong>
                <small>
                  Age limit {row.max_age} · normal-request probe every{" "}
                  {row.probe_every} selections · {row.selections} selections
                </small>
                {row.targets.map((target) => (
                  <small key={target.index}>
                    {target.provider_id} / {target.model_id} ·{" "}
                    {target.known
                      ? `${target.header_latency_ms!.toFixed(1)} ms header score`
                      : "Unknown or expired header score"}{" "}
                    · {target.samples} observed sends · {target.selected}{" "}
                    primary selections
                    {target.observed_at
                      ? ` · observed ${new Date(target.observed_at).toLocaleString()}`
                      : ""}
                  </small>
                ))}
              </div>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
