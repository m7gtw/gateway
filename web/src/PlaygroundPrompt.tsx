import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { PlaygroundError } from "./playgroundProtocol";
import {
  promptSummaries,
  promptToChat,
  promptVariables,
  renderPrompt,
  revisionDetail,
  revisionSummaries,
  type PromptRef,
  type PromptRevisionDetail,
  type PromptRevisionSummary,
  type PromptSummary,
} from "./playgroundPrompts";

// promptsAvailable: the Prompt group of the Chat tab. The
// console role must read prompts; the inference key must render them.
export function promptsAvailable(config: Config) {
  const f = config.features;
  return Boolean(
    f.playground &&
      f.playground_prompts &&
      f.prompt_registry &&
      f.prompt_api_render &&
      can(config, "prompts:read") &&
      (config.admin_role === "admin" || f.prompt_scoped_read),
  );
}

export function PlaygroundPrompt({
  gatewayKey,
  disabled,
  session,
  onLoad,
}: {
  gatewayKey: string;
  disabled: boolean;
  session: number;
  onLoad: (
    chat: ReturnType<typeof promptToChat>,
    ref: PromptRef,
    contentHash: string,
  ) => void;
}) {
  const [prompts, setPrompts] = useState<PromptSummary[] | null>(null);
  const [id, setID] = useState("");
  const [revisions, setRevisions] = useState<PromptRevisionSummary[]>([]);
  const [revision, setRevision] = useState(0);
  const [detail, setDetail] = useState<PromptRevisionDetail | null>(null);
  const [values, setValues] = useState<Record<string, string>>({});
  const [json, setJSON] = useState("{}");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [loaded, setLoaded] = useState("");
  const abort = useRef<AbortController | null>(null);
  useEffect(() => {
    abort.current?.abort();
    setPrompts(null);
    setID("");
    setRevisions([]);
    setRevision(0);
    setDetail(null);
    setValues({});
    setJSON("{}");
    setError("");
    setLoaded("");
    setBusy(false);
  }, [session]);
  useEffect(() => () => abort.current?.abort(), []);
  const selected = prompts?.find((p) => p.id === id);
  function start() {
    abort.current?.abort();
    const a = new AbortController();
    abort.current = a;
    setBusy(true);
    setError("");
    return a;
  }
  function fail(a: AbortController, e: unknown, fallback: string) {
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
  async function loadPrompts() {
    const a = start();
    try {
      const data = await api<unknown>("/prompts", {
        signal: a.signal,
      });
      if (a.signal.aborted) return;
      const list = promptSummaries(data);
      setPrompts(list);
      if (list[0]) void pick(list[0].id, list);
    } catch (e) {
      fail(a, e, "Prompts are unavailable.");
    } finally {
      if (!a.signal.aborted) setBusy(false);
    }
  }
  async function pick(next: string, list = prompts ?? []) {
    setID(next);
    setRevisions([]);
    setDetail(null);
    setLoaded("");
    const a = start();
    try {
      const data = await api<unknown>(
        `/prompts/${encodeURIComponent(next)}/versions`,
        { signal: a.signal },
      );
      if (a.signal.aborted) return;
      const items = revisionSummaries(data);
      setRevisions(items);
      const published = list.find((p) => p.id === next)?.publishedRevision;
      const first =
        items.find((v) => v.revision === published)?.revision ??
        items[0]?.revision ??
        0;
      if (first) await pickRevision(next, first, a);
    } catch (e) {
      fail(a, e, "This prompt's revisions are unavailable.");
    } finally {
      if (!a.signal.aborted) setBusy(false);
    }
  }
  async function pickRevision(
    prompt: string,
    rev: number,
    a = start(),
  ): Promise<void> {
    setRevision(rev);
    setDetail(null);
    try {
      const data = await api<unknown>(
        `/prompts/${encodeURIComponent(prompt)}/versions/${rev}`,
        { signal: a.signal },
      );
      if (a.signal.aborted) return;
      const d = revisionDetail(data);
      setDetail(d);
      setValues({});
      setJSON("{}");
    } catch (e) {
      fail(a, e, "This revision is unavailable.");
    } finally {
      if (!a.signal.aborted) setBusy(false);
    }
  }
  async function render() {
    if (!detail || !selected) return;
    const vars = promptVariables(detail, values, json);
    if (!vars.ok) {
      setError(vars.error);
      return;
    }
    const a = start();
    try {
      const r = await renderPrompt(
        gatewayKey.trim(),
        id,
        revision,
        vars.variables,
        a.signal,
      );
      if (a.signal.aborted) return;
      onLoad(
        promptToChat(r.messages),
        { id, revision: r.revision, variables: vars.variables },
        r.contentHash,
      );
      setLoaded(`Loaded ${id} revision ${r.revision}.`);
    } catch (e) {
      fail(a, e, "The prompt could not be rendered.");
    } finally {
      if (!a.signal.aborted) setBusy(false);
    }
  }
  const published = selected?.publishedRevision ?? 0;
  return (
    <fieldset
      className="playground-parameters playground-prompt"
      disabled={disabled}
    >
      <legend>Prompt</legend>
      {prompts === null ? (
        <button
          type="button"
          className="identity-button"
          disabled={busy}
          onClick={() => void loadPrompts()}
        >
          Load prompts
        </button>
      ) : prompts.length === 0 ? (
        <p className="muted" role="status">
          No prompt you may read.
        </p>
      ) : (
        <>
          <label htmlFor="playground-prompt-id">Prompt</label>
          <select
            id="playground-prompt-id"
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
          {revisions.length > 0 && (
            <>
              <label htmlFor="playground-prompt-revision">Revision</label>
              <select
                id="playground-prompt-revision"
                value={revision}
                disabled={busy}
                onChange={(e) => void pickRevision(id, Number(e.target.value))}
              >
                {revisions.map((v) => (
                  <option key={v.revision} value={v.revision}>
                    Revision {v.revision}
                    {v.revision === published ? " (published)" : ""}
                  </option>
                ))}
              </select>
            </>
          )}
          {detail && (
            <>
              <details className="playground-prompt-preview">
                <summary>Revision {detail.revision} messages</summary>
                {detail.messages.map((m, i) => (
                  <p key={i}>
                    <strong>{m.role}</strong> {m.content}
                  </p>
                ))}
              </details>
              {detail.typed ? (
                <>
                  <label htmlFor="playground-prompt-json">
                    Variables (JSON)
                  </label>
                  <textarea
                    id="playground-prompt-json"
                    rows={3}
                    spellCheck={false}
                    maxLength={16384}
                    value={json}
                    onChange={(e) => setJSON(e.target.value)}
                  />
                </>
              ) : (
                Object.entries(detail.variables).map(([name, spec]) => (
                  <div key={name} className="playground-prompt-variable">
                    <label htmlFor={`playground-prompt-var-${name}`}>
                      {name}
                      {spec.required ? " (required)" : ""}
                    </label>
                    {spec.enum?.length ? (
                      <select
                        id={`playground-prompt-var-${name}`}
                        value={values[name] ?? ""}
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
                      <input
                        id={`playground-prompt-var-${name}`}
                        maxLength={spec.maxLength ?? 8000}
                        value={values[name] ?? ""}
                        onChange={(e) =>
                          setValues((v) => ({ ...v, [name]: e.target.value }))
                        }
                      />
                    )}
                  </div>
                ))
              )}
              {revision === published ? (
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy || !gatewayKey.trim()}
                  onClick={() => void render()}
                >
                  Render and load
                </button>
              ) : (
                <p className="muted">
                  Only the published revision
                  {published ? ` (${published})` : ""} renders through the API.
                  This revision is shown for reading.
                </p>
              )}
            </>
          )}
        </>
      )}
      {loaded && (
        <p className="muted" role="status">
          {loaded}
        </p>
      )}
      {error && (
        <p className="form-error" role="status">
          {error}
        </p>
      )}
    </fieldset>
  );
}
