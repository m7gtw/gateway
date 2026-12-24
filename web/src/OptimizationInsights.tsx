import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";

// Optimization insights: measured effects at exact approved
// rates, priced per request (reported service tier, long-context tier,
// cache reads and writes), immutable baselines and advisory
// recommendations.

type Effect = {
  effect: string;
  state: string;
  requests: number;
  estimated_usd: string;
  unpriced_requests: number;
  // provider_prompt_cache only: the read savings and the cache-write
  // premium whose difference is estimated_usd, and the requests left out
  // because their cache writes are unknown.
  gross_savings_usd?: string;
  write_premium_usd?: string;
  cache_write_unknown_requests?: number;
  notes?: string;
};
type ModelRow = {
  model: string;
  state: string;
  baseline_requests: number;
  window_requests: number;
  baseline_estimated_usd_per_request?: string;
  window_estimated_usd_per_request?: string;
};
type Recommendation = {
  kind: string;
  model: string;
  confidence: string;
  sample_requests: number;
  ceiling_usd: string;
  prerequisites: string[];
  caveats: string[];
};
export type OptimizationReport = {
  basis: string;
  effects: Effect[];
  models: ModelRow[];
  recommendations: Recommendation[];
  applies_changes: boolean;
  note: string;
};
type Baseline = {
  id: string;
  name: string;
  team?: string;
  from: string;
  to: string;
};

export const optimizationStateLabel: Record<string, string> = {
  comparable: "Comparable",
  insufficient_sample: "Too few requests to compare",
  workload_changed: "Workload changed; not comparable",
  unpriced: "No approved rate",
  incomplete:
    "Requests without token counts or with unknown cache writes; not comparable",
  truncated: "Rows truncated; not comparable",
  no_baseline: "No baseline selected",
};

export function OptimizationInsights({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [report, setReport] = useState<OptimizationReport | null>(null);
  const [baselines, setBaselines] = useState<Baseline[]>([]);
  const [baseline, setBaseline] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const active = useRef<AbortController | null>(null);
  const enabled =
    !!config.features.optimization_insights && can(config, "quotas:read");
  const manage =
    enabled && config.admin_role === "admin" && can(config, "quotas:manage");
  useEffect(() => {
    active.current?.abort();
    const c = new AbortController();
    active.current = c;
    if (!enabled) return () => c.abort();
    setBusy(true);
    setError("");
    const query = baseline
      ? `?baseline_id=${encodeURIComponent(baseline)}`
      : "";
    void Promise.all([
      api<OptimizationReport>(`/optimization${query}`, { signal: c.signal }),
      api<{ items: Baseline[] }>("/optimization/baselines", {
        signal: c.signal,
      }),
    ])
      .then(([r, b]) => {
        if (c.signal.aborted) return;
        setReport(r);
        // The panel reads every team; a team-scoped baseline needs the API.
        setBaselines((b.items ?? []).filter((x) => !x.team));
      })
      .catch((e) => {
        if (!c.signal.aborted) setError((e as Error).message);
      })
      .finally(() => {
        if (!c.signal.aborted) setBusy(false);
      });
    return () => c.abort();
  }, [enabled, baseline, reload]);
  if (!enabled) return null;
  async function capture() {
    const c = active.current!;
    // The 30 days before the default window, so the two never overlap.
    const to = new Date(Date.now() - 30 * 86400000);
    const from = new Date(to.getTime() - 30 * 86400000);
    setBusy(true);
    setError("");
    try {
      await api(
        "/optimization/baselines",
        {
          method: "POST",
          signal: c.signal,
          body: JSON.stringify({
            name: `Baseline ${to.toISOString().slice(0, 10)}`,
            from: from.toISOString(),
            to: to.toISOString(),
          }),
        },
        csrf,
      );
      if (!c.signal.aborted) setReload((n) => n + 1);
    } catch (e) {
      if (!c.signal.aborted) setError((e as Error).message);
    } finally {
      if (!c.signal.aborted) setBusy(false);
    }
  }
  return (
    <details className="feature-group">
      <summary>Optimization insights</summary>
      <section className="panel" aria-label="Optimization insights">
        <h2 aria-label="Optimization insights">
          Optimization insights
          <Help>
            Measured effects valued at exact approved rates, each request in the
            service tier the provider reported and in the long-context tier
            above its threshold, with cache reads and writes at their own
            prices; each request counts in one effect. Estimates from approved
            rates, not provider charges or guaranteed savings. Nothing here
            changes a policy.
          </Help>
        </h2>

        <label>
          Baseline
          <select
            aria-label="Baseline"
            value={baseline}
            onChange={(e) => setBaseline(e.target.value)}
          >
            <option value="">None (current approved rates)</option>
            {baselines.map((b) => (
              <option key={b.id} value={b.id}>
                {b.name} · {b.from.slice(0, 10)} – {b.to.slice(0, 10)}
              </option>
            ))}
          </select>
        </label>
        {manage && (
          <button
            className="identity-button"
            disabled={busy}
            onClick={() => void capture()}
          >
            Capture baseline (the 30 days before)
          </button>
        )}
        {report && (
          <>
            <p>Basis: {report.basis}</p>
            <p className="muted">{report.note}</p>
            {/* A table scrolls inside this box, never the page. */}
            <div className="table-scroll">
              <table aria-label="Measured effects">
                <thead>
                  <tr>
                    <th>Effect</th>
                    <th>State</th>
                    <th>Requests</th>
                    <th>Estimated USD</th>
                    <th>Unpriced</th>
                    <th>Read savings / write premium</th>
                    <th>Unknown writes</th>
                  </tr>
                </thead>
                <tbody>
                  {report.effects.map((e) => (
                    <tr key={e.effect} title={e.notes}>
                      <td>{e.effect}</td>
                      <td>
                        {e.state === "measured" ? "Measured" : "Not measured"}
                      </td>
                      <td>{e.requests}</td>
                      <td>{e.estimated_usd}</td>
                      <td>{e.unpriced_requests}</td>
                      <td>
                        {e.gross_savings_usd !== undefined
                          ? `${e.gross_savings_usd} / ${e.write_premium_usd}`
                          : "—"}
                      </td>
                      <td>
                        {e.cache_write_unknown_requests !== undefined
                          ? e.cache_write_unknown_requests
                          : "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div className="table-scroll">
              <table aria-label="Models against the baseline">
                <thead>
                  <tr>
                    <th>Model</th>
                    <th>State</th>
                    <th>Baseline / window requests</th>
                    <th>USD per request (baseline → window)</th>
                  </tr>
                </thead>
                <tbody>
                  {report.models.map((m) => (
                    <tr key={m.model}>
                      <td>{m.model}</td>
                      <td>{optimizationStateLabel[m.state] ?? m.state}</td>
                      <td>
                        {m.baseline_requests} / {m.window_requests}
                      </td>
                      <td>
                        {m.baseline_estimated_usd_per_request
                          ? `${m.baseline_estimated_usd_per_request} → ${m.window_estimated_usd_per_request}`
                          : "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <h3>Recommendations</h3>
            {report.recommendations.length === 0 && (
              <p>No recommendation has enough evidence.</p>
            )}
            <ul aria-label="Recommendations">
              {report.recommendations.map((r) => (
                <li key={`${r.kind}/${r.model}`}>
                  <strong>
                    {r.kind} · {r.model}
                  </strong>{" "}
                  — ceiling {r.ceiling_usd} USD, confidence {r.confidence},{" "}
                  {r.sample_requests} requests. Needs:{" "}
                  {r.prerequisites.join("; ")}. {r.caveats.join("; ")}.
                </li>
              ))}
            </ul>
          </>
        )}
        {error && (
          <p role="alert" className="insight-error">
            Optimization insights unavailable: {error}
          </p>
        )}
      </section>
    </details>
  );
}
