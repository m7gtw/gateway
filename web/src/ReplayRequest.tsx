import { useState } from "react";
import { RotateCcw } from "lucide-react";
import { api, can, type Config } from "./api";
import { featureAvailable } from "./featureAccess";
import { Identifier } from "./Identifier";

// Request replay (request_replay): an operator sends the
// captured sent view of a request again as a new request of their own.
// The action shows only with the flag, requests:replay and
// content_sent:read; the server decides again, and refuses with the
// reason when the content was not captured or cannot be replayed.

type ReplayAnswer = {
  request_id: string;
  trace_id: string;
  status: number;
  output?: string;
  error?: { code: string; message: string };
};

export function replayAllowed(config: Config | null): boolean {
  return (
    !!config &&
    featureAvailable(config, "request_replay") &&
    can(config, "requests:replay") &&
    can(config, "content_sent:read")
  );
}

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
  csrf,
  onOpenTrace,
  onClose,
  onDone,
}: {
  requestID: string;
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
  return (
    <div
      className="trace-replay"
      role="group"
      aria-label="Replay request"
      data-replay={done ? "done" : "ask"}
    >
      {!done ? (
        <>
          <p>
            <strong>Replay this request?</strong> The content captured for
            request <Identifier value={requestID} max={22} /> is sent again as a
            new request. It runs as you, on your own limits, it is recorded with
            origin replay and linked to this one, and it spends.
          </p>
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
  csrf,
  onOpenTrace,
}: {
  requestID: string;
  teamID?: string;
  csrf: string;
  onOpenTrace?: (traceID: string) => void;
}) {
  const [open, setOpen] = useState(false);
  if (!open) return <ReplayButton onClick={() => setOpen(true)} />;
  return (
    <ReplayDialog
      requestID={requestID}
      teamID={teamID}
      csrf={csrf}
      onOpenTrace={onOpenTrace}
      onClose={() => setOpen(false)}
    />
  );
}
