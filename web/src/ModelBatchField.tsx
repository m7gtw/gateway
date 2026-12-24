import type { Model } from "./api";
import { Help } from "./Help";

// Alias-level choice of who runs a batch file of this alias: the
// gateway line by line, or the provider's own batch API at its batch
// price. Shown while provider batches are on, or when a stored value would
// otherwise be invisible.
export function ModelBatchField({
  model,
  enabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  if (!enabled && model.batch !== "provider") return null;
  return (
    <fieldset className="target-routing" aria-label="Batches">
      <legend>
        Batches
        <Help>
          Provider sends a batch file of this alias to the provider&apos;s own
          batch API, at its batch price. The alias needs one target of OpenAI,
          Anthropic, Gemini, Vertex AI or Bedrock, and no fallback or routing
          policy.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Provider batches disabled; the stored choice is inactive"}
        </small>
      )}
      <label>
        Batch files run
        <select
          value={model.batch || "gateway"}
          onChange={(e) => {
            const next = { ...model };
            if (e.target.value === "provider") next.batch = "provider";
            else delete next.batch;
            onChange(next);
          }}
        >
          <option value="gateway">Line by line on the gateway</option>
          <option value="provider">On the provider&apos;s batch API</option>
        </select>
      </label>
    </fieldset>
  );
}
