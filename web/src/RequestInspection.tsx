import { useEffect, useState, type ReactNode } from "react";
import type { Event } from "./api";
import { formatUSD } from "./format";
import type { JourneySend } from "./RequestJourneyPanel";
import { fetchTrace, type TraceSpan } from "./TraceDrawer";

const outcomes: Record<string, string> = {
  answered: "Answered",
  provider_error: "Provider error",
  transport_failure: "No answer",
  unmeasured_answer: "Answer not measured",
};

function words(value: string) {
  return value.replaceAll("_", " ");
}

function metadata(
  attributes: Record<string, unknown> | undefined,
  key: string,
) {
  const value = attributes?.[key];
  return typeof value === "string" ? value : undefined;
}

function Fact({ name, children }: { name: string; children: ReactNode }) {
  return (
    <div>
      <dt>{name}</dt>
      <dd>{children}</dd>
    </div>
  );
}

function Attempt({ send, span }: { send?: JourneySend; span?: TraceSpan }) {
  const attributes = span?.attributes;
  const transition = span?.events?.find(
    ({ name }) => name === "retry" || name === "fallback",
  );
  const failure = span?.events?.find(({ name }) => name === "attempt_failed");
  const reason =
    metadata(transition?.attributes, "reason") ??
    metadata(attributes, "fallback_reason");
  const move =
    transition?.name === "retry" || attributes?.retry === true
      ? "Retry"
      : "Fallback";
  const status = span?.http_status ?? send?.status;
  const outcome =
    metadata(attributes, "outcome") || send?.outcome || span?.status;
  const attempt = span?.attempt ?? send?.attempt;
  const provider = span?.provider || send?.provider;
  const target = span?.provider_model || send?.model;
  const latency = span ? `${span.duration_us / 1000} ms` : undefined;
  const final = attributes?.final ?? send?.final;
  const timeout = metadata(attributes, "timeout_kind");
  const cause = metadata(failure?.attributes, "cause");
  const wire = metadata(attributes, "wire_api");
  const outcomeLabel = outcome
    ? (outcomes[outcome] ?? words(outcome))
    : undefined;
  return (
    <li>
      <details>
        <summary>
          <strong>
            Attempt {attempt}
            {final === true ? " (final)" : ""}
          </strong>
          <span>
            {[provider, target].filter(Boolean).join(" / ") ||
              "Target not recorded"}
          </span>
          <span>
            {status !== undefined
              ? `HTTP ${status}`
              : (outcomeLabel ?? "Status not recorded")}
          </span>
          <span>{latency ?? "Latency not recorded"}</span>
          {(transition || reason) && (
            <span>
              {move}
              {reason ? ` · ${words(reason)}` : ""}
            </span>
          )}
        </summary>
        <dl className="inspection-facts">
          {outcomeLabel && <Fact name="Outcome">{outcomeLabel}</Fact>}
          <Fact name="Retry or fallback reason">
            {reason ? words(reason) : "Not recorded"}
          </Fact>
          {wire && <Fact name="Upstream API">{wire}</Fact>}
          {timeout && <Fact name="Timeout">{words(timeout)}</Fact>}
          {cause && <Fact name="Failure cause">{words(cause)}</Fact>}
          {send?.valuation_state && (
            <Fact name="Valuation">
              {send.valuation_state}
              {send.valuation_reason && ` · ${words(send.valuation_reason)}`}
              {send.amount_usd !== undefined &&
                ` · ${formatUSD(send.amount_usd)}`}
            </Fact>
          )}
          {send?.input_tokens !== undefined && (
            <Fact name="Input tokens">{send.input_tokens}</Fact>
          )}
          {send?.output_tokens !== undefined && (
            <Fact name="Output tokens">{send.output_tokens}</Fact>
          )}
        </dl>
      </details>
    </li>
  );
}

export function RequestInspection({
  event,
  tracesOn,
  storedTrace,
  sends = [],
  blockedGuardrail,
}: {
  event: Event & { guardrail_blocked?: string };
  tracesOn: boolean;
  storedTrace?: { trace_id: string; span_id: string };
  sends?: JourneySend[];
  blockedGuardrail?: string;
}) {
  const traceID = event.trace_id || storedTrace?.trace_id;
  const rootID =
    storedTrace?.trace_id === traceID ? storedTrace?.span_id : undefined;
  const requestID = event.request_id;
  const [view, setView] = useState<{ spans: TraceSpan[]; partial?: boolean }>();
  useEffect(() => {
    if (!tracesOn || !traceID) return;
    const controller = new AbortController();
    fetchTrace(traceID, controller.signal)
      .then((trace) => {
        if (controller.signal.aborted) return;
        const matches = trace.spans.filter(
          (span) => span.request_id === requestID,
        );
        const roots = matches.filter((span) => span.kind === "request");
        // Reused IDs can appear more than once in the same trace.
        const root =
          rootID || (roots.length === 1 ? roots[0].span_id : undefined);
        setView({
          spans: root
            ? matches.filter((span) => span.parent_span_id === root)
            : [],
          partial: trace.truncated || !root,
        });
      })
      .catch(() => {
        if (!controller.signal.aborted) setView({ spans: [], partial: true });
      });
    return () => controller.abort();
  }, [requestID, rootID, traceID, tracesOn]);

  const spans = tracesOn ? (view?.spans ?? []) : [];
  const attempts = new Map<number, { send?: JourneySend; span?: TraceSpan }>();
  for (const send of sends) attempts.set(send.attempt, { send });
  for (const span of spans) {
    if (span.kind === "provider_attempt" && span.attempt != null)
      attempts.set(span.attempt, { ...attempts.get(span.attempt), span });
  }
  const guards = spans.filter((span) => span.kind === "guardrail");
  const blocked = blockedGuardrail ?? event.guardrail_blocked;
  const recordedBlock = guards.some(
    (span) =>
      metadata(span.attributes, "guardrail") === blocked &&
      metadata(span.attributes, "outcome") === "blocked",
  );
  const blockedStage =
    event.error_code === "guardrail_blocked_output"
      ? "Output"
      : event.error_code === "guardrail_blocked"
        ? "Input"
        : "Stage not recorded";
  const loading = tracesOn && !!traceID && !view;

  return (
    <div className="request-inspection" aria-busy={loading}>
      <section aria-label="Upstream attempts">
        <h3>Upstream attempts</h3>
        {attempts.size ? (
          <ol className="inspection-rows">
            {[...attempts.entries()]
              .sort(([a], [b]) => a - b)
              .map(([id, attempt]) => (
                <Attempt key={id} {...attempt} />
              ))}
          </ol>
        ) : loading ? (
          <p>Loading attempts…</p>
        ) : event.attempts === 1 && event.provider ? (
          <ol className="inspection-rows">
            <li>
              <details>
                <summary>
                  <strong>Attempt 1</strong>
                  <span>{event.provider}</span>
                  <span>Target, status and latency not recorded</span>
                </summary>
                <dl className="inspection-facts">
                  {event.model && (
                    <Fact name="Gateway model">{event.model}</Fact>
                  )}
                  <Fact name="Request HTTP status">{event.status}</Fact>
                </dl>
              </details>
            </li>
          </ol>
        ) : (
          <p>No per-attempt details recorded.</p>
        )}
        {event.attempts != null &&
          event.attempts > 1 &&
          event.attempts > attempts.size && (
            <p>
              {event.attempts} attempts · {attempts.size} with details
            </p>
          )}
      </section>
      <section aria-label="Guardrail outcomes">
        <h3>Guardrail outcomes</h3>
        {guards.length || blocked ? (
          <ul className="inspection-rows">
            {guards.map((span) => {
              const attributes = span.attributes;
              const name = metadata(attributes, "guardrail") ?? span.name;
              const stage = metadata(attributes, "stage");
              const action = metadata(attributes, "outcome");
              const reason = metadata(attributes, "reason");
              const mode = metadata(attributes, "mode");
              const findings = attributes?.findings;
              const findingReason =
                typeof findings === "number" && findings > 0
                  ? `${findings} ${findings === 1 ? "finding" : "findings"}`
                  : action === "passed" && findings === 0
                    ? "No findings"
                    : "Reason not recorded";
              return (
                <li key={span.span_id}>
                  <details>
                    <summary>
                      <strong>{name}</strong>
                      <span>{stage ?? "Stage not recorded"}</span>
                      <span>
                        {action ? words(action) : "Action not recorded"}
                      </span>
                      <span>{reason ? words(reason) : findingReason}</span>
                    </summary>
                    <dl className="inspection-facts">
                      {mode && (
                        <Fact name="Enforcement">
                          {mode === "block" ? "Enforced" : words(mode)}
                        </Fact>
                      )}
                      <Fact name="Check duration">
                        {span.duration_us / 1000} ms
                      </Fact>
                    </dl>
                  </details>
                </li>
              );
            })}
            {blocked && !recordedBlock && (
              <li>
                <details>
                  <summary>
                    <strong>{blocked}</strong>
                    <span>{blockedStage}</span>
                    <span>Blocked</span>
                    <span>
                      {event.error_code
                        ? words(event.error_code)
                        : "Reason not recorded"}
                    </span>
                  </summary>
                  <p>Blocking decision from the request log.</p>
                </details>
              </li>
            )}
          </ul>
        ) : (
          <p>
            {loading
              ? "Loading guardrails…"
              : "No guardrail outcomes recorded."}
          </p>
        )}
      </section>
      {tracesOn && view?.partial && (
        <p>Some trace details may be unavailable.</p>
      )}
    </div>
  );
}
