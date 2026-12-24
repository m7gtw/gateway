import { Help } from "./Help";
import type { Target } from "./api";

// Pre-dispatch context window check of a target: the most input
// tokens it accepts, and how far the gateway's estimate must exceed that
// before the target is skipped without a provider call. Text-generation
// aliases only, as the gateway validates.
const textCapabilities = ["chat", "messages", "responses", "generate_content"];
const maxLimit = 100_000_000;

export function TargetContextWindowFields({
  target,
  capabilities,
  enabled,
  onChange,
}: {
  target: Target;
  capabilities?: string[];
  enabled: boolean;
  onChange: (target: Target) => void;
}) {
  const applies = (capabilities?.length ? capabilities : ["chat"]).every((c) =>
    textCapabilities.includes(c),
  );
  const limit = target.max_input_tokens;
  const update = (next: Partial<Target>) => {
    const t: Target = { ...target, ...next };
    if (!t.max_input_tokens) {
      delete t.max_input_tokens;
      delete t.max_input_tokens_margin_percent;
    }
    if (t.max_input_tokens_margin_percent === undefined)
      delete t.max_input_tokens_margin_percent;
    onChange(t);
  };
  if (!applies) {
    // The capabilities changed under a stored limit the server refuses:
    // say so and offer to remove it.
    if (!limit && target.max_input_tokens_margin_percent === undefined)
      return null;
    return (
      <fieldset className="target-routing" aria-label="Target context window">
        <legend>Context window</legend>
        <p>
          The context window check applies to chat, messages, responses and
          generate_content aliases only; remove it to save this target.
        </p>

        <button
          type="button"
          onClick={() => update({ max_input_tokens: undefined })}
        >
          Remove context window
        </button>
      </fieldset>
    );
  }
  return (
    <fieldset className="target-routing" aria-label="Target context window">
      <legend>Context window</legend>
      <div className="field-with-help">
        <label>
          Maximum input tokens
          <input
            type="number"
            min={1}
            max={maxLimit}
            step={1}
            placeholder="Unset: no check before the call"
            value={limit ?? ""}
            onChange={(e) =>
              update({
                max_input_tokens:
                  e.target.value === "" ? undefined : Number(e.target.value),
              })
            }
          />
        </label>
        <Help>
          Before calling this target, the gateway estimates the request&apos;s
          input tokens from below (images and files count zero). The next target
          is tried, then the alias&apos;s context window fallback, then the
          client gets 400 context_length_exceeded. The provider&apos;s own
          refusal remains the backstop.
        </Help>
      </div>
      <p>
        If the estimate exceeds the limit and its margin, this target is skipped
        without a provider call.
      </p>
      {limit ? (
        <label>
          Margin above the limit (%)
          <input
            type="number"
            min={0}
            max={100}
            step={1}
            placeholder="Default: 10"
            value={target.max_input_tokens_margin_percent ?? ""}
            onChange={(e) =>
              update({
                max_input_tokens_margin_percent:
                  e.target.value === "" ? undefined : Number(e.target.value),
              })
            }
          />
        </label>
      ) : null}

      {!enabled && (
        <small>
          context_window_check is off: the limit is saved but not applied.
        </small>
      )}
    </fieldset>
  );
}
