import { EvalsAction } from "./EvalsEmpty";
import { RowMenu } from "./RowMenu";
import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { api, time } from "./api";
import { parseComment, type Inline } from "./commentMarkdown";

// Mentions in evaluation comments: typing "@" in a
// comment lists the people who can read the thread, and choosing one writes
// the token @[Name](user:usr_…), which the server validates and turns into an
// entry in that person's inbox.

type Person = { id: string; name: string };

// The comment text with Markdown and each mention token shown
// as @Name.
export function MentionText({ content }: { content: string }) {
  return (
    <div className="comment-body">
      {parseComment(content).map((b, i) =>
        b.t === "pre" ? (
          <pre key={i}>
            <code>{b.v}</code>
          </pre>
        ) : b.t === "p" ? (
          <p key={i}>
            {b.lines.map((line, j) => (
              <span key={j}>
                {j > 0 && <br />}
                {inline(line)}
              </span>
            ))}
          </p>
        ) : b.t === "ul" ? (
          <ul key={i}>
            {b.items.map((item, j) => (
              <li key={j}>{inline(item)}</li>
            ))}
          </ul>
        ) : (
          <ol key={i}>
            {b.items.map((item, j) => (
              <li key={j}>{inline(item)}</li>
            ))}
          </ol>
        ),
      )}
    </div>
  );
}

function inline(parts: Inline[]): ReactNode[] {
  return parts.map((p, i) => {
    switch (p.t) {
      case "text":
        return p.v;
      case "code":
        return <code key={i}>{p.v}</code>;
      case "strong":
        return <strong key={i}>{inline(p.c)}</strong>;
      case "em":
        return <em key={i}>{inline(p.c)}</em>;
      case "link":
        return (
          <a key={i} href={p.href} target="_blank" rel="noopener noreferrer">
            {inline(p.c)}
          </a>
        );
      case "mention":
        return (
          <span className="mention" key={i} title={p.id}>
            @{p.name}
          </span>
        );
    }
  });
}

// The "@query" being typed right before the caret, if any.
function pending(text: string, caret: number) {
  const m = /(^|\s)@([^\s@[\]()]{0,40})$/.exec(text.slice(0, caret));
  return m ? { start: caret - m[2].length - 1, query: m[2] } : null;
}

export function MentionComposer({
  teamId,
  targetType,
  value,
  onChange,
  onSubmit,
  isolate = false,
}: {
  teamId: string;
  targetType: string;
  value: string;
  onChange: (v: string) => void;
  onSubmit: () => void;
  // Keeps keys from reaching an outer form's shortcuts.
  isolate?: boolean;
}) {
  const [people, setPeople] = useState<Person[]>([]);
  const [open, setOpen] = useState<{ start: number; query: string } | null>(
    null,
  );
  const [active, setActive] = useState(0);
  const area = useRef<HTMLTextAreaElement>(null);
  // The caret goes after an inserted mention in the same commit as the new
  // text, before the next key: a frame later, fast typing landed behind it.
  const caretAfter = useRef<number | null>(null);
  useLayoutEffect(() => {
    const at = caretAfter.current;
    if (at === null || !area.current) return;
    caretAfter.current = null;
    area.current.focus();
    area.current.setSelectionRange(at, at);
  }, [value]);
  useEffect(() => {
    let current = true;
    setPeople([]);
    if (!teamId) return;
    api<{ data: Person[] }>(
      `/evals/mentionable?team_id=${encodeURIComponent(teamId)}&target_type=${encodeURIComponent(targetType)}`,
    )
      .then((r) => current && setPeople(r.data || []))
      .catch(() => current && setPeople([]));
    return () => {
      current = false;
    };
  }, [teamId, targetType]);
  const matches = open
    ? people
        .filter((p) => p.name.toLowerCase().includes(open.query.toLowerCase()))
        .slice(0, 6)
    : [];
  function track(text: string, caret: number) {
    setOpen(pending(text, caret));
    setActive(0);
  }
  function choose(p: Person) {
    if (!open) return;
    const caret = open.start + open.query.length + 1;
    const name = p.name.replace(/[\]\n]/g, " ").slice(0, 80);
    const inserted = `@[${name}](user:${p.id}) `;
    caretAfter.current = open.start + inserted.length;
    onChange(value.slice(0, open.start) + inserted + value.slice(caret));
    setOpen(null);
  }
  return (
    <div className="mention-composer">
      <textarea
        ref={area}
        aria-label="New comment"
        aria-autocomplete="list"
        aria-expanded={matches.length > 0}
        rows={2}
        maxLength={3000}
        placeholder="Add a comment... (@ to mention)"
        value={value}
        onChange={(e) => {
          onChange(e.target.value);
          track(e.target.value, e.target.selectionStart);
        }}
        onClick={(e) =>
          track(e.currentTarget.value, e.currentTarget.selectionStart)
        }
        onBlur={() => setTimeout(() => setOpen(null), 150)}
        onKeyDown={(e) => {
          if (isolate) e.stopPropagation();
          if (matches.length) {
            if (e.key === "ArrowDown" || e.key === "ArrowUp") {
              e.preventDefault();
              const step = e.key === "ArrowDown" ? 1 : -1;
              setActive((active + step + matches.length) % matches.length);
              return;
            }
            if (e.key === "Enter" || e.key === "Tab") {
              e.preventDefault();
              choose(matches[active]);
              return;
            }
            if (e.key === "Escape") {
              e.preventDefault();
              setOpen(null);
              return;
            }
          }
          if ((e.metaKey || e.ctrlKey) && e.key === "Enter") onSubmit();
        }}
      />
      {matches.length > 0 && (
        <ul className="mention-options" role="listbox" aria-label="People">
          {matches.map((p, i) => (
            <li
              key={p.id}
              role="option"
              aria-selected={i === active}
              className={i === active ? "active" : ""}
              onMouseDown={(e) => {
                e.preventDefault();
                choose(p);
              }}
            >
              {p.name}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

type Mention = {
  id: string;
  team_id: string;
  target_type: string;
  target_id: string;
  content: string;
  author: string;
  created_at: string;
  read_at: string | null;
};

const targetLabel: Record<string, string> = {
  request: "Request",
  session: "Session",
  run_item: "Experiment item",
  prompt: "Prompt",
};

// The session user's inbox of comments that mention them.
export function MentionsInbox({
  csrf,
  teamName,
  onUnread,
  empty,
}: {
  csrf: string;
  teamName: (id: string) => string;
  onUnread: (n: number) => void;
  // The empty state of the inbox (the Evals page explains what
  // a mention is and links its guide).
  empty?: (onlyUnread: boolean) => ReactNode;
}) {
  const [items, setItems] = useState<Mention[] | null>(null);
  const [onlyUnread, setOnlyUnread] = useState(true);
  const [error, setError] = useState("");
  async function load() {
    try {
      const r = await api<{ data: Mention[]; unread: number }>(
        `/evals/mentions${onlyUnread ? "?unread=true" : ""}`,
      );
      setItems(r.data || []);
      onUnread(r.unread);
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [onlyUnread]);
  async function markRead(ids: string[]) {
    try {
      await api(
        "/evals/mentions/read",
        { method: "POST", body: JSON.stringify({ comment_ids: ids }) },
        csrf,
      );
      await load();
    } catch (e) {
      setError((e as Error).message);
    }
  }
  return (
    <section className="panel mentions-inbox" aria-label="Mentions">
      <div className="evals-review-actions" data-records-filter>
        <label className="identity-check-inline">
          <input
            type="checkbox"
            checked={onlyUnread}
            onChange={(e) => setOnlyUnread(e.target.checked)}
          />
          Unread only
        </label>
        <EvalsAction>
          <button
            className="identity-button"
            disabled={!items?.some((m) => !m.read_at)}
            onClick={() => void markRead([])}
          >
            Mark all read
          </button>
        </EvalsAction>
      </div>
      {error && (
        <p className="identity-message error" role="alert">
          {error}
        </p>
      )}
      {items === null ? (
        <p className="muted">Loading mentions…</p>
      ) : !items.length ? (
        empty ? (
          empty(onlyUnread)
        ) : (
          <p className="muted">
            {onlyUnread
              ? "No unread mentions."
              : "Nobody has mentioned you yet."}
          </p>
        )
      ) : (
        <ul className="evals-comments" data-records>
          {items.map((m) => (
            <li
              key={m.id}
              className={`identity-row ${m.read_at ? "" : "unread"}`}
            >
              <div>
                <strong>{m.author}</strong>
                <small title={m.team_id}>
                  {teamName(m.team_id)} · {time(m.created_at)}
                </small>
              </div>
              <div>
                <MentionText content={m.content} />
              </div>
              <div>
                <span>{targetLabel[m.target_type] || m.target_type} </span>
                <small>{m.target_id}</small>
              </div>
              <span className={m.read_at ? "status-off" : "status-on"}>
                {m.read_at ? "Read" : "Unread"}
              </span>
              <RowMenu label={`Manage mention by ${m.author}`}>
                {!m.read_at && (
                  <button
                    className="identity-link"
                    aria-label={`Mark comment by ${m.author} read`}
                    onClick={() => void markRead([m.id])}
                  >
                    Mark read
                  </button>
                )}
              </RowMenu>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
