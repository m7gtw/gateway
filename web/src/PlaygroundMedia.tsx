import { useEffect, useRef, useState } from "react";
import { AudioLines, Binary, Image as ImageIcon, Mic } from "lucide-react";
import type { Config } from "./api";
import { PlaygroundError, playgroundLimits } from "./playgroundProtocol";
import {
  embedTexts,
  generateImage,
  mediaLimits,
  listSpeechVoices,
  synthesizeSpeech,
  transcribeAudio,
  type MediaMode,
  type MediaResult,
} from "./playgroundMediaClient";
import { voiceOptions, type SpeechVoice } from "./modelSpeech.ts";

// Media tabs of the Playground: each mode lists only aliases with its capability and calls the gateway's
// own route with the session's key.

const mediaModes: {
  id: MediaMode;
  label: string;
  capability: string;
}[] = [
  { id: "images", label: "Images", capability: "images" },
  { id: "speech", label: "Speech", capability: "audio_speech" },
  {
    id: "transcription",
    label: "Transcription",
    capability: "audio_transcriptions",
  },
  { id: "embeddings", label: "Embeddings", capability: "embeddings" },
];

const voices = [
  "alloy",
  "ash",
  "coral",
  "echo",
  "fable",
  "nova",
  "onyx",
  "sage",
  "shimmer",
];
const sizes = ["auto", "1024x1024", "1024x1536", "1536x1024"];

export function availableMediaModes(config: Config) {
  if (!config.features.playground || !config.features.playground_media)
    return [];
  return mediaModes.filter(
    (m) => config.features[config.inference_capability_flags[m.capability]],
  );
}

function newRequestID() {
  return "playground-" + crypto.randomUUID();
}

export function PlaygroundMedia({
  config,
  mode,
  gatewayKey,
  onBusy,
}: {
  config: Config;
  mode: MediaMode;
  gatewayKey: string;
  onBusy: (busy: boolean) => void;
}) {
  const spec = mediaModes.find((m) => m.id === mode)!;
  const aliases = config.models
    .filter(
      (m) =>
        !m.disabled &&
        !m.auto_route &&
        m.capabilities?.includes(spec.capability),
    )
    .map((m) => m.id);
  const [model, setModel] = useState(aliases[0] ?? "");
  const [text, setText] = useState("");
  const [size, setSize] = useState("auto");
  const [voice, setVoice] = useState("alloy");
  // Voice discovery: the alias's own voices replace the built-in
  // suggestions when speech_voices is on and a typed key is in use.
  const [discovered, setDiscovered] = useState<SpeechVoice[]>([]);
  const discover =
    mode === "speech" && Boolean(config.features.speech_voices) && model;
  useEffect(() => {
    setDiscovered([]);
    if (!discover) return;
    const ctl = new AbortController();
    listSpeechVoices({ key: gatewayKey, model, signal: ctl.signal }).then(
      (found) => {
        if (!ctl.signal.aborted) setDiscovered(found);
      },
    );
    return () => ctl.abort();
  }, [discover, gatewayKey, model]);
  const suggestions = discovered.length
    ? voiceOptions(discovered, model)
    : voices.map((id) => ({ id, label: id }));
  // Gemini returns 24 kHz PCM only: its aliases are asked for wav.
  const speechProvider = config.models.find((m) => m.id === model)?.targets?.[0]
    ?.provider;
  const speechFormat =
    config.providers?.find((p) => p.id === speechProvider)?.protocol ===
    "gemini"
      ? "wav"
      : "mp3";
  const [language, setLanguage] = useState("");
  const [file, setFile] = useState<File | null>(null);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<MediaResult | null>(null);
  const [latency, setLatency] = useState<number | null>(null);
  const [audioURL, setAudioURL] = useState("");
  const controller = useRef<AbortController | null>(null);
  useEffect(() => {
    setModel(aliases[0] ?? "");
    setResult(null);
    setError("");
    // aliases depends on mode only; the inventory is read once per mode.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mode]);
  useEffect(
    () => () => {
      controller.current?.abort();
    },
    [],
  );
  useEffect(() => {
    if (!result?.audio) return;
    const url = URL.createObjectURL(result.audio);
    setAudioURL(url);
    return () => URL.revokeObjectURL(url);
  }, [result]);
  async function run() {
    controller.current?.abort();
    const ctl = new AbortController();
    controller.current = ctl;
    const timer = window.setTimeout(
      () => ctl.abort(),
      playgroundLimits.timeoutMS,
    );
    const base = {
      key: gatewayKey,
      model,
      requestID: newRequestID(),
      signal: ctl.signal,
    };
    setPending(true);
    onBusy(true);
    setError("");
    setResult(null);
    setAudioURL("");
    const started = performance.now();
    try {
      let out: MediaResult;
      if (mode === "images")
        out = await generateImage({ ...base, prompt: text, size });
      else if (mode === "speech")
        out = await synthesizeSpeech({
          ...base,
          text,
          voice,
          format: speechFormat,
        });
      else if (mode === "transcription") {
        if (!file) throw new PlaygroundError("Choose an audio file.");
        out = await transcribeAudio({ ...base, file, language });
      } else out = await embedTexts({ ...base, texts: text.split("\n") });
      setResult(out);
      setLatency(Math.round(performance.now() - started));
    } catch (e) {
      setError(
        e instanceof PlaygroundError
          ? e.message
          : ctl.signal.aborted
            ? "The request was cancelled or timed out."
            : "The gateway could not be reached.",
      );
    } finally {
      window.clearTimeout(timer);
      setPending(false);
      onBusy(false);
    }
  }
  const ready =
    !!gatewayKey.trim() &&
    !!model.trim() &&
    (mode === "transcription" ? !!file : !!text.trim());
  const Icon = {
    images: ImageIcon,
    speech: AudioLines,
    transcription: Mic,
    embeddings: Binary,
  }[mode];
  return (
    <div
      className="panel playground-conversation"
      aria-label={`${spec.label} playground`}
    >
      <div className="playground-section-title">
        <Icon size={17} />
        <h2>{spec.label}</h2>
      </div>
      <div className="playground-media-form">
        <label htmlFor="media-model">Model alias</label>
        <select
          id="media-model"
          value={model}
          disabled={pending}
          onChange={(e) => setModel(e.target.value)}
        >
          {!aliases.length && (
            <option value="">No alias with this capability</option>
          )}
          {aliases.map((a) => (
            <option key={a} value={a}>
              {a}
            </option>
          ))}
        </select>
        {mode === "images" && (
          <>
            <label htmlFor="media-size">Size</label>
            <select
              id="media-size"
              value={size}
              disabled={pending}
              onChange={(e) => setSize(e.target.value)}
            >
              {sizes.map((s) => (
                <option key={s} value={s}>
                  {s === "auto" ? "Provider default" : s}
                </option>
              ))}
            </select>
          </>
        )}
        {mode === "speech" && (
          <>
            <label htmlFor="media-voice">Voice</label>
            <input
              id="media-voice"
              list="media-voice-list"
              value={voice}
              disabled={pending}
              autoComplete="off"
              spellCheck={false}
              onChange={(e) => setVoice(e.target.value.trim())}
            />
            <datalist id="media-voice-list">
              {suggestions.map((v) => (
                <option key={v.id} value={v.id}>
                  {v.label}
                </option>
              ))}
            </datalist>
            <small id="media-voice-source">
              {discovered.length
                ? `${suggestions.length} voices listed for this model`
                : "Type the provider's voice name or ID; the suggestions are OpenAI's voices"}
            </small>
          </>
        )}
        {mode === "transcription" ? (
          <>
            <label htmlFor="media-file">Audio file (up to 10 MiB)</label>
            <input
              id="media-file"
              type="file"
              accept="audio/*,.mp3,.m4a,.wav,.webm,.ogg,.flac"
              disabled={pending}
              onChange={(e) => {
                const f = e.target.files?.[0] ?? null;
                setFile(f && f.size <= mediaLimits.audioUploadBytes ? f : null);
                setError(
                  f && f.size > mediaLimits.audioUploadBytes
                    ? "The file is larger than 10 MiB."
                    : "",
                );
              }}
            />
            <label htmlFor="media-language">Language (optional)</label>
            <input
              id="media-language"
              value={language}
              maxLength={2}
              placeholder="pt"
              disabled={pending}
              onChange={(e) => setLanguage(e.target.value.toLowerCase())}
            />
          </>
        ) : (
          <>
            <label htmlFor="media-text">
              {mode === "images"
                ? "Describe the image"
                : mode === "speech"
                  ? "Text to speak"
                  : "Texts to embed, one per line (up to 8)"}
            </label>
            <textarea
              id="media-text"
              rows={mode === "embeddings" ? 5 : 3}
              maxLength={
                mode === "embeddings"
                  ? mediaLimits.promptCharacters * mediaLimits.embeddingInputs
                  : mediaLimits.promptCharacters
              }
              value={text}
              disabled={pending}
              onChange={(e) => setText(e.target.value)}
            />
          </>
        )}
        <div className="playground-media-actions">
          <button
            className="identity-button primary"
            disabled={!ready || pending}
            onClick={() => void run()}
          >
            {pending ? "Running…" : "Run"}
          </button>
          {pending && (
            <button
              className="identity-button"
              onClick={() => controller.current?.abort()}
            >
              Cancel
            </button>
          )}
        </div>
      </div>
      {error && (
        <p className="identity-message error" role="alert">
          {error}
        </p>
      )}
      {result && (
        <div className="playground-media-result" aria-label="Playground result">
          {result.images?.map((img, i) => (
            <figure key={i}>
              {img.src ? (
                <img src={img.src} alt={`Generated image ${i + 1}`} />
              ) : (
                <a href={img.url} target="_blank" rel="noreferrer noopener">
                  Open the generated image (hosted by the provider)
                </a>
              )}
              {img.revisedPrompt && (
                <figcaption>{img.revisedPrompt}</figcaption>
              )}
            </figure>
          ))}
          {audioURL && (
            <>
              <audio controls src={audioURL} aria-label="Generated speech" />
              <a href={audioURL} download={`speech.${speechFormat}`}>
                Download
              </a>
            </>
          )}
          {result.text !== undefined && (
            <blockquote aria-label="Transcript">
              {result.text || "(empty transcript)"}
            </blockquote>
          )}
          {result.vectors && (
            <>
              <ul className="playground-vectors">
                {result.vectors.map((v) => (
                  <li key={v.index}>
                    <strong>Line {v.index + 1}</strong> · {v.dimensions}{" "}
                    dimensions ·{" "}
                    <code>
                      [{v.head.map((x) => x.toFixed(4)).join(", ")}, …]
                    </code>
                  </li>
                ))}
              </ul>
              {result.similarity && (
                <table
                  className="playground-similarity"
                  aria-label="Cosine similarity"
                >
                  <thead>
                    <tr>
                      <th />
                      {result.similarity.map((_, j) => (
                        <th key={j}>{j + 1}</th>
                      ))}
                    </tr>
                  </thead>
                  <tbody>
                    {result.similarity.map((row, i) => (
                      <tr key={i}>
                        <th>{i + 1}</th>
                        {row.map((x, j) => (
                          <td key={j}>{x.toFixed(3)}</td>
                        ))}
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </>
          )}
          <footer
            className="playground-metadata"
            aria-label="Last request metadata"
          >
            <div>
              <span>Request ID</span>
              <code>{result.requestID}</code>
            </div>
            {result.inputTokens !== undefined && (
              <div>
                <span>Input tokens</span>
                <strong>{result.inputTokens}</strong>
              </div>
            )}
            {latency !== null && (
              <div>
                <span>Elapsed in browser</span>
                <strong>{latency} ms</strong>
              </div>
            )}
          </footer>
        </div>
      )}
    </div>
  );
}
