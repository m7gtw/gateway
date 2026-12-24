import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api } from "./api";
import {
  ceilingPayload,
  ceilingSubject,
  ceilingSummary,
  reasoningEfforts,
  type RequestCeilingView,
} from "./requestCeilings";

// Request ceilings (request_ceilings): the ceiling of one
// organization, team, key or end user, edited where that subject is. The
// effective line shows what a request under the subject gets with every
// level above it; the tightest level always wins.
export function RequestCeilingPanel({
  path,
  title,
  csrf,
  canEdit,
  models,
  onClose,
}: {
  path: string;
  title: string;
  csrf: string;
  canEdit: boolean;
  models: string[];
  onClose: () => void;
}) {
  const [view, setView] = useState<RequestCeilingView | null>(null);
  const [maxOutput, setMaxOutput] = useState("");
  const [effort, setEffort] = useState("");
  const [model, setModel] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  function load(v: RequestCeilingView) {
    setView(v);
    setMaxOutput(v.max_output_tokens ? String(v.max_output_tokens) : "");
    setEffort(v.reasoning_effort || "");
    setModel(v.default_model || "");
  }
  useEffect(() => {
    let live = true;
    api<RequestCeilingView>(path)
      .then((v) => live && load(v))
      .catch((e) => live && setMessage((e as Error).message));
    return () => {
      live = false;
    };
  }, [path]);
  const request_ceilings = ceilingPayload(maxOutput, effort, model);
  async function save() {
    if (!view || !request_ceilings) return;
    setBusy(true);
    setMessage("");
    try {
      load(
        await api<RequestCeilingView>(
          path,
          {
            method: "PUT",
            body: JSON.stringify({
              version: view.version,
              ...request_ceilings,
            }),
          },
          csrf,
        ),
      );
      setMessage("Saved. It applies to the next request.");
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function remove() {
    if (!view || view.source !== "stored") return;
    setBusy(true);
    setMessage("");
    try {
      load(
        await api<RequestCeilingView>(
          `${path}?version=${view.version}`,
          { method: "DELETE" },
          csrf,
        ),
      );
      setMessage("Removed. The YAML ceiling, if any, applies again.");
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      className="panel identity-form request-ceiling-panel"
      aria-label={`Request ceilings of ${title}`}
    >
      <header className="panel-head">
        <h3 aria-label={`Request ceilings · ${title}`}>
          Request ceilings · {title}
          <Help>
            A larger output limit is lowered and a request without one gets this
            one; a higher effort or thinking budget is lowered, never added; the
            default model fills requests that name none. A level above still
            wins when it is tighter.
          </Help>
        </h3>
        <button className="identity-link" onClick={onClose}>
          Close
        </button>
      </header>
      {view && (
        <>
          <p className="muted" role="status">
            {view.source === "stored"
              ? "Set in the console."
              : view.source === "yaml"
                ? "Set in the gateway YAML; saving here replaces it."
                : "No ceiling of its own."}{" "}
            Effective for {ceilingSubject(view)}:{" "}
            {ceilingSummary(view.effective)}
          </p>
          <div className="identity-grid">
            <label>
              Max output tokens
              <input
                name="max_output_tokens"
                inputMode="numeric"
                value={maxOutput}
                disabled={!canEdit || busy}
                onChange={(e) => setMaxOutput(e.target.value)}
                placeholder="No cap"
              />
            </label>
            <label>
              Reasoning effort ceiling
              <select
                name="reasoning_effort"
                value={effort}
                disabled={!canEdit || busy}
                onChange={(e) => setEffort(e.target.value)}
              >
                <option value="">No ceiling</option>
                {reasoningEfforts.map((word) => (
                  <option key={word} value={word}>
                    {word}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Default model
              <select
                name="default_model"
                value={model}
                disabled={!canEdit || busy}
                onChange={(e) => setModel(e.target.value)}
              >
                <option value="">None</option>
                {models.map((id) => (
                  <option key={id} value={id}>
                    {id}
                  </option>
                ))}
              </select>
            </label>

            {canEdit && (
              <div className="identity-form-foot">
                <button
                  className="identity-button primary"
                  disabled={busy || !request_ceilings}
                  onClick={() => void save()}
                >
                  Save ceilings
                </button>
                {view.source === "stored" && (
                  <button
                    className="identity-button"
                    disabled={busy}
                    onClick={() => void remove()}
                  >
                    Remove console ceilings
                  </button>
                )}
              </div>
            )}
          </div>
        </>
      )}
      {message && <p role="alert">{message}</p>}
    </section>
  );
}
