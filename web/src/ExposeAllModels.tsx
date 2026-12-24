import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { Help } from "./Help";

// True when the console may write the wildcard alias of a provider: the same
// gate the model editor uses (models:manage and admin_model_editor), plus the
// wildcard_aliases flag, without which no request resolves through it.
export function canExposeAllModels(config: Config | null | undefined) {
  return (
    can(config, "models:manage") &&
    !!config?.features.admin_model_editor &&
    config.features.wildcard_aliases !== false
  );
}

export const wildcardAliasID = (providerID: string) => providerID + "/*";

// The model written for "all of a provider's models": the same body the model
// editor PUTs for an alias (PUT /api/v1/admin/models/{id}) and the same entry
// a YAML models: list declares:
//   - id: <provider>/*
//     targets: [{provider: <provider>, model: "*"}]
export function wildcardAliasModel(providerID: string) {
  return {
    id: wildcardAliasID(providerID),
    targets: [{ provider: providerID, model: "*" }],
    capabilities: ["chat"],
    passthrough: null,
    disabled: false,
  };
}

// "Expose all models" action for one provider, or "All models exposed" with a
// link to the alias once it exists. Renders nothing without the permission or
// the flags.
export function ExposeAllModels({
  config,
  csrf,
  providerID,
  onChanged,
  label = "Expose all models",
  variant,
  onError,
}: {
  config: Config;
  csrf: string;
  providerID: string;
  onChanged: () => Promise<void>;
  label?: string;
  // "menu": a plain item for a row's Manage menu; nothing once exposed (the
  // row shows that), errors go to onError.
  variant?: "menu";
  onError?: (message: string) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const alive = useRef(true);
  useEffect(
    () => () => {
      alive.current = false;
    },
    [],
  );
  if (!canExposeAllModels(config)) return null;
  const id = wildcardAliasID(providerID);
  if (config.models.some((m) => m.id === id))
    return variant === "menu" ? null : (
      <span className="expose-all">
        <span>All models exposed</span>
        <a className="identity-link" href="#/models">
          {id}
        </a>
      </span>
    );
  async function expose() {
    setBusy(true);
    setError("");
    try {
      await api<{ version: number }>(
        "/models/" + encodeURIComponent(id),
        {
          method: "PUT",
          body: JSON.stringify({
            version: config.version,
            model: wildcardAliasModel(providerID),
          }),
        },
        csrf,
      );
      await onChanged();
    } catch (e) {
      if (onError) onError((e as Error).message);
      else if (alive.current) setError((e as Error).message);
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  if (variant === "menu")
    return (
      <button
        type="button"
        className="identity-link"
        disabled={busy}
        title={`Creates the alias ${id}: clients call ${providerID}/MODEL without one alias per model`}
        onClick={() => void expose()}
      >
        {busy ? "Exposing…" : label}
      </button>
    );
  return (
    <span className="expose-all">
      <button
        type="button"
        className="identity-link"
        disabled={busy}
        onClick={() => void expose()}
      >
        {busy ? "Exposing…" : label}
      </button>
      <Help label="About exposing all models">
        <p>
          Creates the alias <code>{id}</code>. Clients then call{" "}
          <code>{providerID}/&lt;model&gt;</code> without one alias per model.
        </p>
        <p>
          A key must allow it: add <code>{id}</code> to its models. With catalog
          review on, only approved models are served.
        </p>
        <p>A wildcard alias cannot use adaptive or canary routing.</p>
      </Help>
      {error && (
        <small className="provider-test" data-state="error" role="alert">
          {error}
        </small>
      )}
    </span>
  );
}
