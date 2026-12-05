import { useEffect, useRef, useState } from "react";
import { Save } from "lucide-react";
import { api, can, type Config } from "./api";
import type { PlaygroundMessage } from "./playgroundClient";
import { promptAuthorTeams } from "./promptDelegations";
import {
  defaultItemID,
  evalItemBody,
  itemIDPattern,
  newPromptBody,
  placeholderIn,
  promptIDPattern,
  promptVersionBody,
  sessionMessages,
} from "./playgroundSaveBodies";

// saveAvailable: what this console session may save to. The
// gateway checks the same rights again on every write.
export function saveAvailable(config: Config) {
  const f = config.features;
  const on = Boolean(f.playground && f.playground_save_session);
  const authorTeams = promptAuthorTeams(config);
  const admin = config.admin_role === "admin" && can(config, "prompts:manage");
  return {
    prompt:
      on &&
      Boolean(f.prompt_registry && f.prompt_management) &&
      (admin || (Boolean(f.prompt_scoped_write) && authorTeams.length > 0)),
    eval: on && Boolean(f.evals) && can(config, "evals:manage"),
    admin,
    authorTeams,
  };
}

type Target = "prompt" | "new-prompt" | "eval";

export function PlaygroundSave({
  available,
  csrf,
  system,
  history,
  prompt,
  model,
  disabled,
  session,
}: {
  available: ReturnType<typeof saveAvailable>;
  csrf: string;
  system: string;
  history: PlaygroundMessage[];
  prompt: string;
  model: string;
  disabled: boolean;
  session: number;
}) {
  const targets: [Target, string][] = [
    ...(available.prompt
      ? ([
          ["prompt", "New revision of a prompt"],
          ["new-prompt", "New prompt"],
        ] as [Target, string][])
      : []),
    ...(available.eval
      ? ([["eval", "Eval dataset item"]] as [Target, string][])
      : []),
  ];
  const [target, setTarget] = useState<Target>(targets[0]?.[0] ?? "eval");
  const [prompts, setPrompts] = useState<{ id: string; name: string }[] | null>(
    null,
  );
  const [datasets, setDatasets] = useState<
    { id: string; name: string }[] | null
  >(null);
  const [choice, setChoice] = useState("");
  const [newID, setNewID] = useState("");
  const [newName, setNewName] = useState("");
  const [team, setTeam] = useState(available.authorTeams[0] ?? "");
  const [itemID, setItemID] = useState(defaultItemID());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState("");
  const abort = useRef<AbortController | null>(null);
  useEffect(() => {
    abort.current?.abort();
    setPrompts(null);
    setDatasets(null);
    setChoice("");
    setError("");
    setDone("");
    setBusy(false);
  }, [session, target]);
  useEffect(() => () => abort.current?.abort(), []);
  const { messages, skipped } = sessionMessages(system, history, prompt);
  function begin() {
    abort.current?.abort();
    const a = new AbortController();
    abort.current = a;
    setBusy(true);
    setError("");
    setDone("");
    return a;
  }
  function failed(a: AbortController, e: unknown) {
    if (a.signal.aborted) return;
    const status = (e as { status?: number })?.status;
    setError(
      status === 403
        ? "Your console role may not write there."
        : status === 404
          ? "Not found, or this feature is off."
          : status === 409
            ? "It changed meanwhile. Load the list again and retry."
            : status === 422 || status === 400
              ? "The gateway refused the content (for example a size or schema limit)."
              : "The save failed. Nothing may have been written; check before retrying.",
    );
  }
  async function load() {
    const a = begin();
    try {
      if (target === "eval") {
        const data = await api<any>("/evals/datasets", { signal: a.signal });
        if (a.signal.aborted) return;
        const list = (Array.isArray(data?.data) ? data.data : [])
          .filter((d: any) => typeof d?.id === "string")
          .map((d: any) => ({ id: d.id, name: String(d.name ?? d.id) }));
        setDatasets(list);
        setChoice(list[0]?.id ?? "");
      } else {
        const data = await api<any>("/prompts", { signal: a.signal });
        if (a.signal.aborted) return;
        const list = (Array.isArray(data?.items) ? data.items : [])
          .filter(
            (p: any) =>
              typeof p?.id === "string" &&
              !p.deleted &&
              (available.admin || p.actions?.write === true),
          )
          .map((p: any) => ({ id: p.id, name: String(p.name ?? p.id) }));
        setPrompts(list);
        setChoice(list[0]?.id ?? "");
      }
    } catch (e) {
      failed(a, e);
    } finally {
      if (!a.signal.aborted) setBusy(false);
    }
  }
  async function save() {
    if (!messages.length) return;
    if (target !== "eval" && placeholderIn(messages)) {
      setError(
        "The session has {{name}} text, which a prompt reads as a variable. Edit it before saving.",
      );
      return;
    }
    const a = begin();
    try {
      if (target === "eval") {
        if (!itemIDPattern.test(itemID)) throw { status: 400 };
        await api(
          `/evals/datasets/${encodeURIComponent(choice)}/items/${encodeURIComponent(itemID)}`,
          {
            method: "PUT",
            signal: a.signal,
            body: JSON.stringify(evalItemBody(messages, model)),
          },
          csrf,
        );
        if (!a.signal.aborted) setDone(`Saved as item ${itemID} of ${choice}.`);
        setItemID(defaultItemID());
      } else if (target === "prompt") {
        const detail = await api<any>(
          `/prompts/${encodeURIComponent(choice)}`,
          {
            signal: a.signal,
          },
        );
        if (a.signal.aborted) return;
        const r = await api<any>(
          `/prompts/${encodeURIComponent(choice)}`,
          {
            method: "PUT",
            signal: a.signal,
            body: JSON.stringify(
              promptVersionBody(detail.entry, detail.prompt, messages),
            ),
          },
          csrf,
        );
        if (!a.signal.aborted)
          setDone(
            `Saved as draft revision ${r?.current_revision ?? "?"} of ${choice}. Publish it from Prompts.`,
          );
      } else {
        if (!promptIDPattern.test(newID) || !newName.trim() || !team.trim())
          throw { status: 400 };
        const r = await api<any>(
          `/prompts/${encodeURIComponent(newID)}`,
          {
            method: "PUT",
            signal: a.signal,
            body: JSON.stringify(
              newPromptBody(newID, team.trim(), newName.trim(), messages),
            ),
          },
          csrf,
        );
        if (!a.signal.aborted)
          setDone(
            `Saved as prompt ${newID}, draft revision ${r?.current_revision ?? 1}. Publish it from Prompts.`,
          );
      }
    } catch (e) {
      failed(a, e);
    } finally {
      if (!a.signal.aborted) setBusy(false);
    }
  }
  if (!targets.length) return null;
  const list =
    target === "eval" ? datasets : target === "prompt" ? prompts : [];
  return (
    <details className="playground-save">
      <summary>
        <Save size={14} /> Save session
      </summary>
      <fieldset disabled={disabled || busy} className="playground-parameters">
        <legend>Save as</legend>
        <label htmlFor="playground-save-target">Save as</label>
        <select
          id="playground-save-target"
          value={target}
          onChange={(e) => setTarget(e.target.value as Target)}
        >
          {targets.map(([id, label]) => (
            <option key={id} value={id}>
              {label}
            </option>
          ))}
        </select>
        <p className="muted">
          {messages.length} messages will be saved
          {skipped ? `; ${skipped} tool or image turns are left out` : ""}.
        </p>
        {target === "new-prompt" ? (
          <>
            <label htmlFor="playground-save-id">Prompt ID</label>
            <input
              id="playground-save-id"
              maxLength={64}
              value={newID}
              onChange={(e) => setNewID(e.target.value)}
            />
            <label htmlFor="playground-save-name">Prompt name</label>
            <input
              id="playground-save-name"
              maxLength={128}
              value={newName}
              onChange={(e) => setNewName(e.target.value)}
            />
            <label htmlFor="playground-save-team">Owner team</label>
            {available.admin ? (
              <input
                id="playground-save-team"
                maxLength={128}
                value={team}
                onChange={(e) => setTeam(e.target.value)}
              />
            ) : (
              <select
                id="playground-save-team"
                value={team}
                onChange={(e) => setTeam(e.target.value)}
              >
                {available.authorTeams.map((t) => (
                  <option key={t} value={t}>
                    {t}
                  </option>
                ))}
              </select>
            )}
          </>
        ) : list === null ? (
          <button
            type="button"
            className="identity-button"
            onClick={() => void load()}
          >
            {target === "eval" ? "Load datasets" : "Load prompts"}
          </button>
        ) : list.length === 0 ? (
          <p className="muted" role="status">
            {target === "eval"
              ? "No dataset you may write to."
              : "No prompt you may write to."}
          </p>
        ) : (
          <>
            <label htmlFor="playground-save-choice">
              {target === "eval" ? "Dataset" : "Prompt"}
            </label>
            <select
              id="playground-save-choice"
              value={choice}
              onChange={(e) => setChoice(e.target.value)}
            >
              {list.map((x) => (
                <option key={x.id} value={x.id}>
                  {x.name} ({x.id})
                </option>
              ))}
            </select>
            {target === "eval" && (
              <>
                <label htmlFor="playground-save-item">Item ID</label>
                <input
                  id="playground-save-item"
                  maxLength={64}
                  value={itemID}
                  onChange={(e) => setItemID(e.target.value)}
                />
              </>
            )}
          </>
        )}
        <button
          type="button"
          className="primary"
          disabled={
            !messages.length ||
            (target === "new-prompt" ? !newID || !newName.trim() : !choice)
          }
          onClick={() => void save()}
        >
          Save
        </button>
        {done && (
          <p className="identity-message ok" role="status">
            {done}
          </p>
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
      </fieldset>
    </details>
  );
}
