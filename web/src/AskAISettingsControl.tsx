import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";

// m7 ai's models: the default the panel preselects and the models it
// may use. YAML is the base; saving here stores a versioned, audited
// override of the whole block, and reverting goes back to the YAML.
type AskAISettings = { model: string; models: string[] };
type AskAISettingsState = {
  version: number;
  settings: AskAISettings;
  yaml: AskAISettings;
  override: AskAISettings | null;
  source: "default" | "yaml" | "console";
  default_model: string;
  allowed_models: string[];
  eligible_models: string[];
};

const sourceLabel = {
  default: "Default (every eligible model, the first preselected)",
  yaml: "YAML",
  console: "Console override",
};

export function AskAISettingsControl({
  config,
  csrf,
  onChanged,
}: {
  config: Config;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const allowed =
    config.features.ui === true &&
    config.features.ask_ai === true &&
    ["admin", "viewer"].includes(config.admin_role) &&
    can(config, "models:read");
  const manage = allowed && config.can_manage && can(config, "models:manage");
  const [data, setData] = useState<AskAISettingsState | null>(null);
  const [draft, setDraft] = useState<AskAISettings | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);

  useEffect(() => {
    if (!allowed) return;
    const abort = new AbortController();
    setBusy(true);
    setError("");
    void api<AskAISettingsState>("/ask/settings", { signal: abort.signal })
      .then((value) => {
        // A response of another shape is refused, not rendered half.
        const list = (v: unknown) =>
          Array.isArray(v) && v.every((x) => typeof x === "string");
        if (
          !value ||
          typeof value.version !== "number" ||
          !list(value.eligible_models) ||
          !list(value.allowed_models) ||
          !list(value.settings?.models) ||
          typeof value.settings?.model !== "string"
        )
          throw new Error("Invalid m7 ai settings response");
        setData(value);
        setDraft(null);
      })
      .catch(() => {
        if (!abort.signal.aborted)
          setError(
            "m7 ai settings are unavailable. Reload after access or service recovery.",
          );
      })
      .finally(() => {
        if (!abort.signal.aborted) setBusy(false);
      });
    return () => abort.abort();
  }, [allowed, reload]);

  if (!allowed) return null;
  const form = draft ?? data?.settings ?? null;

  async function save(revert: boolean) {
    if (!data || !manage || busy || (!revert && !draft)) return;
    setBusy(true);
    setError("");
    try {
      await api(
        "/ask/settings",
        {
          method: revert ? "DELETE" : "PUT",
          body: JSON.stringify(
            revert
              ? { version: data.version }
              : { version: data.version, ask_ai: draft },
          ),
        },
        csrf,
      );
      await onChanged();
      setReload((n) => n + 1);
    } catch (cause: unknown) {
      const status = (cause as { status?: number })?.status;
      setError(
        status === 409
          ? "Configuration changed. Reload and review the latest version."
          : (cause as Error).message,
      );
      setBusy(false);
    }
  }

  const toggle = (id: string, on: boolean) => {
    if (!form) return;
    const models = on
      ? data!.eligible_models.filter((m) => m === id || form.models.includes(m))
      : form.models.filter((m) => m !== id);
    setDraft({
      model: models.length && !models.includes(form.model) ? "" : form.model,
      models,
    });
  };
  const choices = form?.models.length ? form.models : data?.eligible_models;
  return (
    <InsightPanel
      title="m7 ai models"
      description="The model m7 ai preselects and the models people may pick in its panel."
      action="Reload m7 ai settings"
      loading={busy}
      onRefresh={() => setReload((n) => n + 1)}
    >
      <div className="ask-ai-settings">
        {error && <p role="alert">{error}</p>}
        {data && (
          <dl>
            <div>
              <dt>Default model</dt>
              <dd>{data.default_model || "None eligible"}</dd>
            </div>
            <div>
              <dt>Allowed models</dt>
              <dd>{data.allowed_models.join(", ") || "None eligible"}</dd>
            </div>
            <div>
              <dt>Source</dt>
              <dd>{sourceLabel[data.source]}</dd>
            </div>
            <div>
              <dt>Configuration version</dt>
              <dd>{data.version}</dd>
            </div>
          </dl>
        )}
        {manage && data && form && (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void save(false);
            }}
          >
            <label>
              Default m7 ai model
              <select
                aria-label="Default m7 ai model"
                value={form.model}
                disabled={busy}
                onChange={(e) => setDraft({ ...form, model: e.target.value })}
              >
                <option value="">First allowed model</option>
                {choices!.map((id) => (
                  <option key={id} value={id}>
                    {id}
                  </option>
                ))}
              </select>
            </label>
            <fieldset disabled={busy}>
              <legend>Allowed m7 ai models (none checked allows all)</legend>
              {data.eligible_models.map((id) => (
                <label key={id}>
                  <input
                    type="checkbox"
                    checked={form.models.includes(id)}
                    onChange={(e) => toggle(id, e.target.checked)}
                  />
                  {id}
                </label>
              ))}
            </fieldset>
            <button
              type="submit"
              className="identity-button"
              disabled={busy || !draft}
            >
              Save m7 ai models
            </button>
            {data.override && (
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => void save(true)}
              >
                Revert m7 ai models to YAML
              </button>
            )}
          </form>
        )}
      </div>
    </InsightPanel>
  );
}
