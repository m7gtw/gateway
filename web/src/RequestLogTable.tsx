import { originLabel } from "./requestOrigin";
import { ArrowRight, GitBranch } from "lucide-react";
import { type Event, number } from "./api";
import { Empty } from "./components";
import { IdentityValue } from "./RequestLogDetails";
import { Identifier } from "./Identifier";
import { useTeamNames } from "./teamNames";
import { ScrollTable } from "./ScrollTable";
import { utcTitle } from "./format";
import {
  logColumnCatalog,
  selectedLogColumns,
  type LogColumn,
} from "./logColumns";
import "./logColumns.css";
import {
  requestFailed,
  requestOutcomeNote,
  requestOutcomeTitle,
} from "./requestOutcome";
import { EvaluationChips, type EvaluationResult } from "./Evaluations";
// What ended a request on a deadline, as the request log names it.
const timeoutLabels: Record<string, string> = {
  first_byte: "First byte",
  idle: "Idle stream",
  max_duration: "Stream maximum",
  client_stall: "Client stalled",
  request: "Request deadline",
  attempt: "Attempt timeout",
};

// on:key reads "On (key)": the setting that applied to a stream whose
// client may disconnect, and the level it came from.
const streamSettleSources: Record<string, string> = {
  key: "key",
  alias: "alias",
  global: "global flag",
};
function streamSettleLabel(value: string) {
  const [setting, source] = value.split(":");
  return `${setting === "on" ? "On" : "Off"} (${streamSettleSources[source] ?? source})`;
}

export function RequestLogTable({
  events,
  columns,
  tagsEnabled,
  onSelect,
  onFilter,
  onOpenTrace,
  evaluations,
  judgedBy,
  testCallIDs,
}: {
  events: Event[];
  testCallIDs?: ReadonlySet<string>;
  // Evaluation results by request ID (evaluation_results),
  // shown as chips under the request ID.
  evaluations?: Record<string, EvaluationResult[]>;
  // What a judge request judged, by its judge trace ID (evaluation_tracing),
  // shown as "Judge of …" under the request ID.
  judgedBy?: Record<string, EvaluationResult>;
  columns: LogColumn[];
  tagsEnabled: boolean;
  onSelect: (event: Event) => void;
  // Opens the row's stored trace (span_store); absent when off.
  onOpenTrace?: (traceID: string) => void;
  // onFilter narrows the log query to one session or end user.
  onFilter?: (key: "session_id" | "end_user", value: string) => void;
}) {
  function filterButton(key: "session_id" | "end_user", value: string) {
    return onFilter ? (
      <button
        type="button"
        className="identity-link log-filter-link"
        title={`Show only ${value}`}
        aria-label={`Show only ${value}`}
        onClick={(e) => {
          e.stopPropagation();
          onFilter(key, value);
        }}
      >
        <code>{value}</code>
      </button>
    ) : (
      <code title={value}>{value}</code>
    );
  }
  const visible = selectedLogColumns(columns, tagsEnabled);
  const teamNames = useTeamNames();
  function cell(event: Event, column: LogColumn) {
    switch (column) {
      case "status":
        return (
          <span
            className={"status " + (requestFailed(event) ? "bad" : "ok")}
            title={requestOutcomeTitle(event)}
          >
            <span />
            {event.status}
            {requestOutcomeNote(event) && ` · ${requestOutcomeNote(event)}`}
          </span>
        );
      case "at":
        return (
          <time dateTime={event.at} title={utcTitle(event.at)}>
            {new Date(event.at).toLocaleString()}
          </time>
        );
      case "duration_ms":
        return `${number(event.duration_ms)} ms`;
      case "input_tokens":
      case "output_tokens":
        return event[column] === undefined ? (
          <span className="muted">Not reported</span>
        ) : (
          number(event[column]!)
        );
      case "tags":
        return event.tags && Object.keys(event.tags).length ? (
          <code>{JSON.stringify(event.tags)}</code>
        ) : (
          <span className="muted">Not reported</span>
        );
      case "timeout_kind":
        return event.timeout_kind ? (
          <span>{timeoutLabels[event.timeout_kind]}</span>
        ) : (
          <span className="muted">None</span>
        );
      case "stream_settle":
        return event.stream_settle ? (
          <span>{streamSettleLabel(event.stream_settle)}</span>
        ) : (
          <span className="muted">Not a measured stream</span>
        );
      case "attempts":
        return event.attempts === undefined ? (
          <span className="muted">Not recorded</span>
        ) : (
          <span>{event.attempts}</span>
        );
      case "session_id":
        return event.session_id ? (
          filterButton("session_id", event.session_id)
        ) : (
          <span className="muted">Not declared</span>
        );
      case "end_user":
        return event.end_user ? (
          filterButton("end_user", event.end_user)
        ) : (
          <span className="muted">Not declared</span>
        );
      case "ttfb_ms":
        return event.ttfb_ms === undefined ? (
          <span className="muted">Not measured</span>
        ) : (
          `${number(event.ttfb_ms)} ms`
        );
      case "organization_id":
        return (
          <IdentityValue
            id={event.organization_id}
            name={event.organization_name}
          />
        );
      case "project_id":
        return (
          <IdentityValue id={event.project_id} name={event.project_name} />
        );
      case "created_by":
        return (
          <IdentityValue id={event.created_by} name={event.created_by_name} />
        );
      case "owner":
        return (
          <IdentityValue
            id={
              event.owner_kind && event.owner_id
                ? `${event.owner_kind}:${event.owner_id}`
                : event.owner_id
            }
            name={event.owner_name}
          />
        );
      case "model":
        // A request through a model alias shows the canonical model that
        // served it and the name the client sent; the service tier the
        // provider reported prices the answer.
        // A refused model served nothing: the row has only the name the
        // client asked for, which is the one to grant or to correct.
        if (!event.model && event.requested_model)
          return (
            <span
              className="log-refused-model"
              title="The model name the client sent. The request was refused before any model served it."
            >
              <span className="muted">Asked for</span> {event.requested_model}
            </span>
          );
        return event.requested_model || event.service_tier ? (
          <span>
            {event.model || "Not reported"}
            {event.requested_model && (
              <>
                {" "}
                <span className="muted" title="Model alias the client sent">
                  via {event.requested_model}
                </span>
              </>
            )}
            {event.service_tier && (
              <>
                {" "}
                <span
                  className="tag"
                  title="Service tier the provider reported serving the answer in"
                >
                  {event.service_tier} tier
                </span>
              </>
            )}
          </span>
        ) : (
          event.model || "Not reported"
        );
      // IDs stay on one line, shortened in the middle with a copy button
      // (long evaluation IDs wrapped to three lines and the
      // Request ID column was clipped at the right edge at 1440 px).
      case "request_id":
        return event.request_id ? (
          <>
            <Identifier value={event.request_id} max={24} />
            {testCallIDs?.has(event.request_id) && (
              <span className="tag test-call-label">Test call</span>
            )}
            {event.origin && event.origin !== "app" && (
              <span
                className="tag log-origin-tag"
                title="How this request entered the gateway (its own judge, experiment, evaluator test, Playground or helper call)"
              >
                {originLabel(event.origin, event.helper_kind)}
              </span>
            )}
            {event.parent_request_id && (
              <span
                className="log-judge-of"
                title="A helper call or fallback attempt made for this client request; it is not counted as a request of its own"
              >
                {event.origin === "helper" ? "For " : "Attempt of "}
                <Identifier value={event.parent_request_id} max={20} />
              </span>
            )}
            {event.trace_id && judgedBy?.[event.trace_id] && (
              <span className="log-judge-of">
                Judge of{" "}
                <Identifier
                  value={
                    judgedBy[event.trace_id].request_id ||
                    judgedBy[event.trace_id].trace_id ||
                    judgedBy[event.trace_id].session_id ||
                    judgedBy[event.trace_id].target_id ||
                    ""
                  }
                  max={20}
                />
              </span>
            )}
            {evaluations?.[event.request_id] && (
              <EvaluationChips results={evaluations[event.request_id]} />
            )}
          </>
        ) : (
          <code>Not reported</code>
        );
      case "trace_id":
      case "key_id":
        return event[column] ? (
          <Identifier value={event[column]} max={18} />
        ) : (
          <code>Not reported</code>
        );
      case "principal":
        return event.principal ? (
          <Identifier value={event.principal} copy={false} max={22} />
        ) : (
          "Not reported"
        );
      case "team":
        return event.team ? (
          <span title={event.team}>
            {event.team_name || teamNames[event.team] || event.team}
          </span>
        ) : (
          "Not reported"
        );
      default:
        return event[column] || "Not reported";
    }
  }
  // Below 768 px each request is a card (on a phone the 1342 px
  // table showed status, time and principal with no hint of the rest).
  return events.length ? (
    <ScrollTable label="Request rows" stack="md" className="request-log-table">
      {/* Explicit roles: the card layout changes the table's display,
          which would drop its table semantics in the accessibility tree. */}
      <table role="table">
        <thead>
          <tr role="row">
            {visible.map((column) => (
              <th key={column} role="columnheader">
                {logColumnCatalog.find((item) => item.id === column)!.label}
              </th>
            ))}
            <th role="columnheader">Details</th>
          </tr>
        </thead>
        <tbody>
          {events.map((event, index) => (
            <tr
              role="row"
              key={`${event.request_id}-${event.at}-${index}`}
              data-test-call={testCallIDs?.has(event.request_id) || undefined}
              onClick={() => onSelect(event)}
            >
              {visible.map((column) => (
                <td
                  key={column}
                  role="cell"
                  className={`log-column-${column}`}
                  data-label={
                    logColumnCatalog.find((item) => item.id === column)!.label
                  }
                >
                  {cell(event, column)}
                </td>
              ))}
              <td className="log-column-open" role="cell">
                {onOpenTrace && event.trace_id && (
                  <button
                    className="row-open row-trace"
                    aria-label={`Open trace of request ${event.request_id}`}
                    title="Open trace"
                    onClick={(click) => {
                      click.stopPropagation();
                      onOpenTrace(event.trace_id);
                    }}
                  >
                    <GitBranch size={16} />
                  </button>
                )}
                <button
                  className="row-open"
                  aria-label={`Open request ${event.request_id}`}
                  onClick={(click) => {
                    click.stopPropagation();
                    onSelect(event);
                  }}
                >
                  <ArrowRight size={16} />
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </ScrollTable>
  ) : (
    <Empty label="No requests found for this selection" />
  );
}
