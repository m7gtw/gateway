import { useEffect, useState } from "react";
import { api } from "./api";
import "./agentSessionGraph.css";

type Basis = "observed" | "asserted";
type GraphGroup = {
  id: string;
  basis: Basis;
  steps: number[];
  first_at: string;
  last_at: string;
};
type GraphStep = {
  index: number;
  kind: "model_call" | "tool_call";
  at: string;
  offset_ms: number;
  request_id: string;
  trace_id: string;
  span_id: string | null;
  parent_span_id: string | null;
  key_id: string;
  principal: string;
  operation: string;
  model: string;
  provider: string | null;
  status: number;
  outcome: string;
  duration_ms: number;
  input_tokens: number | null;
  output_tokens: number | null;
  finish_reasons: string[];
  tool_requested: boolean;
  tool_name: string | null;
  tool_server: string | null;
  agent_id: string | null;
  turn_id: string | null;
  agent_context_recorded: boolean;
};
type GraphEdge = {
  from: number;
  to: number;
  relation: "caused_by_span" | "same_turn_next";
  basis: Basis;
};
export type AgentGraph = {
  session_id: string;
  observed_at: string;
  parent_sessions: { session_id: string; basis: Basis; visible: boolean }[];
  child_sessions: {
    session_id: string;
    basis: Basis;
    steps: number;
    first_at: string;
    last_at: string;
  }[];
  child_sessions_truncated: boolean;
  agents: GraphGroup[];
  turns: GraphGroup[];
  traces: GraphGroup[];
  steps: GraphStep[];
  steps_truncated: boolean;
  edges: GraphEdge[];
  totals: {
    steps: number;
    model_calls: number;
    tool_calls: number;
    errors: number;
    duration_ms: number;
    // Null when no model call reported them: unknown is not zero.
    input_tokens: number | null;
    output_tokens: number | null;
    input_reported_steps: number;
    output_reported_steps: number;
    child_sessions: number;
    truncated: boolean;
  };
  gaps: { code: string; message: string }[];
};

const relationLabel: Record<GraphEdge["relation"], string> = {
  caused_by_span: "continues trace of",
  same_turn_next: "next in turn after",
};

function BasisBadge({ basis }: { basis: Basis }) {
  return (
    <span
      className={`agent-basis agent-basis-${basis}`}
      title={
        basis === "observed"
          ? "Seen by the gateway"
          : "Declared by the client, not authenticated"
      }
    >
      {basis}
    </span>
  );
}

// AgentSessionGraph (agent_sessions) shows one session's steps as
// a timeline grouped by declared turn, with every relationship labelled as
// observed by the gateway or asserted by the client. It asks the server with
// the log query's range; the server applies the viewer's team scope.
// rulerLabel prints a duration on the session's time axis.
function rulerLabel(ms: number) {
  return ms >= 1000
    ? `${+(ms / 1000).toFixed(ms >= 10000 ? 0 : 1)} s`
    : `${Math.round(ms)} ms`;
}

// durationPlace puts a step's duration after its bar, before it when the
// bar ends near the right edge, or over its start when the bar spans the
// session; the label never leaves the track.
function durationPlace(start: number, end: number) {
  if (end <= 0.8) return { left: `${end * 100}%` };
  if (start >= 0.2) return { right: `${(1 - start) * 100}%` };
  return { left: `${start * 100}%` };
}

export function AgentSessionGraph({
  sessionID,
  logQuery,
  onOpenSession,
  onOpenRequest,
}: {
  sessionID: string;
  logQuery: string;
  onOpenSession: (id: string) => void;
  onOpenRequest?: (id: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [graph, setGraph] = useState<AgentGraph | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    setGraph(null);
    setError("");
    if (!open) return;
    const controller = new AbortController();
    const source = new URLSearchParams(logQuery);
    const q = new URLSearchParams();
    for (const key of ["from", "to"]) {
      const value = source.get(key);
      if (value) q.set(key, value);
    }
    api<AgentGraph>(`/sessions/${encodeURIComponent(sessionID)}/graph?${q}`, {
      signal: controller.signal,
    })
      .then((g) => !controller.signal.aborted && setGraph(g))
      .catch((e: Error & { status?: number }) => {
        if (controller.signal.aborted) return;
        setError(
          e.status === 404
            ? "No step of this session is visible to you in this range."
            : e.message,
        );
      });
    return () => controller.abort();
  }, [open, sessionID, logQuery]);
  const total = graph
    ? Math.max(
        1,
        ...graph.steps.map((s) => s.offset_ms + Math.max(s.duration_ms, 1)),
      )
    : 1;
  // Steps without a declared turn form their own lane at the end.
  const lanes = graph
    ? [
        ...graph.turns.map((t) => ({ label: `Turn ${t.id}`, steps: t.steps })),
        {
          label: "No declared turn",
          steps: graph.steps.filter((s) => !s.turn_id).map((s) => s.index),
        },
      ].filter((l) => l.steps.length > 0)
    : [];
  return (
    <section className="agent-graph" aria-label="Agent session graph">
      <button
        type="button"
        className="identity-button"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        {open ? "Hide agent graph" : "Show agent graph"}
      </button>
      {open && error && (
        <div className="identity-message" role="alert">
          {error}
        </div>
      )}
      {open && !error && !graph && (
        <div className="agent-graph-loading" aria-busy="true">
          Loading agent graph…
        </div>
      )}
      {open && graph && (
        <div className="agent-graph-body">
          <div className="agent-graph-meta">
            <span>
              <small>Steps</small>
              <strong>
                {graph.totals.steps}
                {graph.totals.errors ? ` · ${graph.totals.errors} errors` : ""}
              </strong>
            </span>
            <span>
              <small>Tokens in / out</small>
              <strong>
                {graph.totals.input_tokens ?? "unknown"} /{" "}
                {graph.totals.output_tokens ?? "unknown"}
              </strong>
              <small>
                reported by {graph.totals.input_reported_steps} /{" "}
                {graph.totals.output_reported_steps} of{" "}
                {graph.totals.model_calls} model calls
                {graph.totals.truncated ? " · first 200 steps only" : ""} ·
                child sessions not included
              </small>
            </span>
            <span>
              <small>Agents</small>
              <strong>{graph.agents.map((a) => a.id).join(", ") || "—"}</strong>
              {graph.agents.length > 0 && <BasisBadge basis="asserted" />}
            </span>
          </div>
          {graph.parent_sessions.length > 0 && (
            <div className="agent-graph-links">
              <small>Parent session</small>
              {graph.parent_sessions.map((p) =>
                p.visible ? (
                  <button
                    key={p.session_id}
                    type="button"
                    className="agent-link"
                    onClick={() => onOpenSession(p.session_id)}
                  >
                    {p.session_id}
                  </button>
                ) : (
                  <code key={p.session_id}>{p.session_id}</code>
                ),
              )}
              <BasisBadge basis="asserted" />
            </div>
          )}
          {graph.child_sessions.length > 0 && (
            <div className="agent-graph-links">
              <small>Child sessions</small>
              {graph.child_sessions.map((c) => (
                <button
                  key={c.session_id}
                  type="button"
                  className="agent-link"
                  onClick={() => onOpenSession(c.session_id)}
                >
                  {c.session_id} · {c.steps} steps
                </button>
              ))}
              <BasisBadge basis="asserted" />
            </div>
          )}
          {/* A time ruler over the step bars: the bars had no
              scale, so their offsets and widths could not be read. */}
          {lanes.length > 0 && (
            <div className="agent-ruler" aria-label="Session time ruler">
              {[0, 0.25, 0.5, 0.75, 1].map((f) => (
                <span key={f} style={{ left: `${f * 100}%` }}>
                  {rulerLabel(f * total)}
                </span>
              ))}
            </div>
          )}
          {lanes.map((lane) => (
            <div className="agent-lane" key={lane.label}>
              <h4>
                {lane.label}
                {lane.label !== "No declared turn" && (
                  <BasisBadge basis="asserted" />
                )}
              </h4>
              <ol>
                {lane.steps.map((i) => {
                  const s = graph.steps[i];
                  const into = graph.edges.filter((e) => e.to === i);
                  return (
                    <li
                      key={i}
                      className={`agent-step ${s.status >= 400 ? "agent-step-bad" : ""}`}
                    >
                      <div className="agent-step-track" aria-hidden="true">
                        <div
                          className="agent-step-bar"
                          style={{
                            marginLeft: `${(s.offset_ms / total) * 100}%`,
                            width: `${Math.max(1, (Math.max(s.duration_ms, 1) / total) * 100)}%`,
                          }}
                        />
                        <span
                          className="agent-step-duration"
                          style={durationPlace(
                            s.offset_ms / total,
                            (s.offset_ms + Math.max(s.duration_ms, 1)) / total,
                          )}
                        >
                          {rulerLabel(s.duration_ms)}
                        </span>
                      </div>
                      <div className="agent-step-head">
                        <span className="agent-step-index">#{i + 1}</span>
                        <strong>
                          {s.kind === "tool_call"
                            ? `Tool ${s.tool_name ?? ""}`
                            : `${s.operation} · ${s.model}`}
                        </strong>
                        <span>
                          {s.status} · {s.duration_ms} ms · +{s.offset_ms} ms
                        </span>
                      </div>
                      <div className="agent-step-facts">
                        {onOpenRequest && s.kind === "model_call" ? (
                          <button
                            type="button"
                            className="agent-link"
                            onClick={() => onOpenRequest(s.request_id)}
                          >
                            {s.request_id}
                          </button>
                        ) : (
                          <code>{s.request_id}</code>
                        )}
                        {s.agent_id && (
                          <span>
                            agent {s.agent_id} <BasisBadge basis="asserted" />
                          </span>
                        )}
                        {s.kind === "model_call" && s.input_tokens !== null && (
                          <span>
                            {s.input_tokens} / {s.output_tokens ?? "?"} tokens
                          </span>
                        )}
                        {s.finish_reasons.length > 0 && (
                          <span>
                            finish {s.finish_reasons.join(", ")}
                            {s.tool_requested ? " · requested a tool" : ""}
                          </span>
                        )}
                        {s.tool_server && <span>server {s.tool_server}</span>}
                        {!s.agent_context_recorded && (
                          <span className="agent-muted">
                            no agent context recorded
                          </span>
                        )}
                      </div>
                      {into.length > 0 && (
                        <ul className="agent-edges">
                          {into.map((e) => (
                            <li key={`${e.from}-${e.relation}`}>
                              {relationLabel[e.relation]} #{e.from + 1}{" "}
                              <BasisBadge basis={e.basis} />
                            </li>
                          ))}
                        </ul>
                      )}
                    </li>
                  );
                })}
              </ol>
            </div>
          ))}
          <details className="agent-gaps">
            <summary>What this graph does not record</summary>
            <ul>
              {graph.gaps.map((g) => (
                <li key={g.code}>{g.message}</li>
              ))}
            </ul>
          </details>
        </div>
      )}
    </section>
  );
}
