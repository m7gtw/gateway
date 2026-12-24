import "./latencyRouting.css";
import type { Model } from "./api";
import { Help } from "./Help";

/** Mirrors the server's prompt compression validation. */
export function promptCompressionError(model: Model): string {
  const p = model.prompt_compression;
  if (!p) return "";
  if (!model.capabilities?.includes("chat"))
    return "Prompt compression needs the chat capability.";
  if (
    p.mode !== "structural" ||
    (p.min_chars !== undefined &&
      (!Number.isInteger(p.min_chars) ||
        p.min_chars < 0 ||
        p.min_chars > 10_000_000))
  )
    return "Prompt compression needs mode structural and a minimum messages size from 0 to 10000000 bytes.";
  return "";
}

export function ModelCompressionFields({
  model,
  enabled,
  onChange,
}: {
  model: Model;
  enabled: boolean;
  onChange: (model: Model) => void;
}) {
  const eligible = !!model.capabilities?.includes("chat");
  if (!eligible && !model.prompt_compression) return null;
  const p = model.prompt_compression;
  const error = promptCompressionError(model);
  return (
    <fieldset
      className="target-routing latency-policy"
      aria-label="Prompt compression policy"
    >
      <legend>
        Prompt compression
        <Help>
          Conservative: extra empty lines in prose (text with code fences,
          indented lines or diffs is left whole) and a message that repeats the
          one just before it word for word. Lines are never edited; system,
          tool, JSON, image and other non-text messages are never touched;
          nothing is summarized.
        </Help>
      </legend>
      {!enabled && (
        <small>
          {"Global prompt compression disabled; stored policy is inactive"}
        </small>
      )}
      <label>
        <input
          type="checkbox"
          checked={Boolean(p)}
          disabled={!eligible && !p}
          onChange={(e) =>
            onChange({
              ...model,
              prompt_compression: e.target.checked
                ? { mode: "structural" }
                : undefined,
            })
          }
        />
        Compress Chat prompts of this alias
      </label>
      {p && (
        <>
          <label>
            Minimum messages size (bytes)
            <input
              type="number"
              min={0}
              max={10_000_000}
              value={p.min_chars ?? 0}
              onChange={(e) =>
                onChange({
                  ...model,
                  prompt_compression: {
                    ...p,
                    ...(Number(e.target.value)
                      ? { min_chars: Number(e.target.value) }
                      : { min_chars: undefined }),
                  },
                })
              }
            />
          </label>
          <Help>
            0 compresses every eligible request. Answers report the effect in
            X-Gateway-Prompt-Compression (bytes before and after).
          </Help>
          {error && <p role="alert">{error}</p>}
        </>
      )}
    </fieldset>
  );
}
