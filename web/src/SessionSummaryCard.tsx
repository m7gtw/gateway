import { useEffect, useState } from "react";
import { api } from "./api";
import { EvaluationList, type EvaluationResult } from "./Evaluations";

type Summary = {
  session_id: string;
  requests: number;
  errors: number;
  first_at?: string;
  last_at?: string;
  duration_ms: number;
  input_tokens: number;
  output_tokens: number;
  models: string[];
  providers?: string[];
  keys: number;
  end_users: string[];
  // Results on the session and its requests (evaluation_results).
  evaluations?: EvaluationResult[];
};

// SessionSummaryCard aggregates the filtered session over the same range and
// team scope as the log query it sits above.
export function SessionSummaryCard({
  sessionID,
  logQuery,
}: {
  sessionID: string;
  logQuery: string;
}) {
  const [summary, setSummary] = useState<Summary | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true;
    const source = new URLSearchParams(logQuery);
    const q = new URLSearchParams();
    for (const key of ["from", "to", "team"]) {
      const value = source.get(key);
      if (value) q.set(key, value);
    }
    setSummary(null);
    setError("");
    api<Summary>(`/sessions/${encodeURIComponent(sessionID)}?${q}`)
      .then((s) => live && setSummary(s))
      .catch((e) => live && setError((e as Error).message));
    return () => {
      live = false;
    };
  }, [sessionID, logQuery]);
  if (error)
    return (
      <div className="identity-message" role="alert">
        {error}
      </div>
    );
  if (!summary) return null;
  const span =
    summary.first_at && summary.last_at
      ? Math.round(
          (new Date(summary.last_at).getTime() -
            new Date(summary.first_at).getTime()) /
            1000,
        )
      : 0;
  return (
    <section className="session-summary" aria-label="Session summary">
      <div>
        <small>Session</small>
        <code>{summary.session_id}</code>
      </div>
      <div>
        <small>Requests</small>
        <strong>
          {summary.requests}
          {summary.errors ? ` · ${summary.errors} errors` : ""}
        </strong>
      </div>
      <div>
        <small>Span</small>
        <strong>{span} s</strong>
      </div>
      <div>
        <small>Tokens in / out</small>
        <strong>
          {summary.input_tokens} / {summary.output_tokens}
        </strong>
      </div>
      <div>
        <small>Models</small>
        <strong>{summary.models.join(", ") || "—"}</strong>
        {summary.providers?.length ? (
          <small>via {summary.providers.join(", ")}</small>
        ) : null}
      </div>
      <div>
        <small>Keys · end users</small>
        <strong>
          {summary.keys} · {summary.end_users.join(", ") || "—"}
        </strong>
      </div>
      {!!summary.evaluations?.length && (
        <div className="session-evaluations">
          <EvaluationList
            title="Session evaluations"
            results={summary.evaluations}
          />
        </div>
      )}
    </section>
  );
}
