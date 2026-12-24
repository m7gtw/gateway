import { Modal } from "./Modal";
import { EvalsAction } from "./EvalsEmpty";
import { RowMenu } from "./RowMenu";
import { Help } from "./Help";
import { useEffect, useMemo, useRef, useState } from "react";
import { FlaskConical, Pencil, Plus, Send, Trash2 } from "lucide-react";
import { api } from "./api";
import { docsHref } from "./docsSite.ts";
import { EvaluationSettings } from "./EvaluationSettings";
import { localTime, utcTitle } from "./format.ts";
import { ScrollTable } from "./ScrollTable";
import {
  comparisonSymbols,
  comparisonWords,
  consoleHash,
  draftOfMonitor,
  draftSentence,
  evaluationOfQuery,
  evaluationQueryOf,
  everyChoices,
  monitorCounts,
  monitorPayload,
  monitorProblem,
  monitorSentence,
  monitorStateLabels,
  monitorStateOf,
  monitorStatusText,
  monitorTypeHelp,
  monitorTypeLabels,
  monitorValueText,
  muteChoices,
  newMonitorDraft,
  renotifyChoices,
  spanMonitorCounts,
  transitionDeliveryText,
  windowChoices,
  withMonitorType,
  traceMonitorType,
  type Monitor,
  type MonitorBacktest,
  type MonitorChannel,
  type MonitorDraft,
  type MonitorList,
  type MonitorSeed,
  type MonitorTransition,
  type MonitorType,
} from "./monitors.ts";
import "./monitors.css";

type Team = { id: string; name: string };
type EvaluatorRef = { id: string; team_id: string; name: string };

type Detail = {
  monitor: Monitor;
  transitions: MonitorTransition[];
  yaml: string;
  channels: MonitorChannel[];
  example_payload: unknown;
};

type Backtested = {
  backtest: MonitorBacktest;
  example_payload: unknown;
};

const stateClass: Record<string, string> = {
  ok: "is-ok",
  warn: "is-warn",
  alert: "is-alert",
  paused: "is-paused",
};

// StateChip names a state in words; the colour only repeats it.
export function MonitorStateChip({ state }: { state: string }) {
  return (
    <span className={`monitor-state ${stateClass[state] ?? ""}`}>
      {monitorStateLabels[state] ?? state}
    </span>
  );
}

// BacktestChart draws the monitor's value at each step with its
// threshold, and under it the state the monitor would have been in. The
// states are also listed as text beside it, so colour is never the only
// carrier.
function BacktestChart({
  type,
  backtest,
  threshold,
  warning,
}: {
  type: MonitorType;
  backtest: MonitorBacktest;
  threshold: number;
  warning?: number;
}) {
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const measure = () => setWidth(Math.max(220, Math.floor(el.clientWidth)));
    measure();
    const observer =
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver(measure);
    observer?.observe(el);
    return () => observer?.disconnect();
  }, []);
  const points = backtest.points;
  const height = 150;
  const pad = { left: 44, right: 10, top: 12, bottom: 34 };
  const values = points
    .map((p) => p.value)
    .filter((v): v is number => v !== null && v !== undefined);
  const top =
    type === "evaluation_pass_rate"
      ? 1
      : Math.max(1e-9, threshold * 1.2, ...(values.length ? values : [1]));
  const inner = Math.max(1, width - pad.left - pad.right);
  const plot = height - pad.top - pad.bottom;
  const x = (i: number) =>
    pad.left +
    (points.length <= 1 ? inner / 2 : (inner * i) / (points.length - 1));
  const y = (v: number) => pad.top + plot - (plot * Math.min(v, top)) / top;
  // The value line breaks where a window said nothing.
  const segments: string[] = [];
  let current = "";
  points.forEach((p, i) => {
    if (p.value === null || p.value === undefined) {
      if (current) segments.push(current);
      current = "";
      return;
    }
    current += `${current ? "L" : "M"}${x(i).toFixed(1)},${y(p.value).toFixed(1)} `;
  });
  if (current) segments.push(current);
  const band = Math.max(1, inner / Math.max(1, points.length));
  const from = new Date(backtest.from);
  const to = new Date(backtest.to);
  const label = `Backtest from ${from.toLocaleString()} to ${to.toLocaleString()}: ${backtest.alerts} alerts, ${backtest.warnings} warnings, ${backtest.recoveries} recoveries over ${backtest.steps} checks`;
  return (
    <div className="monitor-chart" ref={box}>
      {width > 0 && (
        <svg
          width={width}
          height={height}
          role="img"
          aria-label={label}
          data-testid="monitor-backtest-chart"
        >
          {[0, 0.5, 1].map((f) => (
            <g key={f}>
              <line
                className="monitor-chart-grid"
                x1={pad.left}
                x2={width - pad.right}
                y1={y(top * f)}
                y2={y(top * f)}
              />
              <text
                className="monitor-chart-tick"
                x={pad.left - 6}
                y={y(top * f) + 3}
                textAnchor="end"
              >
                {monitorValueText(type, top * f)}
              </text>
            </g>
          ))}
          {type !== "evaluator_health" && (
            <line
              className="monitor-chart-threshold"
              x1={pad.left}
              x2={width - pad.right}
              y1={y(threshold)}
              y2={y(threshold)}
            >
              <title>{`Alert threshold ${monitorValueText(type, threshold)}`}</title>
            </line>
          )}
          {warning !== undefined && (
            <line
              className="monitor-chart-warning"
              x1={pad.left}
              x2={width - pad.right}
              y1={y(warning)}
              y2={y(warning)}
            >
              <title>{`Warning threshold ${monitorValueText(type, warning)}`}</title>
            </line>
          )}
          {segments.map((d, i) => (
            <path key={i} className="monitor-chart-line" d={d} />
          ))}
          {points.map((p, i) => (
            <rect
              key={p.at}
              className={`monitor-chart-state ${stateClass[p.state] ?? ""}${p.no_data ? " no-data" : ""}`}
              x={x(i) - band / 2}
              y={height - pad.bottom + 6}
              width={band + 0.5}
              height={8}
            >
              <title>{`${new Date(p.at).toLocaleString()}: ${monitorStateLabels[p.state] ?? p.state}, ${monitorValueText(type, p.value)} (${p.count} counted)${p.no_data ? ", not enough results" : ""}`}</title>
            </rect>
          ))}
          <text className="monitor-chart-tick" x={pad.left} y={height - 4}>
            {from.toLocaleDateString()}
          </text>
          <text
            className="monitor-chart-tick"
            x={width - pad.right}
            y={height - 4}
            textAnchor="end"
          >
            {to.toLocaleDateString()}
          </text>
        </svg>
      )}
      <p className="monitor-chart-legend">
        <span className="monitor-legend-line">value</span>
        <span className="monitor-legend-threshold">alert threshold</span>
        {warning !== undefined && (
          <span className="monitor-legend-warning">warning threshold</span>
        )}
        <span>
          the strip under the chart is the state at each check (hover for the
          value)
        </span>
      </p>
    </div>
  );
}

// MonitorsPanel is Evals > Monitors: the monitors of the session's teams
// with their state, and the form that writes one. seed opens the form
// started from an evaluator ("Pass-rate monitor" on the Evaluators tab).
export function MonitorsPanel({
  csrf,
  teams,
  evaluators,
  teamName,
  docsRoot,
  seed,
  onSeedUsed,
  onChanged,
  initialState = "",
}: {
  csrf: string;
  teams: Team[];
  evaluators: EvaluatorRef[];
  teamName: (id: string) => string;
  docsRoot?: string;
  seed: (MonitorSeed & { type: MonitorType }) | null;
  onSeedUsed: () => void;
  onChanged?: () => void;
  initialState?: string;
}) {
  const [list, setList] = useState<MonitorList | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [filter, setFilter] = useState(initialState);
  const [draft, setDraft] = useState<MonitorDraft | null>(null);
  const [channels, setChannels] = useState<MonitorChannel[] | null>(null);
  const [delivery, setDelivery] = useState(true);
  const [backtested, setBacktested] = useState<Backtested | null>(null);
  const [open, setOpen] = useState<Detail | null>(null);
  const request = useRef(0);
  const load = async () => {
    const id = ++request.current;
    try {
      const next = await api<MonitorList>("/monitors");
      if (id === request.current) {
        setList(next);
        setError("");
      }
    } catch (err) {
      if (id === request.current) setError((err as Error).message);
    }
  };
  useEffect(() => {
    void load();
  }, []);
  useEffect(() => {
    if (!seed || !list) return;
    setDraft(newMonitorDraft(seed.type, seed));
    setBacktested(null);
    setOpen(null);
    onSeedUsed();
  }, [seed, list]);
  // The channels a monitor of the draft's team may name.
  const draftTeam = draft?.team_id ?? "";
  useEffect(() => {
    if (!draftTeam) return setChannels(null);
    let current = true;
    api<{ channels: MonitorChannel[]; delivery: boolean }>(
      `/monitors/channels?team=${encodeURIComponent(draftTeam)}`,
    )
      .then((r) => {
        if (!current) return;
        setChannels(r.channels);
        setDelivery(r.delivery);
      })
      .catch(() => current && setChannels([]));
    return () => {
      current = false;
    };
  }, [draftTeam]);
  const writableTeams = useMemo(
    () =>
      teams.filter(
        (t) => list?.manage_all || list?.manage_teams.includes(t.id),
      ),
    [teams, list],
  );
  const act = async (work: () => Promise<string>) => {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      setNotice(await work());
      await load();
      onChanged?.();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const send = (path: string, method: string, body?: unknown) =>
    api(
      path,
      { method, ...(body === undefined ? {} : { body: JSON.stringify(body) }) },
      csrf,
    );
  if (!list)
    return (
      <div className="panel monitors-panel" aria-busy={!error}>
        {error ? (
          <div className="identity-message" role="alert">
            {error}
          </div>
        ) : (
          <p className="muted">Loading monitors…</p>
        )}
      </div>
    );
  const counts = monitorCounts(list.monitors);
  const shown = list.monitors.filter(
    (m) => !filter || monitorStateOf(m) === filter,
  );
  const edit = (d: MonitorDraft) =>
    setDraft((old) => {
      if (old && JSON.stringify(old) !== JSON.stringify(d)) setBacktested(null);
      return d;
    });
  const startNew = (type: MonitorType) => {
    setDraft(
      newMonitorDraft(type, {
        team_id: writableTeams.length === 1 ? writableTeams[0].id : "",
      }),
    );
    setBacktested(null);
    setOpen(null);
  };
  const problem = draft ? monitorProblem(draft) : "";
  const teamEvaluators = evaluators.filter((e) => e.team_id === draftTeam);
  const evaluatorName =
    evaluators.find((e) => e.id === draft?.evaluator_id)?.name ?? "";
  const backtest = () =>
    act(async () => {
      const r = await send(
        "/monitors/backtest",
        "POST",
        monitorPayload(draft!),
      );
      setBacktested(r as Backtested);
      return "";
    });
  const save = () =>
    act(async () => {
      const d = draft!;
      if (d.id) await send(`/monitors/${d.id}`, "PUT", monitorPayload(d));
      else await send("/monitors", "POST", monitorPayload(d));
      setDraft(null);
      setBacktested(null);
      return d.id ? "Monitor saved." : "Monitor created.";
    });
  const openDetail = async (m: Monitor) => {
    if (open?.monitor.id === m.id) return setOpen(null);
    try {
      setOpen(await api<Detail>(`/monitors/${m.id}`));
      setDraft(null);
    } catch (err) {
      setError((err as Error).message);
    }
  };
  const channelsHref = "#/alert_channels";
  const guide = docsHref(docsRoot, "features/evaluation-monitors/");
  return (
    <div className="monitors-panel" data-testid="monitors-panel">
      <div className="panel monitors-head" data-records-filter>
        <div
          className="monitors-summary"
          role="group"
          aria-label="Monitors by state"
        >
          {(["alert", "warn", "ok", "paused"] as const).map((s) => (
            <button
              key={s}
              type="button"
              className={`monitors-count ${stateClass[s]}${filter === s ? " selected" : ""}`}
              aria-pressed={filter === s}
              onClick={() => setFilter(filter === s ? "" : s)}
            >
              <strong>{counts[s]}</strong> {monitorStateLabels[s]}
            </button>
          ))}
        </div>
        {list.can_manage && !draft && (
          <EvalsAction>
            <button
              type="button"
              className="identity-button primary"
              onClick={() => startNew("evaluation_pass_rate")}
            >
              <Plus size={14} /> New monitor
            </button>
          </EvalsAction>
        )}
      </div>
      {!list.features.alert_channels && (
        <p className="monitors-note" role="note">
          Alert channels are off on this gateway: monitors keep their state and
          history here, and send nothing.
        </p>
      )}
      {error && (
        <div className="identity-message" role="alert">
          {error}
        </div>
      )}
      {notice && (
        <div className="success-banner" role="status">
          {notice}
        </div>
      )}
      {draft && (
        <Modal
          title={draft.id ? "Edit monitor" : "New monitor"}
          onClose={() => setDraft(null)}
          busy={busy}
          wide
        >
          {error && (
            <p role="alert" className="identity-message">
              {error}
            </p>
          )}
          <div className="identity-form monitors-editor">
            <p className="monitors-sentence" data-testid="monitor-sentence">
              {draftSentence(draft, evaluatorName)}
            </p>
            <div className="identity-grid">
              <label>
                <span className="identity-field-title">Watch</span>
                <select
                  aria-label="Monitor type"
                  value={draft.type}
                  onChange={(e) =>
                    edit(withMonitorType(draft, e.target.value as MonitorType))
                  }
                >
                  {list.types.map((t) => (
                    <option
                      key={t}
                      value={t}
                      disabled={
                        (t === "span_query" && !list.features.span_query) ||
                        (t === "trace_latency" && !list.features.trace_latency)
                      }
                    >
                      {monitorTypeLabels[t]}
                      {t === "span_query" && !list.features.span_query
                        ? " (needs trace_query and span_store)"
                        : t === "trace_latency" && !list.features.trace_latency
                          ? " (needs span_store)"
                          : ""}
                    </option>
                  ))}
                </select>
                <small>{monitorTypeHelp[draft.type]}</small>
              </label>
              <div className="field-with-help">
                <label>
                  <span className="identity-field-title">Team</span>
                  <select
                    aria-label="Team"
                    value={draft.team_id}
                    disabled={!!draft.id}
                    onChange={(e) =>
                      edit({
                        ...draft,
                        team_id: e.target.value,
                        evaluator_id: "",
                        evaluation: "",
                        channels: [],
                      })
                    }
                  >
                    <option value="">Choose a team</option>
                    {writableTeams.map((t) => (
                      <option key={t.id} value={t.id}>
                        {t.name}
                      </option>
                    ))}
                    {draft.team_id &&
                      !writableTeams.some((t) => t.id === draft.team_id) && (
                        <option value={draft.team_id}>
                          {teamName(draft.team_id)}
                        </option>
                      )}
                  </select>
                </label>
                <Help>
                  The monitor reads only this team&apos;s results and spans.
                </Help>
              </div>
              {!traceMonitorType(draft.type) && (
                <label>
                  <span className="identity-field-title">Evaluation</span>
                  <select
                    aria-label="Evaluation"
                    value={draft.evaluator_id || draft.evaluation}
                    onChange={(e) => {
                      const ev = teamEvaluators.find(
                        (x) => x.id === e.target.value,
                      );
                      edit({
                        ...draft,
                        evaluator_id: ev?.id ?? "",
                        evaluation: ev?.name ?? e.target.value,
                      });
                    }}
                  >
                    <option value="">Choose an evaluation</option>
                    {teamEvaluators.map((ev) => (
                      <option key={ev.id} value={ev.id}>
                        {ev.name}
                      </option>
                    ))}
                    {draft.evaluation && !draft.evaluator_id && (
                      <option value={draft.evaluation}>
                        {draft.evaluation}
                      </option>
                    )}
                  </select>
                  {draft.type !== "evaluator_health" && (
                    <input
                      aria-label="Evaluation name"
                      placeholder="or the name of API results or feedback"
                      value={draft.evaluator_id ? "" : draft.evaluation}
                      onChange={(e) =>
                        edit({
                          ...draft,
                          evaluator_id: "",
                          evaluation: e.target.value,
                        })
                      }
                    />
                  )}
                </label>
              )}
              {draft.type === "evaluation_count" && (
                <>
                  <label>
                    <span className="identity-field-title">Count results</span>
                    <select
                      aria-label="Assessment"
                      value={draft.assessment}
                      onChange={(e) =>
                        edit({ ...draft, assessment: e.target.value })
                      }
                    >
                      <option value="fail">that failed</option>
                      <option value="pass">that passed</option>
                      <option value="none">with no assessment</option>
                      <option value="any">of any assessment</option>
                    </select>
                  </label>
                  <div className="field-with-help">
                    <label>
                      <span className="identity-field-title">
                        With the label
                      </span>
                      <input
                        aria-label="Label"
                        placeholder="any label"
                        value={draft.value}
                        onChange={(e) =>
                          edit({ ...draft, value: e.target.value })
                        }
                      />
                    </label>
                    <Help>
                      One label of a boolean or categorical evaluation; empty
                      counts every label.
                    </Help>
                  </div>
                </>
              )}
              {draft.type === "evaluator_health" && (
                <div className="field-with-help">
                  <label>
                    <span className="identity-field-title">Alert when</span>
                    <select
                      aria-label="Health state"
                      value={draft.value}
                      onChange={(e) =>
                        edit({ ...draft, value: e.target.value })
                      }
                    >
                      <option value="degraded">degraded or blocked</option>
                      <option value="blocked">blocked only</option>
                    </select>
                  </label>
                  <Help>
                    Degraded: at least 5% of the judged results of the last 24
                    hours ended in an error. Blocked: a rule of the evaluator is
                    paused.
                  </Help>
                </div>
              )}
              {draft.type === "span_query" && (
                <SpanQueryBuilder
                  draft={draft}
                  evaluators={teamEvaluators}
                  edit={edit}
                  limit={list.limits.query_bytes}
                />
              )}
              {draft.type === "trace_latency" && (
                <div className="field-with-help identity-wide">
                  <label className="identity-wide">
                    <span className="identity-field-title">
                      Traces matching (optional)
                    </span>
                    <input
                      aria-label="Trace query"
                      placeholder="model:chat-default"
                      value={draft.query}
                      maxLength={list.limits.query_bytes}
                      onChange={(e) =>
                        edit({ ...draft, query: e.target.value })
                      }
                    />
                  </label>
                  <Help>
                    The traces whose average duration is watched, in the query
                    language of the trace explorer; empty watches every trace of
                    the team.
                  </Help>
                </div>
              )}
              {!traceMonitorType(draft.type) &&
                draft.type !== "evaluator_health" && (
                  <div className="field-with-help identity-wide">
                    <label className="identity-wide">
                      <span className="identity-field-title">
                        Only for traffic matching (optional)
                      </span>
                      <input
                        aria-label="Population query"
                        placeholder="model:chat-default"
                        value={draft.query}
                        maxLength={list.limits.query_bytes}
                        onChange={(e) =>
                          edit({ ...draft, query: e.target.value })
                        }
                      />
                    </label>
                    <Help>
                      Narrows the judged traffic by model, key, session and
                      end_user, in the query language.
                    </Help>
                  </div>
                )}
              {draft.type !== "evaluator_health" && (
                <>
                  <label>
                    <span className="identity-field-title">Alert when it</span>
                    <span className="monitors-inline">
                      <select
                        aria-label="Comparison"
                        value={draft.comparison}
                        onChange={(e) =>
                          edit({ ...draft, comparison: e.target.value })
                        }
                      >
                        {Object.keys(comparisonWords).map((c) => (
                          <option key={c} value={c}>
                            {comparisonWords[c]} ({comparisonSymbols[c]})
                          </option>
                        ))}
                      </select>
                      <input
                        aria-label="Threshold"
                        inputMode="decimal"
                        value={draft.threshold}
                        onChange={(e) =>
                          edit({ ...draft, threshold: e.target.value })
                        }
                      />
                      <span className="monitors-unit">
                        {draft.type === "evaluation_pass_rate"
                          ? "%"
                          : draft.type === "evaluation_judge_cost"
                            ? "USD"
                            : draft.type === "trace_latency"
                              ? "ms"
                              : ""}
                      </span>
                    </span>
                  </label>
                  <label>
                    <span className="identity-field-title">
                      Warn at (optional)
                    </span>
                    <input
                      aria-label="Warning threshold"
                      inputMode="decimal"
                      value={draft.warning}
                      onChange={(e) =>
                        edit({ ...draft, warning: e.target.value })
                      }
                    />
                    <small>Crossed before the alert threshold.</small>
                  </label>
                  <label>
                    <span className="identity-field-title">Over the last</span>
                    <select
                      aria-label="Window"
                      value={draft.window}
                      onChange={(e) =>
                        edit({ ...draft, window: e.target.value })
                      }
                    >
                      {[...new Set([...windowChoices, draft.window])].map(
                        (w) => (
                          <option key={w} value={w}>
                            {w}
                          </option>
                        ),
                      )}
                    </select>
                  </label>
                </>
              )}
              <label>
                <span className="identity-field-title">Check every</span>
                <select
                  aria-label="Every"
                  value={draft.every}
                  onChange={(e) => edit({ ...draft, every: e.target.value })}
                >
                  {[...new Set([...everyChoices, draft.every])].map((w) => (
                    <option key={w} value={w}>
                      {w}
                    </option>
                  ))}
                </select>
              </label>
              {(draft.type === "evaluation_pass_rate" ||
                draft.type === "trace_latency") && (
                <div className="field-with-help">
                  <label>
                    <span className="identity-field-title">
                      {draft.type === "trace_latency"
                        ? "With at least (traces)"
                        : "With at least (results)"}
                    </span>
                    <input
                      aria-label="Minimum count"
                      inputMode="numeric"
                      value={draft.min_count}
                      onChange={(e) =>
                        edit({ ...draft, min_count: e.target.value })
                      }
                    />
                  </label>
                  <Help>
                    {draft.type === "trace_latency"
                      ? "A window with fewer traces is not judged."
                      : "A window with fewer pass or fail results is not judged."}
                  </Help>
                </div>
              )}
              {draft.type !== "evaluator_health" && (
                <label>
                  <span className="identity-field-title">
                    When there is not enough data
                  </span>
                  <select
                    aria-label="No data"
                    value={draft.no_data}
                    onChange={(e) =>
                      edit({ ...draft, no_data: e.target.value })
                    }
                  >
                    <option value="keep">keep the current state</option>
                    <option value="ok">read it as OK</option>
                    <option value="alert">alert</option>
                  </select>
                </label>
              )}
              <label>
                <span className="identity-field-title">Name</span>
                <input
                  aria-label="Name"
                  value={draft.name}
                  maxLength={200}
                  onChange={(e) => edit({ ...draft, name: e.target.value })}
                />
              </label>
              <label>
                <span className="identity-field-title">Severity</span>
                <select
                  aria-label="Severity"
                  value={draft.severity}
                  onChange={(e) => edit({ ...draft, severity: e.target.value })}
                >
                  <option value="info">info</option>
                  <option value="warning">warning</option>
                  <option value="critical">critical</option>
                </select>
              </label>
              <label>
                <span className="identity-field-title">Notify again</span>
                <select
                  aria-label="Renotify"
                  value={draft.renotify}
                  onChange={(e) => edit({ ...draft, renotify: e.target.value })}
                >
                  {renotifyChoices.map(([v, label]) => (
                    <option key={v} value={v}>
                      {label}
                    </option>
                  ))}
                  {draft.renotify &&
                    !renotifyChoices.some(([v]) => v === draft.renotify) && (
                      <option value={draft.renotify}>
                        Every {draft.renotify}
                      </option>
                    )}
                </select>
                <small>While the monitor stays in warning or alert.</small>
              </label>
              <label className="identity-check-inline">
                <input
                  type="checkbox"
                  checked={draft.disabled}
                  onChange={(e) =>
                    edit({ ...draft, disabled: e.target.checked })
                  }
                />
                Paused (not checked)
              </label>
              <div className="identity-wide">
                <span className="identity-field-title">Send to</span>
                <div
                  className="identity-checks"
                  role="group"
                  aria-label="Channels"
                >
                  {(channels ?? []).map((ch) => (
                    <label key={ch.id} className="identity-check-inline">
                      <input
                        type="checkbox"
                        checked={draft.channels.includes(ch.id)}
                        onChange={(e) =>
                          edit({
                            ...draft,
                            channels: e.target.checked
                              ? [...draft.channels, ch.id]
                              : draft.channels.filter((c) => c !== ch.id),
                          })
                        }
                      />
                      {ch.name} <small>({ch.kind})</small>
                      {!ch.recovered && <small> alerts only</small>}
                      {!ch.alert && <small> recoveries only</small>}
                    </label>
                  ))}
                  {draft.channels
                    .filter((id) => !(channels ?? []).some((c) => c.id === id))
                    .map((id) => (
                      <label key={id} className="identity-check-inline">
                        <input
                          type="checkbox"
                          checked
                          onChange={() =>
                            edit({
                              ...draft,
                              channels: draft.channels.filter((c) => c !== id),
                            })
                          }
                        />
                        {id} <small>(no longer open to this team)</small>
                      </label>
                    ))}
                </div>
                {draftTeam && channels && channels.length === 0 && (
                  <p className="monitors-note" role="note">
                    {delivery
                      ? "No alert channel is open to this team for monitor events. "
                      : "Alert channels are off on this gateway. "}
                    A channel receives a monitor&apos;s events when it
                    subscribes to evaluation_monitor_alert or
                    evaluation_monitor_recovered and lists the team (or its
                    organization).{" "}
                    <a href={channelsHref}>Configure alert channels</a>
                  </p>
                )}
                {!draftTeam && (
                  <small>Choose a team to see the channels open to it.</small>
                )}
              </div>
            </div>
            {problem && (
              <p className="monitors-problem" role="status">
                {problem}
              </p>
            )}
            <div className="identity-form-foot">
              <button
                type="button"
                className="identity-button"
                onClick={() => {
                  setDraft(null);
                  setBacktested(null);
                }}
              >
                Cancel
              </button>
              <button
                type="button"
                className="identity-button"
                disabled={busy || !!problem}
                onClick={backtest}
              >
                <FlaskConical size={14} /> Backtest {list.limits.backtest_days}{" "}
                d
              </button>
              <button
                type="button"
                className="identity-button primary"
                disabled={busy || !!problem}
                onClick={save}
              >
                {draft.id ? "Save monitor" : "Create monitor"}
              </button>
            </div>
            {backtested && (
              <div
                className="monitors-backtest"
                data-testid="monitor-backtest"
                role="status"
              >
                <strong>
                  In the last {list.limits.backtest_days} days this monitor
                  would have alerted {backtested.backtest.alerts}{" "}
                  {backtested.backtest.alerts === 1 ? "time" : "times"}
                  {backtested.backtest.warnings > 0
                    ? `, warned ${backtested.backtest.warnings} ${backtested.backtest.warnings === 1 ? "time" : "times"}`
                    : ""}{" "}
                  and recovered {backtested.backtest.recoveries}{" "}
                  {backtested.backtest.recoveries === 1 ? "time" : "times"}.
                </strong>
                <small>
                  {backtested.backtest.steps} checks, one every {draft.every}
                  {backtested.backtest.no_data_steps > 0
                    ? `; ${backtested.backtest.no_data_steps} without enough results`
                    : ""}
                  {backtested.backtest.read_store
                    ? `; read from ${backtested.backtest.read_store.replace("+", " and ").replace(/_/g, " ")}`
                    : ""}
                  . Nothing was stored or sent.
                </small>
                {backtested.backtest.note && (
                  <small>{backtested.backtest.note}</small>
                )}
                <BacktestChart
                  type={draft.type}
                  backtest={backtested.backtest}
                  threshold={
                    draft.type === "evaluation_pass_rate"
                      ? Number(draft.threshold) / 100
                      : draft.type === "evaluator_health"
                        ? draft.value === "blocked"
                          ? 2
                          : 1
                        : Number(draft.threshold)
                  }
                  warning={
                    draft.warning.trim()
                      ? draft.type === "evaluation_pass_rate"
                        ? Number(draft.warning) / 100
                        : Number(draft.warning)
                      : undefined
                  }
                />
                {backtested.backtest.transitions.length > 0 && (
                  <ul className="monitors-transitions-brief">
                    {backtested.backtest.transitions.slice(-8).map((t) => (
                      <li key={t.at + t.to}>
                        <time title={utcTitle(t.at)}>{localTime(t.at)}</time>:{" "}
                        {monitorStateLabels[t.from]} →{" "}
                        {monitorStateLabels[t.to]} at{" "}
                        {monitorValueText(draft.type, t.value)} ({t.count}{" "}
                        counted)
                      </li>
                    ))}
                  </ul>
                )}
                <details>
                  <summary>What a webhook channel receives</summary>
                  <pre className="monitors-code" data-testid="monitor-example">
                    {JSON.stringify(backtested.example_payload, null, 2)}
                  </pre>
                </details>
              </div>
            )}
          </div>
        </Modal>
      )}
      {list.monitors.length === 0 && !draft && (
        <p className="table-note" role="note" aria-label="No monitors yet">
          No monitors yet.{" "}
          <a href={channelsHref}>Choose where alerts should go</a>.
          {guide && (
            <>
              {" "}
              <a href={guide} target="_blank" rel="noreferrer">
                Read the guide
              </a>
            </>
          )}
        </p>
      )}
      {list.monitors.length > 0 && shown.length === 0 && (
        <p className="muted" role="status">
          No monitor is {monitorStateLabels[filter]?.toLowerCase()} now.
        </p>
      )}
      <div className="panel identity-list monitors-list" data-records>
        {shown.map((m) => (
          <article
            key={m.id}
            className="identity-row monitors-row"
            aria-label={`Monitor ${m.name}`}
          >
            <div>
              <strong>{m.name}</strong>
              <small title={m.team_id}>
                {monitorTypeLabels[m.type]} · {teamName(m.team_id)}
                {m.source === "yaml" ? " · declared in YAML" : ""}
              </small>
            </div>
            <span>{monitorSentence(m)}</span>
            <span>{monitorStatusText(m)}</span>
            <span>
              <MonitorStateChip state={monitorStateOf(m)} />
              {m.state.muted_until && (
                <small>muted until {localTime(m.state.muted_until)}</small>
              )}
            </span>
            <RowMenu label={`Manage ${m.name}`}>
              {consoleHash(m.link) && (
                <a className="identity-link" href={consoleHash(m.link)}>
                  Matching traces
                </a>
              )}
              <button
                type="button"
                className="identity-link"
                aria-expanded={open?.monitor.id === m.id}
                onClick={() => void openDetail(m)}
              >
                {open?.monitor.id === m.id ? "Hide history" : "History"}
              </button>
              {m.can_manage && (
                <button
                  type="button"
                  className="identity-link"
                  onClick={() => {
                    setDraft(draftOfMonitor(m));
                    setBacktested(null);
                    setOpen(null);
                  }}
                >
                  <Pencil size={12} /> Edit
                </button>
              )}
              {m.can_mute &&
                (m.state.muted_until ? (
                  <button
                    type="button"
                    className="identity-link"
                    disabled={busy}
                    onClick={() =>
                      act(async () => {
                        await send(`/monitors/${m.id}/mute`, "POST", {
                          duration: "",
                        });
                        return "Monitor unmuted.";
                      })
                    }
                  >
                    Unmute
                  </button>
                ) : (
                  muteChoices.map(([duration, label]) => (
                    <button
                      key={duration}
                      className="identity-link"
                      disabled={busy}
                      onClick={() =>
                        void act(async () => {
                          await send(`/monitors/${m.id}/mute`, "POST", {
                            duration,
                          });
                          return "Monitor muted: it keeps being checked and sends nothing.";
                        })
                      }
                    >
                      Mute for {label}
                    </button>
                  ))
                ))}
              {m.can_manage && (
                <button
                  type="button"
                  className="identity-link danger"
                  disabled={busy}
                  onClick={() => {
                    if (
                      !window.confirm(
                        `Delete the monitor "${m.name}"? Its history stays for 90 days.`,
                      )
                    )
                      return;
                    void act(async () => {
                      await send(
                        `/monitors/${m.id}?version=${m.version ?? 0}`,
                        "DELETE",
                      );
                      return "Monitor deleted.";
                    });
                  }}
                >
                  <Trash2 size={12} /> Delete
                </button>
              )}
            </RowMenu>
            {open?.monitor.id === m.id && (
              <div className="monitors-detail" data-testid="monitor-detail">
                {open.transitions.length === 0 ? (
                  <p className="muted">
                    No change of state yet. A transition is recorded each time
                    the monitor enters warning or alert, recovers or notifies
                    again.
                  </p>
                ) : (
                  <ScrollTable label="Monitor history" stack="sm">
                    <table className="data-table">
                      <thead>
                        <tr>
                          <th>When</th>
                          <th>Change</th>
                          <th>Value</th>
                          <th>Sent to</th>
                          <th>Traces</th>
                        </tr>
                      </thead>
                      <tbody>
                        {open.transitions.map((t) => (
                          <tr key={t.id}>
                            <td data-label="When">
                              <time title={utcTitle(t.at)}>
                                {localTime(t.at)}
                              </time>
                            </td>
                            <td data-label="Change">
                              {t.kind === "renotify"
                                ? `Still ${monitorStateLabels[t.to]?.toLowerCase()} (notified again)`
                                : t.kind === "test"
                                  ? "Test notification"
                                  : `${monitorStateLabels[t.from]} → ${monitorStateLabels[t.to]}`}
                            </td>
                            <td data-label="Value">
                              {monitorValueText(m.type, t.value)} ({t.count}{" "}
                              counted)
                            </td>
                            <td data-label="Sent to">
                              {transitionDeliveryText(t)}
                            </td>
                            <td data-label="Traces">
                              {consoleHash(t.link) ? (
                                <a href={consoleHash(t.link)}>Open</a>
                              ) : (
                                "—"
                              )}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </ScrollTable>
                )}
                {m.can_mute && (
                  <button
                    type="button"
                    className="identity-button"
                    disabled={busy}
                    onClick={() =>
                      act(async () => {
                        const r = (await send(
                          `/monitors/${m.id}/test`,
                          "POST",
                        )) as { queued: number };
                        return `Test notification queued for ${r.queued} ${r.queued === 1 ? "channel" : "channels"}; its outcome shows in the channel's deliveries.`;
                      })
                    }
                  >
                    <Send size={14} /> Send test notification
                  </button>
                )}
                <details>
                  <summary>As YAML</summary>
                  <pre className="monitors-code" data-testid="monitor-yaml">
                    {open.yaml}
                  </pre>
                </details>
                <details>
                  <summary>What a webhook channel receives</summary>
                  <pre className="monitors-code">
                    {JSON.stringify(open.example_payload, null, 2)}
                  </pre>
                </details>
              </div>
            )}
          </article>
        ))}
      </div>
      <EvaluationSettings part="monitors" />
    </div>
  );
}

// SpanQueryBuilder is the sentence builder of a span_query monitor: an
// evaluation and what to count write the query, and a query of that form
// fills the builder back; any other query is edited as text.
function SpanQueryBuilder({
  draft,
  evaluators,
  edit,
  limit,
}: {
  draft: MonitorDraft;
  evaluators: EvaluatorRef[];
  edit: (d: MonitorDraft) => void;
  limit: number;
}) {
  const built = evaluationOfQuery(draft.query);
  const names = [...new Set(evaluators.map((e) => e.name))].sort();
  const write = (evaluation: string, assessment: string) =>
    edit({
      ...draft,
      query: evaluation ? evaluationQueryOf(evaluation, assessment, "") : "",
    });
  return (
    <>
      <label>
        <span className="identity-field-title">Count spans judged by</span>
        <select
          aria-label="Builder evaluation"
          value={built?.evaluation ?? ""}
          onChange={(e) => write(e.target.value, built?.assessment ?? "fail")}
        >
          <option value="">(write the query yourself)</option>
          {names.map((n) => (
            <option key={n} value={n}>
              {n}
            </option>
          ))}
          {built && !names.includes(built.evaluation) && (
            <option value={built.evaluation}>{built.evaluation}</option>
          )}
        </select>
      </label>
      <label>
        <span className="identity-field-title">Whose result</span>
        <select
          aria-label="Builder assessment"
          value={built?.assessment ?? "fail"}
          disabled={!built || !!built.value}
          onChange={(e) => write(built?.evaluation ?? "", e.target.value)}
        >
          <option value="fail">failed</option>
          <option value="pass">passed</option>
          <option value="none">has no assessment</option>
          <option value="any">exists</option>
        </select>
      </label>
      <div className="field-with-help">
        <label>
          <span className="identity-field-title">Count</span>
          <select
            aria-label="Count spans or traces"
            value={draft.counts}
            onChange={(e) =>
              edit({
                ...draft,
                counts: e.target.value as MonitorDraft["counts"],
              })
            }
          >
            <option value="">
              Decided by the query (
              {spanMonitorCounts({ ...draft, counts: "" })})
            </option>
            <option value="spans">Spans</option>
            <option value="traces">Traces</option>
          </select>
        </label>
        <Help>
          Traces are counted from their summaries and may be selected by the
          trace aggregates trace.spans, trace.llm_calls, trace.tool_calls,
          trace.errors and trace.tokens (trace.tokens&gt;500).
        </Help>
      </div>
      <div className="field-with-help identity-wide">
        <label className="identity-wide">
          <span className="identity-field-title">Query</span>
          <input
            aria-label="Query"
            placeholder="fell_back:true model:chat-default"
            value={draft.query}
            maxLength={limit}
            onChange={(e) => edit({ ...draft, query: e.target.value })}
          />
        </label>
        <Help>
          The spans counted, in the query language of the Traces screen: any
          span field, evaluation results (evaluation.name.assessment:fail),
          guardrail.blocked:true, status:error. The builder above and this field
          write each other.
        </Help>
      </div>
    </>
  );
}
