import { Help } from "./Help";
import { useEffect, useMemo, useState } from "react";
import { api, can, type Config } from "./api";
import {
  promptPath,
  type PromptRevision,
  type PromptVersion,
} from "./promptRegistry";
import {
  averageTokens,
  evaluationsOf,
  lineDiff,
  passRateText,
  promptExperimentHash,
  promptMetricsPath,
  promptTracesHash,
  promptTrafficRanges,
  relativeChange,
  sourceLabels,
  templateText,
  trackingSettingsText,
  type PromptMetrics,
  type PromptRevisionMetrics,
  type PromptTrackingSettings,
} from "./promptTrafficModel";

/** The prompt page's Traffic panel (prompt_tracking): per
 * revision the requests that recorded it, how the gateway knows each,
 * latency, tokens, cost and the pass rate of every evaluator; the
 * comparison of two revisions with their template diff; the linked
 * requests and Run experiment of a revision. */
export function PromptTraffic({
  config,
  promptID,
  team,
  versions,
  focus,
}: {
  config: Config;
  promptID: string;
  team: string;
  versions: PromptRevision[];
  focus?: number;
}) {
  const [range, setRange] =
    useState<(typeof promptTrafficRanges)[number]["id"]>("7d");
  const [metrics, setMetrics] = useState<PromptMetrics | null>(null);
  const [error, setError] = useState("");
  const [compare, setCompare] = useState<[number, number] | null>(null);
  // The effective prompt_tracking block, for a reader of the configuration.
  const [settings, setSettings] = useState<PromptTrackingSettings | null>(null);
  useEffect(() => {
    if (!can(config, "config:read")) return;
    const abort = new AbortController();
    api<PromptTrackingSettings>("/prompt-tracking", { signal: abort.signal })
      .then((s) => {
        if (!abort.signal.aborted && s?.prompt_tracking) setSettings(s);
      })
      .catch(() => undefined);
    return () => abort.abort();
  }, [config]);
  const hours = promptTrafficRanges.find((r) => r.id === range)!.hours;
  useEffect(() => {
    const abort = new AbortController();
    setError("");
    setMetrics(null);
    api<PromptMetrics>(promptMetricsPath(promptID, hours, new Date(), team), {
      signal: abort.signal,
    })
      .then((m) => {
        if (!abort.signal.aborted)
          setMetrics({
            ...m,
            revisions: Array.isArray(m.revisions) ? m.revisions : [],
          });
      })
      .catch((cause) => {
        if (!abort.signal.aborted)
          setError((cause as Error).message || "Prompt traffic unavailable");
      });
    return () => abort.abort();
  }, [promptID, team, hours]);
  const canExperiment =
    !!config.features.evals &&
    can(config, "evals:manage") &&
    !!config.features.prompt_tracking;
  const known = useMemo(() => {
    const set = new Set<number>(versions.map((v) => v.revision));
    metrics?.revisions.forEach((r) => r.revision > 0 && set.add(r.revision));
    return [...set].sort((a, b) => b - a);
  }, [versions, metrics]);
  useEffect(() => {
    if (!compare && known.length >= 2) setCompare([known[1], known[0]]);
  }, [known, compare]);
  return (
    <section className="panel prompt-traffic" aria-label="Prompt traffic">
      <header>
        <h2 aria-label="Traffic by revision">
          Traffic by revision
          <Help>
            Requests that recorded this prompt, of its team.{" "}
            <strong>Rendered</strong> and <strong>system prompt</strong> are
            observed by the gateway; <strong>declared</strong> is the client's
            own claim.
          </Help>
        </h2>
        <label>
          Range
          <select
            value={range}
            onChange={(e) => setRange(e.target.value as typeof range)}
          >
            {promptTrafficRanges.map((r) => (
              <option key={r.id} value={r.id}>
                {r.label}
              </option>
            ))}
          </select>
        </label>
      </header>

      {settings && (
        <p className="prompt-tracking-settings">
          {trackingSettingsText(settings)}
        </p>
      )}
      <div className="prompt-traffic-links">
        <a className="identity-button" href={promptTracesHash(promptID)}>
          View all linked requests
        </a>
      </div>
      {error && (
        <p role="alert" className="insight-error">
          {error}
        </p>
      )}
      {!error && !metrics && <p>Loading traffic…</p>}
      {metrics && metrics.revisions.length === 0 && (
        <p className="list-empty">
          No request recorded this prompt in the range. Send the render token,
          or <code>X-Gateway-Prompt-Id</code> with{" "}
          <code>X-Gateway-Prompt-Revision</code>, on the inference requests.
        </p>
      )}
      {metrics && metrics.revisions.length > 0 && (
        <ul className="prompt-revision-cards">
          {metrics.revisions.map((m) => (
            <RevisionCard
              key={m.revision}
              m={m}
              metrics={metrics}
              promptID={promptID}
              team={team}
              focused={focus === m.revision}
              canExperiment={canExperiment && m.revision > 0}
            />
          ))}
        </ul>
      )}
      {metrics?.evaluations_error && (
        <p className="insight-error">
          Evaluation results are unavailable right now.
        </p>
      )}
      {metrics && known.length >= 2 && compare && (
        <RevisionCompare
          promptID={promptID}
          team={team}
          revisions={known}
          pair={compare}
          onPair={setCompare}
          metrics={metrics}
        />
      )}
      {metrics?.experiments && (
        <div className="prompt-experiments">
          <h3>Experiments with this prompt</h3>
          {metrics.experiments.length === 0 ? (
            <p className="list-empty">No experiment ran this prompt yet.</p>
          ) : (
            <ul>
              {metrics.experiments.map((e) => (
                <li key={e.id}>
                  <strong>{e.name}</strong>
                  <span>
                    revision {e.prompt_revision || "published"} · {e.status} ·{" "}
                    {e.done}/{e.total} items
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </section>
  );
}

function RevisionCard({
  m,
  metrics,
  promptID,
  team,
  focused,
  canExperiment,
}: {
  m: PromptRevisionMetrics;
  metrics: PromptMetrics;
  promptID: string;
  team: string;
  focused: boolean;
  canExperiment: boolean;
}) {
  const evals = evaluationsOf(metrics, m.revision);
  return (
    <li
      className={`prompt-revision-card${focused ? " is-focused" : ""}`}
      aria-label={`Revision ${m.revision || "unknown"} traffic`}
    >
      <header>
        <strong>
          {m.revision > 0 ? `Revision ${m.revision}` : "No revision named"}
        </strong>
        <span>{m.requests.toLocaleString()} requests</span>
      </header>
      <dl>
        <div>
          <dt>Errors</dt>
          <dd>
            {m.errors} ({(m.error_rate * 100).toFixed(1)}%)
          </dd>
        </div>
        <div>
          <dt>Latency p50 / p95</dt>
          <dd>
            {Math.round(m.p50_latency_ms)} / {Math.round(m.p95_latency_ms)} ms
          </dd>
        </div>
        <div>
          <dt>Tokens in / out per request</dt>
          <dd>
            {averageTokens(m.input_tokens, m.requests)} /{" "}
            {averageTokens(m.output_tokens, m.requests)}
          </dd>
        </div>
        {metrics.cost_visible && (
          <div>
            <dt>Known cost</dt>
            <dd>
              {m.cost_usd ? `$${m.cost_usd}` : "—"}
              {m.unpriced_requests > 0 && ` · ${m.unpriced_requests} unpriced`}
            </dd>
          </div>
        )}
        <div>
          <dt>Source</dt>
          <dd>
            {Object.entries(m.sources)
              .map(([k, v]) => `${sourceLabels[k] ?? (k || "unknown")}: ${v}`)
              .join(" · ") || "—"}
          </dd>
        </div>
      </dl>
      {evals.length > 0 && (
        <table className="prompt-evals">
          <thead>
            <tr>
              <th>Evaluator</th>
              <th>Pass rate</th>
              <th>Results</th>
            </tr>
          </thead>
          <tbody>
            {evals.map((e) => (
              <tr key={e.evaluation + e.evaluator_id}>
                <td>{e.evaluation}</td>
                <td>
                  {e.mean_score !== null && e.pass + e.fail === 0
                    ? `mean ${e.mean_score.toFixed(2)}`
                    : passRateText(e.pass_rate)}
                </td>
                <td>{e.results}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <div className="prompt-revision-actions">
        <a
          className="identity-button"
          href={promptTracesHash(promptID, m.revision)}
        >
          View requests
        </a>
        {canExperiment && (
          <a
            className="identity-button"
            href={promptExperimentHash(promptID, team, m.revision)}
          >
            Run experiment
          </a>
        )}
      </div>
    </li>
  );
}

function RevisionCompare({
  promptID,
  team,
  revisions,
  pair,
  onPair,
  metrics,
}: {
  promptID: string;
  team: string;
  revisions: number[];
  pair: [number, number];
  onPair: (p: [number, number]) => void;
  metrics: PromptMetrics;
}) {
  const [texts, setTexts] = useState<[string, string] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const abort = new AbortController();
    setTexts(null);
    setError("");
    Promise.all(
      pair.map((rev) =>
        api<PromptVersion>(promptPath(promptID, team, `/versions/${rev}`), {
          signal: abort.signal,
        }),
      ),
    )
      .then(([a, b]) => {
        if (!abort.signal.aborted)
          setTexts([
            templateText(a.prompt.messages),
            templateText(b.prompt.messages),
          ]);
      })
      .catch((cause) => {
        if (!abort.signal.aborted)
          setError((cause as Error).message || "Revisions unavailable");
      });
    return () => abort.abort();
  }, [promptID, team, pair[0], pair[1]]);
  const of = (rev: number) => metrics.revisions.find((r) => r.revision === rev);
  const a = of(pair[0]);
  const b = of(pair[1]);
  const row = (label: string, x?: number, y?: number, unit = "") => {
    const change =
      x !== undefined && y !== undefined ? relativeChange(x, y) : null;
    return (
      <tr>
        <th scope="row">{label}</th>
        <td>{x === undefined ? "—" : `${Math.round(x)}${unit}`}</td>
        <td>{y === undefined ? "—" : `${Math.round(y)}${unit}`}</td>
        <td>
          {change === null
            ? "—"
            : `${change > 0 ? "+" : ""}${change.toFixed(0)}%`}
        </td>
      </tr>
    );
  };
  const evalNames = [
    ...new Set((metrics.evaluations ?? []).map((e) => e.evaluation)),
  ];
  return (
    <div className="prompt-compare" aria-label="Compare revisions">
      <h3>Compare revisions</h3>
      <div className="prompt-compare-pick">
        {[0, 1].map((side) => (
          <label key={side}>
            {side === 0 ? "Baseline" : "Candidate"}
            <select
              value={pair[side]}
              onChange={(e) => {
                const next: [number, number] = [...pair];
                next[side] = Number(e.target.value);
                onPair(next);
              }}
            >
              {revisions.map((r) => (
                <option key={r} value={r}>
                  Revision {r}
                </option>
              ))}
            </select>
          </label>
        ))}
      </div>
      <div className="prompt-compare-table">
        <table>
          <thead>
            <tr>
              <th scope="col">Figure</th>
              <th scope="col">r{pair[0]}</th>
              <th scope="col">r{pair[1]}</th>
              <th scope="col">Change</th>
            </tr>
          </thead>
          <tbody>
            {row("Requests", a?.requests, b?.requests)}
            {row("p95 latency", a?.p95_latency_ms, b?.p95_latency_ms, " ms")}
            {row(
              "Tokens per request",
              a
                ? averageTokens(a.input_tokens + a.output_tokens, a.requests)
                : undefined,
              b
                ? averageTokens(b.input_tokens + b.output_tokens, b.requests)
                : undefined,
            )}
            {evalNames.map((name) => {
              const pa = evaluationsOf(metrics, pair[0]).find(
                (e) => e.evaluation === name,
              );
              const pb = evaluationsOf(metrics, pair[1]).find(
                (e) => e.evaluation === name,
              );
              return (
                <tr key={name}>
                  <th scope="row">{name} pass rate</th>
                  <td>{passRateText(pa?.pass_rate)}</td>
                  <td>{passRateText(pb?.pass_rate)}</td>
                  <td>
                    {pa?.pass_rate != null && pb?.pass_rate != null
                      ? `${((pb.pass_rate - pa.pass_rate) * 100).toFixed(1)} pt`
                      : "—"}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {error && (
        <p role="alert" className="insight-error">
          {error}
        </p>
      )}
      {texts && (
        <pre className="prompt-diff" aria-label="Template diff">
          {lineDiff(texts[0], texts[1]).map((l, i) => (
            <span key={i} className={`diff-${l.kind}`}>
              {l.kind === "added" ? "+ " : l.kind === "removed" ? "- " : "  "}
              {l.text}
              {"\n"}
            </span>
          ))}
        </pre>
      )}
    </div>
  );
}
