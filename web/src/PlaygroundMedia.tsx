import { useEffect, useRef, useState, type ComponentType } from "react";
import { createPortal } from "react-dom";
import { PlaygroundCode } from "./PlaygroundCode";
import type { EndpointInput } from "./PlaygroundEndpoints";
import type { PlaygroundToolbar } from "./Playground";
import type { TraceSelection } from "./PlaygroundTrace";
import { ArrowUp, CircleStop, Paperclip } from "lucide-react";
import { More } from "./Help";
import type { Config } from "./api";
import {
  supportsPlaygroundParameter,
  type PlaygroundModelOption,
} from "./playgroundCatalog";
import { PlaygroundError, playgroundLimits } from "./playgroundProtocol";
import {
  embedTexts,
  generateImage,
  mediaLimits,
  moderationInput,
  listSpeechVoices,
  synthesizeSpeech,
  runPlaygroundMediaJSON,
  transcribeAudio,
  type MediaMode,
  type MediaResult,
} from "./playgroundMediaClient";
import { voiceOptions, type SpeechVoice } from "./modelSpeech.ts";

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

function newRequestID() {
  return "playground-" + crypto.randomUUID();
}

export function PlaygroundMedia({
  config,
  mode,
  path,
  label,
  inputKind,
  inputLabel,
  Result,
  codeHost,
  selection,
  gatewayKey,
  requestHeaders,
  onBusy,
  toolbar,
  onTrace,
}: {
  config: Config;
  mode: MediaMode;
  path: string;
  label: string;
  inputKind: EndpointInput;
  inputLabel: string;
  Result: ComponentType<MediaResultProps>;
  codeHost: HTMLElement | null;
  selection?: PlaygroundModelOption;
  gatewayKey: string;
  requestHeaders: Record<string, string>;
  onBusy: (busy: boolean) => void;
  toolbar: PlaygroundToolbar;
  onTrace: (trace: TraceSelection | null) => void;
}) {
  const model = selection?.alias ?? "";
  const protocol = selection?.protocol || "openai";
  const upstreamModel = selection?.model ?? "";
  const has = (...names: string[]) =>
    supportsPlaygroundParameter(selection, ...names);
  const runway = protocol === "runway";
  const imageQuality =
    has("quality") && protocol === "openai" && upstreamModel !== "dall-e-2";
  const imageCount =
    has("n") &&
    ["openai", "fal", "replicate"].includes(protocol) &&
    upstreamModel !== "dall-e-3";
  const sizes =
    upstreamModel === "dall-e-2"
      ? ["auto", "256x256", "512x512", "1024x1024"]
      : upstreamModel === "dall-e-3"
        ? ["auto", "1024x1024", "1024x1792", "1792x1024"]
        : ["fal", "bfl", "replicate", "stability"].includes(protocol)
          ? [
              "auto",
              "1024x1024",
              "1024x1536",
              "1536x1024",
              "1024x1792",
              "1792x1024",
            ]
          : ["auto", "1024x1024", "1024x1536", "1536x1024"];
  const imageSize = has("size");
  const dimensionsAllowed =
    has("dimensions", "output_dimension") &&
    protocol !== "watsonx" &&
    (protocol !== "bedrock" ||
      /titan-embed.*v2|embed-v4/i.test(upstreamModel)) &&
    (protocol !== "cohere" || /embed-v4/i.test(upstreamModel)) &&
    upstreamModel !== "text-embedding-ada-002";
  const embeddingFormatAllowed =
    has("encoding_format") && protocol !== "watsonx";
  const formats: ("mp3" | "wav" | "opus" | "flac")[] =
    protocol === "gemini"
      ? ["wav"]
      : protocol === "polly"
        ? ["mp3", "opus"]
        : protocol === "azure_speech"
          ? ["mp3", "wav", "opus"]
          : protocol === "elevenlabs"
            ? ["mp3"]
            : ["mp3", "wav", "opus", "flac"];
  const speedAllowed =
    has("speed") && ["openai", "azure_speech"].includes(protocol);
  const transcriptFormats: (
    "json" | "text" | "srt" | "vtt" | "verbose_json"
  )[] =
    protocol === "deepgram"
      ? ["json", "text", "verbose_json"]
      : upstreamModel.startsWith("gpt-4o")
        ? ["json"]
        : ["json", "text", "srt", "vtt", "verbose_json"];
  const [text, setText] = useState("");
  const [documents, setDocuments] = useState("");
  const [size, setSize] = useState(runway ? "1280:720" : "auto");
  const [quality, setQuality] = useState("");
  const [count, setCount] = useState("1");
  const [dimensions, setDimensions] = useState("");
  const [encoding, setEncoding] = useState<"" | "float" | "base64">("");
  const [voice, setVoice] = useState(
    selection?.voices?.[0] ??
      (protocol === "gemini" ? "Kore" : protocol === "openai" ? "alloy" : ""),
  );
  const [format, setFormat] = useState(formats[0]);
  const [speed, setSpeed] = useState("");
  const [transcriptFormat, setTranscriptFormat] = useState(
    transcriptFormats[0],
  );
  const [duration, setDuration] = useState(runway ? "5" : "");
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
  const listedVoices =
    selection?.voices ?? (protocol === "openai" ? voices : []);
  const suggestions = discovered.length
    ? voiceOptions(discovered, model)
    : listedVoices.map((id) => ({ id, label: id }));
  const speechFormat = has("response_format") ? format : formats[0];
  const [language, setLanguage] = useState("");
  const [file, setFile] = useState<File | null>(null);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<MediaResult | null>(null);
  const fileInput = useRef<HTMLInputElement>(null);
  const [audioURL, setAudioURL] = useState("");
  const controller = useRef<AbortController | null>(null);
  useEffect(
    () => () => {
      const active = controller.current;
      controller.current = null;
      active?.abort();
    },
    [],
  );
  useEffect(() => {
    if (!result?.audio) return;
    const url = URL.createObjectURL(result.audio);
    setAudioURL(url);
    return () => URL.revokeObjectURL(url);
  }, [result]);
  const documentLines = documents
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
  async function run(job?: NonNullable<MediaResult["videoJob"]>) {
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
      headers: requestHeaders,
    };
    setPending(true);
    onBusy(true);
    setError("");
    if (!job) setResult(null);
    onTrace({ requestID: base.requestID, model });
    setAudioURL("");
    const started = performance.now();
    try {
      let out: MediaResult;
      if (mode === "images")
        out = await generateImage({
          ...base,
          prompt: text,
          size: imageSize ? size : "auto",
          quality: imageQuality ? quality : undefined,
          count: imageCount ? Number(count) : null,
        });
      else if (mode === "speech")
        out = await synthesizeSpeech({
          ...base,
          text,
          voice,
          format:
            protocol === "gemini" || has("response_format")
              ? speechFormat
              : null,
          speed: speedAllowed && speed ? Number(speed) : undefined,
        });
      else if (mode === "transcription") {
        if (!file) throw new PlaygroundError("Choose an audio file.");
        out = await transcribeAudio({
          ...base,
          file,
          language: has("language") ? language : "",
          format: has("response_format") ? transcriptFormat : null,
        });
      } else if (mode === "embeddings") {
        out = await embedTexts({
          ...base,
          texts: text.split("\n"),
          dimensions:
            dimensionsAllowed && dimensions ? Number(dimensions) : undefined,
          encoding: embeddingFormatAllowed && encoding ? encoding : undefined,
        });
      } else {
        out = await runPlaygroundMediaJSON({
          ...base,
          mode,
          protocol,
          text,
          job,
          documents: documentLines,
          duration:
            (runway || has("duration", "seconds")) && duration
              ? Number(duration)
              : undefined,
          size:
            (runway || has("size", "ratio")) && size !== "auto"
              ? size
              : undefined,
        });
      }
      if (ctl.signal.aborted) return;
      setResult(out);
      onTrace({
        requestID: out.requestID,
        model: out.model ?? model,
        traceID: out.traceID,
        cost: out.cost,
        inputTokens: out.inputTokens,
        elapsed: Math.round(performance.now() - started),
      });
    } catch (e) {
      if (controller.current !== ctl) return;
      setError(
        e instanceof PlaygroundError
          ? e.message
          : ctl.signal.aborted
            ? "The request was cancelled or timed out."
            : "The gateway could not be reached.",
      );
    } finally {
      window.clearTimeout(timer);
      if (controller.current === ctl) {
        setPending(false);
        controller.current = null;
        onBusy(false);
      }
    }
  }
  const ready =
    Boolean(
      gatewayKey.trim() &&
      model &&
      (mode === "transcription" ? file : text.trim()),
    ) &&
    (mode !== "speech" || Boolean(voice)) &&
    (mode !== "rerank" || Boolean(documents.trim())) &&
    (!imageCount ||
      (Number.isInteger(Number(count)) &&
        Number(count) >= 1 &&
        Number(count) <= 4)) &&
    (!dimensionsAllowed ||
      !dimensions ||
      (Number.isInteger(Number(dimensions)) && Number(dimensions) > 0)) &&
    (!speedAllowed || !speed || (Number(speed) >= 0.5 && Number(speed) <= 2)) &&
    (mode !== "video" ||
      !duration ||
      (Number.isInteger(Number(duration)) &&
        Number(duration) >= 2 &&
        Number(duration) <= 10));
  const exampleText = text.trim() || inputLabel;
  const exampleBody = {
    model,
    ...(mode === "images"
      ? { prompt: exampleText }
      : mode === "video"
        ? runway
          ? { promptText: exampleText, duration: 5, ratio: "1280:720" }
          : { prompt: exampleText }
        : mode === "speech"
          ? { input: exampleText, voice: voice || "VOICE_ID" }
          : mode === "rerank"
            ? {
                query: exampleText,
                documents: documentLines.length
                  ? documentLines
                  : ["Example document"],
              }
            : mode === "transcription"
              ? {}
              : {
                  input:
                    mode === "embeddings"
                      ? exampleText.split("\n")
                      : moderationInput(exampleText),
                }),
  };
  return (
    <div
      className="panel playground-conversation playground-media"
      aria-label={`${label} playground`}
    >
      <div className="playground-mode-results">
        {error && (
          <p className="form-error playground-error" role="alert" title={error}>
            {error}
          </p>
        )}
        {result && (
          <Result
            result={result}
            audioURL={audioURL}
            speechFormat={speechFormat}
            canRefresh={!pending && Boolean(gatewayKey)}
            refresh={(job) => void run(job)}
          />
        )}
      </div>
      <div className="playground-composer playground-media-form">
        {inputKind === "file-upload" ? (
          <>
            <span className="muted">
              {file?.name ?? "Attach an audio file up to 10 MiB."}
            </span>
            <input
              id="media-file"
              ref={fileInput}
              aria-label="Audio file"
              hidden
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
                e.target.value = "";
              }}
            />
          </>
        ) : (
          <>
            <label htmlFor="media-text">{inputLabel}</label>
            <textarea
              id="media-text"
              rows={3}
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
        {mode === "rerank" && (
          <label>
            Documents, one per line
            <textarea
              rows={3}
              value={documents}
              disabled={pending}
              maxLength={16000}
              onChange={(e) => setDocuments(e.target.value)}
            />
          </label>
        )}
        {toolbar({
          requestOptions: true,
          actions: (
            <>
              {mode === "transcription" && (
                <button
                  type="button"
                  className="identity-button playground-icon-button"
                  aria-label="Attach audio"
                  title="Attach audio"
                  disabled={pending}
                  onClick={() => fileInput.current?.click()}
                >
                  <Paperclip size={15} />
                </button>
              )}
              {pending ? (
                <button
                  type="button"
                  className="identity-button playground-icon-button"
                  aria-label="Cancel"
                  title="Cancel"
                  onClick={() => controller.current?.abort()}
                >
                  <CircleStop size={15} />
                </button>
              ) : (
                <button
                  type="button"
                  className="primary playground-icon-button"
                  disabled={!ready}
                  title="Run"
                  onClick={() => void run()}
                >
                  <ArrowUp size={17} />
                  <span className="playground-sr-only">Run</span>
                </button>
              )}
            </>
          ),
          parameters: (
            <div className="playground-extra">
              {mode === "images" && imageSize && (
                <label>
                  Size
                  <select
                    value={size}
                    disabled={pending}
                    onChange={(e) => setSize(e.target.value)}
                  >
                    {sizes.map((item) => (
                      <option key={item} value={item}>
                        {item === "auto" ? "Provider default" : item}
                      </option>
                    ))}
                  </select>
                </label>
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
                </>
              )}
              {mode === "video" && (
                <div className="playground-media-parameters">
                  {(runway || has("duration", "seconds")) && (
                    <label>
                      Duration (seconds)
                      <input
                        type="number"
                        min={2}
                        max={10}
                        step={1}
                        value={duration}
                        disabled={pending}
                        onChange={(e) => setDuration(e.target.value)}
                      />
                    </label>
                  )}
                  {(runway || has("size", "ratio")) && (
                    <label>
                      Size
                      {runway ? (
                        <select
                          value={size}
                          disabled={pending}
                          onChange={(e) => setSize(e.target.value)}
                        >
                          <option value="1280:720">1280 × 720</option>
                          <option value="720:1280">720 × 1280</option>
                        </select>
                      ) : (
                        <input
                          value={size === "auto" ? "" : size}
                          maxLength={32}
                          disabled={pending}
                          placeholder="Provider default"
                          onChange={(e) => setSize(e.target.value || "auto")}
                        />
                      )}
                    </label>
                  )}
                </div>
              )}
              {((mode === "images" && (imageQuality || imageCount)) ||
                (mode === "speech" &&
                  ((formats.length > 1 && has("response_format")) ||
                    speedAllowed)) ||
                (mode === "transcription" &&
                  (has("language") ||
                    (transcriptFormats.length > 1 &&
                      has("response_format")))) ||
                (mode === "embeddings" &&
                  (dimensionsAllowed || embeddingFormatAllowed))) && (
                <More summary="More">
                  <div className="playground-media-parameters">
                    {mode === "images" && imageQuality && (
                      <label>
                        Quality
                        <select
                          value={quality}
                          disabled={pending}
                          onChange={(e) => setQuality(e.target.value)}
                        >
                          <option value="">Provider default</option>
                          {(upstreamModel.startsWith("dall-e")
                            ? ["standard", "hd"]
                            : ["low", "medium", "high"]
                          ).map((item) => (
                            <option key={item}>{item}</option>
                          ))}
                        </select>
                      </label>
                    )}
                    {mode === "images" && imageCount && (
                      <label>
                        Number of images
                        <input
                          type="number"
                          min={1}
                          max={4}
                          step={1}
                          value={count}
                          disabled={pending}
                          onChange={(e) => setCount(e.target.value)}
                        />
                      </label>
                    )}
                    {mode === "speech" &&
                      formats.length > 1 &&
                      has("response_format") && (
                        <label>
                          Audio format
                          <select
                            value={format}
                            disabled={pending}
                            onChange={(e) =>
                              setFormat(e.target.value as typeof format)
                            }
                          >
                            {formats.map((item) => (
                              <option key={item}>{item}</option>
                            ))}
                          </select>
                        </label>
                      )}
                    {mode === "speech" && speedAllowed && (
                      <label>
                        Speed
                        <input
                          type="number"
                          min={0.5}
                          max={2}
                          step={0.1}
                          value={speed}
                          disabled={pending}
                          placeholder="Provider default"
                          onChange={(e) => setSpeed(e.target.value)}
                        />
                      </label>
                    )}
                    {mode === "transcription" && has("language") && (
                      <label>
                        Language
                        <input
                          id="media-language"
                          value={language}
                          maxLength={protocol === "deepgram" ? 10 : 2}
                          placeholder="Auto"
                          disabled={pending}
                          onChange={(e) => setLanguage(e.target.value)}
                        />
                      </label>
                    )}
                    {mode === "transcription" &&
                      transcriptFormats.length > 1 &&
                      has("response_format") && (
                        <label>
                          Transcript format
                          <select
                            value={transcriptFormat}
                            disabled={pending}
                            onChange={(e) =>
                              setTranscriptFormat(
                                e.target.value as typeof transcriptFormat,
                              )
                            }
                          >
                            {transcriptFormats.map((item) => (
                              <option key={item}>{item}</option>
                            ))}
                          </select>
                        </label>
                      )}
                    {mode === "embeddings" && dimensionsAllowed && (
                      <label>
                        Dimensions
                        <input
                          type="number"
                          min={1}
                          max={65536}
                          step={1}
                          value={dimensions}
                          disabled={pending}
                          placeholder="Provider default"
                          onChange={(e) => setDimensions(e.target.value)}
                        />
                      </label>
                    )}
                    {mode === "embeddings" && embeddingFormatAllowed && (
                      <label>
                        Encoding format
                        <select
                          value={encoding}
                          disabled={pending}
                          onChange={(e) =>
                            setEncoding(e.target.value as typeof encoding)
                          }
                        >
                          <option value="">Provider default</option>
                          <option value="float">Float</option>
                          <option value="base64">Base64</option>
                        </select>
                      </label>
                    )}
                  </div>
                </More>
              )}
            </div>
          ),
        })}
      </div>
      {codeHost &&
        createPortal(
          <PlaygroundCode
            http={{
              url: window.location.origin + path,
              body: exampleBody,
              file: inputKind === "file-upload",
              audio: mode === "speech" ? formats[0] : undefined,
              idempotent: mode === "video",
            }}
          />,
          codeHost,
        )}
    </div>
  );
}

type MediaResultProps = {
  result: MediaResult;
  audioURL: string;
  speechFormat: string;
  canRefresh: boolean;
  downloadImages?: boolean;
  refresh: (job: NonNullable<MediaResult["videoJob"]>) => void;
};

export function MediaResultView({
  result,
  audioURL,
  speechFormat,
  canRefresh,
  refresh,
  downloadImages,
}: MediaResultProps) {
  return (
    <div className="playground-media-result" aria-label="Playground result">
      {result.json && (
        <pre className="playground-media-json">{result.json}</pre>
      )}
      {result.videoJob && (
        <div className="playground-media-actions">
          <span>Video job {result.videoJob.state}</span>
          <button
            className="identity-button"
            disabled={!canRefresh}
            onClick={() => result.videoJob && refresh(result.videoJob)}
          >
            Check status
          </button>
          {result.links?.map((url) => (
            <a key={url} href={url} target="_blank" rel="noreferrer noopener">
              Open generated video
            </a>
          ))}
        </div>
      )}
      {result.images?.map((img, i) => (
        <figure key={i}>
          {img.src ? (
            <img src={img.src} alt={`Generated image ${i + 1}`} />
          ) : (
            <a href={img.url} target="_blank" rel="noreferrer noopener">
              Open the generated image (hosted by the provider)
            </a>
          )}
          {downloadImages && img.src && (
            <a
              href={img.src}
              download={`edited-image-${i + 1}.${img.src.split(/[;/]/)[1]}`}
            >
              Download image
            </a>
          )}
          {img.revisedPrompt && <figcaption>{img.revisedPrompt}</figcaption>}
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
                <strong>Line {v.index + 1}</strong> · {v.dimensions} dimensions
                · <code>[{v.head.map((x) => x.toFixed(4)).join(", ")}, …]</code>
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
    </div>
  );
}
