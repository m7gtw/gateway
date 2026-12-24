import type { Model } from "./api";
import { Help } from "./Help";

// models[].codex of the YAML (flag codex_model_catalog): the base
// prompt the Codex CLI sends with this alias. The server counts bytes, not
// characters, and refuses text over the limit, so the editor counts the same.
export const maxCodexBaseInstructionsBytes = 64 << 10;

type Codex = NonNullable<Model["codex"]>;

export function codexError(codex?: Codex): string {
  if (!codex) return "";
  const text = codex.base_instructions;
  if (!text.trim())
    return "Base instructions cannot be blank; clear the field to keep the client's own prompt.";
  if (new TextEncoder().encode(text).length > maxCodexBaseInstructionsBytes)
    return "Base instructions are longer than 65536 bytes.";
  if (text.includes("\0")) return "Base instructions cannot contain NUL.";
  return "";
}

// Empty text removes the block: the server requires text whenever codex is
// set, and omitting it keeps the client's own prompt.
export function ModelCodexFields({
  codex,
  enabled,
  busy,
  onChange,
}: {
  codex?: Codex;
  enabled: boolean;
  busy: boolean;
  onChange: (codex?: Codex) => void;
}) {
  if (!enabled) return null;
  const text = codex?.base_instructions ?? "";
  const bytes = new TextEncoder().encode(text).length;
  return (
    <>
      <label className="editor-label" htmlFor="model-codex-base-instructions">
        <span className="model-label-text">
          Codex base instructions
          <Help>
            Replaces the base prompt the Codex CLI sends with this alias in its
            model catalog (models[].codex.base_instructions).
          </Help>
        </span>
      </label>
      <textarea
        id="model-codex-base-instructions"
        className="editor-input"
        rows={6}
        value={text}
        disabled={busy}
        spellCheck={false}
        placeholder="Empty keeps the Codex client's own base prompt"
        onChange={(e) =>
          onChange(
            e.target.value ? { base_instructions: e.target.value } : undefined,
          )
        }
      />
      <small>
        {bytes} of {maxCodexBaseInstructionsBytes} bytes.
      </small>
    </>
  );
}
