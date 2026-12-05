import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  ArrowUp,
  CircleStop,
  Code2,
  Eraser,
  KeyRound,
  MessageSquare,
  ShieldCheck,
} from "lucide-react";
import { can, type Config } from "./api";
import {
  PlaygroundError,
  playgroundImageMaxBytes,
  playgroundLimits,
  sendPlaygroundChat,
  type PlaygroundMessage,
  type PlaygroundReply,
} from "./playgroundClient";
import { PlaygroundCode } from "./PlaygroundCode";
import { PlaygroundCompare } from "./PlaygroundCompare";
import { availableMediaModes, PlaygroundMedia } from "./PlaygroundMedia";
import { PlaygroundCompliance } from "./PlaygroundCompliance";
import { decisionsAvailable, PlaygroundDecisions } from "./PlaygroundDecisions";
import {
  emptyParameters,
  parameterBody,
  parameterLimits,
  reasoningEfforts,
  type PlaygroundParameters,
  type ReasoningEffort,
  type ResponseFormatKind,
} from "./playgroundParameters";
import { resolvePlaygroundCost, type PlaygroundCost } from "./playgroundCost";
import {
  costLookupContext,
  PlaygroundCostLabel,
  valuationModel,
} from "./PlaygroundCostLabel";
import type { MediaMode } from "./playgroundMediaClient";
import {
  takePlaygroundHandoff,
  type PlaygroundHandoffOwner,
} from "./playgroundHandoff";
import {
  PlaygroundToolCalls,
  PlaygroundToolsEditor,
  toolsAvailable,
} from "./PlaygroundTools";
import {
  codeModeTool,
  toolSet,
  type ToolCall,
  type ToolChoice,
  type ToolDraft,
  type ToolSpec,
} from "./playgroundToolSpec";
import { audioVoices, type AudioVoice } from "./playgroundAudio";
import { checkStructured } from "./playgroundStructured";
import { StructuredView } from "./PlaygroundStructuredView";
import {
  dialects,
  sendPlaygroundDialect,
  type Dialect,
} from "./playgroundDialects";
import { PlaygroundPrompt, promptsAvailable } from "./PlaygroundPrompt";
import { PlaygroundVariants, variantsAvailable } from "./PlaygroundVariants";
import { parsePlaygroundHash } from "./playgroundPrompts";
import type { PromptRef } from "./playgroundPrompts";
import {
  emptyRequestOptions,
  PlaygroundRequestOptions,
  requestOptionsAvailable,
  type RequestOptions,
} from "./PlaygroundRequestOptions";
import {
  contextBlock,
  requestHeaders,
  searchVectorStore,
  withContext,
  type VectorHit,
} from "./playgroundOptionsWire";
import { PlaygroundSave, saveAvailable } from "./PlaygroundSave";
import { PlaygroundRealtime, realtimeAliases } from "./PlaygroundRealtime";
import "./playground.css";
import { sessionCredential } from "./playgroundAuth";
import { featureAvailable } from "./featureAccess";

export function PlaygroundPage({
  config,
  csrf = "",
  handoffOwner = null,
}: {
  config: Config;
  csrf?: string;
  handoffOwner?: PlaygroundHandoffOwner | null;
}) {
  // Responses and Messages next to Chat
  // Completions, each only with its route flag on.
  const dialectsOn = Boolean(
    config.features.playground && config.features.playground_dialects,
  );
  const availableDialects = dialects.filter(
    (d) =>
      d.id === "chat" ||
      (dialectsOn &&
        config.features[config.inference_capability_flags[d.id] ?? ""]),
  );
  const [dialect, setDialect] = useState<Dialect>("chat");
  // The published prompt revision loaded into this session.
  const promptsOn = promptsAvailable(config);
  const [promptRef, setPromptRef] = useState<PromptRef | null>(null);
  // Guardrails, tags and vector-store context per request.
  const optionsOn = requestOptionsAvailable(config);
  // Save the session as a prompt revision or an eval item.
  const saveOn = saveAvailable(config);
  const [options, setOptions] = useState<RequestOptions>(emptyRequestOptions);
  const [context, setContext] = useState<{
    store: string;
    hits: VectorHit[];
    text: string;
  } | null>(null);
  const optionHeaders = optionsOn.enabled
    ? requestHeaders(options.guardrails, options.tags)
    : {};
  const aliases = config.models.filter(
    (model) =>
      !model.disabled &&
      (dialect === "chat"
        ? !model.capabilities?.length || model.capabilities.includes("chat")
        : model.capabilities?.includes(dialect)),
  );
  const [key, setKey] = useState("");
  // The console session sends as one of its teams, through
  // the session route (origin playground); a typed key stays app.
  const sessionOn = sessionPlaygroundAvailable(config);
  const [access, setAccess] = useState<"key" | "session">(
    sessionOn ? "session" : "key",
  );
  const [sessionTeam, setSessionTeam] = useState(
    config.viewer_team_ids[0] ?? "",
  );
  const useSession = sessionOn && access === "session";
  const credential = useSession
    ? sessionTeam.trim()
      ? sessionCredential(sessionTeam.trim(), csrf)
      : ""
    : key;
  const [model, setModel] = useState(aliases[0]?.id ?? "");
  const [prompt, setPrompt] = useState("");
  const [image, setImage] = useState("");
  const imagesEnabled = Boolean(config.features.playground_images);
  const [maxTokens, setMaxTokens] = useState(128);
  // Prompt revisions side by side, and a trace's request
  // reopened there (#/playground?prompt=&revision=&request=).
  const variants = variantsAvailable(config);
  const [reopen] = useState(() =>
    variants ? parsePlaygroundHash(window.location.hash) : null,
  );
  // The link is read once: a reload or a restored tab does not read the
  // request's content again, and its ID leaves the address.
  useEffect(() => {
    if (window.location.hash.startsWith("#/playground?"))
      window.history.replaceState(null, "", "#/playground");
  }, []);
  const [view, setView] = useState<
    | "chat"
    | "compare"
    | "variants"
    | "compliance"
    | "decisions"
    | "realtime"
    | MediaMode
  >(reopen ? "variants" : "chat");
  const media = availableMediaModes(config);
  const decisions = decisionsAvailable(config);
  const parametersEnabled = Boolean(
    config.features.playground && config.features.playground_parameters,
  );
  const [parameters, setParameters] =
    useState<PlaygroundParameters>(emptyParameters);
  const setParameter = (patch: Partial<PlaygroundParameters>) =>
    setParameters((p) => ({ ...p, ...patch }));
  // Only fields the user set, and only while the flag is on.
  const parameterResult = parametersEnabled
    ? parameterBody(parameters)
    : ({ ok: true, body: {} } as const);
  const wireParameters = parameterResult.ok ? parameterResult.body : {};
  const costing = costLookupContext(config);
  // Tools: user functions, MCP tools of the key, code mode.
  const toolsOn = toolsAvailable(config);
  const [toolDrafts, setToolDrafts] = useState<ToolDraft[]>([]);
  const [toolChoice, setToolChoice] = useState<ToolChoice>("auto");
  const [mcpTools, setMcpTools] = useState<ToolSpec[]>([]);
  const [codeMode, setCodeMode] = useState(false);
  const toolResult = toolsOn.enabled
    ? toolSet(toolDrafts, [
        ...(toolsOn.mcp ? mcpTools : []),
        ...(toolsOn.codeMode && codeMode ? [codeModeTool] : []),
      ])
    : { ok: true as const, tools: [] as ToolSpec[] };
  const offeredTools = toolResult.ok ? toolResult.tools : [];
  // Costs of assistant messages, by their index in the conversation.
  const [costs, setCosts] = useState<Record<number, PlaygroundCost>>({});
  const [lastCost, setLastCost] = useState<PlaygroundCost | null>(null);
  const costControllers = useRef<AbortController[]>([]);
  // Bumped on every session clear so child tabs drop their own state.
  const [sessionEpoch, setSessionEpoch] = useState(0);
  const compliance =
    !!config.features.guardrails &&
    !!config.features.guardrail_compliance &&
    can(config, "guardrails:manage");
  const isMedia =
    view !== "chat" &&
    view !== "compare" &&
    view !== "variants" &&
    view !== "compliance" &&
    view !== "decisions" &&
    view !== "realtime";
  // Tabs with their own route, form and code (Decisions, Realtime).
  const special = view === "decisions" || view === "realtime";
  // The Realtime tab, for aliases with the realtime capability.
  const realtime = realtimeAliases(config);
  const [showCode, setShowCode] = useState(false);
  const [system, setSystem] = useState("");
  // Empty = provider default; the field accepts 0–2.
  const [temperatureText, setTemperatureText] = useState("");
  const temperature =
    temperatureText.trim() === "" ? null : Number(temperatureText);
  const [messages, setMessages] = useState<PlaygroundMessage[]>([]);
  const conversationHasImage = messages.some((m) => m.image);
  const [pending, setPending] = useState("");
  const onVariantsBusy = useCallback(
    (busy: boolean) => setPending(busy ? "variants" : ""),
    [],
  );
  const [streaming, setStreaming] = useState(false);
  const [streamText, setStreamText] = useState("");
  const [error, setError] = useState("");
  const [reply, setReply] = useState<PlaygroundReply | null>(null);
  const [requestID, setRequestID] = useState("");
  const [latency, setLatency] = useState<number | null>(null);
  const controller = useRef<AbortController | null>(null);
  const generation = useRef(0);
  // A conversation sent from a capture or review is read once.
  const [handoffNote, setHandoffNote] = useState("");
  useEffect(() => {
    const h = takePlaygroundHandoff(handoffOwner);
    if (!h) return;
    const known = aliases.some((a) => a.id === h.model);
    if (known) setModel(h.model);
    setSystem(h.system);
    setMessages(h.messages);
    setPrompt(h.prompt);
    setView("chat");
    setHandoffNote(
      `Loaded from ${h.source}` +
        (known ? "" : `; ${h.model} is not a chat alias here, pick a model`),
    );
  }, []);
  const timeoutRef = useRef<number | null>(null);
  const mounted = useRef(true);
  const enabled = Boolean(
    config.features.playground &&
      config.features[config.inference_capability_flags[dialect] ?? ""] &&
      availableDialects.some((d) => d.id === dialect),
  );
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      generation.current++;
      controller.current?.abort();
      costControllers.current.forEach((c) => c.abort());
      if (timeoutRef.current !== null) window.clearTimeout(timeoutRef.current);
    };
  }, []);
  const streamingEnabled =
    enabled && Boolean(config.features.playground_streaming);
  // Tool calls and audio in the stream, spoken answers and the
  // structured-output view.
  const streamContentOn = Boolean(
    config.features.playground && config.features.playground_stream_content,
  );
  const [audioVoice, setAudioVoice] = useState<AudioVoice | "">("");
  // Blob URLs of spoken answers, revoked with the conversation.
  const audioURLs = useRef<string[]>([]);
  function dropAudio() {
    audioURLs.current.forEach((u) => URL.revokeObjectURL(u));
    audioURLs.current = [];
  }
  useEffect(() => () => dropAudio(), []);
  function audioURL(wav: Uint8Array) {
    const url = URL.createObjectURL(
      new Blob([wav as Uint8Array<ArrayBuffer>], { type: "audio/wav" }),
    );
    audioURLs.current.push(url);
    return url;
  }
  const scope = JSON.stringify([
    csrf,
    config.admin_user_id,
    config.admin_role,
    [...(config.viewer_team_ids ?? [])].sort(),
    [...(config.permissions ?? [])].sort(),
  ]);
  const scopeRef = useRef(scope);
  useEffect(() => {
    if (scopeRef.current !== scope) {
      scopeRef.current = scope;
      clearSession();
    }
  }, [scope]);
  useEffect(() => {
    if (!enabled) clearSession();
    else if (streaming && !streamingEnabled && controller.current)
      cancelRequest();
    if (!streamingEnabled) setStreaming(false);
  }, [enabled, streamingEnabled, streaming]);

  function cancelRequest(timedOut = false) {
    const active = controller.current;
    generation.current++;
    controller.current = null;
    if (timeoutRef.current !== null) window.clearTimeout(timeoutRef.current);
    timeoutRef.current = null;
    setPending("");
    setStreamText("");
    setError(
      timedOut
        ? "The request timed out. The provider may already have processed tokens."
        : "Request cancelled. The provider may already have processed tokens.",
    );
    active?.abort();
  }
  function dropCosts() {
    costControllers.current.forEach((c) => c.abort());
    costControllers.current = [];
    setCosts({});
    setLastCost(null);
  }
  function clearSession() {
    generation.current++;
    controller.current?.abort();
    controller.current = null;
    dropCosts();
    setParameters(emptyParameters);
    setToolDrafts([]);
    setToolChoice("auto");
    setMcpTools([]);
    setCodeMode(false);
    setAudioVoice("");
    dropAudio();
    setDialect("chat");
    setPromptRef(null);
    setOptions(emptyRequestOptions);
    setContext(null);
    setSessionEpoch((n) => n + 1);
    if (timeoutRef.current !== null) window.clearTimeout(timeoutRef.current);
    timeoutRef.current = null;
    setKey("");
    setSystem("");
    setHandoffNote("");
    setPrompt("");
    setImage("");
    setMessages([]);
    setPending("");
    setStreamText("");
    setReply(null);
    setRequestID("");
    setLatency(null);
    setError("");
  }
  async function attachImage(file?: File) {
    setError("");
    if (!file) return;
    if (!["image/png", "image/jpeg", "image/webp"].includes(file.type)) {
      setError("Attach a PNG, JPEG or WebP image.");
      return;
    }
    if (file.size > playgroundImageMaxBytes) {
      setError("Images are limited to 512 KiB.");
      return;
    }
    const bytes = new Uint8Array(await file.arrayBuffer());
    let binary = "";
    bytes.forEach((b) => (binary += String.fromCharCode(b)));
    setImage(`data:${file.type};base64,${btoa(binary)}`);
  }
  function changeDialect(value: Dialect) {
    setDialect(value);
    setAudioVoice("");
    changeModel(
      config.models.find(
        (m) =>
          !m.disabled &&
          (value === "chat"
            ? !m.capabilities?.length || m.capabilities.includes("chat")
            : m.capabilities?.includes(value)),
      )?.id ?? "",
    );
  }
  function changeModel(value: string) {
    setModel(value);
    dropCosts();
    dropAudio();
    setMessages([]);
    setReply(null);
    setRequestID("");
    setLatency(null);
    setError("");
  }
  const pendingCalls: ToolCall[] =
    messages.length && messages[messages.length - 1].toolCalls?.length
      ? messages[messages.length - 1].toolCalls!
      : [];
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!enabled || controller.current || !prompt.trim()) return;
    const draft: PlaygroundMessage = {
      role: "user",
      content: prompt.trim(),
      ...(image && imagesEnabled ? { image } : {}),
    };
    await run(messages, [draft], draft.content);
  }
  // sendToolResults answers the pending tool calls and asks the model again.
  async function sendToolResults(
    results: { call: ToolCall; content: string }[],
  ) {
    if (!enabled || controller.current) return;
    const turns: PlaygroundMessage[] = results.map((r) => ({
      role: "tool",
      content: r.content,
      toolCallID: r.call.id,
      toolName: r.call.name,
    }));
    await run(
      messages,
      turns,
      `Tool results: ${results.map((r) => r.call.name).join(", ")}`,
    );
  }
  async function run(
    history: PlaygroundMessage[],
    added: PlaygroundMessage[],
    pendingLabel: string,
  ) {
    if (!parameterResult.ok) {
      setError(parameterResult.error);
      return;
    }
    if (!toolResult.ok) {
      setError(toolResult.error);
      return;
    }
    if (
      offeredTools.length &&
      streaming &&
      streamingEnabled &&
      !streamContentOn
    ) {
      setError(
        "Tools are not streamed in this Playground. Uncheck Stream text response to use tools.",
      );
      return;
    }
    if (history.length + added.length + 1 > playgroundLimits.messages) {
      setError(
        "This session reached its message limit. Clear the session to continue.",
      );
      return;
    }
    const current = ++generation.current;
    const abort = new AbortController();
    controller.current = abort;
    const timeout = window.setTimeout(() => {
      if (generation.current === current) cancelRequest(true);
    }, playgroundLimits.timeoutMS);
    timeoutRef.current = timeout;
    const id = `playground-${crypto.randomUUID()}`;
    setPending(pendingLabel);
    setStreamText("");
    setError("");
    setReply(null);
    setRequestID(id);
    setLatency(null);
    setLastCost(null);
    const started = performance.now();
    const startedAt = Date.now();
    const streamed = streaming && streamingEnabled;
    try {
      // Vector-store context: a user message is searched first; a
      // tool-result turn keeps the context of the message it follows.
      let used = added[0]?.role === "user" ? null : context;
      if (
        optionsOn.enabled &&
        optionsOn.vectorStores &&
        options.vectorStore &&
        added[0]?.role === "user"
      ) {
        const hits = await searchVectorStore(
          credential.trim(),
          options.vectorStore.id,
          added[0].content,
          options.vectorResults,
          abort.signal,
        );
        if (
          !mounted.current ||
          generation.current !== current ||
          abort.signal.aborted
        )
          return;
        used = {
          store: options.vectorStore.name,
          hits,
          text: contextBlock(options.vectorStore.name, hits),
        };
      }
      setContext(used);
      const turn = {
        key: credential.trim(),
        model: model.trim(),
        messages: [...history, ...added],
        maxTokens,
        system: withContext(system, used?.text ?? ""),
        temperature,
        parameters: wireParameters,
        headers: optionHeaders,
        tools: offeredTools,
        toolChoice,
        streamContent: streamContentOn,
        requestID: id,
        signal: abort.signal,
        stream: streamed,
        onProgress: (text: string) => {
          if (
            mounted.current &&
            generation.current === current &&
            !abort.signal.aborted
          )
            setStreamText(text);
        },
      };
      const result =
        dialect === "chat"
          ? await sendPlaygroundChat({
              ...turn,
              ...(streamContentOn && audioVoice ? { audioVoice } : {}),
            })
          : await sendPlaygroundDialect(dialect, turn);
      if (
        !mounted.current ||
        generation.current !== current ||
        abort.signal.aborted
      )
        return;
      // Only completed text turns become conversation history. No partial answer
      // or late response may restore a cancelled/cleared session.
      if (result.toolsRequested || result.completed === false) {
        setReply(result);
        setRequestID(result.requestID);
        setLatency(Math.round(performance.now() - started));
        setError(
          result.completed === false
            ? `The provider ended with ${result.finishReason}. This incomplete turn was not added to conversation history.`
            : "The provider requested a tool. No tool was executed and this turn was not added to conversation history.",
        );
        return;
      }
      setMessages([
        ...history,
        ...added,
        {
          role: "assistant",
          content: result.content,
          ...(result.toolCalls?.length ? { toolCalls: result.toolCalls } : {}),
          ...(result.replay?.length ? { replay: result.replay } : {}),
          ...(result.audio?.wav.byteLength
            ? { audioURL: audioURL(result.audio.wav) }
            : {}),
          ...(streamContentOn && result.content
            ? (() => {
                const structured = checkStructured(
                  result.content,
                  (wireParameters as Record<string, unknown>).response_format,
                );
                return structured ? { structured } : {};
              })()
            : {}),
        },
      ]);
      if (costing.enabled) {
        const index = history.length + added.length;
        const lookup = new AbortController();
        costControllers.current.push(lookup);
        const pendingCost: PlaygroundCost = { state: "pending" };
        setCosts((all) => ({ ...all, [index]: pendingCost }));
        setLastCost(pendingCost);
        resolvePlaygroundCost({
          features: costing.features,
          canReadValuation: costing.canReadValuation,
          canReadRequests: costing.canReadRequests,
          details: costing.details,
          requestID: result.requestID,
          operation: dialect,
          model: valuationModel(config, model.trim()),
          startedAt,
          streamed,
          header: result.costHeader,
          inBand: result.costInBand,
          signal: lookup.signal,
        })
          .then((c) => {
            if (!mounted.current || lookup.signal.aborted) return;
            setCosts((all) => ({ ...all, [index]: c }));
            if (generation.current === current) setLastCost(c);
          })
          .catch(() => {});
      }
      if (added[0]?.role === "user") {
        setPrompt("");
        setImage("");
      }
      setReply(result);
      setRequestID(result.requestID);
      setLatency(Math.round(performance.now() - started));
    } catch (failure) {
      if (!mounted.current || generation.current !== current) return;
      setError(
        abort.signal.aborted
          ? "Request cancelled. The provider may already have processed tokens."
          : failure instanceof PlaygroundError
            ? failure.message
            : "The request could not be completed. Review the request ID in gateway logs.",
      );
    } finally {
      window.clearTimeout(timeout);
      if (timeoutRef.current === timeout) timeoutRef.current = null;
      if (mounted.current && generation.current === current) {
        controller.current = null;
        setPending("");
        setStreamText("");
      }
    }
  }

  return (
    <section className="playground-page">
      <header className="page-heading">
        <div>
          <span className="eyebrow">
            DEVELOPER /{" "}
            {isMedia || view === "compliance" || special
              ? view.toUpperCase()
              : "TEXT CHAT"}
          </span>
          <h1>Playground</h1>
          <p>
            Send an explicit test through your gateway and follow its request
            journey.
          </p>
        </div>
        <div className="identity-actions">
          {!isMedia && view !== "compliance" && (
            <button
              className="identity-button"
              type="button"
              aria-expanded={showCode}
              onClick={() => setShowCode((v) => !v)}
            >
              <Code2 size={15} /> {showCode ? "Hide code" : "Get code"}
            </button>
          )}
          <button
            className="identity-button"
            type="button"
            onClick={clearSession}
          >
            <Eraser size={15} /> Clear session
          </button>
        </div>
      </header>
      <div className="page-tabs" role="tablist" aria-label="Playground mode">
        {(
          [
            ["chat", "Chat"],
            ["compare", "Compare"],
            ...(variants ? [["variants", "Prompt variants"] as const] : []),
            ...media.map((m) => [m.id, m.label] as const),
            ...(decisions ? [["decisions", "Decisions"] as const] : []),
            ...(realtime.length ? [["realtime", "Realtime"] as const] : []),
            ...(compliance ? [["compliance", "Compliance"] as const] : []),
          ] as const
        ).map(([id, label]) => (
          <button
            key={id}
            role="tab"
            type="button"
            aria-selected={view === id}
            className={view === id ? "active" : ""}
            disabled={Boolean(pending)}
            onClick={() => setView(id)}
          >
            {label}
          </button>
        ))}
      </div>
      {handoffNote && (
        <div className="identity-message ok" role="status">
          {handoffNote}
        </div>
      )}
      {!enabled && !isMedia && view !== "compliance" && !special && (
        <div className="identity-warning" role="status">
          Playground or Chat Completions is disabled.
        </div>
      )}
      {view === "compliance" ? (
        <PlaygroundCompliance config={config} csrf={csrf} />
      ) : (
        <div className="playground-layout">
          <aside
            className="panel playground-controls"
            aria-label="Playground connection"
          >
            <div className="playground-section-title">
              <KeyRound size={17} />
              <h2>Gateway access</h2>
            </div>
            {sessionOn && (
              <>
                <label htmlFor="playground-access">Send with</label>
                <select
                  id="playground-access"
                  value={access}
                  disabled={Boolean(pending)}
                  onChange={(event) =>
                    setAccess(event.target.value as "key" | "session")
                  }
                >
                  <option value="session">My console session</option>
                  <option value="key">Typed key</option>
                </select>
              </>
            )}
            {useSession ? (
              <>
                <label htmlFor="playground-team">Team</label>
                {config.viewer_team_ids.length ? (
                  <select
                    id="playground-team"
                    value={sessionTeam}
                    disabled={Boolean(pending)}
                    onChange={(event) => setSessionTeam(event.target.value)}
                  >
                    {config.viewer_team_ids.map((id) => (
                      <option key={id}>{id}</option>
                    ))}
                  </select>
                ) : (
                  <input
                    id="playground-team"
                    autoComplete="off"
                    spellCheck={false}
                    maxLength={128}
                    value={sessionTeam}
                    disabled={Boolean(pending)}
                    onChange={(event) => setSessionTeam(event.target.value)}
                    placeholder="Team ID"
                  />
                )}
                <p className="muted">
                  Requests run as you in this team: its models, limits and
                  budgets apply, they are billed to it and labelled playground.
                  Realtime, prompts, tools and vector store context need a typed
                  key.
                </p>
              </>
            ) : (
              <>
                <label htmlFor="playground-key">Gateway inference key</label>
                <input
                  id="playground-key"
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  autoCapitalize="none"
                  maxLength={16384}
                  value={key}
                  disabled={Boolean(pending)}
                  onChange={(event) => setKey(event.target.value)}
                  placeholder="Paste a gateway key"
                />
                <p className="muted">
                  Use a gateway key with{" "}
                  {isMedia || special ? "access to this route" : "chat access"}{" "}
                  and an allowed model. Its traffic is the application's.
                </p>
              </>
            )}
            {isMedia || special ? (
              <div className="playground-security-note">
                <ShieldCheck size={17} />
                <span>
                  The key and results stay in this page’s memory. Requests run
                  only when you press Run; provider charges apply.
                </span>
              </div>
            ) : (
              <>
                {availableDialects.length > 1 && (
                  <>
                    <label htmlFor="playground-dialect">API</label>
                    <select
                      id="playground-dialect"
                      value={dialect}
                      disabled={Boolean(pending)}
                      onChange={(e) => changeDialect(e.target.value as Dialect)}
                    >
                      {availableDialects.map((d) => (
                        <option key={d.id} value={d.id}>
                          {d.label} ({d.path})
                        </option>
                      ))}
                    </select>
                  </>
                )}
                <label htmlFor="playground-model">Model alias</label>
                <input
                  id="playground-model"
                  list="playground-aliases"
                  maxLength={256}
                  value={model}
                  disabled={Boolean(pending)}
                  onChange={(event) => changeModel(event.target.value)}
                  placeholder="Enter an authorized alias"
                  autoComplete="off"
                />
                <datalist id="playground-aliases">
                  {aliases.map((alias) => (
                    <option key={alias.id} value={alias.id} />
                  ))}
                </datalist>
                <p className="muted">
                  Suggestions use your console inventory. The inference key and
                  team policy are checked by the gateway.
                </p>
                <label htmlFor="playground-max-tokens">
                  Maximum output tokens
                </label>
                <input
                  id="playground-max-tokens"
                  type="number"
                  min={16}
                  max={512}
                  step={1}
                  value={maxTokens}
                  disabled={Boolean(pending)}
                  onChange={(event) => setMaxTokens(Number(event.target.value))}
                />
                {optionsOn.enabled && (
                  <PlaygroundRequestOptions
                    available={optionsOn}
                    model={model}
                    gatewayKey={credential}
                    disabled={Boolean(pending)}
                    value={options}
                    onChange={setOptions}
                    session={sessionEpoch}
                  />
                )}
                {promptsOn && view !== "variants" && (
                  <PlaygroundPrompt
                    gatewayKey={credential}
                    disabled={Boolean(pending)}
                    session={sessionEpoch}
                    onLoad={(chat, ref) => {
                      if (chat.history.length + 2 > playgroundLimits.messages) {
                        setError(
                          "This prompt has more turns than a Playground session holds.",
                        );
                        return;
                      }
                      dropCosts();
                      dropAudio();
                      setSystem(chat.system);
                      setMessages(chat.history);
                      setPrompt(chat.prompt);
                      setReply(null);
                      setRequestID("");
                      setLatency(null);
                      setError("");
                      setPromptRef(ref);
                    }}
                  />
                )}
                <label htmlFor="playground-system">System prompt</label>
                <textarea
                  id="playground-system"
                  rows={3}
                  maxLength={playgroundLimits.promptCharacters}
                  value={system}
                  disabled={Boolean(pending)}
                  onChange={(event) => setSystem(event.target.value)}
                  placeholder="Optional instructions sent before the conversation"
                />
                <label htmlFor="playground-temperature">Temperature</label>
                <input
                  id="playground-temperature"
                  type="number"
                  min={0}
                  max={2}
                  step={0.1}
                  value={temperatureText}
                  disabled={Boolean(pending)}
                  onChange={(event) => setTemperatureText(event.target.value)}
                  placeholder="Provider default"
                />
                {parametersEnabled && (
                  <fieldset
                    className="playground-parameters"
                    disabled={Boolean(pending)}
                  >
                    <legend>Request parameters</legend>
                    <p className="muted">
                      Empty fields keep the provider default and are not sent.
                    </p>
                    <label htmlFor="playground-top-p">Top-p</label>
                    <input
                      id="playground-top-p"
                      type="number"
                      min={0}
                      max={1}
                      step={0.05}
                      value={parameters.topP}
                      onChange={(e) => setParameter({ topP: e.target.value })}
                      placeholder="Provider default"
                    />
                    <label htmlFor="playground-stop">
                      Stop sequences (one per line, up to{" "}
                      {parameterLimits.stopSequences})
                    </label>
                    <textarea
                      id="playground-stop"
                      rows={2}
                      value={parameters.stop}
                      onChange={(e) => setParameter({ stop: e.target.value })}
                    />
                    <label htmlFor="playground-seed">Seed</label>
                    <input
                      id="playground-seed"
                      inputMode="numeric"
                      value={parameters.seed}
                      maxLength={17}
                      onChange={(e) => setParameter({ seed: e.target.value })}
                      placeholder="Not sent"
                    />
                    <label htmlFor="playground-reasoning">
                      Reasoning effort
                    </label>
                    <select
                      id="playground-reasoning"
                      value={parameters.reasoningEffort}
                      onChange={(e) =>
                        setParameter({
                          reasoningEffort: e.target.value as ReasoningEffort,
                        })
                      }
                    >
                      <option value="">Provider default</option>
                      {reasoningEfforts.map((r) => (
                        <option key={r} value={r}>
                          {r}
                        </option>
                      ))}
                    </select>
                    <label htmlFor="playground-format">Response format</label>
                    <select
                      id="playground-format"
                      value={parameters.responseFormat}
                      onChange={(e) =>
                        setParameter({
                          responseFormat: e.target.value as ResponseFormatKind,
                        })
                      }
                    >
                      <option value="">Text (provider default)</option>
                      <option value="json_object">JSON object</option>
                      <option value="json_schema">JSON schema</option>
                    </select>
                    {parameters.responseFormat === "json_schema" && (
                      <>
                        <label htmlFor="playground-schema-name">
                          Schema name
                        </label>
                        <input
                          id="playground-schema-name"
                          maxLength={64}
                          value={parameters.schemaName}
                          onChange={(e) =>
                            setParameter({ schemaName: e.target.value })
                          }
                          placeholder="answer"
                        />
                        <label htmlFor="playground-schema">JSON schema</label>
                        <textarea
                          id="playground-schema"
                          rows={5}
                          spellCheck={false}
                          maxLength={parameterLimits.schemaCharacters}
                          value={parameters.schema}
                          onChange={(e) =>
                            setParameter({ schema: e.target.value })
                          }
                          placeholder='{"type": "object", "properties": {}}'
                        />
                      </>
                    )}
                    {!parameterResult.ok && (
                      <p className="form-error" role="status">
                        {parameterResult.error}
                      </p>
                    )}
                  </fieldset>
                )}
                {toolsOn.enabled && (
                  <PlaygroundToolsEditor
                    available={toolsOn}
                    gatewayKey={credential}
                    disabled={Boolean(pending)}
                    drafts={toolDrafts}
                    onDrafts={setToolDrafts}
                    choice={toolChoice}
                    onChoice={setToolChoice}
                    mcpTools={mcpTools}
                    onMcpTools={setMcpTools}
                    codeMode={codeMode}
                    onCodeMode={setCodeMode}
                    error={toolResult.ok ? "" : toolResult.error}
                    session={sessionEpoch}
                  />
                )}
                {streamContentOn && dialect === "chat" && (
                  <>
                    <label htmlFor="playground-voice">Spoken answer</label>
                    <select
                      id="playground-voice"
                      value={audioVoice}
                      disabled={Boolean(pending)}
                      onChange={(e) =>
                        setAudioVoice(e.target.value as AudioVoice | "")
                      }
                    >
                      <option value="">Text only</option>
                      {audioVoices.map((v) => (
                        <option key={v} value={v}>
                          Text and audio, voice {v}
                        </option>
                      ))}
                    </select>
                  </>
                )}
                {streamingEnabled && (
                  <div className="playground-stream-control">
                    <label htmlFor="playground-streaming">
                      <input
                        id="playground-streaming"
                        type="checkbox"
                        checked={streaming}
                        disabled={Boolean(pending)}
                        onChange={(event) => setStreaming(event.target.checked)}
                      />
                      Stream text response
                    </label>
                    <p className="muted">
                      Opt in to the OpenAI Chat SSE profile with final usage
                      requested. Your selected provider must support
                      stream_options.include_usage.
                      {streamContentOn &&
                        " Tool calls and audio are received in the stream too."}
                    </p>
                  </div>
                )}
                <div className="playground-security-note">
                  <ShieldCheck size={17} />
                  <span>
                    Key and conversation stay in this page’s memory. Clear the
                    session or leave this page to discard them.
                  </span>
                </div>
                <p className="muted">
                  Requests run only when you send. Provider charges and data
                  policies apply.{" "}
                  {toolsOn.enabled
                    ? "A tool runs only when you click Run."
                    : "This profile supports text chat and does not execute tools."}
                </p>
              </>
            )}
          </aside>
          {view === "realtime" ? (
            <PlaygroundRealtime
              aliases={realtime}
              gatewayKey={credential}
              session={sessionEpoch}
              showCode={showCode}
              onBusy={(busy) => setPending(busy ? "realtime" : "")}
            />
          ) : view === "decisions" ? (
            <PlaygroundDecisions
              config={config}
              gatewayKey={credential}
              showCode={showCode}
              session={sessionEpoch}
              onBusy={(busy) => setPending(busy ? "decisions" : "")}
            />
          ) : isMedia ? (
            <PlaygroundMedia
              config={config}
              mode={view}
              gatewayKey={credential}
              onBusy={(busy) => setPending(busy ? "media" : "")}
            />
          ) : view === "variants" ? (
            <PlaygroundVariants
              config={config}
              csrf={csrf}
              gatewayKey={credential}
              aliases={aliases.map((alias) => alias.id)}
              maxTokens={maxTokens}
              temperature={temperature}
              parameters={parameterResult}
              session={sessionEpoch}
              reopen={reopen}
              onBusy={onVariantsBusy}
              cost={costing}
              costModel={(alias) => valuationModel(config, alias)}
            />
          ) : view === "compare" ? (
            <PlaygroundCompare
              enabled={enabled}
              gatewayKey={credential}
              aliases={aliases.map((alias) => alias.id)}
              maxTokens={maxTokens}
              system={system}
              temperature={temperature}
              parameters={parameterResult}
              cost={costing}
              costModel={(alias) => valuationModel(config, alias)}
              multiTurn={Boolean(
                config.features.playground &&
                  config.features.playground_compare_turns,
              )}
              session={sessionEpoch}
            />
          ) : (
            <div className="panel playground-conversation">
              <div className="playground-section-title">
                <MessageSquare size={17} />
                <h2>Conversation</h2>
                <span className="muted">
                  {messages.length} / {playgroundLimits.messages} messages
                </span>
              </div>
              <div
                className="playground-messages"
                role="log"
                aria-label="Playground conversation"
                aria-live="polite"
              >
                {!messages.length && !pending && (
                  <div className="playground-empty">
                    <MessageSquare size={28} />
                    <strong>Start a small, deliberate test.</strong>
                    <p>
                      Choose an alias, supply a scoped gateway key and write a
                      message. Opening this page sends no inference request.
                    </p>
                  </div>
                )}
                {messages.map((message, index) => (
                  <article
                    className={`playground-message ${message.role}`}
                    key={index}
                  >
                    <strong>
                      {message.role === "user"
                        ? "You"
                        : message.role === "tool"
                          ? `Tool result · ${message.toolName ?? "tool"}`
                          : "Assistant"}
                    </strong>
                    {message.image && (
                      <img
                        className="playground-image"
                        src={message.image}
                        alt="Attached to this message"
                      />
                    )}
                    {message.structured ? (
                      <StructuredView check={message.structured} />
                    ) : (
                      message.content && <div>{message.content}</div>
                    )}
                    {message.audioURL && (
                      <audio
                        className="playground-audio"
                        controls
                        src={message.audioURL}
                        aria-label="Spoken answer"
                      />
                    )}
                    {message.toolCalls?.map((call) => (
                      <div className="playground-tool-request" key={call.id}>
                        Called <code>{call.name}</code>
                        <code>{call.arguments}</code>
                      </div>
                    ))}
                    {message.role === "assistant" && costing.enabled && (
                      <PlaygroundCostLabel cost={costs[index]} />
                    )}
                  </article>
                ))}
                {pending && (
                  <>
                    <article className="playground-message user">
                      <strong>You</strong>
                      <div>{pending}</div>
                    </article>
                    {streamText ? (
                      <article
                        className="playground-message assistant playground-partial"
                        aria-label="Streaming answer, not yet saved"
                      >
                        <strong>Assistant · Receiving, not yet saved</strong>
                        <div>{streamText}</div>
                      </article>
                    ) : (
                      <p className="playground-waiting" role="status">
                        Waiting for the provider…
                      </p>
                    )}
                  </>
                )}
              </div>
              {reply?.completed === false && !pending && (
                <article
                  className="playground-message assistant playground-partial"
                  aria-label="Incomplete answer, not saved"
                >
                  <strong>Assistant · Incomplete, not saved</strong>
                  <div>{reply.content}</div>
                </article>
              )}
              {pendingCalls.length > 0 && !pending && (
                <PlaygroundToolCalls
                  calls={pendingCalls}
                  tools={offeredTools}
                  gatewayKey={credential}
                  disabled={!enabled}
                  session={sessionEpoch}
                  onSend={(r) => void sendToolResults(r)}
                />
              )}
              {error && (
                <div className="form-error playground-error" role="alert">
                  {error}
                </div>
              )}
              <form onSubmit={submit} className="playground-composer">
                <label htmlFor="playground-prompt">Message</label>
                <textarea
                  id="playground-prompt"
                  value={prompt}
                  onChange={(event) => setPrompt(event.target.value)}
                  disabled={
                    !enabled || Boolean(pending) || pendingCalls.length > 0
                  }
                  maxLength={playgroundLimits.promptCharacters}
                  rows={4}
                  placeholder="Ask a short question…"
                  required
                />
                {imagesEnabled && (
                  <div className="playground-attach">
                    {image ? (
                      <>
                        <img
                          className="playground-image"
                          src={image}
                          alt="Image to send"
                        />
                        <button
                          type="button"
                          className="identity-link danger"
                          onClick={() => setImage("")}
                        >
                          Remove image
                        </button>
                      </>
                    ) : (
                      <label className="playground-attach-label">
                        Attach image (PNG, JPEG or WebP, up to 512 KiB; one per
                        session)
                        <input
                          type="file"
                          accept="image/png,image/jpeg,image/webp"
                          disabled={conversationHasImage || Boolean(pending)}
                          onChange={(event) =>
                            void attachImage(event.target.files?.[0])
                          }
                        />
                      </label>
                    )}
                  </div>
                )}
                <div className="playground-composer-actions">
                  <span className="muted">
                    {prompt.length} / {playgroundLimits.promptCharacters}{" "}
                    characters
                  </span>
                  {pending ? (
                    <button
                      key="cancel-request"
                      type="button"
                      className="identity-button"
                      onClick={(event) => {
                        event.preventDefault();
                        cancelRequest();
                      }}
                    >
                      <CircleStop size={15} /> Cancel request
                    </button>
                  ) : (
                    <button
                      key="send-request"
                      className="primary"
                      type="submit"
                      disabled={
                        !enabled ||
                        !credential.trim() ||
                        !model.trim() ||
                        !prompt.trim() ||
                        pendingCalls.length > 0
                      }
                    >
                      <ArrowUp size={15} /> Send message
                    </button>
                  )}
                </div>
              </form>
              {(requestID || reply) && (
                <footer
                  className="playground-metadata"
                  aria-label="Last request metadata"
                >
                  <div>
                    <span>Request ID</span>
                    <code>{requestID}</code>
                  </div>
                  {reply?.traceID && (
                    <div>
                      <span>Trace ID</span>
                      <code>{reply.traceID}</code>
                    </div>
                  )}
                  {reply && (
                    <>
                      <div>
                        <span>Reported model</span>
                        <code>{reply.model}</code>
                      </div>
                      <div>
                        <span>Reported tokens</span>
                        <strong>
                          Input {reply.inputTokens ?? "unavailable"} · Output{" "}
                          {reply.outputTokens ?? "unavailable"}
                        </strong>
                      </div>
                      <div>
                        <span>Elapsed in browser</span>
                        <strong>{latency} ms</strong>
                      </div>
                      {costing.enabled && lastCost && (
                        <div>
                          <span>Cost</span>
                          <PlaygroundCostLabel cost={lastCost} bare />
                        </div>
                      )}
                      {context && (
                        <div>
                          <span>Context</span>
                          <details className="playground-context">
                            <summary>
                              {context.hits.length} passages from{" "}
                              {context.store}
                            </summary>
                            {context.hits.map((h, i) => (
                              <p key={i}>
                                <strong>
                                  [{i + 1}] {h.filename} · {h.score}
                                </strong>{" "}
                                {h.text}
                              </p>
                            ))}
                          </details>
                        </div>
                      )}
                    </>
                  )}
                </footer>
              )}
              {(saveOn.prompt || saveOn.eval) &&
                (messages.length > 0 || Boolean(system.trim())) && (
                  <PlaygroundSave
                    available={saveOn}
                    csrf={csrf}
                    system={system}
                    history={messages}
                    prompt={prompt}
                    model={model}
                    disabled={Boolean(pending)}
                    session={sessionEpoch}
                  />
                )}
            </div>
          )}
        </div>
      )}
      {showCode && !isMedia && view !== "compliance" && !special && (
        <PlaygroundCode
          baseURL={window.location.origin + "/v1"}
          model={model}
          system={system}
          prompt={prompt}
          maxTokens={maxTokens}
          temperature={temperature}
          stream={streaming && streamingEnabled}
          parameters={wireParameters}
          history={messages}
          tools={offeredTools}
          toolChoice={toolChoice}
          dialect={dialect}
          promptRef={promptRef}
          headers={optionHeaders}
          vectorSearch={
            optionsOn.enabled && options.vectorStore
              ? { id: options.vectorStore.id, results: options.vectorResults }
              : null
          }
        />
      )}
    </section>
  );
}

// sessionPlaygroundAvailable: the session route needs the Playground and
// labelled traffic (evaluation_tracing), and a role that may send as a team.
export function sessionPlaygroundAvailable(config: Config): boolean {
  return (
    Boolean(config.features.playground) &&
    featureAvailable(config, "evaluation_tracing") &&
    !["viewer", "team_viewer"].includes(config.admin_role)
  );
}
