import { useState } from "react";
import type { TargetWhen } from "./api";
import { targetWhenError } from "./targetWhen";
import type { TargetWhenDefinition } from "./parameterCatalog";
export function TargetWhenFields({
  value,
  definition,
  writable,
  enabled,
  busy,
  onChange,
}: {
  value?: TargetWhen;
  definition: TargetWhenDefinition | null;
  writable: boolean;
  enabled: boolean;
  busy: boolean;
  onChange: (v?: TargetWhen) => void;
}) {
  const [name, setName] = useState("");
  const blocked = busy || !writable || !definition;
  const error = targetWhenError(value, definition);
  const ids = (key: "key_ids" | "team_ids", text: string) => {
    const next = { ...value };
    if (text === "") delete next[key];
    else next[key] = text.split("\n");
    onChange(next);
  };
  const tagNames = Object.keys(value?.tags || {}),
    validName =
      !!definition &&
      new RegExp(
        `^[A-Za-z0-9][A-Za-z0-9_.-]{0,${definition.tag_token_max_bytes - 1}}$`,
      ).test(name) &&
      !tagNames.includes(name) &&
      tagNames.length < definition.tag_max_keys;
  return (
    <fieldset className="target-when-fields" disabled={blocked}>
      <legend>Target eligibility</legend>
      <label className="checkbox-label">
        <input
          type="checkbox"
          checked={value !== undefined}
          onChange={(e) => onChange(e.target.checked ? {} : undefined)}
        />
        Restrict this target by server identity or admitted tags
      </label>
      <p>
        Unconditional targets remain eligible. Conditions filter candidates;
        they neither grant access nor give matching targets priority.{" "}
        {enabled
          ? "Conditional routing is enabled."
          : "Conditional routing is disabled: an alias with a saved condition returns 503 before dispatch."}
      </p>
      {!writable && (
        <p>
          Conditional configuration is read only for this permission or license.
          Existing conditions are retained.
        </p>
      )}
      {value !== undefined && (
        <>
          <label>
            Allowed key IDs
            <textarea
              value={(value.key_ids || []).join("\n")}
              onChange={(e) => ids("key_ids", e.target.value)}
              placeholder="One exact authenticated key ID per line; empty omits this dimension"
              rows={3}
            />
          </label>
          <label>
            Allowed team IDs
            <textarea
              value={(value.team_ids || []).join("\n")}
              onChange={(e) => ids("team_ids", e.target.value)}
              placeholder="One exact authenticated team ID per line; empty omits this dimension"
              rows={3}
            />
          </label>
          <p>
            OR within each list; AND across key, team and every tag name.
            Identity values are exact server-owned IDs, not request header
            claims.
          </p>
          {Object.entries(value.tags || {}).map(([key, values]) => (
            <div className="target-when-tag" key={key}>
              <label>
                Admitted tag: {key}
                <textarea
                  rows={2}
                  value={values.join("\n")}
                  onChange={(e) =>
                    onChange({
                      ...value,
                      tags: {
                        ...value.tags,
                        [key]:
                          e.target.value === ""
                            ? []
                            : e.target.value.split("\n"),
                      },
                    })
                  }
                  placeholder="One allowed exact value per line"
                />
              </label>
              <button
                type="button"
                className="identity-button"
                onClick={() => {
                  const tags = { ...value.tags };
                  delete tags[key];
                  const next = { ...value };
                  if (Object.keys(tags).length) next.tags = tags;
                  else delete next.tags;
                  onChange(next);
                }}
              >
                Remove tag {key}
              </button>
            </div>
          ))}
          <label>
            New admitted tag name
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              maxLength={definition?.tag_token_max_bytes}
            />
          </label>
          <button
            type="button"
            className="identity-button"
            disabled={!validName || blocked}
            onClick={() => {
              onChange({ ...value, tags: { ...value.tags, [name]: [] } });
              setName("");
            }}
          >
            Add tag condition
          </button>
          {definition && (
            <small>
              At most {definition.id_max_items} IDs per list,{" "}
              {definition.id_max_bytes} UTF-8 bytes per ID,{" "}
              {definition.tag_max_keys} tags and {definition.tag_max_values}{" "}
              alternatives per tag. Tags must be admitted by the configured
              usage taxonomy.
            </small>
          )}
        </>
      )}
      {error && value !== undefined && <p role="status">{error}</p>}
    </fieldset>
  );
}
