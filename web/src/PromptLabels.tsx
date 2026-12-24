import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { Rocket, X } from "lucide-react";
import { api, can, type Config } from "./api";
import {
  promptPath,
  type PromptEntry,
  type PromptRevision,
} from "./promptRegistry";

// Prompt labels and Deploy to (prompt_labels): labels such as
// production and staging point at one revision each. Deploy to moves a
// label to a revision, or copies another label's revision (staging to
// production); the gateway audits each move and reports it as
// prompt_label_deployed. Moving a label is a publication: a global
// administrator, or a member whose delegation lets the team publish.

export type PromptLabel = {
  label: string;
  revision: number;
  version: number;
  updated_at: string;
  updated_by?: string;
};

export const suggestedPromptLabels = ["production", "staging", "development"];
export const promptLabelPattern = /^[a-z][a-z0-9_-]{0,31}$/;

export function labelsAvailable(config: Config | null) {
  return Boolean(
    config?.features.prompt_labels &&
    config.features.prompt_registry &&
    can(config, "prompts:read"),
  );
}

export function PromptLabels({
  csrf,
  entry,
  versions,
  busy,
  onLabels,
}: {
  csrf: string;
  entry: PromptEntry;
  versions: PromptRevision[];
  busy: boolean;
  onLabels?: (labels: PromptLabel[]) => void;
}) {
  const [labels, setLabels] = useState<PromptLabel[] | null>(null);
  const [canDeploy, setCanDeploy] = useState(false);
  const [target, setTarget] = useState("production");
  const [source, setSource] = useState("");
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const [note, setNote] = useState("");
  const [reload, setReload] = useState(0);
  const report = useRef(onLabels);
  report.current = onLabels;
  const path = promptPath(entry.id, entry.team, "/labels");
  const labelPath = (label: string) =>
    promptPath(entry.id, entry.team, `/labels/${encodeURIComponent(label)}`);
  useEffect(() => {
    const controller = new AbortController();
    setError("");
    void api<{ labels: PromptLabel[]; can_deploy: boolean }>(path, {
      signal: controller.signal,
    })
      .then((value) => {
        setLabels(value.labels);
        setCanDeploy(value.can_deploy);
        report.current?.(value.labels);
      })
      .catch((cause) => {
        if (controller.signal.aborted) return;
        setError(cause.message);
        report.current?.([]);
      });
    return () => controller.abort();
  }, [path, reload, entry.version]);
  // The default source: the newest revision.
  useEffect(() => {
    if (!source && versions.length)
      setSource(`revision:${Math.max(...versions.map((v) => v.revision))}`);
  }, [versions, source]);
  const current = labels?.find((l) => l.label === target);
  const valid = promptLabelPattern.test(target);
  async function deploy() {
    if (!valid || !source) return;
    const [kind, value] = source.split(":");
    const body: Record<string, unknown> =
      kind === "label" ? { from_label: value } : { revision: Number(value) };
    body.expected_revision = current?.revision ?? 0;
    setWorking(true);
    setError("");
    setNote("");
    try {
      const out = await api<{
        label: PromptLabel;
        previous_revision: number;
      }>(
        labelPath(target),
        { method: "PUT", body: JSON.stringify(body) },
        csrf,
      );
      setNote(
        out.previous_revision
          ? `${target} moved from revision ${out.previous_revision} to revision ${out.label.revision}.`
          : `${target} now points at revision ${out.label.revision}.`,
      );
      setReload((v) => v + 1);
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setWorking(false);
    }
  }
  async function remove(label: string) {
    if (
      !window.confirm(
        `Remove the label ${label}? Requests rendering by it get 404.`,
      )
    )
      return;
    setWorking(true);
    setError("");
    setNote("");
    try {
      await api(labelPath(label), { method: "DELETE" }, csrf);
      setNote(`${label} removed.`);
      setReload((v) => v + 1);
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setWorking(false);
    }
  }
  const disabled = busy || working;
  const options = [
    ...new Set([
      ...suggestedPromptLabels,
      ...(labels ?? []).map((l) => l.label),
    ]),
  ];
  return (
    <section className="panel prompt-labels" aria-label="Labels">
      <div className="heading-with-help">
        <h2>
          <Rocket size={16} aria-hidden="true" /> Labels
        </h2>
        <Help>
          A label names the revision an environment uses. Applications read or
          render the prompt by label; a request rendered by label records it.
        </Help>
      </div>

      {labels === null ? (
        <p className="muted">{error ? "" : "Reading the labels…"}</p>
      ) : labels.length === 0 ? (
        <p className="muted">No label yet.</p>
      ) : (
        <ul className="prompt-label-list">
          {labels.map((l) => (
            <li key={l.label}>
              <span className="prompt-label-pill">{l.label}</span>
              <span>
                revision {l.revision}
                {l.revision === entry.published_revision ? " (published)" : ""}
              </span>
              <small>
                {new Date(l.updated_at).toLocaleString()}
                {l.updated_by ? ` · ${l.updated_by}` : ""}
              </small>
              {canDeploy && (
                <button
                  type="button"
                  className="icon-button"
                  aria-label={`Remove label ${l.label}`}
                  disabled={disabled}
                  onClick={() => void remove(l.label)}
                >
                  <X size={14} />
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
      {canDeploy ? (
        <div className="prompt-deploy">
          <h3>Deploy to</h3>
          <label htmlFor="prompt-deploy-source">What</label>
          <select
            id="prompt-deploy-source"
            value={source}
            disabled={disabled}
            onChange={(e) => setSource(e.target.value)}
          >
            {[...versions]
              .sort((a, b) => b.revision - a.revision)
              .map((v) => (
                <option key={v.revision} value={`revision:${v.revision}`}>
                  Revision {v.revision}
                  {v.revision === entry.published_revision
                    ? " (published)"
                    : ""}
                </option>
              ))}
            {(labels ?? []).map((l) => (
              <option key={l.label} value={`label:${l.label}`}>
                What {l.label} points at (revision {l.revision})
              </option>
            ))}
          </select>
          <label htmlFor="prompt-deploy-target">Label</label>
          <input
            id="prompt-deploy-target"
            list="prompt-deploy-labels"
            maxLength={32}
            value={target}
            disabled={disabled}
            onChange={(e) => setTarget(e.target.value.trim().toLowerCase())}
          />
          <datalist id="prompt-deploy-labels">
            {options.map((o) => (
              <option key={o} value={o} />
            ))}
          </datalist>
          {!valid && (
            <p className="insight-error">
              A label is 1–32 lowercase letters, digits, - or _, starting with a
              letter.
            </p>
          )}
          <p className="muted">
            {current
              ? `${target} points at revision ${current.revision} now.`
              : `${target} is a new label.`}
          </p>
          <button
            type="button"
            className="primary"
            disabled={
              disabled || !valid || !source || source === `label:${target}`
            }
            onClick={() => void deploy()}
          >
            Deploy to {valid ? target : "label"}
          </button>
        </div>
      ) : (
        labels !== null && (
          <p className="muted">
            Moving a label needs the right to publish this prompt.
          </p>
        )
      )}
      {note && (
        <p className="muted" role="status">
          {note}
        </p>
      )}
      {error && (
        <p className="insight-error" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
