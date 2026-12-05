import { useEffect, useState } from "react";
import { api } from "./api";
import { MonitorStateChip } from "./MonitorsPanel";
import { automateLink } from "./reviewModel";
import {
  evaluationQueryOf,
  monitorStateOf,
  monitorsOfEvaluator,
  monitorTypeLabels,
  worstState,
  type Monitor,
  type MonitorType,
} from "./monitors.ts";
import "./monitors.css";

// The evaluation monitors as the evaluator screens of
// evaluators show them: a count on the list, and on the
// evaluator page the monitors that watch it with the three monitors one
// can start from it. null when evaluation_monitors is off or the session
// may not read monitors.
export type EvaluatorMonitoring = {
  monitors: Monitor[];
  // The read of the monitors: until it is ready, nothing is counted.
  state: "loading" | "ready" | "failed";
  canMonitor: (team: string) => boolean;
  onMonitor: (
    type: MonitorType,
    ev: { id: string; team_id: string; name: string },
  ) => void;
  onShowMonitors: () => void;
};

type Watched = { id: string; team_id: string; name: string; type?: string };

// MonitorsCount is the list's cell: how many monitors watch the evaluator
// and the worst of their states.
export function MonitorsCount({
  monitoring,
  ev,
}: {
  monitoring: EvaluatorMonitoring;
  ev: Watched;
}) {
  if (monitoring.state !== "ready")
    return (
      <small className="muted">
        {monitoring.state === "failed" ? "Unavailable" : "…"}
      </small>
    );
  const own = monitorsOfEvaluator(monitoring.monitors, ev);
  if (!own.length) return <small className="muted">None</small>;
  return (
    <button
      type="button"
      className="identity-link evaluator-monitors"
      data-testid={`evaluator-monitors-${ev.id}`}
      onClick={monitoring.onShowMonitors}
      title={own.map((m) => m.name).join(", ")}
    >
      {own.length} {own.length === 1 ? "monitor" : "monitors"}{" "}
      <MonitorStateChip state={worstState(own)} />
    </button>
  );
}

// MonitorsSection is the monitors half of the evaluator page's
// Automations & monitors tab.
function MonitorsSection({
  monitoring,
  ev,
}: {
  monitoring: EvaluatorMonitoring;
  ev: Watched;
}) {
  const own = monitorsOfEvaluator(monitoring.monitors, ev);
  const templates: [MonitorType, string, string][] = [
    [
      "evaluation_pass_rate",
      "Pass-rate monitor",
      "Alert when the share of passing results falls below a threshold",
    ],
    [
      "evaluation_count",
      "Failure count monitor",
      "Alert when failing results pass a count in a window",
    ],
    // A rule evaluator makes no judge call: it has no spend to watch.
    ...(ev.type === "rule"
      ? []
      : ([
          [
            "evaluation_judge_cost",
            "Judge spend monitor",
            "Alert when the judge's spend in a window passes an amount",
          ],
        ] as [MonitorType, string, string][])),
  ];
  return (
    <section className="evaluator-monitors-section" aria-label="Monitors">
      <h3>Monitors</h3>
      {monitoring.state === "failed" ? (
        <p className="identity-message" role="alert">
          The monitors could not be read. Open Monitors to try again.
        </p>
      ) : monitoring.state === "loading" ? (
        <p className="muted">Reading the monitors…</p>
      ) : own.length ? (
        <ul className="evaluator-monitor-list">
          {own.map((m) => (
            <li key={m.id}>
              <strong>{m.name}</strong>{" "}
              <MonitorStateChip state={monitorStateOf(m)} />
              <small>
                {monitorTypeLabels[m.type] ?? m.type}
                {m.source === "yaml" ? " · declared in YAML" : ""}
              </small>
            </li>
          ))}
        </ul>
      ) : (
        <p className="muted">No monitor watches this evaluator yet.</p>
      )}
      <div className="evaluator-monitor-actions">
        <button
          type="button"
          className="identity-button"
          onClick={monitoring.onShowMonitors}
        >
          Open Monitors
        </button>
      </div>
      {monitoring.canMonitor(ev.team_id) && (
        <div className="evaluator-monitor-templates">
          <h4>Start a monitor from this evaluator</h4>
          {templates.map(([type, label, help]) => (
            <button
              key={type}
              type="button"
              className="identity-link"
              onClick={() => monitoring.onMonitor(type, ev)}
            >
              {label}
              <small>{help}</small>
            </button>
          ))}
        </div>
      )}
    </section>
  );
}

// EvaluatorAutomations are the review automations as the
// evaluator page shows them; null when review_automations is off.
export type EvaluatorAutomations = {
  // review_queues:manage: may start an automation.
  canManage: boolean;
};

type Automation = {
  id: string;
  team_id: string;
  name: string;
  scope: string;
  query: string;
  destination: string;
  status: string;
  added: number;
};

// automationsOfEvaluator are the automations of the evaluator's team whose
// query reads its results (evaluation.<name>…).
export function automationsOfEvaluator(
  list: Automation[],
  ev: { team_id: string; name: string },
): Automation[] {
  const field = `evaluation.${ev.name}`;
  return list.filter(
    (a) =>
      a.team_id === ev.team_id &&
      a.query
        .split(/[\s()]+/)
        .some(
          (term) =>
            term.replace(/^-/, "").startsWith(field + ".") ||
            term.replace(/^-/, "").startsWith(field + ":"),
        ),
  );
}

// AutomationsSection is the automations half: the automations that act on
// the evaluator's results, and one to start from it, which sends what the
// evaluator failed to a review queue or a dataset (the automation form of
// Review, with the query filled in).
function AutomationsSection({
  automations,
  ev,
}: {
  automations: EvaluatorAutomations;
  ev: Watched;
}) {
  const [list, setList] = useState<Automation[] | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    const controller = new AbortController();
    api<{ data: Automation[] }>("/automations", { signal: controller.signal })
      .then((r) => setList(r?.data ?? []))
      .catch(() => {
        if (!controller.signal.aborted) setFailed(true);
      });
    return () => controller.abort();
  }, []);
  const failing = evaluationQueryOf(ev.name, "fail", "");
  const own = list ? automationsOfEvaluator(list, ev) : [];
  return (
    <section className="evaluator-monitors-section" aria-label="Automations">
      <h3>Automations</h3>
      {failed ? (
        <p className="identity-message" role="alert">
          The automations could not be read.
        </p>
      ) : !list ? (
        <p className="muted">Reading the automations…</p>
      ) : own.length ? (
        <ul className="evaluator-monitor-list">
          {own.map((a) => (
            <li key={a.id}>
              <strong>{a.name}</strong>{" "}
              <span className="evaluator-chip">{a.status}</span>
              <small>
                to a {a.destination} · {a.added} added · <code>{a.query}</code>
              </small>
            </li>
          ))}
        </ul>
      ) : (
        <p className="muted">No automation acts on this evaluator's results.</p>
      )}
      {automations.canManage && (
        <div className="evaluator-monitor-templates">
          <h4>Start an automation from this evaluator</h4>
          {failing ? (
            <button
              type="button"
              className="identity-link"
              onClick={() => {
                window.location.hash = automateLink(failing, "traces");
              }}
            >
              Review failing results
              <small>
                Send the traces this evaluator fails to a review queue or a
                dataset (<code>{failing}</code>)
              </small>
            </button>
          ) : (
            <small>
              The name of this evaluator cannot be written in the query
              language, so no automation can name it: rename it with letters,
              digits, _ or -.
            </small>
          )}
        </div>
      )}
    </section>
  );
}

// AutomationsMonitorsTab is the evaluator page's Automations & monitors
// tab: what watches the evaluator's results and what acts on them.
export function AutomationsMonitorsTab({
  monitoring,
  automations,
  ev,
}: {
  monitoring: EvaluatorMonitoring | null;
  automations: EvaluatorAutomations | null;
  ev: Watched;
}) {
  return (
    <div
      role="tabpanel"
      className="panel evaluator-monitors-tab"
      aria-label="Automations & monitors"
    >
      {monitoring && <MonitorsSection monitoring={monitoring} ev={ev} />}
      {automations && <AutomationsSection automations={automations} ev={ev} />}
    </div>
  );
}
