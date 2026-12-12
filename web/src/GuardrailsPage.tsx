import { configParameterCatalog } from "./parameterCatalog.ts";
import { policyEnum } from "./policyConstraints.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { Fragment, useEffect, useRef, useState } from "react";
import { FlaskConical, Plus, ShieldAlert, X } from "lucide-react";
import { api, can, type Config } from "./api";
import { Empty } from "./components";
import { GuardrailCatalog } from "./GuardrailCatalog";
import { GuardrailPolicies } from "./GuardrailPolicies";
import {
  checkTimeoutError,
  defaultOutputRefusal,
  guardrailModes,
  canReverse,
  providerMasks,
  guardrailPayload,
  judgeBoundsError,
  maxRefusalLength,
  parseParams,
  parsePatterns,
  streamingSummary,
  type Guardrail,
  type GuardrailStreaming,
} from "./guardrails";
import "./routeExperiments.css";

type View = Guardrail & { source: "yaml" | "console"; declared: boolean };
type Draft = Guardrail & {
  patternText: string;
  paramsText: string;
  // Selectable_teams as typed, comma separated.
  teamsText: string;
};

// selectableTeams reads the comma-separated team list.
export function selectableTeams(text: string): string[] {
  return [
    ...new Set(
      text
        .split(",")
        .map((t) => t.trim())
        .filter(Boolean),
    ),
  ];
}
type Simulation = {
  findings: Record<string, number>;
  blocked: boolean;
  output: string;
  // passed, masked, blocked, would_block or would_mask; absent on older
  // gateways.
  outcome?: string;
};

type Provider = NonNullable<Guardrail["provider"]>;

// withSharedSettings keeps the settings every service type takes (the check
// timeout) when the editor switches the service.
// An extension takes its deadline from the plugin manifest, so the timeout
// does not follow the switch to it.
function withSharedSettings(previous: Provider, next: Provider): Provider {
  return previous.timeout && next.type !== "extension"
    ? { ...next, timeout: previous.timeout }
    : next;
}

export function GuardrailsPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const policySchemaValid = matchingParameterCatalog(
    configParameterCatalog(config),
  );
  const canManage =
    policySchemaValid &&
    !!config.features.guardrail_management &&
    can(config, "guardrails:manage");
  const authority = useRef({ allowed: canManage, generation: 0 });
  if (authority.current.allowed !== canManage) {
    authority.current = {
      allowed: canManage,
      generation: authority.current.generation + 1,
    };
  }
  useEffect(
    () => () => {
      authority.current.generation++;
    },
    [],
  );
  const [items, setItems] = useState<View[]>([]);
  const [tab, setTab] = useState<"guardrails" | "catalog" | "policies">(
    "guardrails",
  );
  const [detectors, setDetectors] = useState<string[]>([]);
  // Agents (agent:<id>) and MCP servers (mcp:<id>) a guardrail may name.
  const [targets, setTargets] = useState<string[]>([]);
  const [streaming, setStreaming] = useState<GuardrailStreaming | null>(null);
  const [version, setVersion] = useState(config.version);
  const [draft, setDraft] = useState<Draft | null>(null);
  useEffect(() => {
    if (!canManage) {
      setDraft(null);
      setSimulation(null);
      setSample("");
      setBusy(false);
      setMessage("");
    }
  }, [canManage]);
  const [isNew, setIsNew] = useState(false);
  const [sample, setSample] = useState("");
  const [simulation, setSimulation] = useState<Simulation | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const result = await api<{
        version: number;
        data: View[];
        detectors: string[];
        guardrail_streaming?: GuardrailStreaming;
        targets?: string[];
      }>("/guardrails");
      if (id !== request.current) return;
      setItems(result.data);
      setDetectors(result.detectors);
      setTargets(result.targets || []);
      setStreaming(result.guardrail_streaming || null);
      setVersion(result.version);
    } catch (e) {
      if (id === request.current) setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  const models = config.models.filter((m) => !m.disabled).map((m) => m.id);
  const bedrockConnections = config.providers
    .filter((p) => p.protocol === "bedrock")
    .map((p) => p.id);
  // A guardrail of type extension runs an approved plugin; the type is
  // offered while both flags it needs are on.
  const extensionGuardrails =
    !!config.features.extension_guardrails && !!config.features.extensions;
  const judgeGuardrails =
    !!config.features.judge_guardrails && !!config.features.evaluators;
  const [judgeEvaluators, setJudgeEvaluators] = useState<
    { id: string; name: string; team_id: string }[]
  >([]);
  useEffect(() => {
    if (!judgeGuardrails || !canManage) return;
    const abort = new AbortController();
    api<{ data: { id: string; name: string; team_id: string }[] }>(
      "/evals/evaluators",
      { signal: abort.signal },
    )
      .then((r) => setJudgeEvaluators(Array.isArray(r.data) ? r.data : []))
      .catch(() => setJudgeEvaluators([]));
    return () => abort.abort();
  }, [judgeGuardrails, canManage]);
  const moderationModels = config.models
    .filter((m) => !m.disabled && m.capabilities?.includes("moderations"))
    .map((m) => m.id);
  const parsed = draft ? parsePatterns(draft.patternText) : null;
  const parsedParams = draft ? parseParams(draft.paramsText) : null;
  const paramsValid = !parsedParams?.error;
  const timeoutError = checkTimeoutError(draft?.provider?.timeout);
  const draftGuardrail = (): Guardrail | null => {
    if (!draft || !parsed || parsed.error) return null;
    const { paramsText: _, teamsText, ...rest } = draft;
    const provider =
      rest.provider?.type === "generic_api" &&
      parsedParams &&
      Object.keys(parsedParams.params).length
        ? { ...rest.provider, params: parsedParams.params }
        : rest.provider;
    return guardrailPayload({
      ...rest,
      provider,
      patterns: parsed.patterns,
      selectable_teams: config.features.request_guardrails
        ? selectableTeams(teamsText)
        : rest.selectable_teams,
    });
  };
  const valid =
    !!draft &&
    /^[a-z][a-z0-9_-]{0,63}$/.test(draft.id) &&
    !!draft.name.trim() &&
    !!parsed &&
    !parsed.error &&
    (draft.provider
      ? timeoutError
        ? false
        : draft.provider.type === "judge"
          ? /^[A-Za-z0-9_-]{1,64}$/.test(draft.provider.evaluator || "") &&
            !judgeBoundsError(
              draft.provider.max_tokens,
              draft.provider.max_input_chars,
            )
          : draft.provider.type === "extension"
            ? /^[a-z][a-z0-9-]{1,63}$/.test(draft.provider.extension || "")
            : draft.provider.type === "lakera_guard"
              ? !!draft.provider.api_key_env &&
                (!draft.provider.endpoint ||
                  /^https:\/\//.test(draft.provider.endpoint)) &&
                /^[A-Za-z0-9_-]{0,64}$/.test(draft.provider.project_id || "")
              : draft.provider.type === "generic_api"
                ? /^https?:\/\//.test(draft.provider.endpoint) && paramsValid
                : draft.provider.type === "bedrock_guardrail"
                  ? !!draft.provider.connection &&
                    /^[a-z0-9]{1,64}$/.test(
                      draft.provider.guardrail_id || "",
                    ) &&
                    /^(DRAFT|[1-9][0-9]{0,7})?$/.test(
                      draft.provider.guardrail_version || "",
                    )
                  : draft.provider.type === "moderation"
                    ? !!draft.provider.model
                    : draft.provider.type === "presidio"
                      ? /^https?:\/\//.test(draft.provider.endpoint) &&
                        !!draft.provider.entities?.length
                      : /^https:\/\//.test(draft.provider.endpoint) &&
                        (!!draft.provider.categories?.length ||
                          !!draft.provider.prompt_shields)
      : draft.detectors.length + parsed.patterns.length > 0) &&
    !!draft.stages?.length &&
    (draft.mode !== "monitor" ||
      draft.sample_percent === undefined ||
      (Number.isInteger(draft.sample_percent) &&
        draft.sample_percent >= 0 &&
        draft.sample_percent <= 100)) &&
    [...(draft.refusal || "").trim()].length <= maxRefusalLength;
  async function act(fn: (current: () => boolean) => Promise<void>) {
    if (!authority.current.allowed) return;
    const generation = authority.current.generation;
    const current = () =>
      authority.current.allowed && authority.current.generation === generation;
    setBusy(true);
    setMessage("");
    try {
      await fn(current);
    } catch (e) {
      if (current()) setMessage((e as Error).message);
    } finally {
      if (current()) setBusy(false);
    }
  }
  const simulate = () =>
    act(async (current) => {
      const guardrail = draftGuardrail();
      if (!guardrail) return;
      const result = await api<Simulation>(
        "/guardrails/simulate",
        { method: "POST", body: JSON.stringify({ guardrail, text: sample }) },
        csrf,
      );
      if (current()) setSimulation(result);
    });
  const save = () =>
    act(async (current) => {
      const guardrail = draftGuardrail();
      if (!guardrail) return;
      await api(
        `/guardrails/${encodeURIComponent(guardrail.id)}`,
        { method: "PUT", body: JSON.stringify({ version, guardrail }) },
        csrf,
      );
      if (!current()) return;
      setDraft(null);
      setMessage(`Guardrail ${guardrail.id} saved`);
      await load();
    });
  const remove = (g: View) =>
    window.confirm(
      g.declared ? `Revert ${g.name} to YAML?` : `Remove ${g.name}?`,
    ) &&
    act(async (current) => {
      await api(
        `/guardrails/${encodeURIComponent(g.id)}`,
        { method: "DELETE", body: JSON.stringify({ version }) },
        csrf,
      );
      if (current()) await load();
    });
  function edit(g?: View) {
    setIsNew(!g);
    setSimulation(null);
    setDraft({
      id: g?.id || "",
      name: g?.name || "",
      mode: g?.mode || "mask",
      monitor_action: g?.monitor_action,
      sample_percent: g?.sample_percent,
      detectors: g ? [...(g.detectors || [])] : ["email", "cpf", "secret_key"],
      models: g?.models ? [...g.models] : [],
      stages: g?.stages?.length ? [...g.stages] : ["input"],
      provider: g?.provider ? { ...g.provider } : undefined,
      refusal: g?.refusal || "",
      stream: g?.stream,
      tool_calls: g?.tool_calls,
      reversible: g?.reversible,
      disabled: !!g?.disabled,
      default_on: g?.default_on,
      selectable_teams: g?.selectable_teams,
      teamsText: (g?.selectable_teams ?? []).join(", "),
      patternText: (g?.patterns || [])
        .map((p) => `${p.name}=${p.regex}`)
        .join("\n"),
      paramsText: Object.entries(g?.provider?.params || {})
        .map(([k, v]) => `${k}=${v}`)
        .join("\n"),
    });
  }
  const toggle = (list: string[] = [], value: string, on: boolean) =>
    on ? [...list, value] : list.filter((x) => x !== value);
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / GUARDRAILS</div>
          <h1>Guardrails</h1>
          <p>
            Mask or block personal data, secrets and your own RE2 patterns in
            request text of Chat Completions, Anthropic Messages and OpenAI
            Responses before it reaches a provider, and in their non-streaming
            answers before they reach the app. Only finding counts are logged,
            never the text.
          </p>
        </div>
        <span className="count-pill">{items.length} guardrails</span>
      </div>
      <div className="page-tabs" role="tablist" aria-label="Guardrails view">
        {(
          [
            ["guardrails", "Guardrails"],
            ["catalog", "Catalog"],
            ...(config.features.guardrail_policies
              ? [["policies", "Policies"] as const]
              : []),
          ] as const
        ).map(([id, label]) => (
          <button
            key={id}
            role="tab"
            type="button"
            aria-selected={tab === id}
            className={tab === id ? "active" : ""}
            onClick={() => setTab(id)}
          >
            {label}
          </button>
        ))}
      </div>
      {tab === "policies" ? (
        <GuardrailPolicies
          config={config}
          csrf={csrf}
          guardrails={items.filter((g) => !g.disabled)}
        />
      ) : tab === "catalog" ? (
        <GuardrailCatalog
          config={config}
          csrf={csrf}
          guardrails={items.filter((g) => !g.disabled)}
        />
      ) : (
        <>
          {message && (
            <div className="identity-message" role="status">
              {message}
            </div>
          )}
          {canManage && !draft && (
            <div className="identity-actions">
              <button
                className="identity-button primary"
                onClick={() => edit()}
              >
                <Plus size={16} /> Create guardrail
              </button>
            </div>
          )}
          {draft && (
            <div className="panel identity-form" aria-label="Guardrail form">
              <div className="panel-head">
                <h3>{isNew ? "New guardrail" : `Edit ${draft.id}`}</h3>
                <button
                  className="icon-button"
                  aria-label="Close guardrail form"
                  onClick={() => setDraft(null)}
                >
                  <X size={16} />
                </button>
              </div>
              <div className="identity-grid">
                <label>
                  ID
                  <input
                    value={draft.id}
                    disabled={!isNew}
                    maxLength={64}
                    placeholder="pii-mask"
                    onChange={(e) =>
                      setDraft({ ...draft, id: e.target.value.toLowerCase() })
                    }
                  />
                </label>
                <label>
                  Name
                  <input
                    value={draft.name}
                    onChange={(e) =>
                      setDraft({ ...draft, name: e.target.value })
                    }
                  />
                </label>
                <label>
                  Mode
                  <select
                    value={draft.mode}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        mode: e.target.value as Guardrail["mode"],
                      })
                    }
                  >
                    {guardrailModes().map((value) => (
                      <option
                        key={value}
                        value={value}
                        disabled={
                          value === "mask" &&
                          !!draft.provider &&
                          !providerMasks(draft.provider)
                        }
                      >
                        {value === "mask"
                          ? "Mask matches and forward"
                          : value === "block"
                            ? "Block the request"
                            : "Monitor only (record, change nothing)"}
                      </option>
                    ))}
                  </select>
                </label>
                {draft.mode === "monitor" && (
                  <>
                    <label>
                      Would
                      <select
                        value={
                          draft.provider && !providerMasks(draft.provider)
                            ? "block"
                            : draft.monitor_action || "block"
                        }
                        disabled={
                          !!draft.provider && !providerMasks(draft.provider)
                        }
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            monitor_action: e.target.value as "block" | "mask",
                          })
                        }
                        aria-describedby="guardrail-monitor-help"
                      >
                        <option value="block">Block</option>
                        <option value="mask">Mask</option>
                      </select>
                    </label>
                    <label>
                      Sample percent
                      <input
                        type="number"
                        min={0}
                        max={100}
                        step={1}
                        value={draft.sample_percent ?? 100}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            sample_percent:
                              e.target.value === ""
                                ? undefined
                                : Number(e.target.value),
                          })
                        }
                        aria-describedby="guardrail-monitor-help"
                      />
                      <small id="guardrail-monitor-help">
                        Evaluates this share of requests as the chosen action
                        would and records would_block or would_mask in logs,
                        metrics and request events. Requests and answers are
                        never changed.
                      </small>
                    </label>
                  </>
                )}
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={draft.disabled}
                    onChange={(e) =>
                      setDraft({ ...draft, disabled: e.target.checked })
                    }
                  />
                  Disabled
                </label>
                {(config.features.guardrail_policies ||
                  config.features.request_guardrails) && (
                  <label className="identity-check-inline">
                    <input
                      type="checkbox"
                      checked={draft.default_on === false}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          default_on: e.target.checked ? false : undefined,
                        })
                      }
                    />
                    Off by default (only where a policy
                    {config.features.request_guardrails
                      ? " or a request"
                      : ""}{" "}
                    adds it)
                  </label>
                )}
              </div>
              {config.features.request_guardrails && (
                <label>
                  Selectable by teams (comma separated, * for any team)
                  <input
                    value={draft.teamsText}
                    maxLength={4096}
                    placeholder="Not selectable per request"
                    onChange={(e) =>
                      setDraft({ ...draft, teamsText: e.target.value })
                    }
                  />
                  <span className="muted">
                    Keys of these teams may add this guardrail to one request
                    with X-Gateway-Add-Guardrails.
                  </span>
                </label>
              )}
              <div className="identity-field-title">
                Stages (output covers Chat, Messages and Responses answers;
                streamed ones with streaming inspection on)
              </div>
              <div className="identity-checks">
                {(["input", "output"] as const).map((st) => (
                  <label key={st}>
                    <input
                      type="checkbox"
                      checked={!!draft.stages?.includes(st)}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          stages: e.target.checked
                            ? [...(draft.stages || []), st]
                            : (draft.stages || []).filter((x) => x !== st),
                        })
                      }
                    />
                    {st === "input" ? "Request (input)" : "Answer (output)"}
                  </label>
                ))}
              </div>
              {draft.stages?.includes("output") &&
                draft.provider?.type === "judge" && (
                  <p className="guardrail-text">
                    <small>
                      A judge reads a whole answer once: streams are refused
                      (stream: refuse).
                    </small>
                  </p>
                )}
              {draft.stages?.includes("output") &&
                draft.provider?.type !== "judge" && (
                  <label className="guardrail-text">
                    Streamed answers
                    <select
                      aria-label="Streamed answers"
                      value={draft.stream || "inspect"}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          stream:
                            e.target.value === "refuse" ? "refuse" : undefined,
                        })
                      }
                    >
                      <option value="inspect">Inspect in windows</option>
                      <option value="refuse">
                        Refuse stream requests (400)
                      </option>
                    </select>
                    <small>{streamingSummary(streaming)}</small>
                  </label>
                )}
              {canReverse(draft) && (
                <>
                  <label>
                    <input
                      type="checkbox"
                      checked={!!draft.reversible}
                      onChange={(e) =>
                        setDraft({ ...draft, reversible: e.target.checked })
                      }
                    />
                    Put the values back in the answer (reversible)
                  </label>
                  <p className="guardrail-text guardrail-hint">
                    <small>
                      The provider reads numbered placeholders such as
                      [EMAIL_1]; the client gets its own values back in the
                      answer's text and tool calls. The values stay in memory
                      for that request only. Needs the
                      guardrail_reversible_masking flag.
                    </small>
                  </p>
                </>
              )}
              {(draft.stages || []).includes("input") &&
                !draft.provider &&
                !(draft.reversible && canReverse(draft)) && (
                  <label className="guardrail-text">
                    Assistant's tool calls in the history
                    <select
                      aria-label="Assistant's tool calls in the history"
                      value={draft.tool_calls || ""}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          tool_calls:
                            e.target.value === "read" ||
                            e.target.value === "ignore"
                              ? e.target.value
                              : undefined,
                        })
                      }
                    >
                      <option value="">
                        Default (a block reads them, a mask leaves them)
                      </option>
                      <option value="read">Read</option>
                      <option value="ignore">Leave as sent</option>
                    </select>
                    <small>
                      Answers are always read, tool calls included, while
                      guardrail_tool_calls is on.
                    </small>
                  </label>
                )}
              <label>
                <input
                  type="checkbox"
                  checked={!!draft.provider}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      mode:
                        e.target.checked && draft.mode !== "monitor"
                          ? "block"
                          : draft.mode,
                      provider: e.target.checked
                        ? {
                            type: "azure_content_safety",
                            endpoint: "",
                            categories: [
                              "Hate",
                              "SelfHarm",
                              "Sexual",
                              "Violence",
                            ],
                            severity_threshold: 4,
                            prompt_shields: true,
                            on_error: "block",
                          }
                        : undefined,
                    })
                  }
                />
                Check with an external service (blocks)
              </label>
              {draft.provider && (
                <fieldset
                  className="identity-checks"
                  aria-label="External service"
                >
                  <label>
                    Service
                    <select
                      aria-label="Guardrail service"
                      value={draft.provider.type}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          provider: withSharedSettings(
                            draft.provider!,
                            e.target.value === "judge"
                              ? {
                                  type: "judge",
                                  endpoint: "",
                                  evaluator: judgeEvaluators[0]?.id || "",
                                  on_error: draft.provider!.on_error || "block",
                                }
                              : e.target.value === "extension"
                                ? {
                                    type: "extension",
                                    endpoint: "",
                                    extension: "",
                                    on_error:
                                      draft.provider!.on_error || "block",
                                  }
                                : e.target.value === "lakera_guard"
                                  ? {
                                      type: "lakera_guard",
                                      endpoint: "",
                                      api_key_env: "LAKERA_API_KEY",
                                      on_error:
                                        draft.provider!.on_error || "block",
                                    }
                                  : e.target.value === "generic_api"
                                    ? {
                                        type: "generic_api",
                                        endpoint: "",
                                        on_error:
                                          draft.provider!.on_error || "block",
                                      }
                                    : e.target.value === "bedrock_guardrail"
                                      ? {
                                          type: "bedrock_guardrail",
                                          endpoint: "",
                                          connection:
                                            bedrockConnections[0] || "",
                                          guardrail_id: "",
                                          on_error:
                                            draft.provider!.on_error || "block",
                                        }
                                      : e.target.value === "moderation"
                                        ? {
                                            type: "moderation",
                                            endpoint: "",
                                            model: moderationModels[0] || "",
                                            on_error:
                                              draft.provider!.on_error ||
                                              "block",
                                          }
                                        : e.target.value === "presidio"
                                          ? {
                                              type: "presidio",
                                              endpoint: "",
                                              entities: [
                                                "CREDIT_CARD",
                                                "US_SSN",
                                                "IBAN_CODE",
                                              ],
                                              language: "en",
                                              score_threshold: 0.5,
                                              on_error:
                                                draft.provider!.on_error ||
                                                "block",
                                            }
                                          : {
                                              type: "azure_content_safety",
                                              endpoint: "",
                                              categories: [
                                                "Hate",
                                                "SelfHarm",
                                                "Sexual",
                                                "Violence",
                                              ],
                                              severity_threshold: 4,
                                              prompt_shields: true,
                                              on_error:
                                                draft.provider!.on_error ||
                                                "block",
                                            },
                          ),
                        })
                      }
                    >
                      <option value="azure_content_safety">
                        Azure AI Content Safety
                      </option>
                      <option value="presidio">Presidio PII analyzer</option>
                      <option value="moderation">Moderation model</option>
                      <option value="bedrock_guardrail">
                        Amazon Bedrock Guardrails
                      </option>
                      <option value="generic_api">Generic guardrail API</option>
                      <option value="lakera_guard">Lakera Guard</option>
                      {(extensionGuardrails ||
                        draft.provider.type === "extension") && (
                        <option value="extension">Extension plugin</option>
                      )}
                      {(judgeGuardrails || draft.provider.type === "judge") && (
                        <option value="judge">Evaluator (judge)</option>
                      )}
                    </select>
                  </label>
                  {draft.provider.type === "judge" && (
                    <>
                      <label>
                        Evaluator
                        {judgeEvaluators.length > 0 ? (
                          <select
                            className="judge-evaluator-select"
                            aria-label="Judge evaluator"
                            value={draft.provider.evaluator || ""}
                            onChange={(e) =>
                              setDraft({
                                ...draft,
                                provider: {
                                  ...draft.provider!,
                                  evaluator: e.target.value,
                                },
                              })
                            }
                          >
                            {!judgeEvaluators.some(
                              (ev) => ev.id === draft.provider!.evaluator,
                            ) && (
                              <option value={draft.provider.evaluator || ""}>
                                {draft.provider.evaluator || "Choose one"}
                              </option>
                            )}
                            {judgeEvaluators.map((ev) => (
                              <option key={ev.id} value={ev.id}>
                                {ev.name} (team {ev.team_id})
                              </option>
                            ))}
                          </select>
                        ) : (
                          <input
                            aria-label="Judge evaluator"
                            value={draft.provider.evaluator || ""}
                            placeholder="evaluator ID"
                            onChange={(e) =>
                              setDraft({
                                ...draft,
                                provider: {
                                  ...draft.provider!,
                                  evaluator: e.target.value.trim(),
                                },
                              })
                            }
                          />
                        )}
                        <small>
                          Its published version judges the request (input) or
                          the answer (output); a fail assessment blocks. It must
                          be an LLM judge or rule evaluator with pass criteria,
                          of the request&apos;s team or its organization.
                        </small>
                      </label>
                      <label>
                        Judge output tokens
                        <input
                          type="number"
                          min={16}
                          max={600}
                          placeholder="64"
                          value={draft.provider.max_tokens ?? ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                max_tokens:
                                  e.target.value === ""
                                    ? undefined
                                    : Number(e.target.value),
                              },
                            })
                          }
                        />
                      </label>
                      <label>
                        Characters the judge reads
                        <input
                          type="number"
                          min={100}
                          max={100000}
                          placeholder="8000"
                          value={draft.provider.max_input_chars ?? ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                max_input_chars:
                                  e.target.value === ""
                                    ? undefined
                                    : Number(e.target.value),
                              },
                            })
                          }
                        />
                        <small>
                          Longer text is never cut: the check fails and the
                          failure setting decides.
                        </small>
                      </label>
                      <label>
                        Yes from probability (decision models)
                        <input
                          type="number"
                          min={0}
                          max={1}
                          step="any"
                          placeholder="0.5"
                          value={draft.provider.score_threshold ?? ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                score_threshold:
                                  e.target.value === ""
                                    ? undefined
                                    : Number(e.target.value),
                              },
                            })
                          }
                        />
                        <small>
                          Only for an evaluator whose judge is a decision model
                          with a yes/no output (
                          <code>judge_guardrail_decision_models</code>): the
                          probability from which its answer counts as yes.
                        </small>
                      </label>
                      {judgeBoundsError(
                        draft.provider.max_tokens,
                        draft.provider.max_input_chars,
                      ) && (
                        <p role="alert">
                          {judgeBoundsError(
                            draft.provider.max_tokens,
                            draft.provider.max_input_chars,
                          )}
                        </p>
                      )}
                    </>
                  )}
                  {draft.provider.type === "extension" && (
                    <label>
                      Extension plugin ID
                      <input
                        value={draft.provider.extension || ""}
                        placeholder="pii-check"
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            provider: {
                              ...draft.provider!,
                              extension: e.target.value.trim() || undefined,
                            },
                          })
                        }
                      />
                      <small>
                        The approved version of this plugin decides. Its signed
                        manifest carries the limits, egress and deadline, so no
                        endpoint, key or timeout is set here.
                      </small>
                    </label>
                  )}
                  {draft.provider.type === "lakera_guard" && (
                    <>
                      <label>
                        Lakera key environment variable
                        <input
                          value={draft.provider.api_key_env || ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                api_key_env: e.target.value || undefined,
                              },
                            })
                          }
                        />
                      </label>
                      <label>
                        Lakera project (optional)
                        <input
                          value={draft.provider.project_id || ""}
                          placeholder="project-1234"
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                project_id: e.target.value.trim() || undefined,
                              },
                            })
                          }
                        />
                      </label>
                      <small>
                        Empty endpoint uses https://api.lakera.ai. Detectors and
                        policy live in the Lakera project.
                      </small>
                    </>
                  )}
                  {draft.provider.type === "generic_api" && (
                    <>
                      <label>
                        API key environment variable (sent as x-api-key)
                        <input
                          value={draft.provider.api_key_env || ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                api_key_env: e.target.value || undefined,
                              },
                            })
                          }
                        />
                      </label>
                      <label>
                        Parameters (one name=value per line)
                        <textarea
                          rows={3}
                          value={draft.paramsText}
                          onChange={(e) =>
                            setDraft({ ...draft, paramsText: e.target.value })
                          }
                        />
                      </label>
                      {parsedParams?.error && (
                        <p role="alert">{parsedParams.error}</p>
                      )}
                      <label>
                        <input
                          type="checkbox"
                          checked={!!draft.provider.apply_redactions}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                apply_redactions: e.target.checked || undefined,
                              },
                            })
                          }
                        />
                        Apply the service&apos;s redactions
                      </label>
                      <small>
                        Use the full URL of the service. A BLOCKED answer
                        blocks.{" "}
                        {draft.provider.apply_redactions
                          ? "The texts of a GUARDRAIL_INTERVENED answer replace the request text and the visible text of non-streaming answers; a malformed answer follows the failure setting, and a redaction in a streamed answer ends the stream."
                          : "Rewrites are advice and are not applied."}
                      </small>
                    </>
                  )}
                  {draft.provider.type === "bedrock_guardrail" && (
                    <>
                      <label>
                        Bedrock connection
                        <select
                          aria-label="Bedrock connection"
                          value={draft.provider.connection || ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                connection: e.target.value,
                              },
                            })
                          }
                        >
                          {!bedrockConnections.length && (
                            <option value="">
                              No Bedrock provider configured
                            </option>
                          )}
                          {bedrockConnections.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </select>
                      </label>
                      <label>
                        Guardrail ID
                        <input
                          value={draft.provider.guardrail_id || ""}
                          placeholder="abc123def456"
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                guardrail_id: e.target.value.trim(),
                              },
                            })
                          }
                        />
                      </label>
                      <label>
                        Guardrail version (empty = DRAFT)
                        <input
                          value={draft.provider.guardrail_version || ""}
                          placeholder="DRAFT"
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                guardrail_version:
                                  e.target.value.trim() || undefined,
                              },
                            })
                          }
                        />
                      </label>
                      <small>
                        Policies are configured in AWS. Only BLOCKED actions
                        block here; anonymized PII passes unmasked.
                      </small>
                    </>
                  )}
                  {draft.provider.type === "moderation" && (
                    <>
                      <label>
                        Moderation alias
                        <select
                          aria-label="Moderation alias"
                          value={draft.provider.model || ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                model: e.target.value,
                              },
                            })
                          }
                        >
                          {!moderationModels.length && (
                            <option value="">
                              No moderations alias configured
                            </option>
                          )}
                          {moderationModels.map((m) => (
                            <option key={m} value={m}>
                              {m}
                            </option>
                          ))}
                        </select>
                      </label>
                      <label>
                        Categories that block (comma separated, empty = flagged)
                        <input
                          value={(draft.provider.categories || []).join(", ")}
                          placeholder="violence, self-harm/intent"
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                categories: e.target.value
                                  .split(",")
                                  .map((v) => v.trim().toLowerCase())
                                  .filter(Boolean),
                              },
                            })
                          }
                        />
                      </label>
                      <label>
                        Block at score (0 = provider flags)
                        <input
                          type="number"
                          min={0}
                          max={1}
                          step="any"
                          value={draft.provider.score_threshold ?? 0}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                score_threshold:
                                  Number(e.target.value) || undefined,
                              },
                            })
                          }
                        />
                      </label>
                    </>
                  )}
                  {draft.provider.type !== "moderation" &&
                    draft.provider.type !== "bedrock_guardrail" &&
                    draft.provider.type !== "judge" && (
                      <label>
                        Endpoint
                        <input
                          value={draft.provider.endpoint}
                          placeholder={
                            draft.provider.type === "presidio"
                              ? "http://presidio-analyzer:3000"
                              : draft.provider.type === "generic_api"
                                ? "http://guardrail-service:8080"
                                : "https://resource.cognitiveservices.azure.com"
                          }
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                endpoint: e.target.value,
                              },
                            })
                          }
                        />
                      </label>
                    )}
                  {draft.provider.type === "presidio" && (
                    <>
                      <label>
                        Entities to find (comma separated; Mode decides whether
                        a finding blocks or is masked)
                        <input
                          value={(draft.provider.entities || []).join(", ")}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                entities: e.target.value
                                  .split(",")
                                  .map((v) => v.trim().toUpperCase())
                                  .filter(Boolean),
                              },
                            })
                          }
                        />
                      </label>
                      <label>
                        Language
                        <input
                          value={draft.provider.language || "en"}
                          maxLength={2}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                language: e.target.value.toLowerCase(),
                              },
                            })
                          }
                        />
                      </label>
                      <label>
                        Minimum score (0-1)
                        <input
                          type="number"
                          min={0}
                          max={1}
                          step="any"
                          value={draft.provider.score_threshold ?? 0.5}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                score_threshold: Number(e.target.value),
                              },
                            })
                          }
                        />
                      </label>
                    </>
                  )}
                  {draft.provider.type === "azure_content_safety" && (
                    <>
                      <label>
                        Key environment variable (empty = Entra ID)
                        <input
                          value={draft.provider.api_key_env || ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                api_key_env: e.target.value || undefined,
                              },
                            })
                          }
                        />
                      </label>
                      {["Hate", "SelfHarm", "Sexual", "Violence"].map((c) => (
                        <label key={c}>
                          <input
                            type="checkbox"
                            checked={!!draft.provider?.categories?.includes(c)}
                            onChange={(e) =>
                              setDraft({
                                ...draft,
                                provider: {
                                  ...draft.provider!,
                                  categories: toggle(
                                    draft.provider?.categories,
                                    c,
                                    e.target.checked,
                                  ),
                                },
                              })
                            }
                          />
                          {c}
                        </label>
                      ))}
                      <label>
                        Block at severity
                        <input
                          type="number"
                          min={0}
                          max={7}
                          value={draft.provider.severity_threshold ?? 4}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                severity_threshold: Number(e.target.value),
                              },
                            })
                          }
                        />
                      </label>
                      <label>
                        <input
                          type="checkbox"
                          checked={!!draft.provider.prompt_shields}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              provider: {
                                ...draft.provider!,
                                prompt_shields: e.target.checked,
                              },
                            })
                          }
                        />
                        Prompt Shields (jailbreak)
                      </label>
                    </>
                  )}
                  {draft.provider.type !== "extension" && (
                    <label>
                      Check timeout
                      <input
                        value={draft.provider.timeout || ""}
                        placeholder="5s"
                        aria-invalid={!!timeoutError}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            provider: {
                              ...draft.provider!,
                              timeout: e.target.value.trim() || undefined,
                            },
                          })
                        }
                      />
                    </label>
                  )}
                  {timeoutError && <p role="alert">{timeoutError}</p>}
                  <label>
                    If the service fails
                    <select
                      value={
                        draft.provider.on_error ||
                        policyEnum("guardrails[].provider.on_error").default!
                      }
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          provider: {
                            ...draft.provider!,
                            on_error: e.target.value as "block" | "allow",
                          },
                        })
                      }
                    >
                      {policyEnum("guardrails[].provider.on_error").values.map(
                        (value) => (
                          <option key={value} value={value}>
                            {value === "block"
                              ? "Block the request"
                              : "Let it through"}
                          </option>
                        ),
                      )}
                    </select>
                  </label>
                </fieldset>
              )}
              {!draft.provider && (
                <>
                  <div className="identity-field-title">Built-in detectors</div>
                  <div className="identity-checks">
                    {detectors.map((d) => (
                      <label key={d}>
                        <input
                          type="checkbox"
                          checked={draft.detectors.includes(d)}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              detectors: toggle(
                                draft.detectors,
                                d,
                                e.target.checked,
                              ),
                            })
                          }
                        />
                        {d}
                      </label>
                    ))}
                  </div>
                  <label className="guardrail-text">
                    Custom patterns (one name=RE2 regex per line)
                    <textarea
                      rows={3}
                      value={draft.patternText}
                      placeholder="ticket=TCK-\d{6}"
                      onChange={(e) =>
                        setDraft({ ...draft, patternText: e.target.value })
                      }
                    />
                  </label>
                </>
              )}
              {(draft.provider || draft.mode === "block") &&
                draft.stages?.includes("output") && (
                  <label className="guardrail-text">
                    Refusal (replaces a blocked answer)
                    <textarea
                      aria-label="Refusal"
                      rows={2}
                      maxLength={maxRefusalLength * 2}
                      value={draft.refusal || ""}
                      placeholder={
                        draft.provider
                          ? defaultOutputRefusal
                          : "Empty: the request ends with 502 guardrail_blocked_output"
                      }
                      onChange={(e) =>
                        setDraft({ ...draft, refusal: e.target.value })
                      }
                    />
                    <small>
                      {draft.provider
                        ? streaming?.enabled
                          ? "Background responses and conversation turns are refused while this guardrail checks answers; a blocked stream ends with this text as its error event."
                          : "Streams, background responses and conversation turns are refused while this guardrail checks answers."
                        : "Up to 500 characters, sent in the route's own answer shape."}
                    </small>
                  </label>
                )}
              {parsed?.error && (
                <div className="identity-message">{parsed.error}</div>
              )}
              <div className="identity-field-title">
                Models (none selected here or below = every model, agent and MCP
                server)
              </div>
              {[models, targets].map(
                (names, i) =>
                  names.length > 0 && (
                    <Fragment key={i}>
                      {i > 0 && (
                        <div className="identity-field-title">
                          Agents and MCP servers
                        </div>
                      )}
                      <div className="identity-checks">
                        {names.map((m) => (
                          <label key={m}>
                            <input
                              type="checkbox"
                              checked={!!draft.models?.includes(m)}
                              onChange={(e) =>
                                setDraft({
                                  ...draft,
                                  models: toggle(
                                    draft.models,
                                    m,
                                    e.target.checked,
                                  ),
                                })
                              }
                            />
                            {m}
                          </label>
                        ))}
                      </div>
                    </Fragment>
                  ),
              )}
              <label className="guardrail-text">
                Simulator sample (never sent upstream or stored)
                <textarea
                  rows={3}
                  value={sample}
                  maxLength={8192}
                  onChange={(e) => setSample(e.target.value)}
                />
              </label>
              {simulation && (
                <div className="guardrail-simulation" role="status">
                  <strong>
                    {simulation.outcome === "would_block"
                      ? "Monitor: would block (nothing changes)"
                      : simulation.outcome === "would_mask"
                        ? "Monitor: would mask (nothing changes)"
                        : simulation.blocked
                          ? "Would be blocked"
                          : Object.keys(simulation.findings).length
                            ? "Would be masked"
                            : "No findings"}
                  </strong>
                  <small>
                    {Object.entries(simulation.findings)
                      .map(([k, v]) => `${k}: ${v}`)
                      .join(" · ")}
                  </small>
                  {!simulation.blocked && simulation.output && (
                    <code>{simulation.output}</code>
                  )}
                </div>
              )}
              <div className="identity-form-foot">
                <span>
                  Applies to text content of chat, Messages and Responses
                  requests and, with the output stage, non-streaming answers.
                </span>
                <div className="identity-actions">
                  <button
                    className="identity-button"
                    disabled={busy || !valid || !sample}
                    onClick={() => void simulate()}
                  >
                    <FlaskConical size={15} /> Simulate
                  </button>
                  <button
                    className="identity-button primary"
                    disabled={busy || !valid}
                    onClick={() => void save()}
                  >
                    <ShieldAlert size={15} /> Save guardrail
                  </button>
                </div>
              </div>
            </div>
          )}
          {!items.length ? (
            <Empty label="No guardrails" />
          ) : (
            <div className="panel identity-list" aria-label="Guardrail results">
              <div className="identity-list-head">
                <span>GUARDRAIL</span>
                <span>DETECTION</span>
                <span>MODELS</span>
                <span>STATUS</span>
                <span></span>
              </div>
              {items.map((g) => (
                <div className="identity-row" key={g.id}>
                  <div>
                    <strong>{g.name}</strong>
                    <small>
                      {g.id} · {g.mode}
                      {g.reversible ? " (reversible)" : ""}
                      {g.mode === "monitor"
                        ? ` (${g.provider && !providerMasks(g.provider) ? "block" : g.monitor_action || "block"}, ${g.sample_percent ?? 100}%)`
                        : ""}{" "}
                      · {(g.stages?.length ? g.stages : ["input"]).join("+")} ·{" "}
                      {g.source === "yaml" ? "YAML" : "console"}
                    </small>
                  </div>
                  <span className="identity-scopes">
                    {g.provider
                      ? g.provider.type
                      : [
                          ...g.detectors,
                          ...(g.patterns || []).map((p) => p.name),
                        ].join(", ")}
                  </span>
                  <span className="identity-scopes">
                    {g.models?.length
                      ? g.models.join(", ")
                      : "All models, agents and MCP servers"}
                  </span>
                  <span className={g.disabled ? "status-off" : "status-on"}>
                    {g.disabled ? "Disabled" : "Active"}
                  </span>
                  <span>
                    {canManage && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        onClick={() => edit(g)}
                      >
                        Edit
                      </button>
                    )}
                    {canManage && g.source === "console" && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        onClick={() => void remove(g)}
                      >
                        {g.declared ? "Revert" : "Remove"}
                      </button>
                    )}
                  </span>
                </div>
              ))}
            </div>
          )}
        </>
      )}
    </>
  );
}
