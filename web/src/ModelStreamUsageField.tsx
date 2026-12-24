import type { Model } from "./api";
import { Help } from "./Help";

// Alias-level choice of who asks a Chat Completions stream for its usage.
// Shown while stream metering is on, or when a stored value would
// otherwise be invisible.
export function ModelStreamUsageField({
  model,
  enabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  if (!enabled && !model.stream_usage) return null;
  const chat =
    !model.capabilities?.length || model.capabilities.includes("chat");
  if (!chat && !model.stream_usage) return null;
  return (
    <fieldset className="target-routing" aria-label="Stream usage">
      <legend>
        Stream usage
        <Help>
          A Chat Completions stream reports its tokens only when the request
          sets <code>stream_options.include_usage</code>. Inject asks the
          provider for them when the client did not, so budgets, TPM, cost and
          request events see the tokens, and removes the usage from the
          client&apos;s stream.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Stream usage metering disabled; the stored choice is inactive"}
        </small>
      )}
      <label>
        Usage of streamed chat
        <select
          value={model.stream_usage || "client"}
          onChange={(e) => {
            const next = { ...model };
            if (e.target.value === "inject") next.stream_usage = "inject";
            else delete next.stream_usage;
            onChange(next);
          }}
        >
          <option value="client">Only when the client asks for it</option>
          <option value="inject">Inject, meter and hide from the client</option>
        </select>
      </label>
    </fieldset>
  );
}
