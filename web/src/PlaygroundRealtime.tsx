import { useEffect, useRef, useState } from "react";
import { Mic, PlugZap, Send, Square, Unplug } from "lucide-react";
import type { Config } from "./api";
import { PlaygroundCode } from "./PlaygroundCode";
import { PlaygroundError } from "./playgroundProtocol";
import {
  audioVoices,
  bytesBase64,
  floatToPCM16,
  pcm16ToWav,
  resample,
  type AudioVoice,
} from "./playgroundAudio";
import {
  mintRealtimeToken,
  realtimeLimits,
  realtimeURL,
  RealtimeSocket,
  sessionUpdate,
  type RealtimeAnswer,
} from "./playgroundRealtimeSocket";

// realtimeAvailable: the Realtime tab needs its flag, the
// realtime route and browser tokens, and an alias with the capability.
export function realtimeAliases(config: Config): string[] {
  const f = config.features;
  if (
    !f.playground ||
    !f.playground_realtime ||
    !f[config.inference_capability_flags.realtime ?? "realtime"] ||
    !f.realtime_client_secrets
  )
    return [];
  return config.models
    .filter((m) => !m.disabled && m.capabilities?.includes("realtime"))
    .map((m) => m.id);
}

type Turn =
  | { role: "user"; text: string }
  | {
      role: "assistant";
      text: string;
      audioURL?: string;
      status?: string;
      inputTokens?: number;
      outputTokens?: number;
      done: boolean;
    };

export function PlaygroundRealtime({
  aliases,
  gatewayKey,
  session,
  showCode,
  onBusy,
}: {
  aliases: string[];
  gatewayKey: string;
  session: number;
  showCode: boolean;
  onBusy: (busy: boolean) => void;
}) {
  const [model, setModel] = useState(aliases[0] ?? "");
  const [instructions, setInstructions] = useState("");
  const [voice, setVoice] = useState<AudioVoice | "">("");
  const [status, setStatus] = useState("Not connected.");
  const [connected, setConnected] = useState(false);
  const [connecting, setConnecting] = useState(false);
  const [waiting, setWaiting] = useState(false);
  const [turns, setTurns] = useState<Turn[]>([]);
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  const [recording, setRecording] = useState(0);
  const socket = useRef<RealtimeSocket | null>(null);
  const urls = useRef<string[]>([]);
  const expiry = useRef<number | null>(null);
  const mic = useRef<{ stop: () => void } | null>(null);
  const recorded = useRef(0);
  const abort = useRef<AbortController | null>(null);
  function stopMic() {
    mic.current?.stop();
    mic.current = null;
    setRecording(0);
  }
  function disconnect(reason = "Not connected.") {
    abort.current?.abort();
    stopMic();
    socket.current?.close();
    socket.current = null;
    if (expiry.current !== null) window.clearTimeout(expiry.current);
    expiry.current = null;
    setConnected(false);
    setConnecting(false);
    setWaiting(false);
    setStatus(reason);
  }
  function reset() {
    disconnect();
    urls.current.forEach((u) => URL.revokeObjectURL(u));
    urls.current = [];
    setTurns([]);
    setText("");
    setError("");
  }
  // Clear session, another key and leaving the tab end the session.
  useEffect(() => reset, []);
  useEffect(() => reset(), [session, gatewayKey]);
  useEffect(() => onBusy(connected || connecting), [connected, connecting]);
  function answer(a: RealtimeAnswer, done: boolean) {
    let audioURL: string | undefined;
    if (done && a.audioBytes) {
      const pcm = new Uint8Array(a.audioBytes);
      let at = 0;
      for (const c of a.audio) {
        pcm.set(c, at);
        at += c.byteLength;
      }
      audioURL = URL.createObjectURL(
        new Blob([pcm16ToWav(pcm) as Uint8Array<ArrayBuffer>], {
          type: "audio/wav",
        }),
      );
      urls.current.push(audioURL);
    }
    const turn: Turn = {
      role: "assistant",
      text: a.text || a.transcript,
      audioURL,
      status: a.status,
      inputTokens: a.inputTokens,
      outputTokens: a.outputTokens,
      done,
    };
    setTurns((all) => {
      const last = all[all.length - 1];
      return last?.role === "assistant" && !last.done
        ? [...all.slice(0, -1), turn]
        : [...all, turn];
    });
    if (done) setWaiting(false);
  }
  async function connect() {
    if (!model || connecting || connected) return;
    setError("");
    setConnecting(true);
    setStatus("Minting a token…");
    const a = new AbortController();
    abort.current = a;
    try {
      const { token } = await mintRealtimeToken(
        gatewayKey.trim(),
        model,
        a.signal,
      );
      if (a.signal.aborted) return;
      setStatus("Connecting…");
      socket.current = new RealtimeSocket(
        realtimeURL(window.location.origin, model),
        token,
        sessionUpdate({ instructions, voice }),
        {
          onOpen: () => {
            setConnecting(false);
            setConnected(true);
            setStatus(`Connected to ${model}. The session ends in 10 minutes.`);
          },
          onAnswer: answer,
          onError: (m) => {
            setError(m);
            setWaiting(socket.current?.busy ?? false);
          },
          onClose: (reason) => disconnect(reason),
        },
      );
      expiry.current = window.setTimeout(
        () => disconnect("The session token expired."),
        realtimeLimits.tokenSeconds * 1000,
      );
    } catch (e) {
      if (a.signal.aborted) return;
      setConnecting(false);
      setStatus("Not connected.");
      setError(
        e instanceof PlaygroundError
          ? e.message
          : "The session could not start.",
      );
    }
  }
  function sendText(event: React.FormEvent) {
    event.preventDefault();
    const s = socket.current;
    if (!s?.open || s.busy || !text.trim()) return;
    if (s.responses >= realtimeLimits.turns) {
      setError(
        "This session reached its turn limit. Disconnect to start over.",
      );
      return;
    }
    setTurns((all) => [...all, { role: "user", text: text.trim() }]);
    s.sendText(text.trim());
    setText("");
    setWaiting(true);
  }
  async function record() {
    const s = socket.current;
    if (!s?.open || s.busy || mic.current) return;
    setError("");
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const context = new AudioContext();
      const source = context.createMediaStreamSource(stream);
      // ScriptProcessor keeps everything in this page: an AudioWorklet would
      // need a module URL that the console's script policy does not allow.
      const node = context.createScriptProcessor(4096, 1, 1);
      const started = performance.now();
      let seconds = 0;
      node.onaudioprocess = (e) => {
        const samples = resample(
          e.inputBuffer.getChannelData(0),
          context.sampleRate,
          24000,
        );
        socket.current?.appendAudio(bytesBase64(floatToPCM16(samples)));
        seconds = (performance.now() - started) / 1000;
        recorded.current = Math.max(1, Math.round(seconds));
        setRecording(recorded.current);
        if (seconds >= realtimeLimits.recordSeconds) stopAndSend();
      };
      source.connect(node);
      node.connect(context.destination);
      mic.current = {
        stop: () => {
          node.disconnect();
          source.disconnect();
          stream.getTracks().forEach((t) => t.stop());
          void context.close();
        },
      };
      recorded.current = 1;
      setRecording(1);
    } catch {
      setError("The microphone is not available to this page.");
      stopMic();
    }
  }
  function stopAndSend() {
    if (!mic.current) return;
    const seconds = recorded.current;
    stopMic();
    const s = socket.current;
    if (!s?.open || s.busy) return;
    if (s.responses >= realtimeLimits.turns) {
      setError(
        "This session reached its turn limit. Disconnect to start over.",
      );
      return;
    }
    setTurns((all) => [
      ...all,
      { role: "user", text: `Voice message (${seconds} s)` },
    ]);
    s.commitAudio();
    setWaiting(true);
  }
  return (
    <div className="panel playground-conversation playground-realtime">
      <div className="playground-section-title">
        <PlugZap size={17} />
        <h2>Realtime</h2>
        <span className="muted" role="status">
          {status}
        </span>
      </div>
      <div className="playground-realtime-controls">
        <label htmlFor="realtime-model">Realtime alias</label>
        <select
          id="realtime-model"
          value={model}
          disabled={connected || connecting}
          onChange={(e) => setModel(e.target.value)}
        >
          {aliases.map((a) => (
            <option key={a} value={a}>
              {a}
            </option>
          ))}
        </select>
        <label htmlFor="realtime-instructions">Instructions</label>
        <textarea
          id="realtime-instructions"
          rows={2}
          maxLength={4000}
          value={instructions}
          disabled={connected || connecting}
          onChange={(e) => setInstructions(e.target.value)}
        />
        <label htmlFor="realtime-voice">Answer</label>
        <select
          id="realtime-voice"
          value={voice}
          disabled={connected || connecting}
          onChange={(e) => setVoice(e.target.value as AudioVoice | "")}
        >
          <option value="">Text</option>
          {audioVoices.map((v) => (
            <option key={v} value={v}>
              Spoken, voice {v}
            </option>
          ))}
        </select>
        {connected || connecting ? (
          <button
            type="button"
            className="identity-button"
            onClick={() => disconnect()}
          >
            <Unplug size={14} /> Disconnect
          </button>
        ) : (
          <button
            type="button"
            className="primary"
            disabled={!gatewayKey.trim() || !model}
            onClick={() => void connect()}
          >
            <PlugZap size={14} /> Connect
          </button>
        )}
      </div>
      <div
        className="playground-messages"
        role="log"
        aria-label="Realtime conversation"
      >
        {turns.map((t, i) => (
          <article key={i} className={`playground-message ${t.role}`}>
            <strong>{t.role === "user" ? "You" : "Assistant"}</strong>
            {t.text && <div>{t.text}</div>}
            {t.role === "assistant" && t.audioURL && (
              <audio
                className="playground-audio"
                controls
                src={t.audioURL}
                aria-label="Spoken answer"
              />
            )}
            {t.role === "assistant" && t.done && (
              <span className="playground-cost">
                {t.status} · input {t.inputTokens ?? "unavailable"} · output{" "}
                {t.outputTokens ?? "unavailable"} tokens
              </span>
            )}
          </article>
        ))}
        {waiting && (
          <p className="playground-waiting" role="status">
            Waiting for the answer…
          </p>
        )}
      </div>
      {error && (
        <div className="form-error playground-error" role="alert">
          {error}
        </div>
      )}
      <form className="playground-composer" onSubmit={sendText}>
        <label htmlFor="realtime-text">Message</label>
        <textarea
          id="realtime-text"
          rows={2}
          maxLength={4000}
          value={text}
          disabled={!connected || waiting || recording > 0}
          onChange={(e) => setText(e.target.value)}
        />
        <div className="playground-composer-actions">
          {recording > 0 ? (
            <button
              type="button"
              className="identity-button"
              onClick={stopAndSend}
            >
              <Square size={14} /> Stop and send ({recording} s)
            </button>
          ) : (
            <button
              type="button"
              className="identity-button"
              disabled={!connected || waiting}
              onClick={() => void record()}
            >
              <Mic size={14} /> Record
            </button>
          )}
          <button
            className="primary"
            type="submit"
            disabled={!connected || waiting || recording > 0 || !text.trim()}
          >
            <Send size={14} /> Send
          </button>
        </div>
      </form>
      {showCode && (
        <PlaygroundCode
          realtime={{ origin: window.location.origin, model, voice }}
        />
      )}
      <p className="muted">
        The key mints a 10-minute token for this alias; only the token reaches
        the WebSocket. Each response is admitted, budgeted and recorded like a
        request; provider charges apply. Audio stays in this page's memory.
      </p>
    </div>
  );
}
