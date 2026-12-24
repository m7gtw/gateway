import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, number } from "./api";

// Savings and Auto-router usage tabs of the key detail. Dollar
// values are estimates at today's automatic price; the server says how many
// requests had no price.

type Bucket = {
  requests: number;
  tokens: number;
  saved_usd: number;
  unpriced_requests: number;
};
type Day = {
  day: string;
  gateway_cache: Bucket;
  prompt_caching: Bucket;
  auto_router: Bucket;
};
export type KeySavingsReport = {
  total_saved_usd: number;
  gateway_cache: Bucket;
  prompt_caching: Bucket;
  auto_router: Bucket;
  days: Day[];
  note: string;
};
type CacheBucket = { turns: number; hits: number; hit_rate: number };
export type RouterUsage = {
  auto_route: string;
  turns: number;
  sessions: number;
  avg_turns_per_session: number;
  avg_session_seconds: number;
  avg_tokens_per_session: number;
  actual_usd: number;
  baseline_usd: number;
  saved_usd: number;
  saved_usd_per_session: number;
  priced_turns: number;
  targets: { model: string; turns: number }[];
  cache_measured_turns: number;
  cache_hit_rate: number;
  same_model: CacheBucket;
  first_visit: CacheBucket;
  return_to_model: CacheBucket;
};

const usd = (v: number) =>
  `$${Math.abs(v) < 0.01 && v !== 0 ? v.toFixed(6) : v.toFixed(2)}`;
const pct = (v: number) => `${(v * 100).toFixed(1)}%`;
const drivers = [
  ["gateway_cache", "Gateway cache"],
  ["prompt_caching", "Provider prompt caching"],
  ["auto_router", "Auto router"],
] as const;

// Each request is the newest one: an older answer arriving late never
// replaces the report of the current window.
function useReport<T>(path: string | null) {
  const [state, setState] = useState<{ data?: T; error?: string }>({});
  const latest = useRef(0);
  useEffect(() => {
    if (!path) return;
    const id = ++latest.current;
    setState({});
    api<T>(path)
      .then((data) => id === latest.current && setState({ data }))
      .catch(
        (e: Error) => id === latest.current && setState({ error: e.message }),
      );
  }, [path]);
  return state;
}

function Unpriced({ b }: { b: Bucket }) {
  return b.unpriced_requests ? (
    <small>{number(b.unpriced_requests)} without a price</small>
  ) : null;
}

export function KeySavings({ path }: { path: string }) {
  const { data, error } = useReport<KeySavingsReport>(path);
  const [view, setView] = useState<"cumulative" | "daily">("cumulative");
  if (error)
    return (
      <div className="identity-message" role="alert">
        {error}
      </div>
    );
  if (!data)
    return (
      <div className="panel entity-detail-section" role="status">
        Loading savings…
      </div>
    );
  let running = 0;
  const rows = data.days.map((d) => {
    const day =
      d.gateway_cache.saved_usd +
      d.prompt_caching.saved_usd +
      d.auto_router.saved_usd;
    running += day;
    return { ...d, day_total: day, running };
  });
  const peak = Math.max(
    ...rows.map((r) => (view === "cumulative" ? r.running : r.day_total)),
    0,
  );
  return (
    <div className="key-savings" aria-label="Key savings">
      <div className="key-savings-cards">
        <section className="panel">
          <span>Total saved</span>
          <strong>{usd(data.total_saved_usd)}</strong>
          <small>Gateway cache + prompt caching + auto router</small>
        </section>
        {drivers.map(([id, label]) => (
          <section className="panel" key={id}>
            <span>{label}</span>
            <strong>{usd(data[id].saved_usd)}</strong>
            <small>
              {number(data[id].requests)} requests · {number(data[id].tokens)}{" "}
              tokens
            </small>
            <Unpriced b={data[id]} />
          </section>
        ))}
      </div>
      <section className="panel entity-detail-section">
        <div className="entity-section-heading">
          <h2>Savings by day (UTC)</h2>
          <select
            aria-label="Savings view"
            value={view}
            onChange={(e) => setView(e.target.value as typeof view)}
          >
            <option value="cumulative">Running total</option>
            <option value="daily">Per day</option>
          </select>
        </div>
        {!rows.length ? (
          <p className="muted">
            No saving recorded for this key in the window.
          </p>
        ) : (
          <div className="key-savings-days" aria-label="Savings by day">
            {rows.map((r) => {
              const value = view === "cumulative" ? r.running : r.day_total;
              return (
                <div className="key-savings-day" key={r.day}>
                  <span>{r.day}</span>
                  <span className="key-savings-bar">
                    <i
                      style={{
                        width: `${peak > 0 ? (value / peak) * 100 : 0}%`,
                      }}
                    />
                  </span>
                  <span>{usd(value)}</span>
                </div>
              );
            })}
          </div>
        )}
        <p className="muted">{data.note}</p>
      </section>
    </div>
  );
}

function bucketRow(label: string, hint: string, b: CacheBucket) {
  return (
    <tr key={label}>
      <td>
        {label}
        <Help>{hint}</Help>
      </td>
      <td>{number(b.turns)}</td>
      <td>{b.turns ? pct(b.hit_rate) : "—"}</td>
    </tr>
  );
}

export function KeyAutoRouteUsage({ path }: { path: string }) {
  const { data, error } = useReport<{
    routers: RouterUsage[];
    truncated: boolean;
    note: string;
  }>(path);
  if (error)
    return (
      <div className="identity-message" role="alert">
        {error}
      </div>
    );
  if (!data)
    return (
      <div className="panel entity-detail-section" role="status">
        Loading auto-router usage…
      </div>
    );
  return (
    <div className="key-savings" aria-label="Auto-router usage">
      {data.truncated && (
        <div className="identity-message" role="status">
          The window has more than 20,000 routed turns; the figures cover the
          first 20,000.
        </div>
      )}
      {!data.routers.length && (
        <section className="panel entity-detail-section">
          <p className="muted">
            This key sent no auto-routed request in the window.
          </p>
        </section>
      )}
      {data.routers.map((u) => (
        <section
          className="panel entity-detail-section"
          key={u.auto_route}
          aria-label={`Router ${u.auto_route}`}
        >
          <div className="entity-section-heading">
            <h2>{u.auto_route}</h2>
            <span className="count-pill">
              {number(u.turns)} turns · {number(u.sessions)} sessions
            </span>
          </div>
          <div className="key-savings-cards">
            <div>
              <span>Estimated savings</span>
              <strong>{usd(u.saved_usd)}</strong>
              <small>
                {u.baseline_usd > 0 ? pct(u.saved_usd / u.baseline_usd) : "—"}{" "}
                of the baseline · {number(u.priced_turns)} of {number(u.turns)}{" "}
                turns priced
              </small>
            </div>
            <div>
              <span>Actual spend</span>
              <strong>{usd(u.actual_usd)}</strong>
              <small>Baseline {usd(u.baseline_usd)}</small>
            </div>
            <div>
              <span>Per session</span>
              <strong>{usd(u.saved_usd_per_session)}</strong>
              <small>
                {u.avg_turns_per_session.toFixed(1)} turns ·{" "}
                {Math.round(u.avg_session_seconds)} s ·{" "}
                {number(Math.round(u.avg_tokens_per_session))} tokens
              </small>
            </div>
          </div>
          <div className="key-savings-days" aria-label="Models chosen">
            {u.targets.map((t) => (
              <div className="key-savings-day" key={t.model}>
                <span>{t.model}</span>
                <span className="key-savings-bar">
                  <i style={{ width: `${(t.turns / u.turns) * 100}%` }} />
                </span>
                <span>{pct(t.turns / u.turns)}</span>
              </div>
            ))}
          </div>
          <h3>Prompt caching by what the router did</h3>
          <p className="muted">
            Hit rate {u.cache_measured_turns ? pct(u.cache_hit_rate) : "—"} over{" "}
            {number(u.cache_measured_turns)} turns with cache counters.
          </p>
          <table className="key-savings-buckets">
            <thead>
              <tr>
                <th>Bucket</th>
                <th>Turns</th>
                <th>Hit rate</th>
              </tr>
            </thead>
            <tbody>
              {bucketRow(
                "Same model",
                "previous turn → same model",
                u.same_model,
              )}
              {bucketRow(
                "First visit",
                "a model the session had not used",
                u.first_visit,
              )}
              {bucketRow(
                "Return to model",
                "a model used earlier in the session",
                u.return_to_model,
              )}
            </tbody>
          </table>
        </section>
      ))}
      <p className="muted">{data.note}</p>
    </div>
  );
}
