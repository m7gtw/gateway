import { Help } from "./Help";
import { useEffect, useMemo, useRef, useState } from "react";
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  CircleDollarSign,
  Clock,
  MessageSquare,
  Scale,
} from "lucide-react";
import { api, can, number, type Config } from "./api";
import { Metric } from "./components";
import { EvaluationSettings } from "./EvaluationSettings";
import { featureAvailable } from "./featureAccess";
import { formatUSD } from "./format.ts";
import { ScrollTable } from "./ScrollTable";
import { TimeSeriesChart } from "./TimeSeriesChart";
import { analyticsWindow, type AnalyticsFilters } from "./analyticsQuery";
import {
  breakdownRows,
  qualityBucket,
  qualityRows,
  qualitySeries,
  qualityTotals,
  rateText,
  scoreText,
  type QualityRow,
  type QueryAnswer,
} from "./quality.ts";
import {
  changeText,
  kpiTone,
  kpisOf,
  type Kpi,
  type KpiAnswer,
} from "./kpiCards.ts";
import "./quality.css";

type Detail = {
  key: string;
  series: QueryAnswer;
  models: QueryAnswer;
  routes: QueryAnswer;
  labels: QueryAnswer;
  // By the judged request's customer organization (customer_portal,
  // Follow-up); null without the flag.
  customers: QueryAnswer | null;
};

// The filters of the Usage screen that an evaluation result can answer:
// the judged request's own dimensions.
function sliceQuery(filters: AnalyticsFilters): URLSearchParams {
  const q = new URLSearchParams(analyticsWindow(filters));
  for (const key of [
    "team",
    "model",
    "provider",
    "key_id",
    "principal",
    "operation",
  ] as const)
    if (filters[key]) q.set(key, filters[key]);
  if (filters.end_user?.trim()) q.set("end_user", filters.end_user.trim());
  return q;
}

function rowFilter(q: URLSearchParams, row: QualityRow) {
  // A row without an evaluator is the results of that name that no
  // evaluator produced: an evaluator of the same name is its own row.
  q.set("evaluator_id", row.evaluator_id);
  if (!row.evaluator_id) q.set("evaluation", row.name);
}

// QualityPanel is the Quality tab of Usage: how the evaluators
// are doing over the same range and filters as the usage figures. Every
// figure is an answer of GET /analytics/query over evaluation results,
// the same numbers the API and Ask AI return.
export function QualityPanel({
  config,
  filters,
  onOpenCost,
}: {
  config: Config;
  filters: AnalyticsFilters;
  // Opens the Cost estimates tab, where spend is split by origin.
  onOpenCost?: () => void;
}) {
  const [rows, setRows] = useState<QualityRow[] | null>(null);
  const [incomplete, setIncomplete] = useState(0);
  const [readStore, setReadStore] = useState("");
  const [truncated, setTruncated] = useState(false);
  const [error, setError] = useState("");
  const [selected, setSelected] = useState("");
  const [detail, setDetail] = useState<Detail | null>(null);
  const [detailError, setDetailError] = useState("");
  const request = useRef(0);
  const customersOn = !!config.features.customer_portal;
  // KPI cards with the previous period (quality_kpi_cards).
  const kpisOn = !!config.features.quality_kpi_cards;
  const [kpis, setKpis] = useState<Kpi[] | null>(null);
  const [kpiError, setKpiError] = useState("");
  const window_ = useMemo(() => {
    try {
      return analyticsWindow(filters);
    } catch {
      return null;
    }
  }, [filters]);
  const slice = useMemo(() => {
    try {
      return sliceQuery(filters).toString();
    } catch {
      return "";
    }
  }, [filters]);
  useEffect(() => {
    if (!slice) return;
    const id = ++request.current;
    setError("");
    const q = new URLSearchParams(slice);
    q.set("group_by", "evaluator_id,evaluation");
    q.set(
      "metrics",
      "evaluations,evaluation_pass,evaluation_fail,pass_rate,mean_score,feedback_count,judge_cost_usd,evaluation_errors",
    );
    q.set("limit", "500");
    // The evaluators' names of now, so a renamed evaluator keeps one row
    // under its current name; a reader without evals:read sees the name
    // most of the results carry.
    const names: Promise<Record<string, string>> =
      featureAvailable(config, "evals") && can(config, "evals:read")
        ? api<{ data: { id: string; name: string }[] }>("/evals/evaluators")
            .then((r) =>
              Object.fromEntries((r.data || []).map((e) => [e.id, e.name])),
            )
            .catch(() => ({}))
        : Promise.resolve({});
    Promise.all([api<QueryAnswer>(`/analytics/query?${q}`), names])
      .then(([a, n]) => {
        if (id !== request.current) return;
        const next = qualityRows(a, n);
        setRows(next);
        setIncomplete(a.judge_cost_incomplete ?? 0);
        setTruncated(!!a.truncated);
        setReadStore(a.read_store ?? "");
        setSelected((old) =>
          next.some((r) => r.key === old) ? old : (next[0]?.key ?? ""),
        );
      })
      .catch((err) => {
        if (id !== request.current) return;
        setError((err as Error).message);
        setRows(null);
      });
  }, [slice, config.version]);
  useEffect(() => {
    if (!slice || !kpisOn) return setKpis(null);
    let live = true;
    setKpiError("");
    const q = new URLSearchParams(slice);
    q.set(
      "metrics",
      [
        "requests",
        "avg_latency_ms",
        "error_rate",
        ...(config.features.usage_valuation
          ? ["cost_usd", "priced_requests", "unpriced_requests"]
          : []),
      ].join(","),
    );
    q.set("compare", "previous");
    api<KpiAnswer>(`/analytics/query?${q}`)
      .then((a) => live && setKpis(kpisOf(a)))
      .catch((err) => {
        if (!live) return;
        setKpis(null);
        setKpiError((err as Error).message);
      });
    return () => {
      live = false;
    };
  }, [slice, kpisOn, config.features.usage_valuation, config.version]);
  const current = rows?.find((r) => r.key === selected) ?? null;
  useEffect(() => {
    if (!current || !slice || !window_) return setDetail(null);
    let live = true;
    setDetailError("");
    const base = () => {
      const q = new URLSearchParams(slice);
      rowFilter(q, current);
      return q;
    };
    const series = base();
    series.set("bucket", qualityBucket(window_.from, window_.to));
    series.set("metrics", "pass_rate,mean_score,evaluations");
    series.set("timezone", Intl.DateTimeFormat().resolvedOptions().timeZone);
    series.set("limit", "500");
    const by = (dimension: string) => {
      const q = base();
      q.set("group_by", dimension);
      q.set("metrics", "evaluations,pass_rate,mean_score");
      q.set("limit", "20");
      return api<QueryAnswer>(`/analytics/query?${q}`);
    };
    Promise.all([
      api<QueryAnswer>(`/analytics/query?${series}`),
      by("model"),
      by("requested_model"),
      by("evaluation_value"),
      customersOn ? by("customer_org") : Promise.resolve(null),
    ])
      .then(([s, models, routes, labels, customers]) => {
        if (live)
          setDetail({
            key: current.key,
            series: s,
            models,
            routes,
            labels,
            customers,
          });
      })
      .catch((err) => live && setDetailError((err as Error).message));
    return () => {
      live = false;
    };
  }, [current?.key, slice, customersOn]);
  if (error)
    return (
      <div className="analysis-error-state" role="alert">
        <strong>Quality figures unavailable</strong>
        <p>{error}</p>
      </div>
    );
  if (!rows || !window_)
    return (
      <div className="analysis-loading" role="status">
        Loading quality…
      </div>
    );
  const totals = qualityTotals(rows);
  const labels =
    detail && detail.key === current?.key
      ? breakdownRows(detail.labels, "evaluation_value").filter((l) => l.label)
      : [];
  const top = Math.max(1, ...labels.map((l) => l.evaluations));
  const shownDetail = detail && detail.key === current?.key ? detail : null;
  const ratePoints = shownDetail ? qualitySeries(shownDetail.series) : [];
  // A score evaluation without pass criteria has no rate: its mean over
  // time is drawn instead.
  const meanPoints =
    shownDetail && ratePoints.length === 0
      ? qualitySeries(shownDetail.series, "mean_score")
      : [];
  const points = ratePoints.length ? ratePoints : meanPoints;
  const charted = ratePoints.length || !meanPoints.length ? "rate" : "mean";
  return (
    <div className="quality-panel" data-testid="quality-panel">
      {kpisOn && (
        <section aria-label="Traffic and previous period">
          {kpiError && (
            <p className="quality-note" role="alert">
              Traffic figures unavailable: {kpiError}
            </p>
          )}
          {kpis && (
            <div className="metric-grid quality-kpis">
              {kpis.map((k) => (
                <KpiCard key={k.key} kpi={k} />
              ))}
            </div>
          )}
        </section>
      )}
      <div className="metric-grid">
        <Metric
          label="Pass rate"
          value={rateText(totals.pass_rate)}
          icon={<CheckCircle2 />}
          detail={
            totals.pass + totals.fail
              ? `${number(totals.pass)} pass of ${number(totals.pass + totals.fail)} assessed`
              : "No result with a pass or fail assessment"
          }
          color="violet"
        />
        <Metric
          label="Evaluation results"
          value={number(totals.evaluations)}
          icon={<Scale />}
          detail={`${rows.length} ${rows.length === 1 ? "evaluation" : "evaluations"} · experiments left out`}
          color="cyan"
        />
        <Metric
          label="Feedback"
          value={number(totals.feedback)}
          icon={<MessageSquare />}
          detail="Results submitted as end-user feedback"
          color="green"
        />
        <Metric
          label="Evaluation spend"
          value={formatUSD(totals.cost)}
          icon={<CircleDollarSign />}
          detail={
            incomplete
              ? `Known judge cost; ${number(incomplete)} runs have no complete cost`
              : "Judge cost of these results, from the ledger"
          }
          color="amber"
        />
      </div>
      <EvaluationSettings part="metrics" />
      {rows.length === 0 ? (
        <div className="analysis-empty-note" role="status">
          <strong>No evaluation results in this selection.</strong>
          <span>
            Results appear here as evaluators judge traffic, reviewers score it
            or the API and end users send feedback. Try a wider range, or{" "}
            <a href="#/evals">create an evaluator</a>.
          </span>
        </div>
      ) : (
        <>
          <section
            className="panel analysis-status"
            aria-label="Pass rate per evaluator"
          >
            <div className="analysis-section-head">
              <h2 aria-label="Pass rate per evaluator">
                Pass rate per evaluator
                <Help>
                  100 × pass / (pass + fail) of the results with status ok; n is
                  what each rate stands on. A sampled evaluator gives the rate
                  of its sample.
                  {truncated
                    ? " This selection has more evaluations than one answer holds: the table and the tiles cover the 500 with the most results."
                    : ""}
                  {readStore.includes("analytics_store")
                    ? " Read from the database and the analytics store."
                    : ""}
                </Help>
              </h2>
            </div>
            <ScrollTable label="Evaluations in this selection" stack="sm">
              <table className="quality-table">
                <thead>
                  <tr>
                    <th>Evaluation</th>
                    <th>Pass rate</th>
                    <th>Results (n)</th>
                    <th>Mean score</th>
                    <th>Feedback</th>
                    <th>Errors</th>
                    <th>Judge spend</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((r) => (
                    <tr
                      key={r.key}
                      className={r.key === selected ? "selected" : ""}
                    >
                      <td data-label="Evaluation">
                        <button
                          type="button"
                          className="identity-link"
                          aria-pressed={r.key === selected}
                          onClick={() => setSelected(r.key)}
                        >
                          {r.name}
                        </button>
                        {r.names.length > 1 && (
                          <small>
                            {" "}
                            (also{" "}
                            {r.names.filter((n) => n !== r.name).join(", ")})
                          </small>
                        )}
                      </td>
                      <td data-label="Pass rate">
                        {rateText(r.pass_rate)}
                        {r.pass_rate !== null && (
                          <small> n={number(r.pass + r.fail)}</small>
                        )}
                      </td>
                      <td data-label="Results (n)">{number(r.evaluations)}</td>
                      <td data-label="Mean score">{scoreText(r.mean_score)}</td>
                      <td data-label="Feedback">{number(r.feedback)}</td>
                      <td data-label="Errors">{number(r.errors)}</td>
                      <td data-label="Judge spend">
                        {r.judge_cost_usd === "0"
                          ? "—"
                          : formatUSD(r.judge_cost_usd)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </ScrollTable>
            {onOpenCost && featureAvailable(config, "usage_valuation") && (
              <p className="quality-note">
                Evaluation, experiment and playground traffic are their own
                lines of spend:{" "}
                <button
                  type="button"
                  className="identity-link"
                  onClick={onOpenCost}
                >
                  spend by origin
                </button>
                .
              </p>
            )}
          </section>
          {current && (
            <section
              className="panel analysis-status"
              aria-label={`Quality of ${current.name}`}
            >
              <div className="analysis-section-head">
                <h2>{current.name}</h2>
                <span className="muted">
                  {rateText(current.pass_rate)} pass · n=
                  {number(current.evaluations)}
                  {current.mean_score !== null
                    ? ` · mean ${scoreText(current.mean_score)}`
                    : ""}
                </span>
              </div>
              {detailError && (
                <p className="quality-note" role="alert">
                  {detailError}
                </p>
              )}
              {!detail || detail.key !== current.key ? (
                !detailError && (
                  <p className="muted" role="status">
                    Loading…
                  </p>
                )
              ) : (
                <div className="quality-detail">
                  <div className="quality-chart">
                    <h3>
                      {charted === "rate"
                        ? "Pass rate over time"
                        : "Mean score over time"}
                    </h3>
                    {points.length === 0 ? (
                      <p className="muted">
                        No result with a pass or fail assessment, and no numeric
                        value, in this range: there is nothing to draw.
                      </p>
                    ) : (
                      <TimeSeriesChart
                        label={`${charted === "rate" ? "Pass rate" : "Mean score"} of ${current.name} per ${qualityBucket(window_.from, window_.to)}`}
                        buckets={points}
                        from={window_.from}
                        to={window_.to}
                        interval={qualityBucket(window_.from, window_.to)}
                        unit={charted === "rate" ? "% pass" : "mean score"}
                      />
                    )}
                    <small className="muted">
                      A bucket without results to stand on is a gap, not a zero.
                    </small>
                  </div>
                  <Breakdown
                    title="By model"
                    rows={breakdownRows(detail.models, "model")}
                    empty="(no model recorded)"
                  />
                  <Breakdown
                    title="By route (requested model)"
                    rows={breakdownRows(detail.routes, "requested_model")}
                    empty="(request not in the log)"
                  />
                  {detail.customers && (
                    <Breakdown
                      title="By customer organization"
                      rows={breakdownRows(detail.customers, "customer_org")}
                      empty="(no customer named)"
                    />
                  )}
                  {labels.length > 0 && (
                    <div className="quality-breakdown">
                      <h3>Label distribution</h3>
                      <ul
                        className="quality-bars"
                        aria-label="Label distribution"
                      >
                        {labels.map((l) => (
                          <li key={l.label}>
                            <span>{l.label}</span>
                            <i
                              style={{
                                width: `${Math.max(2, (100 * l.evaluations) / top)}%`,
                              }}
                            />
                            <b>{number(l.evaluations)}</b>
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                </div>
              )}
            </section>
          )}
        </>
      )}
    </div>
  );
}

const kpiLabels: Record<Kpi["key"], [string, React.ReactNode, string]> = {
  requests: ["Requests", <Activity key="i" />, "cyan"],
  avg_latency_ms: ["Average duration", <Clock key="i" />, "violet"],
  error_rate: ["Error rate", <AlertTriangle key="i" />, "amber"],
  cost_usd: ["Cost", <CircleDollarSign key="i" />, "green"],
};

function kpiValue(key: Kpi["key"], v: number | null): string {
  if (v === null) return "—";
  switch (key) {
    case "requests":
      return number(v);
    case "avg_latency_ms":
      return v >= 10_000
        ? `${(Math.round(v / 100) / 10).toFixed(1)} s`
        : `${Math.round(v)} ms`;
    case "error_rate":
      return `${(Math.round(v * 1000) / 10).toFixed(1)}%`;
    case "cost_usd":
      return formatUSD(String(v));
  }
}

// KpiCard is one figure of the selection with its value in the period of
// equal length just before it, and how it moved.
function KpiCard({ kpi }: { kpi: Kpi }) {
  const [label, icon, color] = kpiLabels[kpi.key];
  const change = changeText(kpi.change);
  const tone = kpiTone(kpi);
  return (
    <div className="metric-card" data-kpi={kpi.key}>
      <div className="metric-top">
        <span>{label}</span>
        <span className={"metric-icon " + color}>{icon}</span>
      </div>
      <div className="metric-value">
        {kpi.unpriced && kpi.current !== null ? (
          <small className="metric-qualifier">at least </small>
        ) : (
          ""
        )}
        {kpiValue(kpi.key, kpi.current)}
      </div>
      <div className="metric-detail">
        {kpi.unpriced
          ? `${number(kpi.unpriced)} requests without a known cost left out · `
          : ""}
        Previous period{" "}
        {kpi.previousUnpriced && kpi.previous !== null ? "at least " : ""}
        {kpiValue(kpi.key, kpi.previous)}
        {change && (
          <>
            {" · "}
            <span className={"kpi-change " + tone}>
              {change}
              {tone === "worse"
                ? " (worse)"
                : tone === "better"
                  ? " (better)"
                  : ""}
            </span>
          </>
        )}
      </div>
    </div>
  );
}

function Breakdown({
  title,
  rows,
  empty,
}: {
  title: string;
  rows: ReturnType<typeof breakdownRows>;
  empty: string;
}) {
  return (
    <div className="quality-breakdown">
      <h3>{title}</h3>
      <ScrollTable label={title} stack="sm">
        <table className="quality-table">
          <thead>
            <tr>
              <th>
                {title
                  .replace(/^By /, "")
                  .replace(/^./, (c) => c.toUpperCase())}
              </th>
              <th>Pass rate</th>
              <th>Results (n)</th>
              <th>Mean score</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.label}>
                <td data-label="Value">{r.label || empty}</td>
                <td data-label="Pass rate">{rateText(r.pass_rate)}</td>
                <td data-label="Results (n)">{number(r.evaluations)}</td>
                <td data-label="Mean score">{scoreText(r.mean_score)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </ScrollTable>
    </div>
  );
}
