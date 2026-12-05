import { useEffect, useRef, useState } from "react";
import type { Model } from "./api";
import {
  isHubWildcard,
  restoreSavedPublication,
  type HubPublication,
} from "./publicModelHub";
import "./publicModelHub.css";

export function ModelHubFields({
  model,
  saved,
  enabled,
  busy,
  onChange,
}: {
  model: Model;
  saved?: HubPublication;
  enabled: boolean;
  busy: boolean;
  onChange: (model: Model) => void;
}) {
  const [tagsText, setTagsText] = useState((model.hub?.tags || []).join(", "));
  const previousEnabled = useRef(enabled);
  const [discarded, setDiscarded] = useState(false);
  useEffect(() => {
    const wasEnabled = previousEnabled.current;
    previousEnabled.current = enabled;
    if (wasEnabled && !enabled) {
      setDiscarded(true);
      setTagsText((saved?.tags || []).join(", "));
      onChange(restoreSavedPublication(model, saved));
    } else if (enabled) setDiscarded(false);
  }, [enabled, saved, model, onChange]);
  if (!enabled && !model.hub && !discarded) return null;
  const hub: HubPublication = model.hub || {
    published: false,
    title: "",
    description: "",
    tags: [],
  };
  const disabled = !enabled || busy;
  function update(patch: Partial<HubPublication>) {
    onChange({ ...model, hub: { ...hub, ...patch } });
  }
  return (
    <fieldset
      className="target-routing publication-fields"
      aria-label="Public model hub publication"
    >
      <legend>Public model hub</legend>
      <p className="publication-warning">
        Publishing intentionally makes this alias ID and the metadata below
        visible without login at <code>/hub</code>. Provider connections,
        upstream model IDs and credentials stay private. Publication grants no
        inference permission.
      </p>
      {discarded && (
        <p className="publication-warning" role="status">
          Unsaved publication changes were cleared when the public hub was
          disabled. Other model changes are retained.
        </p>
      )}
      {!enabled && (
        <p className="publication-warning" role="status">
          Public model hub is disabled. Saved publication metadata is retained
          and read-only.
        </p>
      )}
      <label>
        <input
          type="checkbox"
          checked={hub.published}
          disabled={disabled || isHubWildcard(model.id)}
          onChange={(event) => update({ published: event.target.checked })}
        />
        Publish this model&apos;s metadata
      </label>
      {isHubWildcard(model.id) && (
        <p className="publication-warning">
          Wildcard aliases cannot be published.
        </p>
      )}
      <label>
        Public title
        <input
          value={hub.title || ""}
          disabled={disabled}
          placeholder="Defaults to the alias ID"
          onChange={(event) => update({ title: event.target.value })}
        />
      </label>
      <label htmlFor="model-hub-description">Public description</label>
      <textarea
        id="model-hub-description"
        value={hub.description || ""}
        disabled={disabled}
        onChange={(event) => update({ description: event.target.value })}
      />
      <label>
        Public tags <small>(comma separated)</small>
        <input
          value={tagsText}
          disabled={disabled}
          onChange={(event) => {
            setTagsText(event.target.value);
            update({
              tags: event.target.value
                .split(",")
                .map((value) => value.trim())
                .filter(Boolean),
            });
          }}
        />
      </label>
      <p className="publication-warning">
        Title: up to 128 characters; description: up to 1,024; at most 16
        distinct tags of 64 characters each. Renaming a title never renames an
        alias. Reverting a console override can restore a YAML publication.
      </p>
    </fieldset>
  );
}
