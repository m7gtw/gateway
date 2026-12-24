import type { Config, Model } from "./api";
import { Help } from "./Help";

// Why a declared model of the provider is not a candidate; the
// server's codes, in words.
const skippedText: Record<string, string> = {
  disabled: "disabled",
  auto_route: "auto routing model",
  passthrough: "passthrough model",
  semantic_fallback: "has a semantic fallback",
  targets_outside_provider_or_version:
    "a target is on another provider or version",
};

// The moving-alias part of the model editor (model_follows). A moving alias
// declares only its ID, what it follows and its disabled state; the server
// resolves it and reports the resolution, which this editor shows read-only
// as of the last save.
export function FollowsEditor({
  draft,
  model,
  providers,
  busy,
  enabled,
  onChange,
}: {
  draft: Model;
  model: Model;
  providers: Config["providers"];
  busy: boolean;
  enabled: boolean;
  onChange: (next: Model) => void;
}) {
  const follows = draft.follows;
  const resolution = model.follow_resolution;
  const saved =
    model.follows &&
    follows &&
    model.follows.family === follows.family &&
    model.follows.provider === follows.provider;
  return (
    <fieldset
      className="target-routing follows-fields"
      aria-label="Moving alias"
    >
      <legend>
        Moving alias
        <Help>
          The alias serves the declared, enabled model whose every target is on
          the chosen provider with an upstream model of the family, choosing the
          highest version (then date, then revision). Words such as latest or
          preview never qualify. Keys must be granted this alias by name. Every
          change of resolution is logged and recorded as the
          model_follow_changed alert event.
        </Help>
      </legend>
      <label className="follows-toggle">
        <input
          type="checkbox"
          checked={Boolean(follows)}
          disabled={busy}
          onChange={(e) =>
            onChange(
              e.target.checked
                ? {
                    id: draft.id,
                    follows: model.follows
                      ? { ...model.follows }
                      : { family: "", provider: providers[0]?.id || "" },
                    targets: [],
                    disabled: draft.disabled,
                  }
                : {
                    ...structuredClone(
                      model.follows
                        ? {
                            ...model,
                            follows: undefined,
                            follow_resolution: undefined,
                            targets: [
                              { provider: providers[0]?.id || "", model: "" },
                            ],
                            capabilities: ["chat"],
                          }
                        : model,
                    ),
                    id: draft.id,
                    disabled: draft.disabled,
                  },
            )
          }
        />
        Follow the newest declared version of a model family
      </label>
      {follows && (
        <>
          <label className="editor-label" htmlFor="model-follows-family">
            Family
          </label>
          <input
            id="model-follows-family"
            className="editor-input"
            value={follows.family}
            disabled={busy}
            placeholder="claude-sonnet or gemini-*-flash"
            maxLength={200}
            onChange={(e) =>
              onChange({
                ...draft,
                follows: { ...follows, family: e.target.value },
              })
            }
          />
          <label className="editor-label" htmlFor="model-follows-provider">
            Provider
          </label>
          <select
            id="model-follows-provider"
            className="editor-input"
            value={follows.provider}
            disabled={busy}
            onChange={(e) =>
              onChange({
                ...draft,
                follows: { ...follows, provider: e.target.value },
              })
            }
          >
            {!providers.some((p) => p.id === follows.provider) && (
              <option value={follows.provider}>
                {follows.provider || "—"}
              </option>
            )}
            {providers.map((p) => (
              <option key={p.id} value={p.id}>
                {p.id}
              </option>
            ))}
          </select>
          {!enabled && (
            <p className="feature-help">
              Moving aliases are disabled: this alias is kept and serves
              nothing.
            </p>
          )}
          {saved && resolution && (
            <div className="follows-resolution" role="status">
              <strong>Resolution</strong>{" "}
              {resolution.model ? (
                <span>
                  serves <code>{resolution.model}</code> (upstream{" "}
                  <code>{resolution.upstream_model}</code>, version{" "}
                  {resolution.version})
                  {!resolution.serving && " — not serving while disabled"}
                </span>
              ) : (
                <span>no eligible model: the alias serves nothing</span>
              )}
              {resolution.candidates.length > 0 && (
                // A list rather than a table: the editor panel is narrow,
                // and upstream IDs are long.
                <ul className="follows-candidates" aria-label="Candidates">
                  {resolution.candidates.map((c) => (
                    <li key={c.model}>
                      <span className="follows-candidate-status">
                        {c.model === resolution.model
                          ? "selected"
                          : c.skipped
                            ? skippedText[c.skipped] || c.skipped
                            : "older"}
                      </span>
                      <strong>{c.model}</strong>
                      <span>
                        {c.upstream_model} · version {c.version}
                      </span>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}
          {!saved && model.follows && (
            <p className="feature-help">
              The resolution shown after saving reflects the new family and
              provider.
            </p>
          )}
        </>
      )}
    </fieldset>
  );
}
