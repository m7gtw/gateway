import { Help } from "./Help";
import { useEffect, useState } from "react";
import type { AttributionRequirement, Config } from "./api.ts";

// Attribution requirements: what every inference request of a key,
// or of every key of a team, must declare. The server enforces the union of
// the key's and the team's, so a key can only add to its team.

export const emptyRequirement = (): AttributionRequirement => ({
  end_user: false,
  tags: [],
});

export function requirementEmpty(r?: AttributionRequirement | null) {
  return !r || (!r.end_user && !(r.tags || []).length);
}

export function requirementLabel(r?: AttributionRequirement | null) {
  if (requirementEmpty(r)) return "nothing";
  const parts: string[] = [];
  if (r!.end_user) parts.push("end user");
  if ((r!.tags || []).length) parts.push(`tags ${r!.tags.join(", ")}`);
  return parts.join(" · ");
}

function parseTags(text: string) {
  return text
    .split(",")
    .map((tag) => tag.trim())
    .filter(Boolean);
}

export function RequireFields({
  value,
  onChange,
  config,
  label,
}: {
  value: AttributionRequirement;
  onChange: (next: AttributionRequirement) => void;
  config: Config | null;
  label: string;
}) {
  const [text, setText] = useState(value.tags.join(", "));
  useEffect(() => {
    if (parseTags(text).join(",") !== value.tags.join(","))
      setText(value.tags.join(", "));
  }, [value.tags.join(",")]);
  const tracking = !!config?.features.end_user_tracking;
  const tagging = !!config?.features.usage_tags;
  return (
    <fieldset className="identity-checks attribution-fields" aria-label={label}>
      <legend className="identity-field-title">{label}</legend>
      <label>
        <input
          type="checkbox"
          checked={value.end_user}
          disabled={!tracking && !value.end_user}
          onChange={(e) => onChange({ ...value, end_user: e.target.checked })}
        />
        Require X-Gateway-End-User
        {!tracking && <small> (needs end_user_tracking)</small>}
      </label>
      <div className="field-with-help">
        <label>
          Required usage tags
          <input
            aria-label="Required usage tags"
            placeholder={tagging ? "project, cost_center" : "needs usage_tags"}
            disabled={!tagging && !value.tags.length}
            value={text}
            maxLength={600}
            onChange={(e) => {
              setText(e.target.value);
              onChange({ ...value, tags: parseTags(e.target.value) });
            }}
          />
        </label>
        <Help>
          Requests that do not declare these are refused with 400
          missing_attribution before any provider call. Tags may come from
          X-Gateway-Tags or the team&apos;s defaults.
        </Help>
      </div>
    </fieldset>
  );
}
