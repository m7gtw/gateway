import { useEffect, useState } from "react";
import type { Model } from "./api";
import {
  speechAlias,
  speechBufferBounds,
  withSpeech,
  voicesFromText,
  voicesToText,
} from "./modelSpeech.ts";
import { Help } from "./Help";

// Alias-level speech settings: how a clip is delivered and which
// voices the alias declares. Shown for aliases that serve speech, or when a
// stored value would otherwise be invisible.
export function ModelSpeechField({
  model,
  bufferEnabled,
  voicesEnabled,
  onChange,
}: {
  model: Model;
  bufferEnabled: boolean;
  voicesEnabled: boolean;
  onChange: (model: Model) => void;
}) {
  const speech = model.speech || {};
  // The list is typed as text: the text is kept as typed (a trailing comma
  // or space is the start of the next voice) and parsed into the alias.
  const stored = voicesToText(speech.voices);
  const [voicesText, setVoicesText] = useState(stored);
  useEffect(() => {
    // Another alias, or a list changed outside this field.
    setVoicesText((typed) =>
      voicesToText(voicesFromText(typed)) === stored ? typed : stored,
    );
  }, [model.id, stored]);
  if (!speechAlias(model) && !model.speech) return null;
  if (!bufferEnabled && !voicesEnabled && !model.speech) return null;
  const buffering = speech.delivery === "buffer";
  return (
    <fieldset className="target-routing" aria-label="Speech">
      <legend>
        Speech
        <Help>
          A clip is sent to the client as the provider produces it. When the
          provider cuts a clip, the connection is aborted, so the client never
          takes part of a clip for a whole one. Whole clips only holds the
          answer until the provider finished it, and answers an error instead of
          part of a clip.
        </Help>
      </legend>
      {(bufferEnabled || speech.delivery) && (
        <>
          {!bufferEnabled && (
            <small>
              {
                "Speech buffer mode disabled; the stored choice is inactive and clips are streamed"
              }
            </small>
          )}
          <label>
            Delivery
            <select
              value={buffering ? "buffer" : "stream"}
              onChange={(e) =>
                onChange(
                  withSpeech(model, {
                    ...speech,
                    delivery:
                      e.target.value === "buffer" ? "buffer" : undefined,
                    buffer_max_mib:
                      e.target.value === "buffer"
                        ? speech.buffer_max_mib
                        : undefined,
                  }),
                )
              }
            >
              <option value="stream">Stream as it arrives</option>
              <option value="buffer">Whole clips only</option>
            </select>
          </label>
          {buffering && (
            <label>
              Largest clip, MiB
              <input
                type="number"
                min={speechBufferBounds.min}
                max={speechBufferBounds.max}
                step={1}
                value={speech.buffer_max_mib ?? ""}
                placeholder={`${speechBufferBounds.default} (default)`}
                onChange={(e) =>
                  onChange(
                    withSpeech(model, {
                      ...speech,
                      buffer_max_mib: e.target.value
                        ? Number(e.target.value)
                        : undefined,
                    }),
                  )
                }
              />
            </label>
          )}
        </>
      )}
      {(voicesEnabled || speech.voices?.length) && (
        <label>
          Declared voices
          <input
            value={voicesText}
            placeholder="af_heart, bm_george"
            onChange={(e) => {
              setVoicesText(e.target.value);
              onChange(
                withSpeech(model, {
                  ...speech,
                  voices: voicesFromText(e.target.value),
                }),
              );
            }}
          />
          <small>
            {voicesEnabled
              ? "Listed by GET /v1/audio/voices instead of the provider's list. Leave empty to use the provider's list or the model's documented voices."
              : "Voice discovery disabled; the stored list is inactive"}
          </small>
        </label>
      )}
    </fieldset>
  );
}
