import { useEffect, useRef, useState, type JSX } from "react";
import { Copy, X } from "lucide-react";
import { api, can, type Config } from "./api";
import { BotMark } from "./BotMark";
import type { M7Handle } from "./m7/index.ts";
import "./askAI.css";

// m7 ai: a slab orb in the
// corner, with the live m7 inside, opens a chat about the gateway's own data. The server answers through the
// console's read endpoints with this session, so it never shows more than
// the screens would. Each answer lists the steps the model took: the tool,
// what it was asked, the outcome and, for usage_query, the structured query
// the server ran, so a reader can check where a number came from.

type Step = {
  round?: number;
  tool: string;
  arguments: Record<string, unknown>;
  status: number;
  error?: string;
  summary?: string;
  query?: Record<string, unknown>;
};
// A change the model proposed. Nothing has run; the card shows it
// and only the user's Confirm click asks the server to run it.
type Change = { field: string; before: unknown; after: unknown };
export type Proposal = {
  id: string;
  action: string;
  method: string;
  path: string;
  body?: unknown;
  card: {
    title: string;
    target: string;
    destructive?: boolean;
    changes: Change[];
    notes?: string[];
  };
  state: string;
  expires_at: string;
};
type Decision = {
  state: "applying" | "done" | "failed" | "cancelled" | "expired";
  message?: string;
  secret?: string;
};
type Turn = {
  role: "user" | "assistant";
  content: string;
  steps?: Step[];
  limit?: string;
  failed?: boolean;
  proposals?: Proposal[];
};

function argText(v: unknown): string {
  if (typeof v === "string") return v;
  return JSON.stringify(v);
}

// The structured query in one readable line: group by, bucket, metrics,
// filters, range, scope, order and limit.
// The answer's Markdown, reduced to what answers use: tables, code blocks,
// bold and paragraphs. Everything is rendered as text by React: no HTML,
// no links, so a URL a logged value carried can never become clickable.
function cells(line: string): string[] {
  return line
    .trim()
    .replace(/^\|/, "")
    .replace(/\|$/, "")
    .split("|")
    .map((c) => c.trim());
}

function inline(text: string, key: string) {
  return text
    .split(/(\*\*[^*]+\*\*)/)
    .map((part, i) =>
      part.startsWith("**") && part.endsWith("**") && part.length > 4 ? (
        <strong key={`${key}-${i}`}>{part.slice(2, -2)}</strong>
      ) : (
        part
      ),
    );
}

function Answer({ text }: { text: string }) {
  const lines = text.split("\n");
  const blocks: JSX.Element[] = [];
  for (let i = 0; i < lines.length;) {
    const line = lines[i];
    if (line.trim().startsWith("```")) {
      const code: string[] = [];
      for (i++; i < lines.length && !lines[i].trim().startsWith("```"); i++)
        code.push(lines[i]);
      i++;
      blocks.push(<pre key={i}>{code.join("\n")}</pre>);
      continue;
    }
    if (line.trim().startsWith("|")) {
      const rows: string[][] = [];
      for (; i < lines.length && lines[i].trim().startsWith("|"); i++)
        if (!/^\|?[\s:|-]+\|?$/.test(lines[i].trim()))
          rows.push(cells(lines[i]));
      if (!rows.length) continue;
      const [head, ...body] = rows;
      blocks.push(
        <div className="ask-ai-table" key={i}>
          <table>
            <thead>
              <tr>
                {head.map((c, j) => (
                  <th key={j}>{inline(c, `h${j}`)}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {body.map((r, k) => (
                <tr key={k}>
                  {r.map((c, j) => (
                    <td key={j}>{inline(c, `c${k}-${j}`)}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>,
      );
      continue;
    }
    const para: string[] = [];
    for (
      ;
      i < lines.length &&
      !lines[i].trim().startsWith("|") &&
      !lines[i].trim().startsWith("```");
      i++
    )
      para.push(lines[i].replace(/^#{1,6}\s+/, ""));
    const joined = para.join("\n").trim();
    if (joined) blocks.push(<p key={i}>{inline(joined, `p${i}`)}</p>);
  }
  return <>{blocks}</>;
}

function queryText(q: Record<string, unknown>): string {
  const parts: string[] = [];
  const groups = (q.group_by as string[] | undefined) || [];
  if (groups.length) parts.push(`by ${groups.join(", ")}`);
  if (q.bucket) parts.push(`per ${q.bucket} (${q.timezone || "UTC"})`);
  if (Array.isArray(q.metrics)) parts.push((q.metrics as string[]).join(", "));
  if (q.filters) parts.push(`where ${argText(q.filters)}`);
  if (q.from && q.to) parts.push(`${q.from} to ${q.to}`);
  if (q.scope === "teams") parts.push("scope: your teams");
  if (q.order_by) parts.push(`order ${q.order_by} ${q.order || ""}`.trim());
  if (q.limit) parts.push(`limit ${q.limit}`);
  return parts.join(" · ");
}

function valueText(v: unknown): string {
  if (v === null || v === undefined || v === "") return "—";
  if (Array.isArray(v)) return v.length ? v.join(", ") : "none";
  if (typeof v === "boolean") return v ? "yes" : "no";
  return typeof v === "string" ? v : JSON.stringify(v);
}

const DONE: Record<string, string> = {
  key_create: "Key created.",
  key_revoke: "Key revoked.",
  team_create: "Team created.",
  budget_set: "Budget saved.",
  team_member_add: "Member added.",
  team_member_remove: "Member removed.",
};

// ProposalCard decides one proposal: m7 ai's (/ask/proposals) or one a
// management MCP key made (/management-mcp/proposals).
export function ProposalCard({
  proposal,
  csrf,
  route = "/ask/proposals",
}: {
  proposal: Proposal;
  csrf: string;
  route?: string;
}) {
  const [decision, setDecision] = useState<Decision | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const expires = new Date(proposal.expires_at).getTime();
  useEffect(() => {
    if (decision) return;
    const timer = window.setInterval(() => setNow(Date.now()), 15000);
    return () => window.clearInterval(timer);
  }, [decision]);
  const expired = !decision && now >= expires;
  const { card } = proposal;
  async function decide(confirm: boolean) {
    setDecision({ state: confirm ? "applying" : "cancelled" });
    try {
      const got = await api<{ secret?: string }>(
        `${route}/${proposal.id}/${confirm ? "confirm" : "cancel"}`,
        { method: "POST" },
        csrf,
      );
      setDecision(
        confirm
          ? {
              state: "done",
              message: DONE[proposal.action] || "Done.",
              secret: got?.secret,
            }
          : { state: "cancelled", message: "Cancelled. Nothing was changed." },
      );
    } catch (e) {
      const status = (e as { status?: number }).status;
      setDecision({
        state: status === 410 ? "expired" : "failed",
        message: (e as Error).message,
      });
    }
  }
  const state = decision?.state || (expired ? "expired" : "review");
  const label: Record<string, string> = {
    review: "Needs your confirmation",
    applying: "Applying…",
    done: "Done",
    failed: "Not applied",
    cancelled: "Cancelled",
    expired: "Expired",
  };
  const publicPath = proposal.path.replace(/^\/api\/admin\//, "/api/v1/admin/");
  return (
    <section
      className={`ask-ai-proposal ${state}${card.destructive ? " destructive" : ""}`}
      role="group"
      aria-label={`Proposed change: ${card.title}`}
    >
      <header>
        <strong>{card.title}</strong>
        <span className="ask-ai-proposal-state" role="status">
          {label[state]}
        </span>
      </header>
      <p className="muted">{card.target}</p>
      <div className="ask-ai-table">
        <table className="ask-ai-diff">
          <thead>
            <tr>
              <th>Field</th>
              <th>Now</th>
              <th>After</th>
            </tr>
          </thead>
          <tbody>
            {card.changes.map((c) => (
              <tr key={c.field}>
                <td>{c.field}</td>
                <td className="before">{valueText(c.before)}</td>
                <td className="after">{valueText(c.after)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {card.notes?.map((n) => (
        <p key={n} className="muted ask-ai-note">
          {n}
        </p>
      ))}
      <details>
        <summary>Request</summary>
        <pre>
          {`${proposal.method} ${publicPath}${proposal.body ? "\n" + JSON.stringify(proposal.body, null, 2) : ""}`}
        </pre>
      </details>
      {state === "review" && (
        <div className="ask-ai-proposal-actions">
          <span className="muted">
            Expires at{" "}
            {new Date(proposal.expires_at).toLocaleTimeString(undefined, {
              hour: "2-digit",
              minute: "2-digit",
            })}
          </span>
          <button
            className="identity-button"
            onClick={() => void decide(false)}
          >
            Cancel
          </button>
          <button
            className={`identity-button ${card.destructive ? "danger" : "primary"}`}
            onClick={() => void decide(true)}
          >
            Confirm change
          </button>
        </div>
      )}
      {decision?.message && (
        <p className={`ask-ai-proposal-result ${decision.state}`}>
          {decision.message}
        </p>
      )}
      {expired && (
        <p className="ask-ai-proposal-result expired">
          This proposal expired without running. Ask again for a fresh one.
        </p>
      )}
      {decision?.secret && (
        <div className="secret-once ask-ai-secret" role="alert">
          <strong>Copy the key now: it is not shown again</strong>
          <code>{decision.secret}</code>
          <button
            className="identity-button"
            onClick={() =>
              void navigator.clipboard?.writeText(decision.secret!)
            }
          >
            <Copy size={15} /> Copy key
          </button>
        </div>
      )}
    </section>
  );
}

const MODEL_KEY = "ask-ai-model";

function readModel() {
  try {
    return localStorage.getItem(MODEL_KEY) || "";
  } catch {
    return "";
  }
}

// rememberModel stores the browser's choice; without storage it just is not
// remembered.
function rememberModel(id: string) {
  try {
    localStorage.setItem(MODEL_KEY, id);
  } catch {
    // Not remembered.
  }
}

export function AskAI({ config, csrf }: { config: Config; csrf: string }) {
  // ask_ai.models narrows the eligible models; ask_ai.model is the
  // one preselected.
  const allowed = config.ask_ai?.models;
  const models = config.models.filter(
    (m) =>
      !m.disabled &&
      !m.auto_route &&
      (!m.capabilities?.length || m.capabilities.includes("chat")) &&
      (!allowed || allowed.includes(m.id)),
  );
  const fallback = models.some((m) => m.id === config.ask_ai?.model)
    ? config.ask_ai!.model
    : models[0]?.id || "";
  const [open, setOpen] = useState(false);
  const [model, setModel] = useState(readModel);
  const [question, setQuestion] = useState("");
  const [turns, setTurns] = useState<Turn[]>([]);
  const [busy, setBusy] = useState(false);
  const end = useRef<HTMLDivElement>(null);
  const bot = useRef<M7Handle | null>(null);
  const chosen = models.some((m) => m.id === model) ? model : fallback;
  // A remembered choice that is no longer allowed gives way to the default,
  // in the browser's memory too.
  useEffect(() => {
    if (model && chosen && model !== chosen) {
      setModel(chosen);
      rememberModel(chosen);
    }
  }, [model, chosen]);
  useEffect(() => {
    end.current?.scrollIntoView?.({ block: "end" });
  }, [turns, busy]);
  if (
    !config.features.ask_ai ||
    !config.features.usage_analytics ||
    !can(config, "analytics:read") ||
    !models.length
  )
    return null;
  async function ask() {
    const text = question.trim();
    if (!text || busy) return;
    const history = turns
      .filter((t) => !t.failed)
      .slice(-6)
      .map((t) => ({ role: t.role, content: t.content }));
    setTurns((t) => [...t, { role: "user", content: text }]);
    setQuestion("");
    setBusy(true);
    try {
      const got = await api<{
        answer: string;
        steps: Step[];
        limit_reached?: string;
        proposals?: Proposal[];
      }>(
        "/ask",
        {
          method: "POST",
          body: JSON.stringify({ question: text, model: chosen, history }),
        },
        csrf,
      );
      setTurns((t) => [
        ...t,
        {
          role: "assistant",
          content: got.answer,
          steps: got.steps,
          limit: got.limit_reached,
          proposals: got.proposals,
        },
      ]);
    } catch (e) {
      setTurns((t) => [
        ...t,
        { role: "assistant", content: (e as Error).message, failed: true },
      ]);
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <button
        className="ask-ai-launcher"
        aria-label={open ? "Close m7 ai" : "Ask m7 ai about this gateway"}
        aria-expanded={open}
        onClick={() => {
          // The bot inside takes no pointer events: it hops when the orb is
          // pressed, except under reduced motion, where it only blinks.
          if (!bot.current?.getState().reducedMotion) bot.current?.poke();
          setOpen(!open);
        }}
      >
        <BotMark
          size={36}
          decorative
          onReady={(m7) => {
            bot.current = m7;
          }}
        />
      </button>
      {open && (
        <section className="ask-ai-panel" role="dialog" aria-label="m7 ai">
          <header>
            <strong>m7 ai</strong>
            <select
              aria-label="m7 ai model"
              value={chosen}
              onChange={(e) => {
                setModel(e.target.value);
                rememberModel(e.target.value);
              }}
            >
              {models.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.id}
                </option>
              ))}
            </select>
            <button
              className="icon-button"
              aria-label="Close m7 ai panel"
              onClick={() => setOpen(false)}
            >
              <X size={16} />
            </button>
          </header>
          <div className="ask-ai-turns" aria-live="polite">
            {!turns.length && (
              <p className="muted">
                Ask about traffic, cost, errors, latency, configuration or the
                documentation, for example "cost per team per model per hour in
                the last 24 hours" or "which keys had the most 429s yesterday?".
                Answers use only what you can see in the console; the model
                calls are billed like any other.
              </p>
            )}
            {turns.map((t, i) => (
              <div
                key={i}
                className={`ask-ai-turn ${t.role}${t.failed ? " failed" : ""}`}
              >
                {t.role === "assistant" && !t.failed ? (
                  <Answer text={t.content} />
                ) : (
                  <p>{t.content}</p>
                )}
                {t.proposals?.map((p) => (
                  <ProposalCard key={p.id} proposal={p} csrf={csrf} />
                ))}
                {t.limit && (
                  <p className="muted ask-ai-limit">
                    Answered at the {t.limit === "rounds" ? "step" : "cost"}{" "}
                    limit: some checks may be missing.
                  </p>
                )}
                {!!t.steps?.length && (
                  <details>
                    <summary>Steps ({t.steps.length})</summary>
                    <ol className="ask-ai-steps">
                      {t.steps.map((s, j) => (
                        <li
                          key={j}
                          className={s.status === 200 ? "" : "failed"}
                        >
                          <code>{s.tool}</code>{" "}
                          {s.query
                            ? queryText(s.query)
                            : Object.entries(s.arguments)
                                .map(([k, v]) => `${k}=${argText(v)}`)
                                .join(" · ") || "defaults"}
                          <span className="muted">
                            {" "}
                            · {s.status}
                            {s.error ? ` ${s.error}` : ""}
                            {s.summary && s.status === 200
                              ? ` · ${s.summary}`
                              : ""}
                          </span>
                        </li>
                      ))}
                    </ol>
                  </details>
                )}
              </div>
            ))}
            {busy && <p className="muted">Looking at the data…</p>}
            <div ref={end} />
          </div>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void ask();
            }}
          >
            <textarea
              aria-label="m7 ai question"
              rows={2}
              maxLength={2000}
              value={question}
              placeholder="Ask about this gateway…"
              onChange={(e) => setQuestion(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !e.shiftKey) {
                  e.preventDefault();
                  void ask();
                }
              }}
            />
            <button
              className="ask-ai-send"
              aria-label="Send question"
              disabled={busy || !question.trim()}
            >
              <svg
                width="18"
                height="18"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.6"
                strokeLinecap="round"
                strokeLinejoin="round"
                aria-hidden="true"
              >
                <path d="M5 12h14M13 6l6 6-6 6" />
              </svg>
            </button>
          </form>
        </section>
      )}
    </>
  );
}
