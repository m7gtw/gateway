import { useState } from "react";
import { MessageSquare, ThumbsDown, ThumbsUp } from "lucide-react";
import { api } from "./api";

// The name of a reviewer's thumbs on a session turn: a boolean human
// result on the turn's trace, so it is one more feedback result (the
// Feedback lens, the turn's badge, Quality) and goes through the console's
// result route with its permission, audit and team checks.
export const turnFeedbackName = "thumbs";

type Result = { id: string };

// TurnVote is a vote this reviewer already left on the turn.
export type TurnVote = { id: string; up: boolean; comment: string };

// TurnFeedback is the thumbs up or down, and an optional comment, a
// reviewer leaves on one turn of a session, shown beside each answer.
// One vote per reviewer and turn, kept by
// the server: the other thumb changes it, and the comment is added to it.
export function TurnFeedback({
  team,
  traceID,
  csrf,
  initial,
  onRecorded,
}: {
  team: string;
  traceID: string;
  csrf: string;
  initial?: TurnVote;
  onRecorded?: () => void;
}) {
  const [vote, setVote] = useState<{ id: string; up: boolean } | null>(
    initial ? { id: initial.id, up: initial.up } : null,
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [commenting, setCommenting] = useState(false);
  const [comment, setComment] = useState("");
  const [saved, setSaved] = useState(initial?.comment ?? "");

  // Every vote and comment is the same POST: the server keeps one result
  // per reviewer, trace and name, so a second write updates the first
  // (audited as an edit), whatever this page knew of it.
  async function record(up: boolean, text: string) {
    const r = await api<Result>(
      "/evaluations",
      {
        method: "POST",
        body: JSON.stringify({
          team_id: team,
          trace_id: traceID,
          name: turnFeedbackName,
          metric_type: "boolean",
          value: up ? 1 : 0,
          assessment: up ? "pass" : "fail",
          ...(text ? { comment: text } : {}),
        }),
      },
      csrf,
    );
    setVote({ id: r.id, up });
  }

  async function cast(up: boolean) {
    if (busy || vote?.up === up) return;
    setBusy(true);
    setError("");
    try {
      // The server keeps the comment the vote already has.
      await record(up, "");
      onRecorded?.();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function saveComment() {
    if (!vote || !comment.trim()) return;
    setBusy(true);
    setError("");
    try {
      await record(vote.up, comment.trim());
      setSaved(comment.trim());
      setCommenting(false);
      onRecorded?.();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div
      className="turn-feedback"
      role="group"
      aria-label="Feedback on this turn"
    >
      <button
        type="button"
        className="turn-feedback-button"
        aria-pressed={vote?.up === true}
        aria-label="Helpful"
        title="Helpful: a passing thumbs result on this turn's trace"
        disabled={busy}
        onClick={() => void cast(true)}
      >
        <ThumbsUp size={14} aria-hidden="true" />
      </button>
      <button
        type="button"
        className="turn-feedback-button"
        aria-pressed={vote?.up === false}
        aria-label="Not helpful"
        title="Not helpful: a failing thumbs result on this turn's trace"
        disabled={busy}
        onClick={() => void cast(false)}
      >
        <ThumbsDown size={14} aria-hidden="true" />
      </button>
      {vote && !commenting && (
        <button
          type="button"
          className="turn-feedback-button"
          aria-label={saved ? "Edit comment" : "Add a comment"}
          title={saved || "Add a comment to this feedback"}
          disabled={busy}
          onClick={() => {
            setComment(saved);
            setCommenting(true);
          }}
        >
          <MessageSquare size={14} aria-hidden="true" />
        </button>
      )}
      {vote && (
        <span className="traces-sub" role="status">
          {vote.up ? "Marked helpful" : "Marked not helpful"}
          {saved ? " · commented" : ""}
        </span>
      )}
      {commenting && (
        <span className="turn-feedback-comment">
          <input
            aria-label="Feedback comment"
            maxLength={2000}
            value={comment}
            onChange={(e) => setComment(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void saveComment();
              if (e.key === "Escape") setCommenting(false);
            }}
          />
          <button
            type="button"
            className="identity-button"
            disabled={busy || !comment.trim()}
            onClick={() => void saveComment()}
          >
            Save
          </button>
        </span>
      )}
      {error && (
        <span className="error-text" role="alert">
          {error}
        </span>
      )}
    </div>
  );
}

// TurnFeedbackState is the read-only form, for a turn whose team this
// session may not record results for: its own earlier vote, if any, and
// never a control that would be refused.
export function TurnFeedbackState({ vote }: { vote?: TurnVote }) {
  if (!vote) return null;
  return (
    <span className="traces-sub turn-feedback-state">
      {vote.up ? "You marked it helpful" : "You marked it not helpful"}
      {vote.comment ? " · commented" : ""}
    </span>
  );
}
