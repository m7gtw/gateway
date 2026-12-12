import { useState } from "react";
import type { TargetRequestWhen, TargetWhen } from "./api";
import { targetRequestMaxTokens, targetWhenError } from "./targetWhen";
import type { TargetWhenDefinition } from "./parameterCatalog";
export function TargetWhenFields({
  value,
  definition,
  writable,
  enabled,
  requestEnabled,
  busy,
  onChange,
}: {
  value?: TargetWhen;
  definition: TargetWhenDefinition | null;
  writable: boolean;
  enabled: boolean;
  requestEnabled: boolean;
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
  // A request condition with nothing chosen is removed, never sent empty.
  const request = (next: Partial<TargetRequestWhen>) => {
    const merged: TargetRequestWhen = { ...value?.request, ...next };
    for (const key of Object.keys(merged) as (keyof TargetRequestWhen)[]) {
      if (merged[key] === undefined) delete merged[key];
    }
    const out = { ...value };
    if (Object.keys(merged).length) out.request = merged;
    else delete out.request;
    onChange(out);
  };
  const flag = (key: "tools" | "images" | "stream", label: string) => (
    <label>
      {label}
      <select
        value={
          value?.request?.[key] === undefined
            ? ""
            : value.request[key]
              ? "yes"
              : "no"
        }
        onChange={(e) =>
          request({
            [key]: e.target.value === "" ? undefined : e.target.value === "yes",
          })
        }
      >
        <option value="">Any</option>
        <option value="yes">Yes</option>
        <option value="no">No</option>
      </select>
    </label>
  );
  const limit = (
    key: "max_tokens_above" | "max_tokens_up_to",
    label: string,
    min: number,
  ) => (
    <label>
      {label}
      <input
        type="number"
        min={min}
        max={targetRequestMaxTokens}
        step={1}
        value={value?.request?.[key] ?? ""}
        placeholder="Any"
        onChange={(e) =>
          request({
            [key]: e.target.value === "" ? undefined : Number(e.target.value),
          })
        }
      />
    </label>
  );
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
        Restrict this target by server identity, admitted tags or request
        attributes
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
          {(requestEnabled || value.request) && (
            <fieldset
              className="target-when-request"
              aria-label="Request attributes"
            >
              <legend>Request attributes</legend>
              <p>
                {requestEnabled
                  ? "Every attribute you choose must hold, together with the identity and tags above. They are read on Chat Completions, Messages and Responses; on any other operation a target with a request attribute is not eligible."
                  : "Request attribute routing is disabled (request_attribute_routing): an alias with a saved request attribute returns 503 before dispatch."}
              </p>
              <div className="target-when-request-grid">
                {flag("tools", "Declares tools")}
                {flag("images", "Carries image input")}
                {flag("stream", "Streams the answer")}
                {limit("max_tokens_above", "Output limit above", 0)}
                {limit("max_tokens_up_to", "Output limit up to", 1)}
              </div>
              <small>
                The output limit is the request&apos;s max_tokens,
                max_completion_tokens or max_output_tokens. A request that sets
                none matches &quot;up to&quot; and never &quot;above&quot;.
              </small>
            </fieldset>
          )}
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
