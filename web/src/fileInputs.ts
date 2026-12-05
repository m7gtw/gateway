import type { ModelFileDefaults } from "./modelFileDefaults.ts";

// File inputs on Gemini targets, read-only: the three flags, the
// effective file_inputs block (YAML) and the aliases that set a default
// slice (edited on the model).
export type FileInputsStatus = {
  gemini_file_inputs: boolean;
  gemini_file_defaults: boolean;
  gemini_interactions: boolean;
  file_inputs: { reference_prefixes: string[]; page_tokens: number };
  // False when organizations share the provider project: a Files API URI is
  // then refused whatever the prefixes say.
  files_api_references: boolean;
  aliases: { id: string; file_defaults: ModelFileDefaults }[];
};

export function validFileInputsStatus(v: unknown): v is FileInputsStatus {
  const s = v as FileInputsStatus;
  return (
    !!s &&
    typeof s.gemini_file_inputs === "boolean" &&
    typeof s.gemini_file_defaults === "boolean" &&
    typeof s.gemini_interactions === "boolean" &&
    !!s.file_inputs &&
    Array.isArray(s.file_inputs.reference_prefixes) &&
    s.file_inputs.reference_prefixes.every((p) => typeof p === "string") &&
    Number.isSafeInteger(s.file_inputs.page_tokens) &&
    typeof s.files_api_references === "boolean" &&
    Array.isArray(s.aliases) &&
    s.aliases.every(
      (a) =>
        !!a &&
        typeof a.id === "string" &&
        !!a.file_defaults &&
        typeof a.file_defaults === "object",
    )
  );
}
