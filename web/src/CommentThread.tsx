import { useEffect, useRef, useState } from "react";
import { api, time } from "./api";
import { MentionComposer, MentionText } from "./mentions";

// A comment thread on one target, outside the evals page:
// the prompt registry shows the thread of a prompt, in the prompt's team.

type Comment = {
  id: string;
  content: string;
  author: string;
  created_at: string;
};

export function CommentThread({
  teamId,
  targetType,
  targetId,
  canWrite,
  csrf,
}: {
  teamId: string;
  targetType: string;
  targetId: string;
  canWrite: boolean;
  csrf: string;
}) {
  const [comments, setComments] = useState<Comment[] | null>(null);
  const [note, setNote] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  const query = `team_id=${encodeURIComponent(teamId)}&target_type=${encodeURIComponent(targetType)}&target_id=${encodeURIComponent(targetId)}`;
  async function load() {
    const id = ++request.current;
    try {
      const list =
        (await api<{ data: Comment[] }>(`/evals/comments?${query}`)).data || [];
      if (id === request.current) setComments(list);
    } catch (e) {
      if (id === request.current) setError((e as Error).message);
    }
  }
  useEffect(() => {
    setComments(null);
    setError("");
    void load();
  }, [query]);
  async function act(fn: () => Promise<unknown>) {
    setBusy(true);
    setError("");
    try {
      await fn();
      await load();
      return true;
    } catch (e) {
      setError((e as Error).message);
      return false;
    } finally {
      setBusy(false);
    }
  }
  async function post() {
    if (!note.trim()) return;
    const ok = await act(() =>
      api(
        "/evals/comments",
        {
          method: "POST",
          body: JSON.stringify({
            team_id: teamId,
            target_type: targetType,
            target_id: targetId,
            content: note,
          }),
        },
        csrf,
      ),
    );
    if (ok) setNote("");
  }
  return (
    <section className="panel comment-thread" aria-label="Comments">
      <h2>Comments</h2>
      {error && (
        <p className="identity-message error" role="alert">
          {error}
        </p>
      )}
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
              {canWrite && (
                <button
                  className="identity-link"
                  aria-label={`Delete comment by ${c.author}`}
                  disabled={busy}
                  onClick={() =>
                    void act(() =>
                      api(
                        `/evals/comments/${encodeURIComponent(c.id)}`,
                        { method: "DELETE" },
                        csrf,
                      ),
                    )
                  }
                >
                  Delete
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
      {canWrite && (
        <>
          <MentionComposer
            teamId={teamId}
            targetType={targetType}
            value={note}
            onChange={setNote}
            onSubmit={() => void post()}
          />
          <div className="evals-review-actions">
            <small>Ctrl/⌘ + Enter posts the comment</small>
            <button
              className="identity-button"
              disabled={busy || !note.trim()}
              onClick={() => void post()}
            >
              Comment
            </button>
          </div>
        </>
      )}
    </section>
  );
}
