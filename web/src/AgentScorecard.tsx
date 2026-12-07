import { useEffect, useState } from "react";
import { api } from "./api";
import {
  formatLedgerCost,
  formatUSD,
  ledgerCostTitle,
  type LedgerCost,
} from "./format";
import { metricsStateLabel, metricsStateTitle } from "./agentScorecardModel";

// Agent evaluations: the scorecard of the evaluation a run belongs
// to, one row per target. The runner executes on the client; the costs,
// tokens and model calls come from the gateway's ledger by each trial's
// trace.

type Latency = {
  mean_ms?: number | null;
  p50_ms?: number | null;
  p95_ms?: number | null;
};

type TargetScore = {
  label: string;
  kind: string;
  model?: string;
  run_id: string;
  planned: number;
  passed: number;
  failed: number;
  errors: number;
  missing: number;
  pass_rate: number;
  pass_at_k: number;
  pass_all_k: number;
  agent_cost: LedgerCost;
  judge_cost: LedgerCost;
  cost_per_success_usd: string | null;
  cost_per_success_state: string;
  model_calls: number;
  tool_calls: number;
  latency: Latency;
  failure_classes: Record<string, number>;
  pending_calls: number;
  metrics_state: string;
};

type Scorecard = {
  agent_eval: { id: string; name: string; trials: number; task_ids: string[] };
  scorecard: {
    targets: TargetScore[];
    recommended?: string;
    recommended_reason?: string;
  };
};

const pct = (v: number) => `${(v * 100).toFixed(1)}%`;

/** The agent evaluation's scorecard, shown on each of its runs. */
export function AgentScorecardPanel({
  agentEvalID,
  runID,
}: {
  agentEvalID: string;
  runID: string;
}) {
  const [data, setData] = useState<Scorecard | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    setData(null);
    setError("");
    api<Scorecard>(`/evals/agent-evals/${encodeURIComponent(agentEvalID)}`)
      .then(setData)
      .catch((e) => setError((e as Error).message));
  }, [agentEvalID]);
  if (error) return <p role="alert">{error}</p>;
  if (!data) return <p>Loading the agent evaluation…</p>;
  const { targets, recommended, recommended_reason } = data.scorecard;
  const k = data.agent_eval.trials;
  return (
    <section className="run-trials" aria-label="Agent evaluation scorecard">
      <h4>
        Agent evaluation {data.agent_eval.name}:{" "}
        {data.agent_eval.task_ids.length} tasks × {targets.length} targets × {k}{" "}
        trials
      </h4>
      <div className="table-scroll">
        <table className="evals-cmp-table" aria-label="Scorecard">
          <thead>
            <tr>
              <th>Target</th>
              <th>Passed</th>
              <th>Pass rate</th>
              <th>pass@{k}</th>
              <th>pass^{k}</th>
              <th>Errors</th>
              <th>Agent cost</th>
              <th>Judge cost</th>
              <th>Cost per success</th>
              <th>Model calls</th>
              <th>Tool calls</th>
              <th>p50 latency</th>
              <th>Failure classes</th>
              <th>Metrics</th>
            </tr>
          </thead>
          <tbody>
            {targets.map((t) => (
              <tr
                key={t.label}
                aria-current={t.run_id === runID ? "true" : undefined}
              >
                <td>
                  <strong>{t.label}</strong>
                  {recommended === t.label ? " · recommended" : ""}
                  <br />
                  <small>
                    {t.kind}
                    {t.model ? ` · ${t.model}` : ""}
                  </small>
                </td>
                <td>
                  {t.passed}/{t.planned}
                  {t.missing ? ` (${t.missing} missing)` : ""}
                </td>
                <td>{pct(t.pass_rate)}</td>
                <td>{pct(t.pass_at_k)}</td>
                <td>{pct(t.pass_all_k)}</td>
                <td>{t.errors}</td>
                <td title={ledgerCostTitle(t.agent_cost)}>
                  {formatLedgerCost(t.agent_cost)}
                </td>
                <td title={ledgerCostTitle(t.judge_cost)}>
                  {formatLedgerCost(t.judge_cost)}
                </td>
                <td>
                  {t.cost_per_success_usd
                    ? `${formatUSD(t.cost_per_success_usd)}${t.cost_per_success_state === "partial" ? " (partial)" : ""}`
                    : "—"}
                </td>
                <td>{t.model_calls}</td>
                <td>{t.tool_calls}</td>
                <td>
                  {t.latency.p50_ms != null ? `${t.latency.p50_ms} ms` : "—"}
                </td>
                <td>
                  {Object.entries(t.failure_classes)
                    .sort()
                    .map(([c, n]) => `${c} ${n}`)
                    .join(", ") || "—"}
                </td>
                <td
                  title={metricsStateTitle(t)}
                  aria-label={`Metrics of ${t.label}`}
                >
                  {metricsStateLabel(t)}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {recommended && (
        <p>
          Recommended: <strong>{recommended}</strong> ({recommended_reason}).
        </p>
      )}
    </section>
  );
}
