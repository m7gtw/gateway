import { useEffect, useRef, useState } from "react";
import { api, time } from "./api";
import { MentionComposer, MentionText } from "./mentions";
import { wordDiff } from "./textDiff";

// Corrected output and comments of a reviewed target: the editor starts from the original
// answer, a word diff shows the change, and a thread holds the notes.

type Runner = <T>(
  action: () => Promise<T>,
  done: (r: T) => string,
) => Promise<T | undefined>;
type Sender = (
  path: string,
  method: string,
  body?: unknown,
) => Promise<unknown>;
type Comment = {
  id: string;
  content: string;
  author: string;
  created_at: string;
};
type Score = { data_type: string; string_value?: string };

export function ReviewNotes({
  teamId,
  targetType,
  targetId,
  original,
  busy,
  run,
  send,
}: {
  teamId: string;
  targetType: string;
  targetId: string;
  original: string;
  busy: boolean;
  run: Runner;
  send: Sender;
}) {
  const [saved, setSaved] = useState<string | null>(null);
  const [draft, setDraft] = useState(original);
  const [showDiff, setShowDiff] = useState(false);
  const [comments, setComments] = useState<Comment[] | null>(null);
  const [note, setNote] = useState("");
  const request = useRef(0);
  const target = `team_id=${encodeURIComponent(teamId)}&target_type=${encodeURIComponent(targetType)}&target_id=${encodeURIComponent(targetId)}`;
  // A later load wins over a slower earlier one, so a thread just posted
  // to never flips back to an older answer.
  async function loadComments() {
    const id = ++request.current;
    const list =
      (await api<{ data: Comment[] }>(`/evals/comments?${target}`)).data || [];
    if (id === request.current) setComments(list);
  }
  useEffect(() => {
    let live = true;
    void api<{ data: Score[] }>(
      `/evals/scores?target_type=${encodeURIComponent(targetType)}&target_id=${encodeURIComponent(targetId)}&name=output`,
    ).then((r) => {
      const fixed = (r.data || []).find((s) => s.data_type === "correction");
      if (!live) return;
      setSaved(fixed?.string_value ?? null);
      setDraft(fixed?.string_value ?? original);
    });
    void loadComments();
    return () => {
      live = false;
    };
  }, [target, original]);
  const diff = showDiff ? wordDiff(original, draft) : null;
  const changed = draft.trim() !== "" && draft !== (saved ?? original);
  async function saveCorrection() {
    await run(
      () =>
        send("/evals/scores", "POST", {
          team_id: teamId,
          name: "output",
          data_type: "correction",
          string_value: draft,
          target: { type: targetType, id: targetId },
        }),
      () => "Correction saved",
    );
    setSaved(draft);
  }
  async function addComment() {
    if (!note.trim()) return;
    const ok = await run(
      () =>
        send("/evals/comments", "POST", {
          team_id: teamId,
          target_type: targetType,
          target_id: targetId,
          content: note,
        }),
      () => "Comment added",
    );
    if (ok) setNote("");
    await loadComments();
  }
  return (
    <div className="evals-review-notes">
      <section aria-label="Corrected output">
        <div className="evals-review-head">
          <b>Corrected output</b>
          <small>
            {saved === null
              ? "Starts from the original answer"
              : saved === draft
                ? "Saved"
                : "Unsaved changes"}
          </small>
          <label className="identity-check-inline">
            <input
              type="checkbox"
              checked={showDiff}
              onChange={(e) => setShowDiff(e.target.checked)}
            />
            Show diff
          </label>
        </div>
        <textarea
          aria-label="Corrected output text"
          rows={4}
          maxLength={32000}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => e.stopPropagation()}
        />
        {showDiff && (
          <p className="evals-diff" aria-label="Diff against the original">
            {diff === null
              ? "Too long to compare here."
              : diff.map((p, i) =>
                  p.kind === "added" ? (
                    <ins key={i}>{p.text}</ins>
                  ) : p.kind === "removed" ? (
                    <del key={i}>{p.text}</del>
                  ) : (
                    <span key={i}>{p.text}</span>
                  ),
                )}
          </p>
        )}
        <div className="evals-review-actions">
          <small>
            Becomes the expected output when this capture goes to a dataset
          </small>
          <button
            className="identity-button"
            disabled={busy || !changed}
            onClick={() => void saveCorrection()}
          >
            Save correction
          </button>
        </div>
      </section>
      <section aria-label="Comments">
        <b>Comments</b>
        {comments === null ? (
          <p className="muted">Loading comments…</p>
        ) : !comments.length ? (
          <p className="muted">No comments yet.</p>
        ) : (
          <ul className="evals-comments">
            {comments.map((c) => (
              <li key={c.id}>
                <small>
                  {c.author} · {time(c.created_at)}
                </small>
                <MentionText content={c.content} />
                <button
                  className="identity-link"
                  aria-label={`Delete comment by ${c.author}`}
                  disabled={busy}
                  onClick={async () => {
                    await run(
                      () =>
                        send(
                          `/evals/comments/${encodeURIComponent(c.id)}`,
                          "DELETE",
                        ),
                      () => "Comment deleted",
                    );
                    await loadComments();
                  }}
                >
                  Delete
                </button>
              </li>
            ))}
          </ul>
        )}
        {/* Ctrl/⌘+Enter posts the comment here, not the queue form. */}
        <MentionComposer
          teamId={teamId}
          targetType={targetType}
          value={note}
          onChange={setNote}
          onSubmit={() => void addComment()}
          isolate
        />
        <div className="evals-review-actions">
          <small>Ctrl/⌘ + Enter posts the comment</small>
          <button
            className="identity-button"
            disabled={busy || !note.trim()}
            onClick={() => void addComment()}
          >
            Comment
          </button>
        </div>
      </section>
    </div>
  );
}
