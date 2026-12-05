import type { Model } from "./api";

// models[].speech: the console side of the alias's speech settings.
// The bounds mirror internal/config/speech.go.
export type ModelSpeech = NonNullable<Model["speech"]>;

export const speechBufferBounds = { min: 1, max: 256, default: 32 };

// An alias serves speech when audio_speech is its capability.
export function speechAlias(model: Model): boolean {
  return Boolean(model.capabilities?.includes("audio_speech"));
}

// withSpeech stores the settings, or removes the block when nothing in it
// is set, so an untouched alias saves exactly as before.
export function withSpeech(model: Model, speech: ModelSpeech): Model {
  const next = { ...model };
  const kept: ModelSpeech = {};
  if (speech.delivery === "buffer") kept.delivery = "buffer";
  if (speech.delivery === "buffer" && speech.buffer_max_mib)
    kept.buffer_max_mib = speech.buffer_max_mib;
  if (speech.voices?.length) kept.voices = speech.voices;
  if (Object.keys(kept).length) next.speech = kept;
  else delete next.speech;
  return next;
}

// Voices are typed as a comma-separated list; duplicates are dropped.
export function voicesFromText(text: string): string[] {
  const out: string[] = [];
  for (const part of text.split(",")) {
    const voice = part.trim();
    if (voice && !out.includes(voice)) out.push(voice);
  }
  return out;
}

export function voicesToText(voices?: string[]): string {
  return (voices || []).join(", ");
}

// speechProblem is what the server would refuse, said before the save.
export function speechProblem(model: Model): string {
  const speech = model.speech;
  if (!speech) return "";
  if (!speechAlias(model))
    return "Speech settings apply only to aliases with the audio_speech capability";
  const size = speech.buffer_max_mib;
  if (
    size !== undefined &&
    (!Number.isInteger(size) ||
      size < speechBufferBounds.min ||
      size > speechBufferBounds.max)
  )
    return `Largest clip must be ${speechBufferBounds.min}-${speechBufferBounds.max} MiB`;
  if ((speech.voices?.length || 0) > 256) return "At most 256 declared voices";
  for (const voice of speech.voices || [])
    if (!/^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/.test(voice))
      return `Voice "${voice}" must be 1-128 letters, digits, dot, underscore, colon or hyphen`;
  return "";
}

// One voice of GET /v1/audio/voices.
export type SpeechVoice = {
  id: string;
  name?: string;
  model: string;
  provider: string;
  provider_model: string;
  languages?: string[];
  gender?: string;
  source: "declared" | "provider" | "built_in";
};

// voiceOptions are the distinct voices of one alias, in the order listed,
// labelled for a picker.
export function voiceOptions(
  voices: SpeechVoice[],
  alias: string,
): { id: string; label: string }[] {
  const seen = new Set<string>();
  const out: { id: string; label: string }[] = [];
  for (const v of voices) {
    if (v.model !== alias || seen.has(v.id)) continue;
    seen.add(v.id);
    const details = [v.languages?.slice(0, 2).join(", "), v.gender].filter(
      Boolean,
    );
    const name = v.name && v.name !== v.id ? `${v.name} (${v.id})` : v.id;
    out.push({
      id: v.id,
      label: details.length ? `${name} · ${details.join(" · ")}` : name,
    });
  }
  return out;
}
