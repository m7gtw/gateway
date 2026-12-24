import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api } from "./api";
import { evaluatorHash } from "./evaluators.ts";

type AliasEvaluator = {
  id: string;
  name: string;
  team_id: string;
  type: string;
  status: string;
  paused_reason?: string;
  scope: string;
  published_version?: number;
};

/** A guardrail as the alias's Used by lists it. */
export type AliasGuardrail = {
  id: string;
  name: string;
  type: string;
  mode: string;
  stages: string[];
  order: number;
  evaluator_id?: string;
  evaluator_name?: string;
  on_error?: string;
  disabled?: boolean;
};

type Answer = {
  model: string;
  evaluators: AliasEvaluator[];
  count: number;
  truncated: boolean;
  judge_guardrails?: AliasGuardrail[];
  guardrails?: AliasGuardrail[];
};

function stagesLabel(stages: string[]) {
  return stages.length ? stages.join(" and ") : "input";
}

/** The evaluators that use this alias as their judge route (
 * alias_evaluator_usage), within the teams the session reads evaluations
 * of. onCount tells the editor how many, so deleting the alias warns. */
export function AliasEvaluatorsPanel({
  modelID,
  onCount,
}: {
  modelID: string;
  onCount?: (n: number, truncated: boolean, judgeGuardrails: number) => void;
}) {
  const [answer, setAnswer] = useState<Answer | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const abort = new AbortController();
    setError("");
    api<Answer>("/models/" + encodeURIComponent(modelID) + "/evaluators", {
      signal: abort.signal,
    })
      .then((a) => {
        const list = Array.isArray(a.evaluators) ? a.evaluators : [];
        setAnswer({ ...a, evaluators: list });
        onCount?.(
          list.length,
          !!a.truncated,
          Array.isArray(a.judge_guardrails) ? a.judge_guardrails.length : 0,
        );
      })
      .catch((cause) => {
        if (!abort.signal.aborted)
          setError(
            (cause as Error).message ||
              "The evaluators of this alias are unavailable",
          );
      });
    return () => abort.abort();
  }, [modelID]);
  return (
    <section
      className="routing-versions"
      aria-label="Evaluators using this alias"
    >
      <h3 aria-label="Used by evaluators">
        Used by evaluators
        <Help>
          Evaluators whose judge route is this alias, in the teams you read
          evaluations of. Changing the alias changes their judge; deleting it
          pauses them with the reason.
        </Help>
      </h3>

      {error && <p role="alert">{error}</p>}
      {!error && answer === null && <p>Loading evaluators…</p>}
      {answer && answer.evaluators.length === 0 && (
        <p className="list-empty">No evaluator uses this alias as its judge.</p>
      )}
      {answer && answer.evaluators.length > 0 && (
        <ul className="settings-list">
          {answer.evaluators.map((e) => (
            <li className="setting-row" key={e.id}>
              <div>
                <strong>
                  <a
                    href={evaluatorHash({
                      view: "page",
                      id: e.id,
                      tab: "results",
                    })}
                  >
                    {e.name}
                  </a>
                </strong>
                <small>
                  {" "}
                  team {e.team_id} · {e.scope} · {e.status}
                  {e.paused_reason ? ` (${e.paused_reason})` : ""}
                </small>
              </div>
            </li>
          ))}
          {answer.truncated && (
            <li className="setting-row">
              <small>More evaluators use this alias than the list shows.</small>
            </li>
          )}
        </ul>
      )}
      {answer && Array.isArray(answer.judge_guardrails) && (
        <>
          <h3 aria-label="Judge guardrails on this alias">
            Judge guardrails on this alias
            <Help>
              Guardrails backed by an evaluator that judges through this alias.
              Changing or deleting the alias changes or fails their checks.
            </Help>
          </h3>

          {answer.judge_guardrails.length === 0 ? (
            <p className="list-empty">
              No judge guardrail runs its evaluator on this alias.
            </p>
          ) : (
            <ul className="settings-list" aria-label="Judge guardrails">
              {answer.judge_guardrails.map((g) => (
                <li className="setting-row" key={g.id}>
                  <div>
                    <strong>{g.name}</strong>
                    <small>
                      {" "}
                      {stagesLabel(g.stages)} · {g.mode} · evaluator{" "}
                      {g.evaluator_name || g.evaluator_id}
                      {g.on_error ? ` · on error ${g.on_error}` : ""}
                    </small>
                  </div>
                </li>
              ))}
            </ul>
          )}
        </>
      )}
      {answer && Array.isArray(answer.guardrails) && (
        <>
          <h3>Guardrails that check this alias</h3>
          {answer.guardrails.length === 0 ? (
            <p className="list-empty">
              No enabled guardrail checks this alias.
            </p>
          ) : (
            <ul className="settings-list" aria-label="Guardrails on this alias">
              {answer.guardrails.map((g) => (
                <li className="setting-row" key={g.id}>
                  <div>
                    <strong>
                      {g.order}. {g.name}
                    </strong>
                    <small>
                      {" "}
                      {g.type} · {stagesLabel(g.stages)} · {g.mode}
                    </small>
                  </div>
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  );
}
