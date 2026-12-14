import { useState } from "react";
import { RotateCcw } from "lucide-react";
import { api, can, type Config } from "./api";
import { featureAvailable } from "./featureAccess";
import { Identifier } from "./Identifier";

// Request replay (request_replay): an operator sends the
// captured sent view of a request again as a new request of their own.
// The action shows only with the flag, requests:replay and
// content_sent:read; the server decides again, and refuses with the
// reason when the content was not captured or cannot be replayed. An MCP
// operation (mcp_request_replay) replays when it only reads, or calls a
// tool its server declares read-only; the server's refusal says why.

type ReplayAnswer = {
  request_id: string;
  trace_id: string;
  status: number;
  output?: string;
  error?: { code: string; message: string };
};

// nothingSent says a replay's error is the gateway's definite answer that
// nothing was sent: a refusal before the replay ran (a 4xx), or a 503 it
// answered itself (the replay could not be dispatched, and its key was
// released). An outcome that may have sent the replay is not: no answer at
// all (the connection dropped), another 5xx, or replay_already_attempted.
function nothingSent(e: unknown): boolean {
  const { status, body } = e as {
    status?: number;
    body?: { error?: { code?: string } } | null;
  };
  const code = body?.error?.code;
  if (!status || !code || code === "replay_already_attempted") return false;
  if (status === 503)
    return code === "replay_unavailable" || code === "storage_unavailable";
  return status >= 400 && status < 500 && status !== 408 && status !== 499;
}

export function replayAllowed(config: Config | null, mcp = false): boolean {
  return (
    !!config &&
    featureAvailable(config, "request_replay") &&
    (!mcp || featureAvailable(config, "mcp_request_replay")) &&
    can(config, "requests:replay") &&
    can(config, "content_sent:read")
  );
}

/** Whether a request log operation is an MCP operation. */
export const isMCPOperation = (operation?: string) =>
  !!operation && operation.startsWith("mcp_");

export function ReplayButton({ onClick }: { onClick: () => void }) {
  return (
    <button
      type="button"
      className="identity-button"
      title="Send this request's captured content again as a new request of yours"
      onClick={onClick}
    >
      <RotateCcw size={14} /> Replay
    </button>
  );
}

export function ReplayDialog({
  requestID,
  teamID,
  captureID,
  mcp,
  csrf,
  onOpenTrace,
  onClose,
  onDone,
}: {
  requestID: string;
  // An MCP operation: the dialog says which ones replay.
  mcp?: boolean;
  // The captured record the trace's request span names, so a request ID a
  // team used twice replays the request on screen.
  captureID?: string;
  // The team of the request; without it the server finds the request
  // among the teams the session reads and asks when two have the ID.
  teamID?: string;
  csrf: string;
  onOpenTrace?: (traceID: string) => void;
  onClose: () => void;
  // Called after a replay was sent, whatever its answer.
  onDone?: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState<ReplayAnswer | null>(null);
  // One key per attempt: a retried click never replays twice. A new key
  // only after an error that sent nothing (nothingSent), so the next click
  // can replay.
  const [idempotencyKey, setIdempotencyKey] = useState(() =>
    crypto.randomUUID(),
  );
  return (
    <div
      className="trace-replay"
      role="group"
      aria-label="Replay request"
      data-replay={done ? "done" : "ask"}
    >
      {!done ? (
        <>
          {mcp ? (
            <p>
              <strong>Replay this MCP operation?</strong> The operation captured
              for request <Identifier value={requestID} max={22} /> is sent
              again to its MCP server as a new request of yours, on your own
              limits. A listing or a read replays; a tool call replays only when
              its server declares the tool read-only, then and now.
            </p>
          ) : (
            <p>
              <strong>Replay this request?</strong> The content captured for
              request <Identifier value={requestID} max={22} /> is sent again as
              a new request. It runs as you, on your own limits, it is recorded
              with origin replay and linked to this one, and it spends.
            </p>
          )}
          {error && (
            <p className="journey-error" role="alert">
              {error}
            </p>
          )}
          <div className="trace-replay-actions">
            <button
              type="button"
              className="identity-button primary"
              disabled={busy}
              onClick={async () => {
                setBusy(true);
                setError("");
                try {
                  const r = await api<ReplayAnswer>(
                    `/requests/${encodeURIComponent(requestID)}/replay`,
                    {
                      method: "POST",
                      headers: { "Idempotency-Key": idempotencyKey },
                      body: JSON.stringify({
                        ...(teamID ? { team_id: teamID } : {}),
                        ...(captureID ? { capture_id: captureID } : {}),
                      }),
                    },
                    csrf,
                  );
                  setDone(r);
                  onDone?.();
                } catch (e) {
                  setError((e as Error).message);
                  if (nothingSent(e)) setIdempotencyKey(crypto.randomUUID());
                } finally {
                  setBusy(false);
                }
              }}
            >
              {busy ? "Replaying…" : "Replay now"}
            </button>
            <button
              type="button"
              className="identity-button"
              disabled={busy}
              onClick={onClose}
            >
              Cancel
            </button>
          </div>
        </>
      ) : (
        <>
          <p role="status">
            <strong>
              {done.status < 400
                ? "Replayed."
                : `The replay was answered with HTTP ${done.status}.`}
            </strong>{" "}
            New request <Identifier value={done.request_id} max={22} />
            {done.error ? `: ${done.error.code}, ${done.error.message}` : ""}
          </p>
          {done.output && (
            <pre className="trace-replay-output" aria-label="Replay answer">
              {done.output}
            </pre>
          )}
          <div className="trace-replay-actions">
            {onOpenTrace && done.trace_id && (
              <button
                type="button"
                className="identity-button primary"
                onClick={() => {
                  onClose();
                  onOpenTrace(done.trace_id);
                }}
              >
                Open the replay's trace
              </button>
            )}
            <button type="button" className="identity-button" onClick={onClose}>
              Close
            </button>
          </div>
        </>
      )}
    </div>
  );
}

// RequestReplay is the Replay action of a request's details in the
// request log.
export function RequestReplay({
  requestID,
  teamID,
  mcp,
  csrf,
  onOpenTrace,
}: {
  requestID: string;
  teamID?: string;
  mcp?: boolean;
  csrf: string;
  onOpenTrace?: (traceID: string) => void;
}) {
  const [open, setOpen] = useState(false);
  if (!open) return <ReplayButton onClick={() => setOpen(true)} />;
  return (
    <ReplayDialog
      requestID={requestID}
      teamID={teamID}
      mcp={mcp}
      csrf={csrf}
      onOpenTrace={onOpenTrace}
      onClose={() => setOpen(false)}
    />
  );
}
