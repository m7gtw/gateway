import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { HelpCircle, X } from "lucide-react";
import { api } from "./api";
import {
  applyCompletion,
  completions,
  partKind,
  partPieces,
  topParts,
  type Completion,
  type QueryCatalogue,
} from "./queryLanguage.ts";
import "./queryLanguage.css";

// The query bar: one input for the trace explorer and
// the request log. It completes what is being typed from the field
// catalogue the server sent for this reader, shows the parts of the query
// as chips, and, with the whole language on, asks the server whether a
// draft would be read before it is run. The server alone decides what a
// query matches and who may use each field.

type Validation = { valid: boolean; error?: string; query?: string };

// The trace_query block of the configuration file as the gateway applies
// it (GET /query/settings): read at startup, shown here, changed there.
type QuerySettings = {
  trace_query: {
    text_search_max_records: number;
    text_search_max_record_bytes: number;
    saved_views_per_owner: number;
    saved_views_total: number;
  };
  sources: Record<string, string>;
  applies: string;
};

export function QueryBar({
  scope,
  value,
  onRun,
  catalogue,
  full,
  csrf,
  placeholder = "status:error model:chat* duration>2s",
  suggestions = [],
  onFocusBar,
  onDraft,
  runLabel = "Run",
  children,
}: {
  scope: string;
  value: string;
  onRun: (query: string) => void;
  catalogue: QueryCatalogue | null;
  // The whole language is on (trace_query): OR, NOT, groups, validation.
  full: boolean;
  csrf: string;
  placeholder?: string;
  // Terms taken from the rows on screen (a frequent value, the slow tail,
  // a failing evaluator): offered while nothing is being typed.
  suggestions?: Completion[];
  onFocusBar?: () => void;
  // Told every change of the text, before it is run: a form that keeps
  // the query as one of its fields (an evaluator's filter) reads it here.
  onDraft?: (query: string) => void;
  runLabel?: string;
  children?: ReactNode;
}) {
  const [draft, setDraftState] = useState(value);
  const setDraft = (next: string) => {
    setDraftState(next);
    onDraft?.(next);
  };
  const [caret, setCaret] = useState(value.length);
  const [focused, setFocused] = useState(false);
  // The highlighted option belongs to one draft and caret: kept with them,
  // so a new keystroke clears it at once and a fast Arrow key after typing
  // is never undone by a late effect.
  const [chosen, setChosen] = useState({ at: "", index: -1 });
  const [help, setHelp] = useState(false);
  const [checked, setChecked] = useState<{ q: string; result: Validation }>();
  const [settings, setSettings] = useState<QuerySettings | null>(null);
  const input = useRef<HTMLInputElement>(null);
  const pendingCaret = useRef<number | null>(null);
  const listID = `query-options-${scope}`;

  useEffect(() => {
    setDraftState(value);
    setCaret(value.length);
  }, [value]);

  const typed = useMemo(
    () => completions(draft, caret, catalogue, scope),
    [draft, caret, catalogue, scope],
  );
  // Between words, the suggestions from the data take the list.
  const suggesting =
    typed.options.length === 0 &&
    typed.from === typed.to &&
    suggestions.length > 0;
  const offered = suggesting
    ? {
        ...typed,
        options: suggestions.filter(
          (o) => !topParts(draft).includes(o.insert.trim()),
        ),
      }
    : typed;
  const open = focused && offered.options.length > 0;
  const at = `${caret}:${draft}`;
  const active = chosen.at === at ? chosen.index : -1;
  const setActive = (next: (i: number) => number) =>
    setChosen((c) => ({ at, index: next(c.at === at ? c.index : -1) }));

  // The effective bounds, read when the help is first opened.
  useEffect(() => {
    if (!full || !help || settings) return;
    const controller = new AbortController();
    api<QuerySettings>("/query/settings", { signal: controller.signal })
      // An answer without the block (an older gateway) shows nothing.
      .then((r) => {
        if (r?.trace_query && r.sources) setSettings(r);
      })
      .catch(() => undefined);
    return () => controller.abort();
  }, [full, help, settings]);
  // A draft that differs from what ran is checked after a pause; the
  // answer is shown under the bar and never blocks Run.
  useEffect(() => {
    const q = draft.trim();
    if (!full || !q || q === value.trim()) {
      setChecked(undefined);
      return;
    }
    const controller = new AbortController();
    const id = window.setTimeout(() => {
      api<Validation>(
        "/query/validate",
        {
          method: "POST",
          body: JSON.stringify({ scope, q }),
          signal: controller.signal,
        },
        csrf,
      )
        .then((result) => setChecked({ q, result }))
        .catch(() => undefined);
    }, 350);
    return () => {
      window.clearTimeout(id);
      controller.abort();
    };
  }, [draft, value, full, scope, csrf]);

  const accept = (index: number) => {
    const option = offered.options[index];
    if (!option) return;
    const next = applyCompletion(
      draft,
      offered.from,
      offered.to,
      option.insert,
    );
    setDraft(next.text);
    setCaret(next.caret);
    pendingCaret.current = next.caret;
  };
  // The caret goes where the completion ended as soon as the new text is
  // in the input, before the next keystroke: a later timer would move it
  // back under what was typed meanwhile.
  useLayoutEffect(() => {
    if (pendingCaret.current === null || !input.current) return;
    const at = pendingCaret.current;
    pendingCaret.current = null;
    input.current.focus();
    input.current.setSelectionRange(at, at);
  });
  const run = (q: string) => {
    setDraft(q);
    onRun(q.trim());
  };
  const parts = topParts(value);
  const refusal =
    checked && checked.q === draft.trim() && !checked.result.valid
      ? checked.result.error
      : "";

  return (
    <div className="query-bar" data-records-filter>
      <form
        className="traces-query"
        role="search"
        onSubmit={(e) => {
          e.preventDefault();
          run(draft);
        }}
      >
        <div className="query-input">
          <input
            ref={input}
            type="search"
            role="combobox"
            aria-label="Query"
            aria-expanded={open}
            aria-controls={listID}
            aria-autocomplete="list"
            aria-activedescendant={
              open && active >= 0 ? `${listID}-${active}` : undefined
            }
            aria-invalid={refusal ? true : undefined}
            autoComplete="off"
            spellCheck={false}
            placeholder={placeholder}
            value={draft}
            onChange={(e) => {
              setDraft(e.target.value);
              setCaret(e.target.selectionStart ?? e.target.value.length);
            }}
            onSelect={(e) =>
              setCaret(e.currentTarget.selectionStart ?? draft.length)
            }
            onFocus={() => {
              setFocused(true);
              onFocusBar?.();
            }}
            onBlur={() => setFocused(false)}
            onKeyDown={(e) => {
              if (!open) return;
              if (e.key === "ArrowDown") {
                e.preventDefault();
                setActive((i) => (i + 1) % offered.options.length);
              } else if (e.key === "ArrowUp") {
                e.preventDefault();
                setActive((i) => (i <= 0 ? offered.options.length - 1 : i - 1));
              } else if (
                (e.key === "Enter" || e.key === "Tab") &&
                active >= 0
              ) {
                e.preventDefault();
                accept(active);
              } else if (e.key === "Escape") {
                e.preventDefault();
                setFocused(false);
              }
            }}
          />
          {open && (
            <ul
              id={listID}
              className="query-options"
              role="listbox"
              aria-label={
                suggesting ? "Suggestions from these rows" : "Completions"
              }
            >
              {suggesting && (
                <li className="query-suggestions-title" role="presentation">
                  From these rows
                </li>
              )}
              {offered.options.map((o, i) => (
                <li
                  key={o.label}
                  id={`${listID}-${i}`}
                  role="option"
                  aria-selected={i === active}
                  // Before the input loses focus.
                  onMouseDown={(e) => {
                    e.preventDefault();
                    accept(i);
                  }}
                >
                  <code>{o.label}</code>
                  <span>{o.help}</span>
                </li>
              ))}
            </ul>
          )}
        </div>
        <button type="submit" className="identity-button primary">
          {runLabel}
        </button>
        <button
          type="button"
          className="icon-button"
          aria-label="Query help"
          aria-expanded={help}
          onClick={() => setHelp((v) => !v)}
        >
          <HelpCircle size={16} />
        </button>
        {children}
      </form>
      {refusal && (
        <p className="query-refusal" role="status">
          {refusal}
        </p>
      )}
      {help && catalogue && (
        <section className="traces-help" aria-label="Query help">
          <p>
            {full
              ? "Terms side by side are joined by AND; OR, NOT and parentheses group them. Write "
              : "Terms are joined by AND. Write "}
            {catalogue.syntax.map((s, i) => (
              <span key={s}>
                {i ? ", " : ""}
                <code>{s}</code>
              </span>
            ))}
            .
          </p>
          {full && catalogue.text_search && scope !== "rules" && (
            <p>
              {catalogue.text_search.available
                ? `A word or a quoted phrase searches the captured content you may read: the newest ${catalogue.text_search.max_records.toLocaleString()} records of the time range, and each search is audited.`
                : "Text search reads captured content, which this session cannot read here."}
            </p>
          )}
          <p>
            Examples:{" "}
            {catalogue.examples.map((ex) => (
              <button
                key={ex}
                type="button"
                className="trace-chip trace-chip-link"
                onClick={() => {
                  run(ex);
                  setHelp(false);
                }}
              >
                {ex}
              </button>
            ))}
          </p>
          {settings && (
            <p className="query-settings" aria-label="Query settings">
              Settings (<code>trace_query</code> in the configuration file,
              applied at {settings.applies}): text search reads at most{" "}
              <code>text_search_max_records</code>{" "}
              {settings.trace_query.text_search_max_records.toLocaleString()}{" "}
              records ({settings.sources.text_search_max_records}) and{" "}
              <code>text_search_max_record_bytes</code>{" "}
              {settings.trace_query.text_search_max_record_bytes.toLocaleString()}{" "}
              bytes of each ({settings.sources.text_search_max_record_bytes});
              saved views: <code>saved_views_per_owner</code>{" "}
              {settings.trace_query.saved_views_per_owner.toLocaleString()} per
              person ({settings.sources.saved_views_per_owner}),{" "}
              <code>saved_views_total</code>{" "}
              {settings.trace_query.saved_views_total.toLocaleString()} in all (
              {settings.sources.saved_views_total}).
            </p>
          )}
          <dl className="traces-help-fields">
            {[
              ...catalogue.fields.filter((f) => f.scopes.includes(scope)),
              ...(catalogue.span_fields ?? []).map((f) => ({
                ...f,
                help: `${f.help} (through a span)`,
              })),
              ...catalogue.evaluation_fields.map((f) => ({
                ...f,
                type: "",
                values: undefined,
                pattern: undefined,
              })),
            ].map((f) => (
              <div key={f.name}>
                <dt>
                  <code>{f.pattern ?? f.name}</code>
                </dt>
                <dd>
                  {f.help}
                  {f.values?.length ? ` (${f.values.join(", ")})` : ""}
                </dd>
              </div>
            ))}
          </dl>
        </section>
      )}
      {parts.length > 0 && (
        <div className="traces-terms" aria-label="Active filters">
          {parts.map((t) => {
            const kind = partKind(t);
            const p = partPieces(t);
            return (
              <span key={t} className={`trace-chip query-chip is-${kind}`}>
                {kind === "group" || !p.field ? (
                  <span className="query-chip-text">{t}</span>
                ) : (
                  <span className="query-chip-text">
                    {p.negated && <b className="query-chip-not">not</b>}
                    <span className="query-chip-field">{p.field}</span>
                    <span className="query-chip-op">{p.op}</span>
                    <span className="query-chip-value">{p.value}</span>
                  </span>
                )}
                <button
                  type="button"
                  aria-label={`Remove ${t}`}
                  onClick={() => run(parts.filter((x) => x !== t).join(" "))}
                >
                  <X size={11} />
                </button>
              </span>
            );
          })}
          <button type="button" className="link-button" onClick={() => run("")}>
            Clear
          </button>
        </div>
      )}
    </div>
  );
}
