import { useEffect, useState } from "react";
import { api } from "./api";
import { formatUSD, localTime, utcTitle } from "./format";
import "./evaluations.css";

// Evaluation results (evaluation_results): the results attached
// to a request, a span, a trace or a session, as chips on the request log
// and as a list in the trace drawer and the session card. An ERROR or
// SKIPPED result is shown with its reason and is never counted; an edited
// result says so and keeps its history.

export type EvaluationResult = {
  id: string;
  team_id: string;
  name: string;
  data_type: string;
  metric_type?: string;
  value?: number;
  string_value?: string;
  value_json?: unknown;
  comment?: string;
  source: string;
  scope?: string;
  target_type: string;
  target_id: string;
  trace_id?: string;
  span_id?: string;
  request_id?: string;
  session_id?: string;
  assessment?: "pass" | "fail" | "none";
  status?: "ok" | "error" | "skipped" | "pending";
  status_reason?: string;
  error?: { type?: string; message?: string };
  evaluator_id?: string;
  evaluator_version?: number;
  // The judge run of the result (evaluation_tracing): its own
  // trace, the judge's request and what its model calls cost.
  judge_trace_id?: string;
  judge_request_id?: string;
  judge_cost_usd?: string;
  judge_cost_state?: "known" | "partial" | "unknown";
  submitter?: string;
  valid: boolean;
  revision: number;
  edited: boolean;
  updated_at?: string;
  updated_by?: string;
  created_by: string;
  created_at: string;
  reasoning?: string;
  reasoning_state?: "shown" | "reader_grant_required" | "expired" | "stored";
  assessment_backfilled?: boolean;
};

type Revision = {
  revision: number;
  value?: number;
  string_value?: string;
  value_json?: unknown;
  assessment: string;
  comment?: string;
  valid: boolean;
  edited_by: string;
  edited_at: string;
  reason?: string;
};

const sourceLabels: Record<string, string> = {
  llm: "LLM judge",
  code: "Code",
  human: "Human",
  api: "API",
  feedback: "Feedback",
  eval: "LLM judge",
  annotation: "Human",
};

// valueText is a result's value as read: a number, a label, a short JSON
// or a text value.
export function valueText(r: {
  status?: string;
  metric_type?: string;
  data_type?: string;
  value?: number;
  string_value?: string;
  value_json?: unknown;
}) {
  if (r.status && r.status !== "ok") return "—";
  if (r.value_json !== undefined && r.value_json !== null) {
    const raw = JSON.stringify(r.value_json);
    return raw.length > 60 ? raw.slice(0, 57) + "…" : raw;
  }
  if ((r.metric_type ?? r.data_type) === "boolean" && r.value !== undefined)
    return r.value === 1 ? "true" : "false";
  if (r.string_value) return r.string_value;
  if (r.value !== undefined) return String(Number(r.value.toFixed(4)));
  return "—";
}

function stateClass(r: EvaluationResult) {
  if (r.status === "error") return "is-error";
  if (r.status === "skipped") return "is-skipped";
  if (r.assessment === "pass") return "is-pass";
  if (r.assessment === "fail") return "is-fail";
  return "is-none";
}

function stateLabel(r: EvaluationResult) {
  if (r.status === "error") return "Error";
  if (r.status === "skipped") return "Skipped";
  if (r.assessment === "pass") return "Pass";
  if (r.assessment === "fail") return "Fail";
  return "";
}

// EvaluationChips is the compact form: one chip per result.
export function EvaluationChips({
  results,
  max = 4,
}: {
  results: EvaluationResult[];
  max?: number;
}) {
  if (!results.length) return null;
  const shown = results.slice(0, max);
  return (
    <span className="evaluation-chips" aria-label="Evaluation results">
      {shown.map((r) => (
        <span
          key={r.id}
          className={`evaluation-chip ${stateClass(r)}`}
          title={`${r.name}: ${valueText(r)}${stateLabel(r) ? " · " + stateLabel(r) : ""}${r.status_reason ? " (" + r.status_reason + ")" : ""}${r.edited ? " · edited" : ""}`}
        >
          <span className="evaluation-chip-name">{r.name}</span>
          <span className="evaluation-chip-value">
            {r.status === "error"
              ? "ERROR"
              : r.status === "skipped"
                ? "SKIPPED"
                : valueText(r)}
          </span>
          {r.edited && <span className="evaluation-chip-edited">edited</span>}
        </span>
      ))}
      {results.length > max && (
        <span className="evaluation-chip is-more">+{results.length - max}</span>
      )}
    </span>
  );
}

function RevisionHistory({ id }: { id: string }) {
  const [revs, setRevs] = useState<Revision[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true;
    api<{ data: Revision[] }>(
      `/evaluations/${encodeURIComponent(id)}/revisions`,
    )
      .then((r) => live && setRevs(r.data))
      .catch((e) => live && setError((e as Error).message));
    return () => {
      live = false;
    };
  }, [id]);
  if (error) return <p className="evaluation-note">{error}</p>;
  if (!revs) return <p className="evaluation-note">Loading history…</p>;
  if (!revs.length)
    return <p className="evaluation-note">No earlier values.</p>;
  return (
    <ol className="evaluation-history" aria-label="Earlier values">
      {revs.map((v) => (
        <li key={v.revision}>
          <span>
            Revision {v.revision}: <strong>{valueText(v)}</strong>
            {v.assessment && v.assessment !== "none"
              ? ` · ${v.assessment}`
              : ""}
            {!v.valid ? " · withdrawn" : ""}
          </span>
          <span className="evaluation-note">
            replaced by {v.edited_by}{" "}
            <time dateTime={v.edited_at} title={utcTitle(v.edited_at)}>
              {localTime(v.edited_at)}
            </time>
            {v.reason ? ` — ${v.reason}` : ""}
          </span>
        </li>
      ))}
    </ol>
  );
}

const listPreview = 20;

// judgeSpanOf is the judge span of a judge trace: its ID is the first half
// of the trace ID.
export const judgeSpanOf = (traceID: string) => traceID.slice(0, 16);

// judgeCostText is a result's judge cost as read: the known amount, marked
// partial when some of the run's requests have no price, or Unknown.
export function judgeCostText(r: {
  judge_cost_usd?: string;
  judge_cost_state?: string;
}) {
  if (!r.judge_cost_state) return "";
  if (r.judge_cost_usd === undefined || r.judge_cost_state === "unknown")
    return "Judge cost unknown";
  return `Judge cost ${formatUSD(r.judge_cost_usd)}${r.judge_cost_state === "partial" ? " (partial)" : ""}`;
}

// EvaluationList is the detailed form, one row per result, with the
// source, the evaluator version, the reason of an error, the reasoning
// for content readers and the history of an edited result.
export function EvaluationList({
  results,
  title = "Evaluations",
  onOpenTrace,
}: {
  results: EvaluationResult[];
  title?: string;
  // Opens a result's judge trace (evaluation_tracing); absent when traces
  // are off.
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const [open, setOpen] = useState("");
  const [all, setAll] = useState(false);
  if (!results.length) return null;
  // A long list (a batch on one request) shows its first rows; the rest
  // on demand, so the panel stays readable.
  const shown = all ? results : results.slice(0, listPreview);
  return (
    <section className="evaluation-list" aria-label={title}>
      <h4>
        {title}
        {results.length > 1 ? ` · ${results.length}` : ""}
      </h4>
      <ul>
        {shown.map((r) => (
          <li key={r.id} className={stateClass(r)}>
            <div className="evaluation-row">
              <span className="evaluation-name">{r.name}</span>
              <span className="evaluation-value">{valueText(r)}</span>
              {stateLabel(r) && (
                <span className={`evaluation-state ${stateClass(r)}`}>
                  {stateLabel(r)}
                </span>
              )}
              {r.edited && (
                <button
                  type="button"
                  className="evaluation-edited"
                  aria-expanded={open === r.id}
                  onClick={() => setOpen(open === r.id ? "" : r.id)}
                >
                  edited
                </button>
              )}
            </div>
            <div className="evaluation-meta">
              <span>{sourceLabels[r.source] ?? r.source}</span>
              {r.submitter && <span>by {r.submitter}</span>}
              {r.scope && <span>on the {r.scope.replace("_", " ")}</span>}
              {r.evaluator_version !== undefined && (
                <span>version {r.evaluator_version}</span>
              )}
              <time dateTime={r.created_at} title={utcTitle(r.created_at)}>
                {localTime(r.created_at)}
              </time>
            </div>
            {(r.judge_trace_id || r.judge_cost_state) && (
              <div className="evaluation-judge">
                {r.judge_trace_id && onOpenTrace && (
                  <button
                    type="button"
                    className="link-button"
                    aria-label={`View judge trace of ${r.name}`}
                    onClick={() =>
                      onOpenTrace(
                        r.judge_trace_id!,
                        judgeSpanOf(r.judge_trace_id!),
                      )
                    }
                  >
                    View judge trace
                  </button>
                )}
                {judgeCostText(r) && <span>{judgeCostText(r)}</span>}
              </div>
            )}
            {r.status && r.status !== "ok" && (
              <p className="evaluation-reason">
                {r.status_reason ? r.status_reason.replace(/_/g, " ") : ""}
                {r.error?.message ? ` — ${r.error.message}` : ""}
              </p>
            )}
            {r.comment && <p className="evaluation-comment">{r.comment}</p>}
            {r.reasoning_state === "shown" && r.reasoning && (
              <p className="evaluation-reasoning">{r.reasoning}</p>
            )}
            {r.reasoning_state === "reader_grant_required" && (
              <p className="evaluation-note">
                Reasoning hidden: reading it needs the sent view of this team
                (content_sent:read).
              </p>
            )}
            {r.reasoning_state === "expired" && (
              <p className="evaluation-note">Reasoning expired.</p>
            )}
            {open === r.id && <RevisionHistory id={r.id} />}
          </li>
        ))}
      </ul>
      {shown.length < results.length && (
        <button
          type="button"
          className="secondary evaluation-more"
          onClick={() => setAll(true)}
        >
          Show all {results.length} results
        </button>
      )}
    </section>
  );
}

// useRequestEvaluations reads the results of the requests on screen in one
// call, keyed by request ID; empty while disabled.
export function useRequestEvaluations(
  requestIDs: string[],
  enabled: boolean,
): Record<string, EvaluationResult[]> {
  const [byRequest, setByRequest] = useState<
    Record<string, EvaluationResult[]>
  >({});
  const key = enabled ? requestIDs.slice(0, 200).join(",") : "";
  useEffect(() => {
    if (!key) {
      setByRequest({});
      return;
    }
    let live = true;
    // Every result of the page's requests: follow the cursor (at most five
    // pages of 200).
    const load = async () => {
      const out: Record<string, EvaluationResult[]> = {};
      let cursor = "";
      for (let pages = 0; pages < 5; pages++) {
        const page = await api<{
          data: EvaluationResult[];
          next_cursor?: string;
        }>(
          `/evaluations?limit=200&request_id=${encodeURIComponent(key)}${cursor ? "&cursor=" + encodeURIComponent(cursor) : ""}`,
        );
        for (const r of page.data) {
          if (!r.request_id) continue;
          (out[r.request_id] ??= []).push(r);
        }
        if (!page.next_cursor) break;
        cursor = page.next_cursor;
      }
      return out;
    };
    load()
      .then((out) => live && setByRequest(out))
      .catch(() => live && setByRequest({}));
    return () => {
      live = false;
    };
  }, [key]);
  return byRequest;
}

// useJudgedBy reads, in one call, what the judge requests on screen judged
// (evaluation_tracing): the result each judge trace produced,
// keyed by that trace ID; empty while disabled. A failed run that will be
// retried has no result yet, so its row names nothing.
export function useJudgedBy(
  judgeTraceIDs: string[],
  enabled: boolean,
): Record<string, EvaluationResult> {
  const [byTrace, setByTrace] = useState<Record<string, EvaluationResult>>({});
  const key = enabled
    ? [...new Set(judgeTraceIDs.filter((id) => /^[0-9a-f]{32}$/.test(id)))]
        .slice(0, 200)
        .join(",")
    : "";
  useEffect(() => {
    if (!key) {
      setByTrace({});
      return;
    }
    let live = true;
    api<{ data: EvaluationResult[] }>(
      `/evaluations?limit=200&judge_trace_id=${encodeURIComponent(key)}`,
    )
      .then((page) => {
        if (!live) return;
        const out: Record<string, EvaluationResult> = {};
        for (const r of page.data)
          if (r.judge_trace_id && !out[r.judge_trace_id])
            out[r.judge_trace_id] = r;
        setByTrace(out);
      })
      .catch(() => live && setByTrace({}));
    return () => {
      live = false;
    };
  }, [key]);
  return byTrace;
}
