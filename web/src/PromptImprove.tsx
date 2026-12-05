import { useEffect, useRef, useState } from "react";
import { Sparkles } from "lucide-react";
import { api, can, type Config } from "./api";
import {
  promptPath,
  type PromptDefinition,
  type PromptEntry,
  type PromptMessage,
} from "./promptRegistry";
import { lineDiff, templateText } from "./promptTrafficModel";

// Improve (prompt_improve): a suggestion for the current draft's
// messages, generated through the chat alias the prompt's team chose (no
// default). It is shown as a diff; accepting saves it as a new draft
// through the ordinary save, which never publishes.

type Settings = {
  items: { team: string; model: string }[];
  all_teams: boolean;
  manage_teams: string[];
};
type Suggestion = {
  revision: number;
  model: string;
  messages: PromptMessage[];
  rationale: string;
};

export function improveAvailable(config: Config | null) {
  return Boolean(
    config?.features.prompt_improve &&
      config.features.prompt_registry &&
      config.features.prompt_management &&
      can(config, "prompts:read"),
  );
}

export function PromptImprove({
  config,
  csrf,
  entry,
  prompt,
  writable,
  busy,
  onAccept,
}: {
  config: Config;
  csrf: string;
  entry: PromptEntry;
  prompt: PromptDefinition;
  writable: boolean;
  busy: boolean;
  onAccept: (next: PromptDefinition) => Promise<void>;
}) {
  const [settings, setSettings] = useState<Settings | null>(null);
  const [choice, setChoice] = useState("");
  const [note, setNote] = useState("");
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const [suggestion, setSuggestion] = useState<Suggestion | null>(null);
  const [reload, setReload] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    void api<Settings>("/prompt-improve", { signal: controller.signal })
      .then((value) => setSettings(value))
      .catch((cause) => {
        if (!controller.signal.aborted) setError(cause.message);
      });
    return () => controller.abort();
  }, [reload]);
  // Another prompt or draft drops the suggestion, and an answer still on
  // its way for the one before is ignored.
  const pending = useRef<AbortController | null>(null);
  useEffect(() => {
    pending.current?.abort();
    setSuggestion(null);
  }, [entry.id, entry.current_revision]);
  useEffect(() => () => pending.current?.abort(), []);
  const model = settings?.items.find((i) => i.team === entry.team)?.model;
  const manages =
    !!settings &&
    (settings.all_teams || settings.manage_teams.includes(entry.team));
  const aliases = config.models
    .filter((m) => m.capabilities?.includes("chat"))
    .map((m) => m.id);
  async function choose() {
    setWorking(true);
    setError("");
    try {
      await api(
        `/prompt-improve/${encodeURIComponent(entry.team)}`,
        { method: "PUT", body: JSON.stringify({ model: choice }) },
        csrf,
      );
      setReload((v) => v + 1);
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setWorking(false);
    }
  }
  async function improve() {
    setWorking(true);
    setError("");
    setSuggestion(null);
    pending.current?.abort();
    const controller = new AbortController();
    pending.current = controller;
    const asked = { id: entry.id, revision: entry.current_revision };
    try {
      const value = await api<Suggestion & { id: string }>(
        promptPath(asked.id, entry.team, `/versions/${asked.revision}/improve`),
        {
          method: "POST",
          body: JSON.stringify({ note }),
          signal: controller.signal,
        },
        csrf,
      );
      if (
        controller.signal.aborted ||
        value.id !== asked.id ||
        value.revision !== asked.revision
      )
        return;
      setSuggestion(value);
    } catch (cause) {
      if (!controller.signal.aborted) setError((cause as Error).message);
    } finally {
      setWorking(false);
    }
  }
  async function accept() {
    if (!suggestion) return;
    setWorking(true);
    setError("");
    try {
      await onAccept({ ...prompt, messages: suggestion.messages });
      setSuggestion(null);
      setNote("");
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setWorking(false);
    }
  }
  const disabled = busy || working;
  return (
    <section className="panel prompt-improve" aria-label="Improve">
      <h2>
        <Sparkles size={16} aria-hidden="true" /> Improve
      </h2>
      {!settings ? (
        <p className="muted">{error ? "" : "Reading the team's choice…"}</p>
      ) : model ? (
        <p className="muted">
          Suggestions for team {entry.team} come from <code>{model}</code>, as
          calls of that team.
        </p>
      ) : (
        <p className="muted">
          Team {entry.team} has not chosen a chat alias for Improve.
          {manages ? "" : " An administrator of the team chooses one."}
        </p>
      )}
      {manages && (
        <div className="prompt-improve-choice">
          <label htmlFor="prompt-improve-alias">
            Improve alias of the team
          </label>
          <select
            id="prompt-improve-alias"
            value={choice || model || ""}
            disabled={disabled}
            onChange={(e) => setChoice(e.target.value)}
          >
            <option value="">Choose a chat alias</option>
            {aliases.map((a) => (
              <option key={a} value={a}>
                {a}
              </option>
            ))}
          </select>
          <button
            type="button"
            className="identity-button"
            disabled={disabled || !choice || choice === model}
            onClick={() => void choose()}
          >
            Save alias
          </button>
        </div>
      )}
      {model && writable && (
        <>
          <label htmlFor="prompt-improve-note">
            What to improve (optional)
          </label>
          <textarea
            id="prompt-improve-note"
            rows={2}
            maxLength={2000}
            value={note}
            disabled={disabled}
            onChange={(e) => setNote(e.target.value)}
          />
          <button
            type="button"
            className="identity-button"
            disabled={disabled || entry.current_revision < 1}
            onClick={() => void improve()}
          >
            {working && !suggestion
              ? "Asking for a suggestion…"
              : `Suggest an improvement of draft ${entry.current_revision}`}
          </button>
          {entry.current_revision < 1 && (
            <p className="muted">Save a draft of this prompt first.</p>
          )}
        </>
      )}
      {suggestion && (
        <div className="prompt-improve-suggestion">
          {suggestion.rationale && <p>{suggestion.rationale}</p>}
          <pre className="prompt-diff" aria-label="Suggested change">
            {lineDiff(
              templateText(prompt.messages),
              templateText(suggestion.messages),
            ).map((l, i) => (
              <span key={i} className={`diff-${l.kind}`}>
                {l.kind === "added" ? "+ " : l.kind === "removed" ? "- " : "  "}
                {l.text}
                {"\n"}
              </span>
            ))}
          </pre>
          <p className="muted">
            Accepting saves it as a new draft. Nothing is published until you
            publish it.
          </p>
          <div className="prompt-improve-actions">
            <button
              type="button"
              className="primary"
              disabled={disabled}
              onClick={() => void accept()}
            >
              Accept as new draft
            </button>
            <button
              type="button"
              className="identity-button"
              disabled={disabled}
              onClick={() => setSuggestion(null)}
            >
              Discard
            </button>
          </div>
        </div>
      )}
      {error && (
        <p className="insight-error" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
