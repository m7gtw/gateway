import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  ArrowUp,
  CircleStop,
  Paperclip,
  Plus,
  Settings,
  MessageSquare,
} from "lucide-react";
import { api, can, type Config } from "./api";
import { fetchConnectionModels } from "./externalCatalog";
import type { CatalogModel } from "./catalogSnapshot";
import {
  PlaygroundError,
  playgroundImageMaxBytes,
  playgroundLimits,
  sendPlaygroundChat,
  type PlaygroundMessage,
  type PlaygroundReply,
} from "./playgroundClient";
import { PlaygroundTabs, type PlaygroundTab } from "./PlaygroundTabs";
import { PlaygroundTrace, type TraceSelection } from "./PlaygroundTrace";
import { PlaygroundCode } from "./PlaygroundCode";
import { PlaygroundCompare } from "./PlaygroundCompare";
import { enabledPlaygroundEndpoints } from "./PlaygroundEndpoints";
import {
  agentBuilderAvailable,
  PlaygroundAgentBuilder,
} from "./PlaygroundAgentBuilder";
import { PlaygroundCompliance } from "./PlaygroundCompliance";
import { PlaygroundDecisions } from "./PlaygroundDecisions";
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
import { sendPlaygroundDialect, type Dialect } from "./playgroundDialects";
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
import "./playground.css";
import { sessionCredential } from "./playgroundAuth";
import {
  playgroundDecisionTypes,
  readPlaygroundCatalog,
  supportsPlaygroundParameter,
  type PlaygroundCatalog,
  type PlaygroundModelOption,
} from "./playgroundCatalog";
import { PlaygroundTeamSetup } from "./PlaygroundTeamSetup";

type Mode =
  "chat" | "compare" | "decisions" | "prompts" | "compliance" | "builder";
const otherEndpointModels = "Choose a model from another endpoint…";

const suggestions = [
  "Explain a concept in plain language.",
  "Write a short welcome email.",
  "Give me three ideas for a weekend project.",
];

export type PlaygroundToolbar = (options?: {
  actions?: React.ReactNode;
  parameters?: React.ReactNode;
  requestOptions?: boolean;
  routing?: boolean;
}) => React.ReactNode;

export function PlaygroundPage({
  config,
  csrf = "",
  handoffOwner = null,
}: {
  config: Config;
  csrf?: string;
  handoffOwner?: PlaygroundHandoffOwner | null;
}) {
  // The published prompt revision loaded into this session.
  const promptsOn = promptsAvailable(config);
  const variants = variantsAvailable(config);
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
  const [key, setKey] = useState("");
  const [keyAlias, setKeyAlias] = useState("");
  const sessionOn = sessionPlaygroundAvailable(config);
  const [access, setAccess] = useState<"key" | "session">("session");
  const useSession = access === "session";
  const [sessionTeam, setSessionTeam] = useState("");
  const [providerChoice, setProvider] = useState("");
  const [typeChoice, setType] = useState("");
  const [workspace, setWorkspace] = useState<Mode | null>(null);
  const [modelChoice, setModel] = useState("");
  const [allEndpointModels, setAllEndpointModels] = useState(false);
  const catalogScope = JSON.stringify([
    csrf,
    config.version,
    config.admin_user_id,
    config.admin_role,
    config.admin_organization_id,
    config.viewer_team_ids,
    config.permissions,
  ]);
  const [catalogRevision, refreshCatalog] = useState(0);
  const [complianceAgent, setComplianceAgent] = useState("");
  const [catalog, setCatalog] = useState<{
    scope: string;
    requestedTeam: string;
    data?: PlaygroundCatalog;
    error?: string;
  }>();
  useEffect(() => {
    if (!sessionOn) return;
    const ctl = new AbortController();
    const query = new URLSearchParams();
    if (sessionTeam) query.set("team", sessionTeam);
    readPlaygroundCatalog(query, ctl.signal)
      .then((data) => {
        if (!ctl.signal.aborted)
          setCatalog({ scope: catalogScope, requestedTeam: sessionTeam, data });
      })
      .catch((err: Error) => {
        if (!ctl.signal.aborted)
          setCatalog((previous) => ({
            scope: catalogScope,
            requestedTeam: sessionTeam,
            data: previous?.scope === catalogScope ? previous.data : undefined,
            error: err.message,
          }));
      });
    return () => ctl.abort();
  }, [sessionOn, catalogScope, sessionTeam, catalogRevision]);
  const currentCatalog =
    sessionOn && catalog?.scope === catalogScope ? catalog : undefined;
  const teams = currentCatalog?.data?.teams ?? [];
  const readyCatalog =
    currentCatalog &&
    currentCatalog.requestedTeam === sessionTeam &&
    !currentCatalog.error
      ? currentCatalog.data
      : undefined;
  const team = readyCatalog?.policyRequired ? "" : (readyCatalog?.team ?? "");
  const credential = useSession
    ? team
      ? sessionCredential(team, csrf)
      : ""
    : key;
  const endpoints = enabledPlaygroundEndpoints(config);
  const decisionTypes = playgroundDecisionTypes(config);
  const types =
    workspace === "decisions" && decisionTypes.length
      ? decisionTypes
      : workspace === "compare" ||
          (workspace === "prompts" && (promptsOn || variants))
        ? endpoints.filter(({ id }) => id === "chat")
        : endpoints;
  const capability = (id: string) =>
    endpoints.find((endpoint) => endpoint.id === id)?.capability ?? id;
  const offers = (entry: PlaygroundModelOption, id: string) =>
    entry.capabilities.includes(capability(id));
  // Read-only sessions may still test a key against the inventory already
  // visible in their console configuration.
  const keyInventory: PlaygroundModelOption[] = !useSession
    ? config.models.flatMap((entry) => {
        const target = entry.targets?.[0];
        if (entry.disabled || !target || target.model === "*") return [];
        const videoJobsOff =
          !config.features.quota_video &&
          entry.targets?.some((candidate) =>
            config.providers?.some(
              (connection) =>
                connection.id === candidate.provider &&
                connection.protocol === "runway",
            ),
          );
        return [
          {
            alias: entry.id,
            model: target.model,
            provider: target.provider,
            protocol:
              config.providers?.find(
                (provider) => provider.id === target.provider,
              )?.protocol ?? "",
            image_edit_bytes: entry.max_request_body_mib
              ? entry.max_request_body_mib * (1 << 20)
              : undefined,
            interaction_background: entry.targets.length === 1,
            image_edit_mask: !entry.targets.some((t) =>
              config.providers?.some(
                (p) =>
                  p.id === t.provider &&
                  (p.preset === "volcengine" || p.preset === "byteplus"),
              ),
            ),
            capabilities: entry.capabilities?.length
              ? entry.capabilities.filter(
                  (id) => id !== "video" || !videoJobsOff,
                )
              : ["chat"],
          },
        ];
      })
    : [];
  const sessionModels = readyCatalog?.models ?? [];
  const sessionAliases = new Set(sessionModels.map((entry) => entry.alias));
  const targets: PlaygroundModelOption[] = (
    [
      ["a2a", readyCatalog?.agents],
      ["mcp_call", readyCatalog?.mcp_servers],
    ] as const
  ).flatMap(([kind, entries]) =>
    (entries ?? []).map((target) => ({
      alias: `@${kind}:${target.id}`,
      provider: `@${kind}`,
      model: target.name,
      protocol: kind,
      capabilities: [kind],
      target,
    })),
  );
  const inventory = [
    ...sessionModels,
    ...targets,
    ...keyInventory.filter((entry) => !sessionAliases.has(entry.alias)),
  ].filter(
    (entry) =>
      endpoints.some(({ capability }) =>
        entry.capabilities.includes(capability),
      ) || decisionTypes.some(({ id }) => entry.capabilities.includes(id)),
  );
  const workflowInventory = inventory.filter((entry) =>
    types.some(({ id }) => offers(entry, id)),
  );
  const providers = [
    ...new Set(workflowInventory.map((entry) => entry.provider)),
  ];
  const preferredProvider =
    workflowInventory.find((entry) => entry.alias === modelChoice)?.provider ??
    workflowInventory.find((entry) => offers(entry, typeChoice || "chat"))
      ?.provider;
  const provider = providers.includes(providerChoice)
    ? providerChoice
    : (preferredProvider ?? providers[0] ?? "");
  const configured = inventory.filter((entry) => entry.provider === provider);
  const needsDiscovery = Boolean(
    team && configured.some((entry) => entry.alias.endsWith("/*")),
  );
  const [discovery, setDiscovery] = useState<{
    scope: string;
    team: string;
    provider: string;
    models: PlaygroundModelOption[];
  }>();
  useEffect(() => {
    if (!needsDiscovery) return;
    const ctl = new AbortController();
    const query = new URLSearchParams({ team, discover_provider: provider });
    api<PlaygroundCatalog>(
      "/playground/catalog?" + query,
      { signal: ctl.signal },
      csrf,
    )
      .then(({ models }) => {
        if (!ctl.signal.aborted)
          setDiscovery({ scope: catalogScope, team, provider, models });
      })
      .catch(() => {
        if (!ctl.signal.aborted)
          setDiscovery({ scope: catalogScope, team, provider, models: [] });
      });
    return () => ctl.abort();
  }, [needsDiscovery, catalogScope, team, provider, csrf]);
  const discovered =
    needsDiscovery &&
    discovery &&
    discovery.scope === catalogScope &&
    discovery.team === team &&
    discovery.provider === provider
      ? discovery.models
      : undefined;
  const configuredAliases = new Set(configured.map((entry) => entry.alias));
  const providerModels = [
    ...configured,
    ...(discovered ?? []).filter(
      (entry) =>
        entry.provider === provider && !configuredAliases.has(entry.alias),
    ),
  ];
  const availableModels = [
    ...providerModels,
    ...workflowInventory.filter((entry) => entry.provider !== provider),
  ].filter((entry) => !entry.alias.endsWith("/*"));
  const availableTypes = types.filter(({ id }) =>
    availableModels.some((entry) => offers(entry, id)),
  );
  const providerTypes = availableTypes.filter(({ id }) =>
    availableModels.some(
      (entry) => entry.provider === provider && offers(entry, id),
    ),
  );
  const type =
    providerTypes.find(({ id }) => id === typeChoice)?.id ??
    providerTypes[0]?.id;
  const aliases = providerModels.filter(
    (entry) => type && offers(entry, type) && !entry.alias.endsWith("/*"),
  );
  const selectedAlias =
    aliases.find((entry) => entry.alias === modelChoice) ?? aliases[0];
  const [publishedParameters, setPublishedParameters] = useState<{
    scope: string;
    provider: string;
    models: CatalogModel[];
  }>();
  const canReadConnection = Boolean(
    provider &&
    can(config, "catalog:read") &&
    config.features.external_model_catalog &&
    config.features.provider_model_discovery &&
    config.providers?.some(
      (connection) => connection.id === provider && connection.model_listing,
    ),
  );
  useEffect(() => {
    if (!canReadConnection) return;
    const ctl = new AbortController();
    fetchConnectionModels(provider, ctl.signal)
      .then(({ models }) => {
        if (!ctl.signal.aborted)
          setPublishedParameters({ scope: catalogScope, provider, models });
      })
      .catch(() => {
        // Discovery is optional. The configured parameter policy still applies.
      });
    return () => ctl.abort();
  }, [canReadConnection, catalogScope, provider]);
  const published =
    canReadConnection &&
    publishedParameters &&
    publishedParameters.scope === catalogScope &&
    publishedParameters.provider === provider
      ? publishedParameters.models.find(
          (entry) =>
            entry.id === selectedAlias?.model && entry.active !== false,
        )
      : undefined;
  const manualKeyAlias = !useSession && !inventory.length;
  const selection: PlaygroundModelOption | undefined =
    selectedAlias && published?.parameters
      ? { ...selectedAlias, parameters: published.parameters }
      : (selectedAlias ??
        (manualKeyAlias && keyAlias.trim()
          ? {
              alias: keyAlias.trim(),
              provider: "",
              model: keyAlias.trim(),
              protocol: "",
              capabilities: ["chat"],
            }
          : undefined));
  const chatAliases = [
    ...new Set(
      [...inventory, ...(discovered ?? [])]
        .filter(
          (entry) =>
            entry.capabilities.includes("chat") && !entry.alias.endsWith("/*"),
        )
        .map((entry) => entry.alias),
    ),
  ];
  const model = selection?.alias ?? "";
  const endpoint = endpoints.find(({ id }) => id === type);
  const EndpointComposer = endpoint?.Composer;
  const optionHeaders =
    optionsOn.view && optionsOn.enabled
      ? requestHeaders(
          options.guardrails.filter((id) =>
            optionsOn.view?.guardrails.some(
              (guardrail) =>
                guardrail.id === id &&
                (!guardrail.models.length || guardrail.models.includes(model)),
            ),
          ),
          options.tags,
        )
      : {};
  const dialect: Dialect = endpoint?.dialect ?? "chat";
  const supports = (...names: string[]) =>
    supportsPlaygroundParameter(selection, ...names);
  const [prompt, setPrompt] = useState("");
  const [image, setImage] = useState("");
  const imagesEnabled =
    Boolean(config.features.playground_images) &&
    (!selection?.modalities?.length || selection.modalities.includes("image"));
  const [maxTokens, setMaxTokens] = useState(128);
  const maxTokensSupported =
    dialect === "messages" ||
    supports(
      dialect === "responses" ? "max_output_tokens" : "max_completion_tokens",
      "max_tokens",
    );
  const systemSupported = Boolean(
    selection &&
    !selection.drop?.some(
      (name) => name === "system" || name === "instructions",
    ),
  );
  // Prompt revisions side by side, and a trace's request
  // reopened there (#/playground?prompt=&revision=&request=).
  const [reopen] = useState(() =>
    variants ? parsePlaygroundHash(window.location.hash) : null,
  );
  // The link is read once: a reload or a restored tab does not read the
  // request's content again, and its ID leaves the address.
  useEffect(() => {
    if (reopen) {
      setWorkspace("prompts");
      setType("chat");
    }
    if (window.location.hash.startsWith("#/playground?"))
      window.history.replaceState(null, "", "#/playground");
  }, []);

  const decisionFormat =
    type === "decisions" || type === "gemini_decisions" || type === "systemone"
      ? type
      : undefined;
  const preferredMode = workspace ?? "chat";
  const parametersEnabled = Boolean(
    config.features.playground && config.features.playground_parameters,
  );
  const [parameters, setParameters] =
    useState<PlaygroundParameters>(emptyParameters);
  const setParameter = (patch: Partial<PlaygroundParameters>) =>
    setParameters((p) => ({ ...p, ...patch }));
  // Only fields the user set, and only while the flag is on.
  const parameterResult = parametersEnabled
    ? parameterBody({
        topP: supports("top_p") ? parameters.topP : "",
        stop:
          dialect !== "responses" && supports("stop", "stop_sequences")
            ? parameters.stop
            : "",
        seed: dialect === "chat" && supports("seed") ? parameters.seed : "",
        reasoningEffort:
          dialect !== "messages" && supports("reasoning_effort", "reasoning")
            ? parameters.reasoningEffort
            : "",
        responseFormat:
          dialect !== "messages" && supports("response_format", "text")
            ? parameters.responseFormat
            : "",
        schemaName: parameters.schemaName,
        schema: parameters.schema,
      })
    : ({ ok: true, body: {} } as const);
  const wireParameters = parameterResult.ok ? parameterResult.body : {};
  const costing = costLookupContext(config);
  // Tools: user functions, MCP tools of the key, code mode.
  const toolsOn = toolsAvailable(config);
  const [toolDrafts, setToolDrafts] = useState<ToolDraft[]>([]);
  const [toolChoice, setToolChoice] = useState<ToolChoice>("auto");
  const [mcpTools, setMcpTools] = useState<ToolSpec[]>([]);
  const [codeMode, setCodeMode] = useState(false);
  const modelTools = toolsOn.enabled && supports("tools", "tool_choice");
  const toolResult = modelTools
    ? toolSet(toolDrafts, [
        ...(toolsOn.mcp ? mcpTools : []),
        ...(toolsOn.codeMode && codeMode ? [codeModeTool] : []),
      ])
    : { ok: true as const, tools: [] as ToolSpec[] };
  const offeredTools = toolResult.ok ? toolResult.tools : [];
  // Costs of assistant messages, by their index in the conversation.
  const [costs, setCosts] = useState<Record<number, PlaygroundCost>>({});
  const [requestTraces, setRequestTraces] = useState<
    Record<number, TraceSelection & { context: typeof context }>
  >({});
  const [selectedTurn, setSelectedTurn] = useState<number | null>(null);
  const [modeTrace, setModeTrace] = useState<TraceSelection | null>(null);
  const costControllers = useRef<AbortController[]>([]);
  // Bumped on every session clear so child composers drop their own state.
  const [sessionEpoch, setSessionEpoch] = useState(0);
  const compliance =
    !!config.features.guardrails &&
    !!config.features.guardrail_compliance &&
    can(config, "guardrails:manage");
  const compareTurns = Boolean(config.features.playground_compare_turns);
  const modes: PlaygroundTab<Mode>[] = [
    { id: "chat", label: "Chat" },
    { id: "compare", label: "Compare" },
  ];
  if (decisionTypes.length) modes.push({ id: "decisions", label: "Decisions" });
  if (promptsOn || variants) modes.push({ id: "prompts", label: "Prompts" });
  if (compliance) modes.push({ id: "compliance", label: "Compliance" });
  if (sessionOn && useSession && agentBuilderAvailable(config))
    modes.push({ id: "builder", label: "Agent builder" });

  const view = modes.some(({ id }) => id === preferredMode)
    ? preferredMode
    : "chat";
  const messageComposer = view === "chat" && !EndpointComposer;
  const chatSettings =
    messageComposer || view === "compare" || view === "prompts";
  const [inspector, setInspector] = useState<"trace" | "code">("trace");
  const [codeHost, setCodeHost] = useState<HTMLDivElement | null>(null);
  const settingsMenu = useRef<HTMLDetailsElement>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);
  useEffect(() => {
    if (!settingsOpen) return;
    function close(event: PointerEvent | KeyboardEvent) {
      const menu = settingsMenu.current;
      if (!menu?.open) return;
      if (event instanceof KeyboardEvent) {
        if (
          event.key !== "Escape" ||
          event.defaultPrevented ||
          event.isComposing
        )
          return;
        menu.querySelector("summary")?.focus();
      } else if (menu.contains(event.target as Node)) {
        return;
      }
      setSettingsOpen(false);
    }
    document.addEventListener("pointerdown", close);
    document.addEventListener("keydown", close);
    return () => {
      document.removeEventListener("pointerdown", close);
      document.removeEventListener("keydown", close);
    };
  }, [settingsOpen]);
  const messageList = useRef<HTMLDivElement>(null);
  const promptInput = useRef<HTMLTextAreaElement>(null);
  const imageInput = useRef<HTMLInputElement>(null);
  const followMessages = useRef(true);
  const [system, setSystem] = useState("");
  // Empty = provider default; the field accepts 0–2.
  const [temperatureText, setTemperatureText] = useState("");
  const temperature =
    !supports("temperature") || temperatureText.trim() === ""
      ? null
      : Number(temperatureText);
  const [messages, setMessages] = useState<PlaygroundMessage[]>([]);
  const conversationHasImage = messages.some((m) => m.image);
  const endpointRun =
    view === "chat" && EndpointComposer && selection
      ? JSON.stringify([catalogScope, sessionEpoch, view, type, model])
      : "";
  const [endpointState, setEndpointState] = useState<{
    run: string;
    busy?: boolean;
    trace?: TraceSelection | null;
  }>();
  const activeEndpointState =
    endpointState?.run === endpointRun ? endpointState : undefined;
  const [requestPending, setPending] = useState("");
  const pending =
    requestPending || (activeEndpointState?.busy ? "endpoint" : "");
  function updateEndpointState(patch: {
    busy?: boolean;
    trace?: TraceSelection | null;
  }) {
    setEndpointState((previous) => ({
      ...(previous?.run === endpointRun ? previous : { run: endpointRun }),
      ...patch,
    }));
  }
  const onCompareBusy = useCallback(
    (busy: boolean) => setPending(busy ? "compare" : ""),
    [],
  );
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
  useEffect(() => {
    if (followMessages.current && messageList.current)
      messageList.current.scrollTop = messageList.current.scrollHeight;
  }, [messages, pending, streamText, reply]);
  const controller = useRef<AbortController | null>(null);
  const generation = useRef(0);
  // A conversation sent from a capture or review is read once.
  const [handoffNote, setHandoffNote] = useState("");
  const [handoffModel, setHandoffModel] = useState("");
  useEffect(() => {
    const h = takePlaygroundHandoff(handoffOwner);
    if (!h) return;
    setModel(h.model);
    setHandoffModel(h.model);
    setType("chat");
    setSystem(h.system);
    setMessages(h.messages);
    setPrompt(h.prompt);
    setWorkspace(null);
    setHandoffNote(`Loaded from ${h.source}`);
  }, []);
  const timeoutRef = useRef<number | null>(null);
  const mounted = useRef(true);
  const enabled = Boolean(
    config.features.playground &&
    config.features[config.inference_capability_flags[dialect] ?? ""] &&
    (sessionOn || !useSession),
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
    enabled &&
    supports("stream") &&
    Boolean(config.features.playground_streaming);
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
    config.admin_organization_id,
    [...(config.viewer_team_ids ?? [])].sort(),
    [...(config.permissions ?? [])].sort(),
  ]);
  const scopeRef = useRef(scope);
  useEffect(() => {
    if (scopeRef.current !== scope) {
      scopeRef.current = scope;
      setSessionTeam("");
      setAccess("session");
      clearSession();
    }
  }, [scope]);
  useEffect(() => {
    if (!config.features.playground) clearSession();
    else if (
      streaming &&
      !config.features.playground_streaming &&
      controller.current
    )
      cancelRequest();
    if (!config.features.playground_streaming) setStreaming(false);
  }, [
    config.features.playground,
    config.features.playground_streaming,
    streaming,
  ]);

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
    setRequestTraces({});
    setSelectedTurn(null);
    setModeTrace(null);
    setEndpointState(undefined);
  }
  function clearSession() {
    generation.current++;
    controller.current?.abort();
    controller.current = null;
    dropCosts();
    setParameters(emptyParameters);
    setInspector("trace");
    followMessages.current = true;
    // This is also called by the key toggle inside Settings.
    if (!settingsMenu.current?.matches(":focus-within")) setSettingsOpen(false);
    setToolDrafts([]);
    setToolChoice("auto");
    setMcpTools([]);
    setCodeMode(false);
    setAudioVoice("");
    dropAudio();
    setPromptRef(null);
    setOptions(emptyRequestOptions);
    setContext(null);
    setSessionEpoch((n) => n + 1);
    setComplianceAgent("");
    if (timeoutRef.current !== null) window.clearTimeout(timeoutRef.current);
    timeoutRef.current = null;
    setKey("");
    setKeyAlias("");
    setTemperatureText("");
    setStreaming(false);
    setSystem("");
    setHandoffNote("");
    setHandoffModel("");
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
    const current = generation.current;
    if (!["image/png", "image/jpeg", "image/webp"].includes(file.type)) {
      setError("Attach a PNG, JPEG or WebP image.");
      return;
    }
    if (file.size > playgroundImageMaxBytes) {
      setError("Images are limited to 512 KiB.");
      return;
    }
    let bytes: Uint8Array;
    try {
      bytes = new Uint8Array(await file.arrayBuffer());
    } catch {
      if (generation.current === current)
        setError("The image could not be read.");
      return;
    }
    if (generation.current !== current || !mounted.current) return;
    let binary = "";
    bytes.forEach((b) => (binary += String.fromCharCode(b)));
    setImage(`data:${file.type};base64,${btoa(binary)}`);
  }
  function resetConversation() {
    generation.current++;
    followMessages.current = true;
    dropCosts();
    dropAudio();
    setMessages([]);
    setContext(null);
    setReply(null);
    setRequestID("");
    setLatency(null);
    setError("");
  }
  function changeModel(value: string) {
    setModel(value);
    setAllEndpointModels(false);
    setHandoffModel("");
    resetConversation();
    setImage("");
  }
  function changeTeam(value: string) {
    clearSession();
    setAccess("session");
    setSessionTeam(value);
    setProvider("");
    setModel("");
  }
  const handoffNeedsModel = Boolean(handoffModel && model !== handoffModel);
  const pendingCalls: ToolCall[] =
    messages.length && messages[messages.length - 1].toolCalls?.length
      ? messages[messages.length - 1].toolCalls!
      : [];
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (
      !enabled ||
      handoffNeedsModel ||
      controller.current ||
      !credential.trim() ||
      !model.trim() ||
      !prompt.trim() ||
      pendingCalls.length > 0
    )
      return;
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
    setSelectedTurn(null);
    followMessages.current = true;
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
        maxTokens: maxTokensSupported ? maxTokens : undefined,
        system: systemSupported ? withContext(system, used?.text ?? "") : "",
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
              ...(streamContentOn &&
              audioVoice &&
              supports("audio", "modalities")
                ? { audioVoice }
                : {}),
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
      const index = history.length + added.length;
      setRequestTraces((all) => ({
        ...all,
        [index]: {
          requestID: result.requestID,
          traceID: result.traceID,
          model: result.model,
          inputTokens: result.inputTokens,
          outputTokens: result.outputTokens,
          elapsed: Math.round(performance.now() - started),
          context: used,
        },
      }));
      if (costing.enabled) {
        const lookup = new AbortController();
        costControllers.current.push(lookup);
        const pendingCost: PlaygroundCost = { state: "pending" };
        setCosts((all) => ({ ...all, [index]: pendingCost }));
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
          costState: result.costState,
          inBand: result.costInBand,
          signal: lookup.signal,
        })
          .then((c) => {
            if (!mounted.current || lookup.signal.aborted) return;
            setCosts((all) => ({ ...all, [index]: c }));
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

  function changeMode(next: Mode) {
    if (next === view) return;
    resetConversation();
    setPending("");
    setImage("");
    setHandoffModel("");
    setWorkspace(next);
    setComplianceAgent("");
    if (next === "compliance" || next === "builder") return;
    const choices =
      next === "decisions"
        ? decisionTypes
        : next === "chat"
          ? endpoints
          : endpoints.filter(({ id }) => id === "chat");
    const candidates = [...providerModels, ...inventory];
    const choice = choices.find(({ id }) =>
      candidates.some((entry) => offers(entry, id)),
    );
    const available =
      choice && candidates.find((entry) => offers(entry, choice.id));
    setProvider(available?.provider ?? "");
    setType(choice?.id ?? "");
    setModel("");
    setAllEndpointModels(false);
  }

  function changeEndpoint(id: string) {
    const next =
      availableModels.find(
        (entry) => entry.provider === provider && offers(entry, id),
      ) ?? availableModels.find((entry) => offers(entry, id));
    if (!next) return;
    setProvider(next.provider);
    setType(id);
    changeModel(
      selectedAlias && offers(selectedAlias, id)
        ? selectedAlias.alias
        : next.alias,
    );
  }

  const otherModels =
    view === "chat" && !endpoint?.target
      ? availableModels.filter(
          (entry) =>
            !entry.target &&
            types.some(({ id }) => offers(entry, id)) &&
            (!type || !offers(entry, type)),
        )
      : [];
  function chooseModel(value: string) {
    if (value === otherEndpointModels) {
      setAllEndpointModels(!allEndpointModels);
      return;
    }
    const next = availableModels.find(({ alias }) => alias === value);
    if (next) {
      setProvider(next.provider);
      if (!type || !offers(next, type))
        setType(types.find(({ id }) => offers(next, id))?.id ?? "");
    }
    changeModel(value);
  }

  const teamPicker = teams.length > 1 && (
    <select
      aria-label="Team"
      value={sessionTeam || currentCatalog?.data?.team || ""}
      title={teams.find(({ id }) => id === (sessionTeam || team))?.name}
      disabled={Boolean(pending)}
      onChange={(event) => changeTeam(event.target.value)}
    >
      {teams.map(({ id, name }) => (
        <option key={id} value={id}>
          {name}
        </option>
      ))}
    </select>
  );

  const targetLabel =
    endpoint?.target === "agent"
      ? "Agent"
      : endpoint?.target === "server"
        ? "MCP server"
        : "Model";
  const routing = (
    <div className="playground-routing" aria-label="Playground routing">
      {!endpoint?.target && (
        <label>
          Provider
          <select
            aria-label="Provider"
            value={provider}
            title={provider}
            disabled={Boolean(pending) || !providers.length}
            onChange={(event) => {
              setProvider(event.target.value);
              setType("");
              changeModel("");
            }}
          >
            {!providers.length && <option value="">No provider</option>}
            {providers
              .filter((id) => !id.startsWith("@"))
              .map((id) => (
                <option key={id}>{id}</option>
              ))}
          </select>
        </label>
      )}
      <label>
        {targetLabel}
        <select
          aria-label={targetLabel}
          id="playground-model"
          value={handoffNeedsModel ? "" : (selectedAlias?.alias ?? "")}
          title={
            !handoffNeedsModel && selectedAlias
              ? `${selectedAlias.model} · Alias: ${selectedAlias.alias}`
              : undefined
          }
          disabled={
            Boolean(pending) || (!aliases.length && !otherModels.length)
          }
          onChange={(event) => chooseModel(event.target.value)}
        >
          {(handoffNeedsModel || !aliases.length) && (
            <option value="">
              {aliases.length
                ? "Choose a model"
                : needsDiscovery && !discovered
                  ? "Loading models…"
                  : "No model"}
            </option>
          )}
          {aliases.map(({ alias, model: name }) => (
            <option key={alias} value={alias} title={alias} data-endpoint-model>
              {name}
            </option>
          ))}
          {otherModels.length > 0 && (
            <option value={otherEndpointModels}>
              {allEndpointModels
                ? "Show only matching models"
                : otherEndpointModels}
            </option>
          )}
          {allEndpointModels && otherModels.length > 0 && (
            <optgroup label="Other models">
              {otherModels.map(({ alias, model: name }) => (
                <option key={alias} value={alias} title={alias}>
                  {name}
                </option>
              ))}
            </optgroup>
          )}
        </select>
      </label>
      {(view === "chat" || view === "decisions") && (
        <label>
          {view === "chat" ? "Endpoint" : "Type"}
          <select
            aria-label={view === "chat" ? "Endpoint" : "Type"}
            value={type ?? ""}
            title={endpoint?.path}
            disabled={Boolean(pending) || !availableTypes.length}
            onChange={(event) => changeEndpoint(event.target.value)}
          >
            {!type && (
              <option value="">
                {manualKeyAlias ? "Chat Completions" : "No endpoint"}
              </option>
            )}
            {availableTypes.map(({ id, label }) => (
              <option
                key={id}
                value={id}
                title={endpoints.find((item) => item.id === id)?.path}
              >
                {label}
              </option>
            ))}
          </select>
        </label>
      )}
    </div>
  );

  const settings = (
    modeParameters?: React.ReactNode,
    allowRequestOptions = chatSettings,
  ) => (
    <details
      className="playground-settings"
      ref={settingsMenu}
      open={settingsOpen}
      onToggle={(event) => setSettingsOpen(event.currentTarget.open)}
      onKeyDown={(event) => {
        if (event.key === "Enter" && event.target instanceof HTMLInputElement)
          event.preventDefault();
      }}
    >
      <summary className="identity-button">
        <Settings size={14} /> Settings
      </summary>
      <div className="panel playground-controls">
        {modeParameters}
        {chatSettings && selection && (
          <>
            {maxTokensSupported && (
              <>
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
              </>
            )}
            {systemSupported && (
              <>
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
              </>
            )}
            {supports("temperature") && (
              <>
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
              </>
            )}
            {streamingEnabled && (
              <div className="playground-stream-control">
                <div className="heading-with-help">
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
                  <Help>
                    Opt in to the OpenAI Chat SSE profile with final usage
                    requested. Your selected provider must support
                    stream_options.include_usage.
                    {streamContentOn &&
                      " Tool calls and audio are received in the stream too."}
                  </Help>
                </div>
              </div>
            )}
          </>
        )}
        <More summary="More">
          <div className="playground-extra">
            {allowRequestOptions && selection && optionsOn.enabled && (
              <PlaygroundRequestOptions
                available={{
                  ...optionsOn,
                  vectorStores: chatSettings && optionsOn.vectorStores,
                }}
                model={model}
                gatewayKey={credential}
                disabled={Boolean(pending)}
                value={options}
                onChange={setOptions}
                session={sessionEpoch}
              />
            )}
            {chatSettings && selection && (
              <>
                {parametersEnabled && (
                  <fieldset
                    className="playground-parameters"
                    disabled={Boolean(pending)}
                  >
                    <legend aria-label="Request parameters">
                      Request parameters
                      <Help>
                        Empty fields keep the provider default and are not sent.
                      </Help>
                    </legend>

                    {supports("top_p") && (
                      <>
                        <label htmlFor="playground-top-p">Top-p</label>
                        <input
                          id="playground-top-p"
                          type="number"
                          min={0}
                          max={1}
                          step={0.05}
                          value={parameters.topP}
                          onChange={(e) =>
                            setParameter({ topP: e.target.value })
                          }
                          placeholder="Provider default"
                        />
                      </>
                    )}
                    {dialect !== "responses" &&
                      supports("stop", "stop_sequences") && (
                        <>
                          <label htmlFor="playground-stop">
                            Stop sequences (one per line, up to{" "}
                            {parameterLimits.stopSequences})
                          </label>
                          <textarea
                            id="playground-stop"
                            rows={2}
                            value={parameters.stop}
                            onChange={(e) =>
                              setParameter({ stop: e.target.value })
                            }
                          />
                        </>
                      )}
                    {dialect === "chat" && supports("seed") && (
                      <>
                        <label htmlFor="playground-seed">Seed</label>
                        <input
                          id="playground-seed"
                          inputMode="numeric"
                          value={parameters.seed}
                          maxLength={17}
                          onChange={(e) =>
                            setParameter({ seed: e.target.value })
                          }
                          placeholder="Not sent"
                        />
                      </>
                    )}
                    {dialect !== "messages" &&
                      supports("reasoning_effort", "reasoning") && (
                        <>
                          <label htmlFor="playground-reasoning">
                            Reasoning effort
                          </label>
                          <select
                            id="playground-reasoning"
                            value={parameters.reasoningEffort}
                            onChange={(e) =>
                              setParameter({
                                reasoningEffort: e.target
                                  .value as ReasoningEffort,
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
                        </>
                      )}
                    {dialect !== "messages" &&
                      supports("response_format", "text") && (
                        <>
                          <label htmlFor="playground-format">
                            Response format
                          </label>
                          <select
                            id="playground-format"
                            value={parameters.responseFormat}
                            onChange={(e) =>
                              setParameter({
                                responseFormat: e.target
                                  .value as ResponseFormatKind,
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
                              <label htmlFor="playground-schema">
                                JSON schema
                              </label>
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
                        </>
                      )}
                    {!parameterResult.ok && (
                      <p className="form-error" role="status">
                        {parameterResult.error}
                      </p>
                    )}
                  </fieldset>
                )}
                {modelTools && (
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
                {streamContentOn &&
                  dialect === "chat" &&
                  supports("audio", "modalities") && (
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
              </>
            )}
          </div>
        </More>
        <label className="playground-check">
          <input
            type="checkbox"
            checked={!useSession}
            disabled={Boolean(pending)}
            onChange={(event) => {
              clearSession();
              setSettingsOpen(true);
              setAccess(event.target.checked ? "key" : "session");
            }}
          />
          Test with a specific key
        </label>
        {!useSession && (
          <label>
            Gateway inference key
            <input
              id="playground-key"
              type="password"
              autoComplete="off"
              spellCheck={false}
              maxLength={16384}
              value={key}
              disabled={Boolean(pending)}
              onChange={(event) => setKey(event.target.value)}
            />
          </label>
        )}
        {manualKeyAlias && (
          <label>
            Model alias
            <input
              autoComplete="off"
              value={keyAlias}
              maxLength={256}
              disabled={Boolean(pending)}
              onChange={(event) => {
                setKeyAlias(event.target.value);
                resetConversation();
              }}
            />
          </label>
        )}
      </div>
    </details>
  );

  const toolbar: PlaygroundToolbar = ({
    actions,
    parameters,
    requestOptions: allowRequestOptions,
    routing: includeRouting = true,
  } = {}) => {
    return (
      <div className="playground-toolbar">
        {includeRouting && routing}
        <div className="playground-toolbar-actions">
          {teamPicker}
          {settings(parameters, allowRequestOptions)}
          {actions}
        </div>
      </div>
    );
  };

  const inspected = messageComposer
    ? ((selectedTurn === null ? null : requestTraces[selectedTurn]) ??
      (requestID ? { ...reply, requestID, elapsed: latency } : null))
    : endpointRun
      ? (activeEndpointState?.trace ?? null)
      : modeTrace;
  const costIndex = selectedTurn ?? messages.length - 1;
  const inspectedCost = messageComposer
    ? inspected?.requestID === requestTraces[costIndex]?.requestID
      ? costs[costIndex]
      : undefined
    : inspected?.cost;
  const catalogError =
    useSession && currentCatalog?.requestedTeam === sessionTeam
      ? currentCatalog?.error
      : undefined;
  const needsProvider =
    !targets.length &&
    !config.providers?.length &&
    config.features.provider_catalog &&
    config.features.provider_management &&
    can(config, "providers:manage");
  const needsAlias =
    !inventory.length &&
    !config.models.length &&
    config.features.admin_model_editor &&
    can(config, "models:manage");

  return (
    <section className="playground-page">
      <header className="page-heading">
        <PageTitle title="Playground">
          Session requests use the selected team’s policy and budget. Models
          follow the routing policy of their alias.
        </PageTitle>
        <button
          className="identity-button"
          type="button"
          onClick={clearSession}
        >
          <Plus size={15} /> New chat
        </button>
      </header>
      <PlaygroundTabs
        id="playground-mode"
        label="Playground mode"
        tabs={modes}
        value={view}
        onChange={changeMode}
        disabled={Boolean(pending) && endpoint?.inputKind !== "realtime-mic"}
        panel="playground-workspace"
      />
      {(view === "compare" || view === "prompts") && (
        <datalist id="playground-aliases">
          {chatAliases.map((alias) => (
            <option key={alias} value={alias} />
          ))}
        </datalist>
      )}
      {useSession &&
      readyCatalog &&
      (readyCatalog.policyRequired || !readyCatalog.teams.length) ? (
        <PlaygroundTeamSetup catalog={readyCatalog} config={config} />
      ) : needsProvider || needsAlias ? (
        <p className="muted playground-status">
          No model aliases configured.{" "}
          <a href={needsProvider ? "#/providers" : "#/models"}>
            {needsProvider ? "Add a provider" : "Add a model alias"}
          </a>
        </p>
      ) : catalogError ? (
        <div
          className="form-error playground-error"
          role="alert"
          title={catalogError}
        >
          {catalogError}
        </div>
      ) : sessionOn && useSession && !readyCatalog ? (
        <p role="status" className="muted playground-status">
          Loading Playground models…
        </p>
      ) : useSession && readyCatalog && !inventory.length ? (
        <p role="status" className="muted playground-status">
          No Playground models are available to this team.
        </p>
      ) : !sessionOn && useSession ? (
        <p role="status" className="muted playground-status">
          Open Settings to test with a specific key.
        </p>
      ) : null}
      {view === "prompts" && error && (
        <div className="form-error playground-error" role="alert" title={error}>
          {error}
        </div>
      )}
      {handoffNote && (
        <div className="identity-message ok" role="status">
          {handoffNote}
          {handoffNeedsModel &&
            readyCatalog &&
            " · Choose an available model before sending."}
        </div>
      )}
      {messageComposer && promptRef && (
        <p className="muted" role="status">
          Loaded {promptRef.id} revision {promptRef.revision}.
        </p>
      )}
      <div className="playground-layout">
        <div
          className="playground-workspace"
          data-layout-panel
          id="playground-workspace"
          role="tabpanel"
          aria-labelledby={`playground-mode-${view}`}
        >
          {view === "builder" ? (
            <div className="playground-mode-stack">
              {toolbar({ routing: false })}
              <PlaygroundAgentBuilder
                key={JSON.stringify([catalogScope, sessionEpoch, team])}
                config={config}
                csrf={csrf}
                team={team}
                credential={credential}
                aliases={chatAliases}
                servers={toolsOn.mcp ? (readyCatalog?.mcp_servers ?? []) : []}
                onBusy={(busy) => setPending(busy ? "builder" : "")}
                onSaved={() => refreshCatalog((n) => n + 1)}
                onChat={(agent, tools) => {
                  changeMode("chat");
                  setProvider(agent.targets[0]?.provider ?? "");
                  setType("chat");
                  setModel(agent.id);
                  setHandoffModel(agent.id);
                  setSystem("");
                  setToolDrafts([]);
                  setMcpTools(tools);
                }}
                onCompliance={
                  compliance
                    ? (alias) => {
                        changeMode("compliance");
                        setComplianceAgent(alias);
                      }
                    : undefined
                }
              />
            </div>
          ) : view === "compliance" ? (
            <div className="playground-mode-stack">
              {toolbar({ routing: false })}
              <PlaygroundCompliance
                key={JSON.stringify([
                  sessionEpoch,
                  complianceAgent,
                  team,
                  catalogScope,
                ])}
                config={config}
                csrf={csrf}
                agent={
                  complianceAgent &&
                  useSession &&
                  team &&
                  config.features.playground_agent_builder
                    ? { alias: complianceAgent, credential }
                    : undefined
                }
              />
            </div>
          ) : view === "decisions" && decisionFormat && selection ? (
            <PlaygroundDecisions
              toolbar={toolbar}
              onTrace={setModeTrace}
              config={config}
              model={model}
              format={decisionFormat}
              key={JSON.stringify([sessionEpoch, type, model])}
              gatewayKey={credential}
              codeHost={inspector === "code" ? codeHost : null}
              session={sessionEpoch}
              onBusy={(busy) => setPending(busy ? "decisions" : "")}
            />
          ) : view === "chat" && EndpointComposer && selection ? (
            <EndpointComposer
              key={endpointRun}
              toolbar={toolbar}
              onTrace={(trace) => updateEndpointState({ trace })}
              config={config}
              selection={selection}
              gatewayKey={credential}
              useSession={useSession}
              requestHeaders={optionHeaders}
              session={sessionEpoch}
              codeHost={inspector === "code" ? codeHost : null}
              onBusy={(busy) => updateEndpointState({ busy })}
            />
          ) : view === "prompts" ? (
            <div className="playground-mode-stack">
              {toolbar()}
              {promptsOn && (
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
                    changeMode("chat");
                    setInspector("trace");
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
              {variants && (
                <More
                  summary="Compare prompt revisions"
                  defaultOpen={Boolean(reopen) || !promptsOn}
                >
                  <PlaygroundVariants
                    config={config}
                    csrf={csrf}
                    gatewayKey={credential}
                    aliases={chatAliases}
                    maxTokens={maxTokens}
                    temperature={temperature}
                    parameters={parameterResult}
                    session={sessionEpoch}
                    reopen={reopen}
                    onBusy={onVariantsBusy}
                    cost={costing}
                    costModel={(alias) => valuationModel(config, alias)}
                    onTrace={setModeTrace}
                    onInspect={() => setInspector("trace")}
                    codeHost={inspector === "code" ? codeHost : null}
                  />
                </More>
              )}
            </div>
          ) : view === "compare" ? (
            <PlaygroundCompare
              key={sessionEpoch}
              enabled={enabled}
              gatewayKey={credential}
              aliases={chatAliases}
              maxTokens={maxTokens}
              system={system}
              temperature={temperature}
              parameters={parameterResult}
              cost={costing}
              costModel={(alias) => valuationModel(config, alias)}
              multiTurn={compareTurns}
              session={sessionEpoch}
              onTrace={setModeTrace}
              onInspect={() => setInspector("trace")}
              onBusy={onCompareBusy}
              codeHost={inspector === "code" ? codeHost : null}
              toolbar={toolbar}
            />
          ) : view === "decisions" ? (
            <div className="panel playground-conversation">
              <p>No models are available for this mode.</p>
              {toolbar()}
            </div>
          ) : (
            <div className="panel playground-conversation playground-chat">
              <div
                className="playground-messages"
                ref={messageList}
                tabIndex={0}
                onScroll={(event) => {
                  const list = event.currentTarget;
                  followMessages.current =
                    list.scrollHeight - list.scrollTop - list.clientHeight < 32;
                }}
                role="log"
                aria-label="Playground conversation"
                aria-live="polite"
              >
                {!messages.length && !pending && (
                  <div className="playground-empty">
                    <MessageSquare size={26} aria-hidden="true" />
                    <h2>Send a test request</h2>
                    <p>
                      Choose a model and write a message to see how it responds.
                    </p>
                    <div className="playground-suggestions">
                      {suggestions.map((suggestion) => (
                        <button
                          key={suggestion}
                          className="identity-button"
                          type="button"
                          onClick={() => {
                            setPrompt(suggestion);
                            promptInput.current?.focus();
                          }}
                        >
                          {suggestion}
                        </button>
                      ))}
                    </div>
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
                    {requestTraces[index] && (
                      <button
                        className="identity-button playground-inspect-reply"
                        type="button"
                        aria-pressed={
                          inspector === "trace" &&
                          inspected?.requestID ===
                            requestTraces[index].requestID
                        }
                        onClick={() => {
                          setSelectedTurn(index);
                          setInspector("trace");
                        }}
                      >
                        Inspect reply
                      </button>
                    )}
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
              </div>
              {error && (
                <div
                  className="form-error playground-error"
                  role="alert"
                  title={error}
                >
                  {error}
                </div>
              )}
              <form
                onSubmit={submit}
                className="playground-composer"
                noValidate
              >
                <textarea
                  id="playground-prompt"
                  ref={promptInput}
                  aria-label="Message"
                  value={prompt}
                  onChange={(event) => setPrompt(event.target.value)}
                  disabled={
                    !enabled || Boolean(pending) || pendingCalls.length > 0
                  }
                  maxLength={playgroundLimits.promptCharacters}
                  rows={2}
                  placeholder="Write a message…"
                  required
                />
                {imagesEnabled && image && (
                  <div className="playground-attach">
                    <img
                      className="playground-image"
                      src={image}
                      alt="Image to send"
                    />
                    <button
                      type="button"
                      className="identity-link danger"
                      disabled={Boolean(pending)}
                      onClick={() => setImage("")}
                    >
                      Remove image
                    </button>
                  </div>
                )}
                {toolbar({
                  actions: (
                    <>
                      {imagesEnabled && (
                        <>
                          <input
                            ref={imageInput}
                            type="file"
                            aria-label="Attach image"
                            accept="image/png,image/jpeg,image/webp"
                            hidden
                            onChange={(event) => {
                              void attachImage(event.target.files?.[0]);
                              event.target.value = "";
                            }}
                          />
                          <button
                            type="button"
                            className="identity-button playground-icon-button"
                            aria-label="Attach image"
                            title="Attach a PNG, JPEG or WebP image (up to 512 KiB)"
                            disabled={
                              conversationHasImage ||
                              Boolean(pending) ||
                              Boolean(image)
                            }
                            onClick={() => imageInput.current?.click()}
                          >
                            <Paperclip size={15} />
                          </button>
                        </>
                      )}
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
                          className="primary playground-icon-button"
                          title="Send message"
                          type="submit"
                          disabled={
                            !enabled ||
                            handoffNeedsModel ||
                            !credential.trim() ||
                            !model.trim() ||
                            !prompt.trim() ||
                            pendingCalls.length > 0
                          }
                        >
                          <ArrowUp size={17} />
                          <span className="playground-sr-only">
                            Send message
                          </span>
                        </button>
                      )}
                    </>
                  ),
                })}
              </form>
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
        <aside
          className="panel playground-inspector"
          data-inspector={inspector}
          aria-label="Request inspector"
        >
          <PlaygroundTabs
            id="playground-inspector"
            label="Inspector"
            tabs={[
              { id: "trace", label: "Trace" },
              { id: "code", label: "Code" },
            ]}
            value={inspector}
            onChange={setInspector}
            panel="playground-inspector-content"
          />
          <div
            className="playground-inspector-content"
            id="playground-inspector-content"
            role="tabpanel"
            aria-labelledby={`playground-inspector-${inspector}`}
            tabIndex={0}
          >
            {inspector === "trace" ? (
              <PlaygroundTrace
                key={inspected?.requestID ?? "empty"}
                config={config}
                request={inspected}
                cost={inspectedCost}
                context={
                  messageComposer
                    ? selectedTurn === null
                      ? reply
                        ? context
                        : null
                      : requestTraces[selectedTurn]?.context
                    : null
                }
                waiting={
                  Boolean(pending) &&
                  ((messageComposer && selectedTurn === null) ||
                    view === "decisions" ||
                    (EndpointComposer &&
                      endpoint?.inputKind !== "realtime-mic"))
                }
              />
            ) : (
              <>
                <div ref={setCodeHost} />
                {messageComposer && selection && (
                  <PlaygroundCode
                    baseURL={window.location.origin + "/v1"}
                    model={model}
                    prompt={
                      prompt ||
                      messages
                        .slice()
                        .reverse()
                        .find(({ role }) => role === "user")?.content ||
                      ""
                    }
                    dialect={dialect}
                  />
                )}
                {((view === "chat" && !selection) ||
                  view === "compliance" ||
                  (view === "prompts" && !variants) ||
                  (view === "decisions" &&
                    (!decisionFormat || !selection))) && (
                  <p className="playground-status muted">
                    {view === "chat"
                      ? "Select a model to generate request code."
                      : view === "prompts"
                        ? "Load a prompt into Chat to see its request code."
                        : "Request code is unavailable for this mode."}
                  </p>
                )}
              </>
            )}
          </div>
        </aside>
      </div>
    </section>
  );
}

export function sessionPlaygroundAvailable(config: Config): boolean {
  return (
    Boolean(config.features.playground) &&
    can(config, "playground:use") &&
    !["viewer", "team_viewer"].includes(config.admin_role)
  );
}
