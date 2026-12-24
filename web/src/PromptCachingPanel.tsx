import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api } from "./api";

// Prompt caching: how much of each model's prompt the provider read
// from its cache, over the requests whose measurement split is proven.
// Low and falling hit rates are flagged; missed savings are priced per
// model, an upper bound, never with a blended rate.

type Group = {
  group: string;
  prompt_tokens: number;
  uncached_prompt_tokens: number;
  hit_rate: number | null;
  delta_points: number | null;
  low: boolean;
  regression: boolean;
  new: boolean;
  flagged: boolean;
  missed_savings_usd: number | null;
};
type View = {
  rules: {
    low_hit_rate: number;
    regression_points: number;
    min_prompt_tokens: number;
  };
  summary: {
    hit_rate: number | null;
    prompt_tokens: number;
    uncached_prompt_tokens: number;
    measured_requests: number;
    requests: number;
    flagged: number;
    regressions: number;
    missed_savings_usd: number | null;
    missed_unpriced_tokens: number;
  };
  groups: Group[];
  truncated?: boolean;
  note: string;
};

const pct = (v: number | null) =>
  v == null ? "—" : `${(v * 100).toFixed(1)}%`;
// Missed savings are often cents on a small window: three significant
// digits below a dollar, so $0.0114 does not read as $0.01.
const usd = (v: number | null) =>
  v == null
    ? "unknown"
    : v >= 1 || v === 0
      ? `$${v.toFixed(2)}`
      : `$${v.toPrecision(3)}`;
const count = (v: number) => v.toLocaleString("en-US");
const remembered = (): string => {
  try {
    return localStorage.getItem("promptCaching.low") || "20";
  } catch {
    return "20";
  }
};

export function PromptCachingPanel({
  from,
  to,
  team,
}: {
  from: string;
  to: string;
  team?: string;
}) {
  const [groupBy, setGroupBy] = useState("model");
  const [low, setLow] = useState(remembered);
  const [data, setData] = useState<View | null>(null);
  const [error, setError] = useState("");
  const [onlyFlagged, setOnlyFlagged] = useState(false);
  useEffect(() => {
    const threshold = Number(low);
    if (!(threshold > 0 && threshold <= 100)) return;
    try {
      localStorage.setItem("promptCaching.low", low);
    } catch {
      // The threshold is a convenience; nothing breaks without storage.
    }
    const q = new URLSearchParams({
      from,
      to,
      group_by: groupBy,
      low_hit_rate: String(threshold / 100),
    });
    if (team) q.set("team", team);
    let active = true;
    api<View>(`/prompt-cache?${q}`)
      .then((d) => active && (setData(d), setError("")))
      .catch((e: Error) => active && setError(e.message));
    return () => {
      active = false;
    };
  }, [from, to, team, groupBy, low]);
  if (error)
    return (
      <p className="insight-error" role="alert">
        Prompt caching unavailable: {error}
      </p>
    );
  if (!data) return <p className="muted">Loading prompt caching…</p>;
  const s = data.summary;
  const rows = onlyFlagged ? data.groups.filter((g) => g.flagged) : data.groups;
  return (
    <section className="panel insight-panel" aria-label="Prompt caching">
      <header className="insight-heading">
        <h2 aria-label="Prompt caching">
          Prompt caching
          <Help>
            Low: under {Math.round(data.rules.low_hit_rate * 100)}% with at
            least {count(data.rules.min_prompt_tokens)} prompt tokens. Falling:
            the second half of the period at least{" "}
            {Math.round(data.rules.regression_points * 100)} points below the
            first. To be notified, turn on the prompt-cache alert rules.
          </Help>
        </h2>
        <strong aria-label="Hit rate">{pct(s.hit_rate)} hit rate</strong>
      </header>
      <p className="insight-description">{data.note}</p>
      <div className="filter-row">
        <label>
          Group by
          <select value={groupBy} onChange={(e) => setGroupBy(e.target.value)}>
            <option value="model">Alias</option>
            <option value="requested_model">Requested model</option>
            <option value="key_id">Key</option>
            <option value="team">Team</option>
          </select>
        </label>
        <label>
          Low hit rate under (%)
          <input
            type="number"
            min={1}
            max={100}
            value={low}
            onChange={(e) => setLow(e.target.value)}
          />
        </label>
        <label>
          <input
            type="checkbox"
            checked={onlyFlagged}
            onChange={(e) => setOnlyFlagged(e.target.checked)}
          />
          Flagged only
        </label>
      </div>
      <div className="compliance-summary" aria-label="Prompt caching summary">
        <div>
          <span>Flagged</span>
          <strong>{s.flagged}</strong>
          <small>{s.regressions} with a falling hit rate</small>
        </div>
        <div>
          <span>Uncached prompt tokens</span>
          <strong>{count(s.uncached_prompt_tokens)}</strong>
          <small>of {count(s.prompt_tokens)} prompt tokens</small>
        </div>
        <div>
          <span>Missed savings, at most</span>
          <strong>{usd(s.missed_savings_usd)}</strong>
          <small>
            {s.missed_unpriced_tokens
              ? `${count(s.missed_unpriced_tokens)} tokens without a cache price`
              : "every model priced"}
          </small>
        </div>
        <div>
          <span>Measured requests</span>
          <strong>{count(s.measured_requests)}</strong>
          <small>of {count(s.requests)} in the period</small>
        </div>
      </div>
      {rows.length ? (
        <div className="compliance-table-wrap">
          <table
            className="compliance-table"
            aria-label="Prompt caching by group"
          >
            <thead>
              <tr>
                <th>Group</th>
                <th>Hit</th>
                <th>Change</th>
                <th>Uncached</th>
                <th>Missed</th>
                <th>Status</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((g) => (
                <tr key={g.group}>
                  <td>
                    <code>{g.group || "—"}</code>
                  </td>
                  <td>{pct(g.hit_rate)}</td>
                  <td>
                    {g.delta_points == null
                      ? "—"
                      : `${g.delta_points > 0 ? "+" : ""}${(g.delta_points * 100).toFixed(1)} pts`}
                  </td>
                  <td>{count(g.uncached_prompt_tokens)}</td>
                  <td>{usd(g.missed_savings_usd)}</td>
                  <td>
                    {[g.low && "Low", g.regression && "Falling", g.new && "New"]
                      .filter(Boolean)
                      .join(" · ") || "OK"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p className="list-empty">
          {onlyFlagged
            ? "Nothing flagged in this period."
            : "No request with a proven prompt split in this period."}
        </p>
      )}

      {data.truncated && (
        <p className="insight-meta" role="note">
          A storage bound cut some rows: these figures may be a lower bound.
        </p>
      )}
    </section>
  );
}
