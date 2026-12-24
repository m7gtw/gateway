import { Modal } from "./Modal";
import { EvalsAction } from "./EvalsEmpty";
import { RowMenu } from "./RowMenu";
import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { Plus, Square, Trash2 } from "lucide-react";
import { api, can, number, type Config } from "./api";
import { ScrollTable } from "./ScrollTable";
import { localTime, utcTitle } from "./format.ts";
import {
  canaryAliases,
  costText,
  liftText,
  passRateText,
  routeDecisionLabels,
  routeExperimentProblem,
  routeStatusLabels,
  windowText,
  type RouteExperiment,
  type RouteExperimentList,
  type RouteSide,
} from "./routeExperiments.ts";
import "./routeExperiments.css";

type Team = { id: string; name: string };
type EvaluatorRef = { id: string; team_id: string; name: string };

type Draft = {
  team_id: string;
  name: string;
  alias: string;
  evaluator_id: string;
  min_samples: number;
  max_drop: number;
  window_minutes: number;
  guarded_rollback: boolean;
};

function SideFigures({ side }: { side: RouteSide }) {
  return (
    <section className="panel" aria-label={`${side.side} side`}>
      <h3>{side.side === "stable" ? "Stable" : "Canary"}</h3>
      <dl>
        <dt>Traces</dt>
        <dd>{number(side.traces)}</dd>
        <dt>Pass rate</dt>
        <dd>
          {passRateText(side.pass_rate)}{" "}
          <small>
            ({number(side.pass)} of {number(side.judged)})
          </small>
        </dd>
        <dt>Errors</dt>
        <dd>{number(side.errors)}</dd>
        <dt>Cost per trace</dt>
        <dd>{costText(side.cost_per_trace_usd)}</dd>
        <dt>Tokens per trace</dt>
        <dd>
          {side.tokens_per_trace === null
            ? "—"
            : number(Math.round(side.tokens_per_trace))}
        </dd>
        <dt>p95 duration</dt>
        <dd>{number(Math.round(side.p95_ms))} ms</dd>
      </dl>
    </section>
  );
}

// RouteExperimentsPanel is Evals → Route experiments
// (route_experiments): a team scores the two sides of a canary alias by one
// of its evaluators, with an optional guarded rollback.
export function RouteExperimentsPanel({
  config,
  csrf,
  teams,
  evaluators,
  teamName,
}: {
  config: Config;
  csrf: string;
  teams: Team[];
  evaluators: EvaluatorRef[];
  teamName: (id: string) => string;
}) {
  const canManage = can(config, "route_experiments:manage");
  const [list, setList] = useState<RouteExperimentList | null>(null);
  const [open, setOpen] = useState<RouteExperiment | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [error, setError] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  const aliases = canaryAliases(
    config.models as { id: string; disabled?: boolean; canary?: unknown }[],
  );
  const writable =
    config.admin_role === "admin"
      ? teams.map((t) => t.id)
      : (config.admin_team_ids ?? []);
  const load = () => {
    const id = ++request.current;
    api<RouteExperimentList>("/route-experiments")
      .then((l) => {
        if (id === request.current) {
          setList({ ...l, data: Array.isArray(l.data) ? l.data : [] });
          setError("");
        }
      })
      .catch((err) => {
        if (id === request.current) setError((err as Error).message);
      });
  };
  useEffect(load, [config.version]);
  const openOne = (x: RouteExperiment) => {
    setOpen(x);
    api<RouteExperiment>(`/route-experiments/${encodeURIComponent(x.id)}`)
      .then(setOpen)
      .catch((err) => setMessage((err as Error).message));
  };
  const startDraft = () => {
    const d = list?.defaults;
    const team = writable[0] ?? "";
    setOpen(null);
    setDraft({
      team_id: team,
      name: "",
      alias: aliases[0] ?? "",
      evaluator_id: evaluators.find((e) => e.team_id === team)?.id ?? "",
      min_samples: d?.min_samples ?? 50,
      max_drop: d?.max_drop ?? 10,
      window_minutes: d?.window_minutes ?? 1440,
      guarded_rollback: false,
    });
  };
  async function act(fn: () => Promise<void>) {
    setBusy(true);
    setMessage("");
    try {
      await fn();
    } catch (err) {
      setMessage((err as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const problem = draft ? routeExperimentProblem(draft) : "";
  if (error)
    return (
      <div className="analysis-error-state" role="alert">
        <strong>Route experiments unavailable</strong>
        <p>{error}</p>
      </div>
    );
  if (!list)
    return (
      <div className="analysis-loading" role="status">
        Loading route experiments…
      </div>
    );
  const r = open?.readout;
  return (
    <div
      className="quality-panel"
      data-testid="route-experiments-panel"
      data-records
    >
      <div className="analysis-section-head">
        <h2 aria-label="Route experiments">
          Route experiments
          <Help>
            Score the stable and canary sides of a canary alias by an evaluator
            of your team: pass rate, errors, cost and tokens per trace, with the
            canary&apos;s lift.
          </Help>
        </h2>
      </div>
      {canManage && !draft && (
        <EvalsAction>
          <button
            type="button"
            className="identity-button"
            onClick={startDraft}
            disabled={aliases.length === 0 || writable.length === 0}
          >
            <Plus size={15} /> New experiment
          </button>
        </EvalsAction>
      )}
      {canManage && aliases.length === 0 && (
        <p className="muted">No alias has a canary policy yet.</p>
      )}
      {message && (
        <p className="identity-message" role="status">
          {message}
        </p>
      )}
      {draft && (
        <Modal
          title="New route experiment"
          onClose={() => setDraft(null)}
          busy={busy}
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <section>
            <div className="route-form">
              <label>
                Team
                <select
                  value={draft.team_id}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      team_id: e.target.value,
                      evaluator_id:
                        evaluators.find((x) => x.team_id === e.target.value)
                          ?.id ?? "",
                    })
                  }
                >
                  {writable.map((id) => (
                    <option key={id} value={id}>
                      {teamName(id)}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Name
                <input
                  value={draft.name}
                  maxLength={120}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label>
                Canary alias
                <select
                  value={draft.alias}
                  onChange={(e) =>
                    setDraft({ ...draft, alias: e.target.value })
                  }
                >
                  {aliases.map((a) => (
                    <option key={a} value={a}>
                      {a}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Evaluator
                <select
                  value={draft.evaluator_id}
                  onChange={(e) =>
                    setDraft({ ...draft, evaluator_id: e.target.value })
                  }
                >
                  <option value="">Choose one</option>
                  {evaluators
                    .filter((x) => x.team_id === draft.team_id)
                    .map((x) => (
                      <option key={x.id} value={x.id}>
                        {x.name}
                      </option>
                    ))}
                </select>
              </label>
              <label>
                Minimum judged traces per side
                <input
                  type="number"
                  min={5}
                  max={100000}
                  value={draft.min_samples}
                  onChange={(e) =>
                    setDraft({ ...draft, min_samples: Number(e.target.value) })
                  }
                />
              </label>
              <label>
                Maximum pass-rate drop (points)
                <input
                  type="number"
                  min={0.01}
                  max={100}
                  step="any"
                  value={draft.max_drop}
                  onChange={(e) =>
                    setDraft({ ...draft, max_drop: Number(e.target.value) })
                  }
                />
              </label>
              <label>
                Window (minutes)
                <input
                  type="number"
                  min={5}
                  max={10080}
                  value={draft.window_minutes}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      window_minutes: Number(e.target.value),
                    })
                  }
                />
              </label>
              <div className="heading-with-help">
                <label>
                  <span>
                    <input
                      type="checkbox"
                      checked={draft.guarded_rollback}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          guarded_rollback: e.target.checked,
                        })
                      }
                    />{" "}
                    Guarded rollback
                  </span>
                </label>
                <Help>
                  Rolls the canary back when its pass rate falls more than the
                  maximum drop below stable. The operator must turn on canary
                  auto-rollback for the alias.
                </Help>
              </div>
            </div>
            {problem && <p role="alert">{problem}</p>}
            <div className="identity-actions">
              <button
                type="button"
                className="identity-button"
                disabled={busy || !!problem}
                onClick={() =>
                  act(async () => {
                    const out = await api<RouteExperiment>(
                      "/route-experiments",
                      {
                        method: "POST",
                        body: JSON.stringify({
                          ...draft,
                          name: draft.name.trim(),
                        }),
                      },
                      csrf,
                    );
                    setDraft(null);
                    load();
                    openOne(out);
                  })
                }
              >
                Start experiment
              </button>
              <button
                type="button"
                className="secondary"
                onClick={() => setDraft(null)}
              >
                Cancel
              </button>
            </div>
          </section>
        </Modal>
      )}
      {list.data.length === 0 ? (
        <div className="analysis-empty-note" role="status">
          <strong>No route experiment yet.</strong>
        </div>
      ) : (
        <ScrollTable label="Route experiments" stack="sm">
          <table className="quality-table">
            <thead>
              <tr>
                <th>Name</th>
                <th>Alias</th>
                <th>Evaluator</th>
                <th>Status</th>
                <th>Window</th>
                <th>Guarded</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {list.data.map((x) => (
                <tr key={x.id}>
                  <td data-label="Name">
                    <button
                      type="button"
                      className="identity-link"
                      onClick={() => openOne(x)}
                    >
                      {x.name}
                    </button>
                    <small title={x.team_id}>{teamName(x.team_id)}</small>
                  </td>
                  <td data-label="Alias">{x.alias}</td>
                  <td data-label="Evaluator">
                    {x.evaluator_name || x.evaluator_id}
                  </td>
                  <td data-label="Status">
                    <span className="trace-chip">
                      {routeStatusLabels[x.status] ?? x.status}
                    </span>
                  </td>
                  <td data-label="Window">{windowText(x.window_minutes)}</td>
                  <td data-label="Guarded">
                    {x.guarded_rollback ? "Yes" : "No"}
                  </td>
                  <td data-label="Actions">
                    <RowMenu label={`Manage ${x.name}`}>
                      <button
                        className="identity-link"
                        onClick={() => openOne(x)}
                      >
                        Open experiment
                      </button>
                    </RowMenu>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </ScrollTable>
      )}
      {open && (
        <section
          className="panel analysis-status"
          aria-label={`Experiment ${open.name}`}
        >
          <div className="analysis-section-head">
            <h2>{open.name}</h2>
            <span className="muted">
              {open.alias} · {open.evaluator_name || open.evaluator_id} ·{" "}
              {routeStatusLabels[open.status] ?? open.status}
              {open.status_reason ? ` (${open.status_reason})` : ""} · started{" "}
              <span title={utcTitle(open.started_at)}>
                {localTime(open.started_at)}
              </span>
            </span>
          </div>
          {!r ? (
            <p className="muted">Loading the readout…</p>
          ) : (
            <>
              <p>
                <strong>{routeDecisionLabels[r.decision] ?? r.decision}</strong>
                {r.reason ? ` — ${r.reason}` : ""}. Pass-rate lift{" "}
                {liftText(r.pass_rate_lift, "points")}, cost per trace{" "}
                {liftText(r.cost_per_trace_lift, "percent")}.
                {r.canary_policy
                  ? ` Canary at ${r.canary_policy.percent}%${r.canary_policy.auto_rollback ? ", auto-rollback on" : ""}.`
                  : ""}
              </p>
              {r.truncated && (
                <p role="alert">
                  An evaluation read was cut at 2,000 traces: the counts are
                  lower bounds and no rollback is decided. Shorten the window.
                </p>
              )}
              <div className="route-readout">
                <SideFigures side={r.stable} />
                <SideFigures side={r.canary} />
              </div>
            </>
          )}
          {canManage && (
            <div className="identity-actions">
              {open.status === "running" && (
                <button
                  type="button"
                  className="secondary"
                  disabled={busy}
                  onClick={() =>
                    act(async () => {
                      const out = await api<RouteExperiment>(
                        `/route-experiments/${encodeURIComponent(open.id)}/stop`,
                        { method: "POST" },
                        csrf,
                      );
                      load();
                      openOne(out);
                    })
                  }
                >
                  <Square size={14} /> Stop
                </button>
              )}
              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={() =>
                  act(async () => {
                    await api(
                      `/route-experiments/${encodeURIComponent(open.id)}`,
                      { method: "DELETE" },
                      csrf,
                    );
                    setOpen(null);
                    load();
                  })
                }
              >
                <Trash2 size={14} /> Delete
              </button>
            </div>
          )}
        </section>
      )}
    </div>
  );
}
