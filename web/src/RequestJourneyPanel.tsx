import { useEffect, useState } from "react";
import { Check, Link2 } from "lucide-react";
import { api, type Event } from "./api";
import { Identifier } from "./Identifier";
import { formatUSD, localTime, utcTitle } from "./format";
import { evaluatorLabel, judgeTarget, type JudgeOf } from "./TraceDrawer";
import "./requestJourney.css";

export type JourneyFact = { name: string; value: string };
export type JourneyStage = { id: string; state: string; facts: JourneyFact[] };
export type JourneyGap = { code: string; stage: string; message: string };
export type JourneyRelated = {
  at: string;
  request_id: string;
  operation: string;
  model: string;
  status: number;
  duration_ms: number;
};
// One provider send of a retried or fallen-back request
// (journey_attempt_lines); valuation fields only for analytics readers.
export type JourneySend = {
  attempt: number;
  provider: string;
  model: string;
  outcome: string;
  status?: number;
  final: boolean;
  valuation_state?: string;
  valuation_reason?: string;
  amount_usd?: string;
  input_tokens?: number;
  output_tokens?: number;
};
export type JourneyEvent = Event & {
  valuation_state?: string;
  valuation_reason?: string;
  amount_usd?: string;
};
export type RequestJourney = {
  request_id: string;
  permalink: string;
  event: JourneyEvent;
  events: JourneyEvent[];
  events_truncated: boolean;
  stages: JourneyStage[];
  trace: { trace_id: string; related: JourneyRelated[]; truncated: boolean };
  session?: { session_id: string };
  gaps: JourneyGap[];
  valuation_shown: boolean;
  upstream_sends?: JourneySend[];
  // The request's stored trace (span_store).
  stored_trace?: { trace_id: string; span_id: string; source?: string };
  span_state?: string;
  // On a judge's own request (evaluation_tracing): what it
  // judged.
  judge_of?: JudgeOf;
};

const outcomeLabels: Record<string, string> = {
  answered: "Answered",
  provider_error: "Provider error",
  transport_failure: "No answer",
  unmeasured_answer: "Answer not measured",
};

export const fetchJourney = (id: string, signal?: AbortSignal) =>
  api<RequestJourney>(`/requests/${encodeURIComponent(id)}/journey`, {
    signal,
  });

// The permalink holds only the request ID: opening it asks the server again
// with the viewer's own session, which answers 404 outside their access.
export function journeyLink(requestID: string) {
  return `${window.location.origin}${window.location.pathname}#/logs/request/${encodeURIComponent(requestID)}`;
}

export function journeyIDFromHash(hash = window.location.hash) {
  const match = /^#\/logs\/request\/([A-Za-z0-9._:%-]{1,400})$/.exec(hash);
  if (!match) return null;
  try {
    const id = decodeURIComponent(match[1]);
    return /^[A-Za-z0-9._:-]{1,128}$/.test(id) ? id : null;
  } catch {
    return null;
  }
}

const stageLabels: Record<string, string> = {
  received: "Client request received",
  admission: "Admission and guardrails",
  routing: "Routing",
  upstream: "Upstream provider",
  response: "Response",
  accounting: "Valuation",
};

const stateLabels: Record<string, string> = {
  recorded: "Recorded",
  passed: "Passed",
  refused: "Refused by the gateway",
  blocked: "Blocked by a guardrail",
  cache_hit: "Served from cache",
  skipped: "Skipped",
  not_reached: "Not reached",
  failed: "Failed",
  succeeded: "Succeeded",
  known: "Known cost",
  partial: "Partial cost",
  unknown: "Unknown cost",
  unvalued: "Not valued",
};

const factLabels: Record<string, string> = {
  at: "At",
  principal: "Principal",
  key_id: "Key",
  team: "Team",
  owner: "Owner",
  end_user: "End user (client-declared)",
  session_id: "Session (client-declared)",
  operation: "Operation",
  tag_sources: "Tag sources",
  client_ip: "Client address (verified)",
  guardrail: "Guardrail",
  error_code: "Gateway error",
  requested_model: "Requested model",
  model: "Model",
  auto_route: "Auto-route alias",
  auto_route_baseline: "Auto-route baseline",
  auto_route_choice: "Auto-route choice",
  auto_route_reason: "Auto-route reason",
  auto_route_transition: "Auto-route cache transition",
  cache_kind: "Cache",
  provider: "Provider",
  attempts: "Attempts",
  service_tier: "Service tier",
  timeout_kind: "Timeout",
  stream_settle: "Settle on disconnect",
  status: "HTTP status",
  duration_ms: "Duration (ms)",
  ttfb_ms: "Time to first byte (ms)",
  input_tokens: "Input tokens",
  output_tokens: "Output tokens",
  cached_input_tokens: "Cached input tokens",
  valuation_reason: "Valuation basis",
  amount_usd: "Amount",
};

// Facts that are identifiers stay on one line with a copy button, money
// goes through the console's formatter, and instants show local time with
// the UTC instant as a tooltip, like the request table (the
// drawer printed `USD 0.000001860000000000000000`, a raw UTC ISO string
// wrapping to two lines, and split `eval:rule:rule_...` mid-identifier).
const identifierFacts = new Set([
  "principal",
  "key_id",
  "owner",
  "session_id",
  "end_user",
  "trace_id",
  "request_id",
]);
function FactValue({ fact }: { fact: JourneyFact }) {
  if (fact.name === "at")
    return (
      <time dateTime={fact.value} title={utcTitle(fact.value)}>
        {localTime(fact.value)}
      </time>
    );
  if (fact.name === "amount_usd") return <>{formatUSD(fact.value)}</>;
  if (identifierFacts.has(fact.name))
    return <Identifier value={fact.value} max={18} />;
  return <>{fact.value}</>;
}

function stateTone(state: string) {
  if (["failed", "refused", "blocked", "unknown"].includes(state)) return "bad";
  if (["not_reached", "skipped", "unvalued", "partial"].includes(state))
    return "muted";
  return "ok";
}

// RequestJourneyPanel replaces the fixed three-step sketch when
// request_journey is on: every stage, fact and gap comes from the server.
export function RequestJourneyPanel({
  requestID,
  onOpenRequest,
  csrf = "",
  canErase = false,
  onOpenTrace,
}: {
  requestID: string;
  onOpenRequest: (id: string) => void;
  // Opens the stored trace of the request (span_store); absent when off.
  onOpenTrace?: (traceID: string, spanID: string) => void;
  csrf?: string;
  // Global administrators may erase a stored client address.
  canErase?: boolean;
}) {
  const [journey, setJourney] = useState<RequestJourney | null>(null);
  const [error, setError] = useState("");
  const [copied, setCopied] = useState(false);
  const [eraseNote, setEraseNote] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    setJourney(null);
    setError("");
    fetchJourney(requestID, controller.signal)
      .then(setJourney)
      .catch((e: Error & { status?: number }) => {
        if (controller.signal.aborted) return;
        setError(
          e.status === 404
            ? "No request with this ID is visible to you."
            : e.message,
        );
      });
    return () => controller.abort();
  }, [requestID]);
  if (error)
    return (
      <div className="journey-error" role="alert">
        {error}
      </div>
    );
  if (!journey)
    return (
      <div className="journey" aria-busy="true">
        Loading journey…
      </div>
    );
  const clientIP = journey.stages[0]?.facts.find((f) => f.name === "client_ip");
  const erase = () => {
    if (!window.confirm("Erase the stored client address of this request?"))
      return;
    setEraseNote("");
    api<{ deleted: number }>(
      "/client-sources/erase",
      {
        method: "POST",
        body: JSON.stringify({ request_id: journey.request_id }),
      },
      csrf,
    )
      .then(() => {
        setEraseNote("Client address erased. Usage records are unchanged.");
        setJourney({
          ...journey,
          stages: journey.stages.map((s) => ({
            ...s,
            facts: s.facts.filter((f) => f.name !== "client_ip"),
          })),
        });
      })
      .catch((e: Error) => setEraseNote(e.message));
  };
  const gapsByStage = new Map<string, JourneyGap[]>();
  for (const gap of journey.gaps)
    gapsByStage.set(gap.stage, [...(gapsByStage.get(gap.stage) ?? []), gap]);
  return (
    <section className="request-journey" aria-label="Request journey">
      <div className="journey-actions">
        <button
          type="button"
          className="secondary"
          onClick={() => {
            void navigator.clipboard
              ?.writeText(journeyLink(journey.request_id))
              .then(() => {
                setCopied(true);
                setTimeout(() => setCopied(false), 1500);
              });
          }}
        >
          {copied ? <Check size={14} /> : <Link2 size={14} />}{" "}
          {copied ? "Link copied" : "Copy link"}
        </button>
        <small>The link opens only for people who can already see it.</small>
        {onOpenTrace && journey.stored_trace && (
          <button
            type="button"
            className="secondary"
            onClick={() =>
              onOpenTrace(
                journey.stored_trace!.trace_id,
                journey.stored_trace!.span_id,
              )
            }
          >
            Open trace
          </button>
        )}
        {canErase && clientIP && (
          <button type="button" className="secondary" onClick={erase}>
            Erase client address
          </button>
        )}
      </div>
      {journey.judge_of && (
        <p className="journey-judge-of" aria-label="Judge of">
          <strong>Judge of</strong>{" "}
          <Identifier value={judgeTarget(journey.judge_of)} max={28} />
          <span title={journey.judge_of.evaluator_id}>
            Evaluator {evaluatorLabel(journey.judge_of)}
          </span>
          {onOpenTrace && journey.judge_of.trace_id && (
            <button
              type="button"
              className="link-button"
              onClick={() =>
                onOpenTrace(
                  journey.judge_of!.trace_id!,
                  journey.judge_of!.span_id ?? "",
                )
              }
            >
              View evaluated trace
            </button>
          )}
          {journey.judge_of.request_id && (
            <button
              type="button"
              className="link-button"
              onClick={() => onOpenRequest(journey.judge_of!.request_id!)}
            >
              Open evaluated request
            </button>
          )}
        </p>
      )}
      {eraseNote && (
        <p className="drawer-intro" role="status">
          {eraseNote}
        </p>
      )}
      <ol className="journey journey-stages">
        {journey.stages.map((stage, i) => (
          <li key={stage.id} className="journey-stage">
            <div className="journey-node">
              <span>{i + 1}</span>
              <div>
                <strong>{stageLabels[stage.id] ?? stage.id}</strong>
                <small
                  className={`journey-state journey-state-${stateTone(stage.state)}`}
                >
                  {stateLabels[stage.state] ?? stage.state}
                </small>
              </div>
            </div>
            {stage.facts.length > 0 && (
              <dl className="journey-facts">
                {stage.facts.map((f) => (
                  <div key={f.name}>
                    <dt>{factLabels[f.name] ?? f.name}</dt>
                    <dd>
                      <FactValue fact={f} />
                    </dd>
                  </div>
                ))}
              </dl>
            )}
            {stage.id === "upstream" && !!journey.upstream_sends?.length && (
              <ol
                className="journey-list journey-sends"
                aria-label="Provider sends"
              >
                {journey.upstream_sends.map((send) => (
                  <li key={send.attempt}>
                    <strong>
                      Send {send.attempt}
                      {send.final ? " (final)" : ""}
                    </strong>{" "}
                    {send.provider} · {send.model} ·{" "}
                    {outcomeLabels[send.outcome] ?? send.outcome}
                    {send.status !== undefined ? ` · HTTP ${send.status}` : ""}
                    {send.valuation_state && (
                      <small>
                        {" "}
                        ·{" "}
                        {stateLabels[send.valuation_state] ??
                          send.valuation_state}
                        {send.amount_usd !== undefined
                          ? ` · ${formatUSD(send.amount_usd)}`
                          : ""}
                        {send.input_tokens !== undefined
                          ? ` · ${send.input_tokens} in / ${send.output_tokens ?? 0} out`
                          : ""}
                      </small>
                    )}
                  </li>
                ))}
              </ol>
            )}
            {(gapsByStage.get(stage.id) ?? []).map((gap) => (
              <p className="journey-gap" key={gap.code} data-gap={gap.code}>
                Not recorded: {gap.message}
              </p>
            ))}
          </li>
        ))}
      </ol>
      {journey.events.length > 1 && (
        <section className="journey-section">
          <h3>Records with this request ID</h3>
          <p className="drawer-intro">
            The client reused this ID {journey.events.length} times
            {journey.events_truncated ? " (oldest not shown)" : ""}; the stages
            describe the latest.
          </p>
          <ul className="journey-list">
            {journey.events.map((e, i) => (
              <li key={i}>
                <time dateTime={e.at} title={utcTitle(e.at)}>
                  {localTime(e.at)}
                </time>{" "}
                {e.operation} · {e.model} · HTTP {e.status}
              </li>
            ))}
          </ul>
        </section>
      )}
      <section className="journey-section">
        <h3>Same trace</h3>
        {onOpenTrace && journey.stored_trace && (
          <p className="drawer-intro">
            The gateway stored this request's spans: stage, attempt and
            guardrail timing are in its trace.
          </p>
        )}
        {journey.trace.related.length === 0 ? (
          <p className="drawer-intro">
            {journey.trace.trace_id
              ? "No other request you can see shares this trace."
              : "This record has no trace ID."}
          </p>
        ) : (
          <ul className="journey-list">
            {journey.trace.related.map((r) => (
              <li key={r.request_id + r.at}>
                <button
                  type="button"
                  className="link-button"
                  onClick={() => onOpenRequest(r.request_id)}
                >
                  {r.request_id}
                </button>{" "}
                {r.operation} · {r.model} · HTTP {r.status} · {r.duration_ms} ms
              </li>
            ))}
            {journey.trace.truncated && <li>More requests not shown.</li>}
          </ul>
        )}
      </section>
    </section>
  );
}
