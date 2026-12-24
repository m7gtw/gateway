import { createPortal } from "react-dom";
import { PlaygroundCode, type ChatCodeRequest } from "./PlaygroundCode";
import type { TraceSelection } from "./PlaygroundTrace";
import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowUp, FlaskConical, Plus, X } from "lucide-react";
import { api, can, type Config } from "./api";
import {
  PlaygroundError,
  playgroundLimits,
  sendPlaygroundChat,
  type PlaygroundReply,
} from "./playgroundClient";
import type { ParameterResult } from "./playgroundParameters";
import { resolvePlaygroundCost, type PlaygroundCost } from "./playgroundCost";
import { PlaygroundCostLabel } from "./PlaygroundCostLabel";
import {
  experimentLink,
  promptDeclaration,
  promptSummaries,
  promptToChat,
  promptVariables,
  renderRevision,
  requestVariables,
  revisionDetail,
  revisionSummaries,
  sessionFetcher,
  type PromptRevisionDetail,
  type PromptRevisionSummary,
  type PromptSummary,
} from "./playgroundPrompts";

// variantsAvailable: the Prompt variants tab
// (playground_prompt_variants): the prompt group's rights, and the session
// renders the revisions itself, so no render scope on the key is needed.
export function variantsAvailable(config: Config) {
  const f = config.features;
  return Boolean(
    f.playground &&
    f.playground_prompts &&
    f.playground_prompt_variants &&
    f.prompt_registry &&
    can(config, "prompts:read") &&
    (config.admin_role === "admin" || f.prompt_scoped_read),
  );
}

export type VariantsReopen = {
  prompt: string;
  revision: number;
  request: string;
};

type Column = {
  code?: ChatCodeRequest;
  revision: number;
  model: string | null;
  reply: PlaygroundReply | null;
  team: string;
  error: string;
  latency: number | null;
  pending: boolean;
  // Each variant's own cost (playground_message_cost).
  cost: PlaygroundCost | null;
};

const fresh = (revision: number, model: string | null): Column => ({
  revision,
  model,
  reply: null,
  team: "",
  error: "",
  latency: null,
  pending: false,
  cost: null,
});

// Prompt variants: one prompt, the same variables, up to three revisions
// (published or not) side by side, each on its own model. Each column is
// rendered by the session and sent with its revision declared, so its
// request counts on that revision's traffic; from a column, an experiment
// of that revision and model starts in Evals.
export function PlaygroundVariants({
  config,
  csrf,
  gatewayKey,
  aliases,
  maxTokens,
  temperature,
  parameters = { ok: true, body: {} },
  session,
  reopen,
  onBusy,
  cost,
  costModel = (alias) => alias,
  onTrace,
  onInspect,
  codeHost,
}: {
  config: Config;
  csrf: string;
  gatewayKey: string;
  aliases: string[];
  maxTokens: number;
  temperature: number | null;
  parameters?: ParameterResult;
  session: number;
  reopen?: VariantsReopen | null;
  onBusy: (busy: boolean) => void;
  cost?: {
    enabled: boolean;
    features: Record<string, boolean>;
    canReadValuation: boolean;
    canReadRequests?: boolean;
    details?: boolean;
  };
  costModel?: (alias: string) => string;
  onTrace: (trace: TraceSelection | null) => void;
  onInspect: () => void;
  codeHost: HTMLElement | null;
}) {
  const call = useMemo(() => sessionFetcher(csrf), [csrf]);
  const [prompts, setPrompts] = useState<PromptSummary[] | null>(null);
  const [id, setID] = useState("");
  const [revisions, setRevisions] = useState<PromptRevisionSummary[]>([]);
  const [details, setDetails] = useState<Record<number, PromptRevisionDetail>>(
    {},
  );
  const [columns, setColumns] = useState<Column[]>([]);
  const [values, setValues] = useState<Record<string, string>>({});
  const [json, setJSON] = useState("{}");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [inspectedID, setInspectedID] = useState("");
  const inspected = columns.find(
    (column) => column.reply?.requestID === inspectedID,
  );
  useEffect(() => {
    if (!inspected?.reply) {
      onTrace(null);
      return;
    }
    const { requestID, traceID, model, inputTokens, outputTokens } =
      inspected.reply;
    onTrace({
      requestID,
      traceID,
      model,
      inputTokens,
      outputTokens,
      elapsed: inspected.latency,
      cost: inspected.cost,
    });
  }, [inspected?.reply, inspected?.latency, inspected?.cost, onTrace]);
  const [note, setNote] = useState("");
  const controllers = useRef<AbortController[]>([]);
  const loader = useRef<AbortController | null>(null);
  const busy = loading || columns.some((c) => c.pending);
  useEffect(() => onBusy(columns.some((c) => c.pending)), [columns, onBusy]);
  useEffect(
    () => () => {
      controllers.current.forEach((c) => c.abort());
      loader.current?.abort();
    },
    [],
  );
  // Clear session drops everything read and answered here.
  useEffect(() => {
    controllers.current.forEach((c) => c.abort());
    loader.current?.abort();
    setPrompts(null);
    setID("");
    setRevisions([]);
    setDetails({});
    setColumns([]);
    setValues({});
    setJSON("{}");
    setError("");
    setNote("");
    setLoading(false);
  }, [session]);
  function begin() {
    loader.current?.abort();
    const a = new AbortController();
    loader.current = a;
    setLoading(true);
    setError("");
    return a;
  }
  function failed(a: AbortController, e: unknown, fallback: string) {
    if (a.signal.aborted) return;
    const status = (e as { status?: number })?.status;
    setError(
      e instanceof PlaygroundError
        ? e.message
        : status === 403 || status === 404
          ? "Your console role cannot read this prompt."
          : fallback,
    );
  }
  async function detailOf(prompt: string, rev: number, a: AbortController) {
    if (details[rev] && prompt === id) return details[rev];
    const d = revisionDetail(
      await api<unknown>(
        `/prompts/${encodeURIComponent(prompt)}/versions/${rev}`,
        { signal: a.signal },
      ),
    );
    setDetails((all) => ({ ...all, [rev]: d }));
    return d;
  }
  async function loadPrompts(want?: VariantsReopen) {
    const a = begin();
    try {
      const list = promptSummaries(
        await api<unknown>("/prompts", { signal: a.signal }),
      );
      if (a.signal.aborted) return;
      setPrompts(list);
      const first = want?.prompt ?? list[0]?.id;
      if (first) await pick(first, list, a, want);
    } catch (e) {
      failed(a, e, "Prompts are unavailable.");
    } finally {
      if (!a.signal.aborted) setLoading(false);
    }
  }
  async function pick(
    next: string,
    list = prompts ?? [],
    a = begin(),
    want?: VariantsReopen,
  ) {
    setID(next);
    setRevisions([]);
    setDetails({});
    setColumns([]);
    setValues({});
    setJSON("{}");
    setNote("");
    try {
      const items = revisionSummaries(
        await api<unknown>(`/prompts/${encodeURIComponent(next)}/versions`, {
          signal: a.signal,
        }),
      );
      if (a.signal.aborted) return;
      setRevisions(items);
      const published = list.find((p) => p.id === next)?.publishedRevision;
      // A reopened request: its revision as the gateway recorded it (not
      // as the link says), read back with its variables first.
      const back = want
        ? await requestVariables(call, next, want.request, a.signal)
        : null;
      if (a.signal.aborted) return;
      // The newest revision next to the published one; a reopened
      // request's revision first.
      const firstRev =
        back?.revision ||
        items.find((v) => v.revision === published)?.revision ||
        items[0]?.revision ||
        0;
      const other =
        items.find((v) => v.revision !== firstRev)?.revision ?? firstRev;
      if (!firstRev) return;
      const model = aliases[0] ?? null;
      setColumns([fresh(firstRev, model), fresh(other, model)]);
      const d = await detailOf(next, firstRev, a);
      if (other !== firstRev) await detailOf(next, other, a);
      if (a.signal.aborted) return;
      if (want && back) {
        if (d.typed) setJSON(JSON.stringify(back.variables, null, 2));
        else setValues(back.variables);
        setNote(
          back.missing
            ? `Reopened request ${want.request} at revision ${back.revision}; its variables could not be read back: ${back.missing}.`
            : `Reopened request ${want.request} at revision ${back.revision} with the variables it sent. The read was audited.`,
        );
      }
    } catch (e) {
      failed(a, e, "This prompt's revisions are unavailable.");
    } finally {
      if (!a.signal.aborted) setLoading(false);
    }
  }
  // A trace's "Open in Playground" (#/playground?prompt=&revision=&request=).
  useEffect(() => {
    if (!reopen) return;
    void loadPrompts(reopen);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reopen]);
  function update(index: number, patch: Partial<Column>) {
    setColumns((all) =>
      all.map((c, i) => (i === index ? { ...c, ...patch } : c)),
    );
  }
  async function chooseRevision(index: number, rev: number) {
    update(index, { ...fresh(rev, columns[index]?.model ?? null) });
    const a = begin();
    try {
      await detailOf(id, rev, a);
    } catch (e) {
      failed(a, e, "This revision is unavailable.");
    } finally {
      if (!a.signal.aborted) setLoading(false);
    }
  }
  // The variables every chosen revision names; a typed prompt takes JSON.
  const shown = columns
    .map((c) => details[c.revision])
    .filter((d): d is PromptRevisionDetail => Boolean(d));
  const typed = shown.some((d) => d.typed);
  const merged: PromptRevisionDetail = {
    revision: 0,
    messages: [],
    typed,
    variables: Object.assign({}, ...shown.map((d) => d.variables)),
  };
  const modelOf = (column: Column) => column.model ?? aliases[0] ?? "";
  async function run(index: number, column: Column, signal: AbortSignal) {
    const model = modelOf(column).trim();
    const started = performance.now();
    const startedAt = Date.now();
    try {
      const detail = details[column.revision];
      if (!detail) throw new PlaygroundError("This revision is not read yet.");
      const vars = promptVariables(detail, values, json);
      if (!vars.ok) throw new PlaygroundError(vars.error);
      const rendered = await renderRevision(
        call,
        id,
        column.revision,
        vars.variables,
        signal,
      );
      const chat = promptToChat(rendered.messages);
      if (!chat.prompt)
        throw new PlaygroundError(
          `Revision ${column.revision} does not end with a user message.`,
        );
      if (chat.history.length + 1 > playgroundLimits.messages)
        throw new PlaygroundError(
          "This revision has more turns than a Playground session holds.",
        );
      const headers = promptDeclaration(id, rendered.revision);
      const code = {
        baseURL: window.location.origin + "/v1",
        model,
        prompt: chat.prompt,
      };
      const reply = await sendPlaygroundChat({
        key: gatewayKey.trim(),
        model,
        system: chat.system,
        temperature,
        messages: [...chat.history, { role: "user", content: chat.prompt }],
        maxTokens,
        parameters: parameters.ok ? parameters.body : {},
        requestID: `playground-${crypto.randomUUID()}`,
        headers,
        signal,
      });
      if (signal.aborted) return;
      setInspectedID(reply.requestID);
      update(index, {
        reply,
        code,
        team: rendered.team,
        pending: false,
        latency: Math.round(performance.now() - started),
        cost: cost?.enabled ? { state: "pending" } : null,
      });
      if (cost?.enabled) {
        const valued = await resolvePlaygroundCost({
          features: cost.features,
          canReadValuation: cost.canReadValuation,
          canReadRequests: cost.canReadRequests,
          details: cost.details,
          requestID: reply.requestID,
          operation: "chat",
          model: costModel(model),
          startedAt,
          streamed: false,
          header: reply.costHeader,
          costState: reply.costState,
          signal,
        }).catch(() => null);
        if (valued && !signal.aborted)
          setColumns((all) =>
            all.map((c, i) =>
              i === index && c.reply?.requestID === reply.requestID
                ? { ...c, cost: valued }
                : c,
            ),
          );
      }
    } catch (failure) {
      update(index, {
        pending: false,
        error: signal.aborted
          ? "Cancelled."
          : failure instanceof PlaygroundError
            ? failure.message
            : "The request could not be completed.",
      });
    }
  }
  function submit(event: React.FormEvent) {
    event.preventDefault();
    if (busy || !columns.length || columns.some((c) => !modelOf(c).trim()))
      return;
    if (!parameters.ok) {
      setError(parameters.error);
      return;
    }
    setError("");
    controllers.current.forEach((c) => c.abort());
    controllers.current = columns.map(() => new AbortController());
    setColumns((all) =>
      all.map((c) => ({ ...fresh(c.revision, modelOf(c)), pending: true })),
    );
    columns.forEach(
      (column, index) =>
        void run(index, column, controllers.current[index].signal),
    );
  }
  const published = prompts?.find((p) => p.id === id)?.publishedRevision ?? 0;
  const experiments = Boolean(
    config.features.evals && can(config, "evals:manage"),
  );
  return (
    <div className="playground-compare playground-variants">
      <form className="panel playground-composer" onSubmit={submit}>
        {prompts === null ? (
          <button
            type="button"
            className="identity-button"
            disabled={loading}
            onClick={() => void loadPrompts()}
          >
            Load prompts
          </button>
        ) : prompts.length === 0 ? (
          <p className="muted" role="status">
            No prompt you may read.
          </p>
        ) : (
          <div className="playground-variants-fields">
            <label htmlFor="variants-prompt">Prompt</label>
            <select
              id="variants-prompt"
              value={id}
              disabled={busy}
              onChange={(e) => void pick(e.target.value)}
            >
              {prompts.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name} ({p.id})
                </option>
              ))}
            </select>
            {typed ? (
              <>
                <label htmlFor="variants-json">Variables (JSON)</label>
                <textarea
                  id="variants-json"
                  rows={3}
                  spellCheck={false}
                  maxLength={16384}
                  value={json}
                  disabled={busy}
                  onChange={(e) => setJSON(e.target.value)}
                />
              </>
            ) : (
              Object.entries(merged.variables).map(([name, spec]) => (
                <div key={name} className="playground-prompt-variable">
                  <label htmlFor={`variants-var-${name}`}>
                    {name}
                    {spec.required ? " (required)" : ""}
                  </label>
                  {spec.enum?.length ? (
                    <select
                      id={`variants-var-${name}`}
                      value={values[name] ?? ""}
                      disabled={busy}
                      onChange={(e) =>
                        setValues((v) => ({ ...v, [name]: e.target.value }))
                      }
                    >
                      <option value="">Not set</option>
                      {spec.enum.map((o) => (
                        <option key={o} value={o}>
                          {o}
                        </option>
                      ))}
                    </select>
                  ) : (
                    <textarea
                      id={`variants-var-${name}`}
                      rows={2}
                      maxLength={spec.maxLength ?? 8000}
                      value={values[name] ?? ""}
                      disabled={busy}
                      onChange={(e) =>
                        setValues((v) => ({ ...v, [name]: e.target.value }))
                      }
                    />
                  )}
                </div>
              ))
            )}
          </div>
        )}
        {note && (
          <p className="muted" role="status">
            {note}
          </p>
        )}
        {error && (
          <div className="form-error playground-error" role="alert">
            {error}
          </div>
        )}
        {columns.length > 0 && (
          <div className="playground-composer-actions">
            {columns.length < 3 && (
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() =>
                  setColumns((all) => [
                    ...all,
                    fresh(all[all.length - 1].revision, aliases[0] ?? null),
                  ])
                }
              >
                <Plus size={14} /> Add variant
              </button>
            )}
            <button
              className="primary"
              type="submit"
              disabled={
                busy ||
                !gatewayKey.trim() ||
                columns.some((c) => !modelOf(c).trim() || !details[c.revision])
              }
            >
              <ArrowUp size={15} /> Run variants
            </button>
          </div>
        )}
      </form>
      {columns.length > 0 && (
        <div className="compare-columns">
          {columns.map((column, index) => (
            <section
              key={index}
              className="panel compare-column"
              aria-label={`Variant ${index + 1}`}
            >
              <div className="compare-column-head">
                <select
                  aria-label={`Revision of variant ${index + 1}`}
                  value={column.revision}
                  disabled={busy}
                  onChange={(e) =>
                    void chooseRevision(index, Number(e.target.value))
                  }
                >
                  {revisions.map((v) => (
                    <option key={v.revision} value={v.revision}>
                      Revision {v.revision}
                      {v.revision === published ? " (published)" : ""}
                    </option>
                  ))}
                </select>
                <input
                  aria-label={`Model alias of variant ${index + 1}`}
                  list="playground-aliases"
                  maxLength={256}
                  value={modelOf(column)}
                  disabled={busy}
                  onChange={(e) =>
                    update(index, {
                      ...fresh(column.revision, e.target.value),
                    })
                  }
                />
                {columns.length > 2 && (
                  <button
                    type="button"
                    className="icon-button"
                    aria-label={`Remove variant ${index + 1}`}
                    disabled={busy}
                    onClick={() =>
                      setColumns((all) => all.filter((_, i) => i !== index))
                    }
                  >
                    <X size={14} />
                  </button>
                )}
              </div>
              {details[column.revision] && (
                <details className="playground-prompt-preview">
                  <summary>Revision {column.revision} template</summary>
                  {details[column.revision].messages.map((m, i) => (
                    <p key={i}>
                      <strong>{m.role}</strong> {m.content}
                    </p>
                  ))}
                </details>
              )}
              <div className="compare-answer" role="log" aria-live="polite">
                {column.pending && (
                  <p className="muted">Waiting for the provider…</p>
                )}
                {column.error && (
                  <p
                    className="form-error playground-error"
                    role="alert"
                    title={column.error}
                  >
                    {column.error}
                  </p>
                )}
                {column.reply && <div>{column.reply.content}</div>}
                {!column.pending && !column.error && !column.reply && (
                  <p className="muted">The answer appears here.</p>
                )}
              </div>
              {column.reply && (
                <>
                  <dl className="compare-metrics">
                    <div>
                      <dt>Trace</dt>
                      <dd>
                        <button
                          type="button"
                          className="identity-button"
                          onClick={() => {
                            setInspectedID(column.reply!.requestID);
                            onInspect();
                          }}
                        >
                          Inspect reply
                        </button>
                      </dd>
                    </div>
                    <div>
                      <dt>Latency</dt>
                      <dd>{column.latency} ms</dd>
                    </div>
                    <div>
                      <dt>Tokens</dt>
                      <dd>
                        {column.reply.inputTokens ?? "?"} in ·{" "}
                        {column.reply.outputTokens ?? "?"} out
                      </dd>
                    </div>
                    <div>
                      <dt>Request ID</dt>
                      <dd>
                        <code>{column.reply.requestID}</code>
                      </dd>
                    </div>
                    {column.cost && (
                      <div>
                        <dt>Cost</dt>
                        <dd>
                          <PlaygroundCostLabel cost={column.cost} bare />
                        </dd>
                      </div>
                    )}
                  </dl>
                  {experiments && column.team && (
                    <a
                      className="identity-button"
                      href={experimentLink(
                        id,
                        column.revision,
                        column.team,
                        column.code?.model ?? modelOf(column),
                      )}
                    >
                      <FlaskConical size={14} /> Run experiment
                    </a>
                  )}
                </>
              )}
            </section>
          ))}
        </div>
      )}
      {codeHost &&
        createPortal(
          inspected?.code ? (
            <PlaygroundCode {...inspected.code} />
          ) : (
            <p className="playground-status muted">
              Run a prompt variant to see its request code.
            </p>
          ),
          codeHost,
        )}
    </div>
  );
}
