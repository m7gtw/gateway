import { useEffect, useState, type ReactNode } from "react";
import { api, can, type Config, type Event } from "./api";
import { featureAvailable } from "./featureAccess";
import {
  fetchJourney,
  journeyLink,
  type RequestJourney,
} from "./RequestJourneyPanel";
import { fetchTrace, type TraceSpan } from "./TraceDrawer";
import { PlaygroundCostLabel } from "./PlaygroundCostLabel";
import { valuationBasis, type PlaygroundCost } from "./playgroundCost";

export type TraceSelection = {
  requestID?: string;
  traceID?: string;
  model?: string;
  inputTokens?: number;
  outputTokens?: number;
  elapsed?: number | null;
  cost?: PlaygroundCost | null;
};

type RecordEvent = Event & {
  cache_kind?: string;
  guardrail_blocked?: string;
  valuation?: {
    state: string;
    reason?: string;
    amount_usd?: string;
    basis?: string[];
  };
};

function attribute(span: TraceSpan | undefined, name: string) {
  const value = span?.attributes?.[name];
  return typeof value === "string" ? value : undefined;
}

function Row({ name, children }: { name: string; children?: ReactNode }) {
  return (
    <div>
      <dt>{name}</dt>
      <dd>{children ?? "—"}</dd>
    </div>
  );
}

export function PlaygroundTrace({
  config,
  request,
  cost,
  context,
  waiting = false,
}: {
  config: Config;
  request: TraceSelection | null;
  cost?: PlaygroundCost | null;
  context?: {
    store: string;
    hits: { filename: string; score: number; text: string }[];
  } | null;
  waiting?: boolean;
}) {
  const id = request?.requestID;
  const logs =
    can(config, "logs:read") && featureAvailable(config, "request_logs");
  const analytics = featureAvailable(config, "usage_analytics");
  const journeyOn =
    logs && analytics && featureAvailable(config, "request_journey");
  const spansOn = logs && featureAvailable(config, "span_store");
  const [record, setRecord] = useState<RecordEvent>();
  const [journey, setJourney] = useState<RequestJourney>();
  const [spans, setSpans] = useState<TraceSpan[]>([]);
  const [unavailable, setUnavailable] = useState(false);
  const [loadRecord, setLoadRecord] = useState(false);
  const readRecord = journeyOn || loadRecord;

  useEffect(() => {
    if (!id || !logs || !analytics || waiting || !readRecord) return;
    const controller = new AbortController();
    const { signal } = controller;
    let timer: number | undefined;
    async function load(requestID: string, retry: number) {
      try {
        const result = journeyOn ? await fetchJourney(requestID, signal) : null;
        const event =
          result?.event ??
          (await api<RecordEvent>(
            `/requests/${encodeURIComponent(requestID)}`,
            { signal },
          ));
        if (signal.aborted) return;
        setJourney(result ?? undefined);
        setRecord(event);
      } catch (error) {
        if (signal.aborted) return;
        if ((error as { status?: number }).status === 404 && retry < 2) {
          timer = window.setTimeout(
            () => void load(requestID, retry + 1),
            retry ? 1200 : 400,
          );
        } else {
          setUnavailable(true);
        }
      }
    }
    setUnavailable(false);
    void load(id, 0);
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [id, logs, analytics, journeyOn, waiting, readRecord]);

  const traceID =
    journey?.stored_trace?.trace_id || record?.trace_id || request?.traceID;
  useEffect(() => {
    if (!id || !spansOn || !traceID || waiting) return;
    const controller = new AbortController();
    fetchTrace(traceID, controller.signal)
      .then((trace) => {
        if (!controller.signal.aborted)
          setSpans(trace.spans.filter((span) => span.request_id === id));
      })
      .catch(() => {});
    return () => controller.abort();
  }, [id, spansOn, traceID, waiting]);

  if (!request)
    return (
      <div className="playground-inspector-empty">
        <strong>Nothing to inspect yet</strong>
        <p>Routing, timing, usage and cost appear here after a request.</p>
      </div>
    );

  const attempts = spans.filter(
    (span) => span.kind === "provider_attempt" && span.attempt != null,
  );
  const final = attempts.find((span) => span.attributes?.final === true);
  const sends = journey?.upstream_sends ?? [];
  const lastSend = sends.find((send) => send.final);
  const root = spans.find((span) => span.kind === "request");
  const fallback = root?.attributes?.fell_back;
  const admission = journey?.stages?.find((stage) => stage.id === "admission");
  const routing = journey?.stages?.find((stage) => stage.id === "routing");
  const cacheKind =
    routing?.facts?.find(({ name }) => name === "cache_kind")?.value ??
    record?.cache_kind ??
    attribute(root, "cache_kind") ??
    attribute(
      spans.find(
        (span) => span.kind === "cache" && span.attributes?.hit === true,
      ),
      "kind",
    );
  const blocked =
    admission?.facts?.find(({ name }) => name === "guardrail")?.value ??
    record?.guardrail_blocked;
  const guardrails = spans.filter((span) => span.kind === "guardrail");
  const event = journey?.event;
  const value = event ?? record;
  const amount = event?.amount_usd ?? record?.valuation?.amount_usd;
  const valuation = event?.valuation_state ?? record?.valuation?.state;
  const valuedCost: PlaygroundCost | undefined =
    (valuation === "known" || valuation === "estimated") && amount != null
      ? {
          state: "known",
          amountUSD: amount,
          source: "valuation",
          ...(valuation === "estimated"
            ? {
                estimated: true,
                basis: valuationBasis(record?.valuation?.basis),
              }
            : {}),
        }
      : undefined;
  const costOn = featureAvailable(config, "playground_message_cost");
  const attemptCount =
    value?.attempts ??
    (typeof root?.attributes?.attempts === "number"
      ? root.attributes.attempts
      : undefined);

  return (
    <section className="playground-trace" aria-label="Request details">
      <div className="playground-trace-heading">
        <strong>Request details</strong>
        {!readRecord && logs && analytics && id && !waiting && (
          <button
            className="identity-button"
            type="button"
            onClick={() => setLoadRecord(true)}
          >
            Load request record
          </button>
        )}
        {journeyOn && id && !waiting && (
          <a className="identity-link" href={journeyLink(id)}>
            Open in Logs
          </a>
        )}
      </div>
      <dl>
        {id && (
          <Row name="Request ID">
            <code>{id}</code>
          </Row>
        )}
        {traceID && (
          <Row name="Trace ID">
            <code>{traceID}</code>
          </Row>
        )}
        <Row name="Provider">
          {final?.provider ||
            lastSend?.provider ||
            value?.provider ||
            undefined}
        </Row>
        <Row name="Deployment / target">
          {final?.provider_model || lastSend?.model || undefined}
        </Row>
        {request.model && <Row name="Reported model">{request.model}</Row>}
        <Row name="Attempts">{attemptCount}</Row>
        <Row name="Fallback">
          {typeof fallback === "boolean"
            ? fallback
              ? "Yes"
              : "No"
            : undefined}
        </Row>
        <Row name="Gateway answer cache">
          {cacheKind
            ? `Hit · ${cacheKind}`
            : value
              ? "No hit recorded"
              : undefined}
        </Row>
        <Row name="TTFB">
          {value?.ttfb_ms != null ? `${value.ttfb_ms} ms` : undefined}
        </Row>
        <Row name="Total">
          {value?.duration_ms != null ? `${value.duration_ms} ms` : undefined}
        </Row>
        {request.elapsed != null && (
          <Row name="Elapsed in browser">{request.elapsed} ms</Row>
        )}
        <Row name="Input tokens">
          {request.inputTokens ?? value?.input_tokens}
        </Row>
        <Row name="Output tokens">
          {request.outputTokens ?? value?.output_tokens}
        </Row>
        {costOn && (
          <Row name="Cost">
            {/* The recorded valuation wins over the estimate made while streaming. */}
            {valuedCost || cost ? (
              <PlaygroundCostLabel cost={valuedCost ?? cost} bare />
            ) : (
              "Unavailable"
            )}
          </Row>
        )}
      </dl>
      <section>
        <strong>Guardrails</strong>
        {guardrails.length ? (
          <ul>
            {guardrails.map((span) => (
              <li key={span.span_id}>
                {attribute(span, "guardrail") ?? span.name} ·{" "}
                {attribute(span, "outcome") ?? span.status}
              </li>
            ))}
          </ul>
        ) : (
          <p>{blocked ? `${blocked} · Blocked` : "No outcome recorded."}</p>
        )}
      </section>
      {attempts.length > 0 ? (
        <section>
          <strong>Upstream attempts</strong>
          <ol>
            {attempts.map((span) => (
              <li key={span.span_id}>
                {[
                  span.provider,
                  span.provider_model,
                  attribute(span, "outcome")?.replaceAll("_", " "),
                  span.http_status,
                ]
                  .filter(Boolean)
                  .join(" · ")}
                {span.events?.some(({ name }) => name === "fallback")
                  ? " · Fallback"
                  : span.attributes?.retry === true
                    ? " · Retry"
                    : ""}
              </li>
            ))}
          </ol>
        </section>
      ) : (
        sends.length > 0 && (
          <section>
            <strong>Upstream attempts</strong>
            <ol>
              {sends.map((send) => (
                <li key={send.attempt}>
                  {send.provider} · {send.model} ·{" "}
                  {send.outcome.replaceAll("_", " ")}
                  {send.status ? ` · ${send.status}` : ""}
                </li>
              ))}
            </ol>
          </section>
        )
      )}
      {context && (
        <details className="playground-context">
          <summary>
            {context.hits.length} passages from {context.store}
          </summary>
          {context.hits.map((hit, i) => (
            <p key={i}>
              <strong>
                {hit.filename} · {hit.score}
              </strong>{" "}
              {hit.text}
            </p>
          ))}
        </details>
      )}
      {waiting ? (
        <p role="status">Waiting for the response…</p>
      ) : unavailable ? (
        <p role="status">The request record is unavailable.</p>
      ) : id && !value && logs && analytics && readRecord ? (
        <p role="status">Looking up the request record…</p>
      ) : null}
      <details>
        <summary>About missing values</summary>
        <p>
          Fields marked — were unavailable in the reply or the records visible
          to this session.
        </p>
      </details>
    </section>
  );
}
