import { policyEnum } from "./policyConstraints.ts";
import { useState } from "react";
import {
  api,
  type AutoRoute,
  type ComplexityDimension,
  type Model,
} from "./api";
import { ModelTrajectoryFields } from "./ModelTrajectoryFields";
import { ModelSessionHoldFields } from "./ModelSessionHoldFields";
import { ModelRouteTuning } from "./ModelRouteTuning";
import { ModelTiersFromRankings } from "./ModelTiersFromRankings";
import { Help } from "./Help";

type Decision = {
  route: string;
  target: string;
  score: number;
  reason: string;
  tier?: string;
  signals?: string[];
  detail?: string;
  override?: string;
  direction?: "up" | "down";
  hold_remaining?: number;
  window_results?: number;
  classifier?: {
    mode: string;
    outcome: "decided" | "skipped" | "failed";
    tier?: string;
    error?: string;
  };
  scores: {
    route: string;
    target: string;
    score: number;
    threshold: number;
    permitted: boolean;
  }[];
  dimensions?: {
    name: ComplexityDimension;
    value: number;
    weight: number;
    contribution: number;
  }[];
  modality?: {
    input: string[];
    from?: string;
    refused?: "no_capable_route" | "not_permitted";
    checked: {
      route: string;
      target: string;
      accepts: boolean;
      source: "declared" | "registry" | "unknown";
      permitted: boolean;
    }[];
  };
  session_hold?: {
    mode: string;
    held?: string;
    applied: boolean;
    stateless?: boolean;
  };
};

const reasons: Record<string, string> = {
  matched: "Matched a route",
  below_threshold: "No route reached its threshold",
  no_text: "No user text to compare",
  embedding_unavailable: "Embedding model unavailable; default used",
  complexity: "Scored by complexity",
  keyword_rule: "Matched a keyword rule",
  classifier: "Tier chosen by the classifier model",
  classifier_fallback: "Classifier failed; fallback used",
  tier_not_permitted: "Tier not permitted for the key; default used",
  signals: "Decided by the tool results",
  override: "An override moved the tier up",
  hold: "Held on the session's tier",
  judge: "Tier chosen by the judge model",
  default: "Nothing decided; default used",
  repeat: "The same turn sent again; served as before",
  feature_disabled: "Tool-aware routing is off; default used",
  modality_escalation: "Moved to an alias that takes the input",
  modality_unsupported: "No alias takes the input; refused",
  session_hold: "Held where the session was served",
};
const modalitySources: Record<string, string> = {
  declared: "declared on the alias",
  registry: "from the model catalogs",
  unknown: "not described; kept",
};
// The complexity score's built-in weights and length thresholds
// (config DefaultComplexityWeights, EffectiveTokenThresholds).
// Keyed by the field each control edits (weights.<key>, keywords.<key>),
// so the configuration parity check reads the fields from the code.
const dimensionDefaults: Record<ComplexityDimension, [string, number]> = {
  tokens: ["Length", 0.1],
  code: ["Code", 0.3],
  reasoning: ["Reasoning", 0.25],
  technical: ["Technical terms", 0.25],
  simple: ["Simple-question words (subtracted)", 0.05],
  multi_step: ["Multiple steps", 0.03],
  questions: ["Many questions", 0.02],
};
const dimensions = Object.keys(dimensionDefaults) as ComplexityDimension[];
const keywordLists = {
  code: "Code words",
  reasoning: "Reasoning words",
  technical: "Technical terms",
  simple: "Simple-question words",
};
const keywordKeys = Object.keys(keywordLists) as (keyof typeof keywordLists)[];
const inputKinds = ["image", "audio", "file"] as const;
const details: Record<string, string> = {
  no_tool_history: "no tool results in the conversation",
  ambiguous: "the score is inside the confidence band",
  unknown_tools: "none of the tools is known; declare them under Your tools",
  unreadable: "the conversation or a tool result could not be read",
  judge_failed: "the judge failed",
  repeated_failure: "the newest failure repeats",
  critical_error: "critical error",
  compaction: "the conversation was just compacted",
  stalled_loop: "the agent repeats the same tool call",
};
const sampleConversation = `[
  {"role": "user", "content": "make the tests pass"},
  {"role": "assistant", "tool_calls": [{"id": "1", "type": "function", "function": {"name": "Bash", "arguments": "{\\"command\\": \\"pytest -q\\"}"}}]},
  {"role": "tool", "tool_call_id": "1", "content": "1 failed\\nexit code 1"},
  {"role": "assistant", "tool_calls": [{"id": "2", "type": "function", "function": {"name": "Bash", "arguments": "{\\"command\\": \\"pytest -q\\"}"}}]},
  {"role": "tool", "tool_call_id": "2", "content": "1 failed\\nexit code 1"}
]`;
const tiers = ["simple", "medium", "complex", "reasoning"] as const;
type Classifier = NonNullable<AutoRoute["classifier"]>;
const classifierOutcome = (c: NonNullable<Decision["classifier"]>) =>
  c.outcome === "decided"
    ? `Classifier chose ${c.tier}`
    : c.outcome === "skipped"
      ? "Classifier skipped: the local score was confident"
      : `Classifier failed (${c.error})`;
const optionalNumber = (value: string) =>
  value === "" ? undefined : Number(value);
// The complexity score limits between tiers (config EffectiveBoundaries).
const defaultBoundaries = {
  simple_medium: 0.15,
  medium_complex: 0.35,
  complex_reasoning: 0.6,
};
const boundaryLabels: [keyof typeof defaultBoundaries, string][] = [
  ["simple_medium", "Simple to medium"],
  ["medium_complex", "Medium to complex"],
  ["complex_reasoning", "Complex to reasoning"],
];

function supports(model: Model, capability: string) {
  return (model.capabilities?.length ? model.capabilities : ["chat"]).includes(
    capability,
  );
}

// Semantic auto routing: the alias has no targets of its own and sends each
// chat request to the route whose example utterances the prompt resembles.
export function ModelAutoRouteFields({
  model,
  saved,
  toolAware = false,
  sessionHold = false,
  tuning = false,
  rankings = false,
  models,
  csrf,
  onChange,
}: {
  model: Model;
  saved?: AutoRoute;
  toolAware?: boolean;
  sessionHold?: boolean;
  // auto_route_tuning with content_capture: suggestions and the replay.
  tuning?: boolean;
  // model_rankings: the tiers can be built from the capability index.
  rankings?: boolean;
  models: Model[];
  csrf: string;
  onChange: (model: Model) => void;
}) {
  const [sample, setSample] = useState("");
  const [conversation, setConversation] = useState("");
  const [testKinds, setTestKinds] = useState<string[]>([]);
  const [testHold, setTestHold] = useState("");
  // What the operator typed in each one-per-line box, so a trailing Enter
  // stays while the stored list holds only non-empty lines.
  const [lines, setLines] = useState<Record<string, string>>({});
  const lineBox = (
    key: string,
    list: string[],
    set: (next: string[]) => void,
  ) => ({
    value: lines[key] ?? list.join("\n"),
    onChange: (e: React.ChangeEvent<HTMLTextAreaElement>) => {
      setLines({ ...lines, [key]: e.target.value });
      set(
        e.target.value
          .split("\n")
          .map((line) => line.trim())
          .filter(Boolean),
      );
    },
  });
  const [decision, setDecision] = useState<Decision | null>(null);
  const [error, setError] = useState("");
  // A routed alias serves every surface the router declares (chat when it
  // declares none), as the server requires.
  const surfaces = model.capabilities?.length ? model.capabilities : ["chat"];
  const chatAliases = models.filter(
    (m) =>
      m.id !== model.id &&
      !m.auto_route &&
      !m.id.endsWith("/*") &&
      surfaces.every((capability) => supports(m, capability)),
  );
  const judgeAliases = models.filter(
    (m) =>
      m.id !== model.id &&
      !m.auto_route &&
      !m.id.endsWith("/*") &&
      supports(m, "chat"),
  );
  const embeddingAliases = models.filter(
    (m) => !m.auto_route && supports(m, "embeddings"),
  );
  // Turning routing on or off and a new strategy rebuild the routes and
  // rules, so the text typed for the old ones must not show in new boxes.
  const rebuild = (next: Model) => {
    setLines({});
    onChange(next);
  };
  const auto = model.auto_route;
  const update = (next: Partial<AutoRoute>) =>
    auto && onChange({ ...model, auto_route: { ...auto, ...next } });
  type Tuning = NonNullable<AutoRoute["complexity"]>;
  // Each part of the tuning is dropped when it is back to the defaults, so
  // an untouched form saves no complexity block.
  const updateComplexity = (next: Partial<Tuning>) => {
    const merged: Tuning = { ...auto?.complexity, ...next };
    for (const key of Object.keys(merged) as (keyof Tuning)[]) {
      if (merged[key] === undefined) delete merged[key];
    }
    update({ complexity: Object.keys(merged).length ? merged : undefined });
  };
  const updateKeywords = (next: Partial<NonNullable<Tuning["keywords"]>>) => {
    const merged = { ...auto?.complexity?.keywords, ...next };
    for (const key of Object.keys(merged) as (keyof typeof merged)[]) {
      if (merged[key] === undefined) delete merged[key];
    }
    updateComplexity({
      keywords: Object.keys(merged).length ? merged : undefined,
    });
  };
  const updateThresholds = (
    next: Partial<NonNullable<Tuning["token_thresholds"]>>,
  ) => {
    const merged = { ...auto?.complexity?.token_thresholds, ...next };
    if (merged.simple === undefined) delete merged.simple;
    if (merged.complex === undefined) delete merged.complex;
    updateComplexity({
      token_thresholds: Object.keys(merged).length ? merged : undefined,
    });
  };
  type Route = NonNullable<AutoRoute["routes"]>[number];
  const routes = auto?.routes || [];
  const complexity = auto?.strategy === "complexity";
  const trajectory = auto?.strategy === "trajectory";
  const tiered = complexity || trajectory;
  const updateRoute = (index: number, next: Partial<Route>) =>
    auto &&
    update({
      routes: routes.map((r, i) => (i === index ? { ...r, ...next } : r)),
    });
  async function test() {
    setError("");
    setDecision(null);
    try {
      setDecision(
        await api<Decision>(
          "/auto-routes/test",
          {
            method: "POST",
            body: JSON.stringify({
              ...(conversation.trim()
                ? { model: model.id, messages: JSON.parse(conversation) }
                : { model: model.id, text: sample }),
              ...(saved?.modality_routing && testKinds.length
                ? { modalities: testKinds }
                : {}),
              ...(saved?.session && testHold ? { session_hold: testHold } : {}),
            }),
          },
          csrf,
        ),
      );
    } catch (e) {
      setError((e as Error).message);
    }
  }
  return (
    <fieldset className="target-routing" aria-label="Auto routing">
      <legend>
        Auto routing
        {trajectory ? (
          <Help>
            The alias reads what the agent&apos;s tools returned (tool names,
            shell commands, results and error flags) and moves the session one
            tier up after repeated or critical failures and one tier down after
            writes and passing checks. A turn nothing decides goes to the
            default, where a session also starts. A key only reaches tiers whose
            alias it may call.
          </Help>
        ) : complexity ? (
          <Help>
            The alias scores the last user message and sends the request to the
            alias of its tier; a classifier model can decide the tier instead. A
            key only reaches tiers whose alias it may call; anything else goes
            to the default.
          </Help>
        ) : (
          <Help>
            The alias embeds the last user message and sends the request to the
            route whose examples it resembles most. A key only reaches routes
            whose alias it may call; anything else goes to the default.
          </Help>
        )}
      </legend>
      <label>
        <input
          type="checkbox"
          checked={Boolean(auto)}
          onChange={(e) =>
            rebuild(
              e.target.checked
                ? {
                    ...model,
                    targets: [],
                    capabilities: ["chat"],
                    input_modalities: undefined,
                    cache: undefined,
                    semantic_cache: undefined,
                    retry: undefined,
                    latency_routing: undefined,
                    adaptive_routing: undefined,
                    affinity: undefined,
                    canary: undefined,
                    auto_route: {
                      embedding_model: embeddingAliases[0]?.id || "",
                      default: chatAliases[0]?.id || "",
                      routes: [
                        {
                          name: "route-1",
                          target: chatAliases[0]?.id || "",
                          utterances: [],
                        },
                      ],
                    },
                  }
                : {
                    ...model,
                    auto_route: undefined,
                    targets: [{ provider: "", model: "" }],
                  },
            )
          }
        />
        Route by prompt meaning instead of fixed targets
      </label>
      {auto && (
        <small>
          The alias serves the capabilities listed below among chat, messages
          and responses; every alias it routes to must serve them too.
        </small>
      )}
      {auto && (
        <>
          <label>
            Strategy
            <select
              value={
                auto.strategy ||
                policyEnum("models[].auto_route.strategy").default!
              }
              onChange={(e) =>
                rebuild({
                  ...model,
                  auto_route:
                    e.target.value === "complexity" ||
                    e.target.value === "trajectory"
                      ? {
                          strategy: e.target.value,
                          default: auto.default,
                          tiers: {
                            simple: auto.default,
                            complex:
                              chatAliases.find((m) => m.id !== auto.default)
                                ?.id || auto.default,
                          },
                        }
                      : {
                          default: auto.default,
                          embedding_model: embeddingAliases[0]?.id || "",
                          routes: [
                            {
                              name: "route-1",
                              target: chatAliases[0]?.id || "",
                              utterances: [],
                            },
                          ],
                        },
                })
              }
            >
              {policyEnum("models[].auto_route.strategy").values.map(
                (value) => (
                  <option key={value} value={value}>
                    {value === "semantic"
                      ? "Semantic (embeddings + examples)"
                      : "Complexity (scored tiers, optional classifier)"}
                  </option>
                ),
              )}
              {(toolAware || trajectory) && (
                <option value="trajectory">
                  Trajectory (tool results move the tier, optional judge)
                </option>
              )}
            </select>
          </label>
          <label>
            <input
              type="checkbox"
              checked={Boolean(auto.modality_routing)}
              onChange={(e) =>
                update({ modality_routing: e.target.checked || undefined })
              }
            />
            Send image, audio and file input only to aliases that take it{" "}
            <small>
              ({tiered ? "next more capable tier" : "next matching route"}, then
              the default; refused when none can. An alias declares its input
              under Input the alias takes, else the model catalogs say)
            </small>
          </label>
          {!trajectory && (sessionHold || auto.session) && (
            <ModelSessionHoldFields
              auto={auto}
              enabled={sessionHold}
              update={update}
            />
          )}
          {tiered && rankings && (
            <ModelTiersFromRankings
              auto={auto}
              aliases={chatAliases}
              update={update}
            />
          )}
          {tiered &&
            tiers.map((tier) => (
              <label key={tier}>
                {tier[0].toUpperCase() + tier.slice(1)} tier alias
                <select
                  value={auto.tiers?.[tier] || ""}
                  onChange={(e) => {
                    const next = { ...auto.tiers };
                    if (e.target.value) next[tier] = e.target.value;
                    else delete next[tier];
                    update({ tiers: next });
                  }}
                >
                  <option value="">
                    {trajectory ? "Not used" : "Use the next more capable tier"}
                  </option>
                  {chatAliases.map((m) => (
                    <option key={m.id}>{m.id}</option>
                  ))}
                </select>
              </label>
            ))}
          {complexity && (
            <fieldset className="auto-route-boundaries">
              <legend>
                Score limits between tiers{" "}
                <small>
                  (from 0 to 1, increasing; defaults 0.15, 0.35, 0.60)
                </small>
              </legend>
              {boundaryLabels.map(([key, label]) => (
                <label key={key}>
                  {label}
                  <input
                    type="number"
                    min={0}
                    max={1}
                    step="any"
                    placeholder={String(defaultBoundaries[key])}
                    value={auto.boundaries?.[key] ?? ""}
                    onChange={(e) => {
                      const value = optionalNumber(e.target.value);
                      const next = {
                        ...(auto.boundaries || defaultBoundaries),
                        [key]: value ?? defaultBoundaries[key],
                      };
                      const isDefault = boundaryLabels.every(
                        ([k]) => next[k] === defaultBoundaries[k],
                      );
                      update({ boundaries: isDefault ? undefined : next });
                    }}
                  />
                </label>
              ))}
            </fieldset>
          )}
          {complexity && (
            <fieldset
              className="auto-route-boundaries"
              aria-label="Complexity score tuning"
            >
              <legend>
                Score weights{" "}
                <small>
                  (0 to 1, not renormalized; 0 turns a dimension off)
                </small>
              </legend>
              {dimensions.map((key) => (
                <label key={key}>
                  {dimensionDefaults[key][0]}
                  <input
                    type="number"
                    min={0}
                    max={1}
                    step="any"
                    placeholder={String(dimensionDefaults[key][1])}
                    value={auto.complexity?.weights?.[key] ?? ""}
                    onChange={(e) => {
                      const weights = { ...auto.complexity?.weights };
                      const value = optionalNumber(e.target.value);
                      if (value === undefined) delete weights[key];
                      else weights[key] = value;
                      updateComplexity({
                        weights: Object.keys(weights).length
                          ? weights
                          : undefined,
                      });
                    }}
                  />
                </label>
              ))}
              <label>
                Short below <small>(estimated tokens, default 15)</small>
                <input
                  type="number"
                  min={0}
                  max={4999}
                  placeholder="15"
                  value={auto.complexity?.token_thresholds?.simple ?? ""}
                  onChange={(e) =>
                    updateThresholds({
                      simple: optionalNumber(e.target.value),
                    })
                  }
                />
              </label>
              <label>
                Long above{" "}
                <small>(estimated tokens, default 400, up to 5000)</small>
                <input
                  type="number"
                  min={0}
                  max={5000}
                  placeholder="400"
                  value={auto.complexity?.token_thresholds?.complex ?? ""}
                  onChange={(e) =>
                    updateThresholds({
                      complex: optionalNumber(e.target.value),
                    })
                  }
                />
              </label>
              <label>
                Your keyword lists
                <select
                  value={auto.complexity?.keywords?.mode || "extend"}
                  onChange={(e) =>
                    updateKeywords({
                      mode:
                        e.target.value === "replace" ? "replace" : undefined,
                    })
                  }
                >
                  <option value="extend">
                    Add to the built-in English and Portuguese words
                  </option>
                  <option value="replace">Replace the built-in words</option>
                </select>
              </label>
              {keywordKeys.map((key) => (
                <label key={key}>
                  {keywordLists[key]}{" "}
                  <small>(one per line; empty keeps the built-in list)</small>
                  <textarea
                    rows={2}
                    {...lineBox(
                      `complexity-${key}`,
                      auto.complexity?.keywords?.[key] || [],
                      (words) =>
                        updateKeywords({
                          [key]: words.length ? words : undefined,
                        }),
                    )}
                  />
                </label>
              ))}
            </fieldset>
          )}
          {complexity && (
            <fieldset className="auto-route-keywords">
              <legend>
                Keyword rules{" "}
                <small>
                  (a prompt with any keyword goes to at least that tier)
                </small>
              </legend>
              {(auto.keyword_rules || []).map((rule, i) => (
                <div className="target-editor" key={i}>
                  <label>
                    Keywords <small>(one per line)</small>
                    <textarea
                      rows={3}
                      {...lineBox(`keywords-${i}`, rule.keywords, (keywords) =>
                        update({
                          keyword_rules: (auto.keyword_rules || []).map(
                            (r, n) => (n === i ? { ...r, keywords } : r),
                          ),
                        }),
                      )}
                    />
                  </label>
                  <label>
                    Tier
                    <select
                      aria-label={`Tier of keyword rule ${i + 1}`}
                      value={rule.tier}
                      onChange={(e) =>
                        update({
                          keyword_rules: (auto.keyword_rules || []).map(
                            (r, n) =>
                              n === i ? { ...r, tier: e.target.value } : r,
                          ),
                        })
                      }
                    >
                      {tiers.map((tier) => (
                        <option key={tier}>{tier}</option>
                      ))}
                    </select>
                  </label>
                  <button
                    type="button"
                    className="secondary"
                    onClick={() => {
                      setLines({});
                      const next = (auto.keyword_rules || []).filter(
                        (_, n) => n !== i,
                      );
                      update({ keyword_rules: next.length ? next : undefined });
                    }}
                  >
                    Remove rule
                  </button>
                </div>
              ))}
              <button
                type="button"
                className="add-target"
                onClick={() =>
                  update({
                    keyword_rules: [
                      ...(auto.keyword_rules || []),
                      { keywords: [], tier: "complex" },
                    ],
                  })
                }
              >
                + Add keyword rule
              </button>
            </fieldset>
          )}
          {trajectory && (
            <>
              <ModelTrajectoryFields
                auto={auto}
                enabled={toolAware}
                lineBox={lineBox}
                onChange={(next) => update({ trajectory: next })}
              />
              <label>
                Undecided turns
                <select
                  aria-label="Judge for undecided turns"
                  value={auto.classifier ? "ambiguous" : ""}
                  onChange={(e) =>
                    update({
                      classifier: e.target.value
                        ? {
                            mode: "ambiguous",
                            model:
                              auto.classifier?.model ||
                              judgeAliases[0]?.id ||
                              "",
                            timeout_ms: auto.classifier?.timeout_ms,
                          }
                        : undefined,
                    })
                  }
                >
                  <option value="">Go to the default (no model call)</option>
                  <option value="ambiguous">
                    A judge model names the tier
                  </option>
                </select>
              </label>
              {auto.classifier && (
                <>
                  <label>
                    Judge alias
                    <select
                      value={auto.classifier.model}
                      onChange={(e) =>
                        update({
                          classifier: {
                            ...auto.classifier!,
                            model: e.target.value,
                          },
                        })
                      }
                    >
                      {judgeAliases.map((m) => (
                        <option key={m.id}>{m.id}</option>
                      ))}
                    </select>
                  </label>
                  <label>
                    Judge timeout{" "}
                    <small>(ms, default 3000, 100 to 30000)</small>
                    <input
                      type="number"
                      min={0}
                      max={30000}
                      step={1}
                      placeholder="3000"
                      value={auto.classifier.timeout_ms ?? ""}
                      onChange={(e) =>
                        update({
                          classifier: {
                            ...auto.classifier!,
                            timeout_ms: optionalNumber(e.target.value),
                          },
                        })
                      }
                    />
                  </label>
                  <small>
                    The judge gets the last user message and the kind and
                    outcome of the recent tool results, never their output. It
                    runs as the calling key, so it is metered.
                  </small>
                </>
              )}
              <label>
                <input
                  type="checkbox"
                  checked={Boolean(auto.stall_escalation)}
                  onChange={(e) =>
                    update({
                      stall_escalation: e.target.checked ? {} : undefined,
                    })
                  }
                />
                Move one tier up when an agent repeats the same tool call{" "}
                <small>(newest call 3 times in the last 6)</small>
              </label>
            </>
          )}
          {complexity && (
            <>
              <label>
                Tier decision
                <select
                  value={auto.classifier?.mode || ""}
                  onChange={(e) => {
                    const mode = e.target.value as Classifier["mode"] | "";
                    const current = auto.classifier;
                    update({
                      classifier: mode
                        ? {
                            mode,
                            model: current?.model || chatAliases[0]?.id || "",
                            timeout_ms: current?.timeout_ms,
                            fallback: current?.fallback,
                            max_local_tier:
                              mode === "local_first"
                                ? current?.max_local_tier || "simple"
                                : undefined,
                            boundary_margin:
                              mode === "near_boundary"
                                ? current?.boundary_margin
                                : undefined,
                          }
                        : undefined,
                    });
                  }}
                >
                  <option value="">Local scoring only (no model call)</option>
                  <option value="model">
                    A classifier model decides every request
                  </option>
                  <option value="local_first">
                    Local score up to a tier, the classifier above it
                  </option>
                  <option value="near_boundary">
                    The classifier only near a tier limit
                  </option>
                </select>
              </label>
              {auto.classifier && (
                <>
                  <label>
                    Classifier alias
                    <select
                      value={auto.classifier.model}
                      onChange={(e) =>
                        update({
                          classifier: {
                            ...auto.classifier!,
                            model: e.target.value,
                          },
                        })
                      }
                    >
                      {chatAliases.map((m) => (
                        <option key={m.id}>{m.id}</option>
                      ))}
                    </select>
                  </label>
                  {auto.classifier.mode === "local_first" && (
                    <label>
                      Highest tier the local score decides
                      <select
                        value={auto.classifier.max_local_tier || "simple"}
                        onChange={(e) =>
                          update({
                            classifier: {
                              ...auto.classifier!,
                              max_local_tier: e.target
                                .value as Classifier["max_local_tier"],
                            },
                          })
                        }
                      >
                        {tiers.slice(0, 3).map((tier) => (
                          <option key={tier}>{tier}</option>
                        ))}
                      </select>
                    </label>
                  )}
                  {auto.classifier.mode === "near_boundary" && (
                    <label>
                      Boundary margin{" "}
                      <small>(score distance, default 0.05)</small>
                      <input
                        type="number"
                        min={0}
                        max={0.5}
                        step="any"
                        value={auto.classifier.boundary_margin ?? ""}
                        onChange={(e) =>
                          update({
                            classifier: {
                              ...auto.classifier!,
                              boundary_margin: optionalNumber(e.target.value),
                            },
                          })
                        }
                      />
                    </label>
                  )}
                  <label>
                    Classifier timeout <small>(ms, default 3000)</small>
                    <input
                      type="number"
                      min={0}
                      max={30000}
                      step={1}
                      title="0 selects 3000ms; otherwise an integer from 100 to 30000ms"
                      onInput={(e) => {
                        const value = Number(e.currentTarget.value);
                        e.currentTarget.setCustomValidity(
                          value !== 0 && value < 100
                            ? "Use 0 for the default or 100–30000ms"
                            : "",
                        );
                      }}
                      value={auto.classifier.timeout_ms ?? ""}
                      onChange={(e) =>
                        update({
                          classifier: {
                            ...auto.classifier!,
                            timeout_ms: optionalNumber(e.target.value),
                          },
                        })
                      }
                    />
                  </label>
                  <label>
                    When the classifier fails
                    <select
                      value={auto.classifier.fallback || "local"}
                      onChange={(e) =>
                        update({
                          classifier: {
                            ...auto.classifier!,
                            fallback:
                              e.target.value === "default"
                                ? "default"
                                : undefined,
                          },
                        })
                      }
                    >
                      <option value="local">Use the local score</option>
                      <option value="default">Use the default alias</option>
                    </select>
                  </label>
                </>
              )}
              <label>
                <input
                  type="checkbox"
                  checked={Boolean(auto.stall_escalation)}
                  onChange={(e) =>
                    update({
                      stall_escalation: e.target.checked ? {} : undefined,
                    })
                  }
                />
                Move one tier up when an agent repeats the same tool call
              </label>
              {auto.stall_escalation && (
                <>
                  <label>
                    Tool calls to look at <small>(default 6)</small>
                    <input
                      type="number"
                      min={0}
                      max={50}
                      title="0 selects the default; otherwise an integer from 2 to 50"
                      onInput={(e) => {
                        const value = Number(e.currentTarget.value);
                        e.currentTarget.setCustomValidity(
                          value !== 0 && value < 2
                            ? "Use 0 for the default or 2–50"
                            : "",
                        );
                      }}
                      value={auto.stall_escalation.window ?? ""}
                      onChange={(e) =>
                        update({
                          stall_escalation: {
                            ...auto.stall_escalation,
                            window: optionalNumber(e.target.value),
                          },
                        })
                      }
                    />
                  </label>
                  <label>
                    Repeats that count as stuck <small>(default 3)</small>
                    <input
                      type="number"
                      min={0}
                      max={50}
                      title="0 selects the default; otherwise an integer from 2 to 50"
                      onInput={(e) => {
                        const value = Number(e.currentTarget.value);
                        e.currentTarget.setCustomValidity(
                          value !== 0 && value < 2
                            ? "Use 0 for the default or 2–50"
                            : "",
                        );
                      }}
                      value={auto.stall_escalation.repeat_threshold ?? ""}
                      onChange={(e) =>
                        update({
                          stall_escalation: {
                            ...auto.stall_escalation,
                            repeat_threshold: optionalNumber(e.target.value),
                          },
                        })
                      }
                    />
                  </label>
                </>
              )}
            </>
          )}
          {!tiered && (
            <label>
              Embedding alias
              <select
                value={auto.embedding_model}
                onChange={(e) => update({ embedding_model: e.target.value })}
              >
                {embeddingAliases.map((m) => (
                  <option key={m.id}>{m.id}</option>
                ))}
              </select>
            </label>
          )}
          <label>
            Prompt characters used <small>(default 2000, up to 20000)</small>
            <input
              type="number"
              min={0}
              max={20000}
              value={auto.max_input_chars ?? ""}
              placeholder="2000"
              onChange={(e) =>
                update({ max_input_chars: optionalNumber(e.target.value) })
              }
            />
          </label>
          <label>
            Default alias{" "}
            {trajectory && (
              <small>(must be the alias of one of the tiers)</small>
            )}
            <select
              value={auto.default}
              onChange={(e) => update({ default: e.target.value })}
            >
              {chatAliases.map((m) => (
                <option key={m.id}>{m.id}</option>
              ))}
            </select>
          </label>
          {trajectory &&
            !Object.values(auto.tiers || {}).includes(auto.default) && (
              <p role="alert">
                Choose a default that is the alias of one of the tiers: a
                session starts there and moves up or down from it.
              </p>
            )}
          {!tiered &&
            routes.map((route, i) => (
              <div className="target-editor" key={i}>
                <div className="target-editor-head">
                  <strong>Route {i + 1}</strong>
                </div>
                <label>
                  Name
                  <input
                    value={route.name}
                    onChange={(e) => updateRoute(i, { name: e.target.value })}
                  />
                </label>
                <label>
                  Target alias
                  <select
                    value={route.target}
                    onChange={(e) => updateRoute(i, { target: e.target.value })}
                  >
                    {chatAliases.map((m) => (
                      <option key={m.id}>{m.id}</option>
                    ))}
                  </select>
                </label>
                <label>
                  Description <small>(optional, for operators)</small>
                  <input
                    value={route.description || ""}
                    onChange={(e) =>
                      // The server bounds it at 500 bytes of UTF-8.
                      new TextEncoder().encode(e.target.value).length <= 500 &&
                      updateRoute(i, {
                        description: e.target.value || undefined,
                      })
                    }
                  />
                </label>
                <label>
                  Threshold <small>(cosine similarity, default 0.5)</small>
                  <input
                    type="number"
                    min={0}
                    max={1}
                    step="any"
                    value={route.threshold ?? ""}
                    onChange={(e) =>
                      updateRoute(i, {
                        threshold: e.target.value
                          ? Number(e.target.value)
                          : undefined,
                      })
                    }
                  />
                </label>
                <label>
                  Example prompts <small>(one per line)</small>
                  <textarea
                    rows={4}
                    {...lineBox(
                      `utterances-${i}`,
                      route.utterances,
                      (utterances) => updateRoute(i, { utterances }),
                    )}
                  />
                </label>
                {routes.length > 1 && (
                  <button
                    type="button"
                    className="secondary"
                    onClick={() => {
                      setLines({});
                      update({ routes: routes.filter((_, n) => n !== i) });
                    }}
                  >
                    Remove route
                  </button>
                )}
              </div>
            ))}
          {!tiered && (
            <button
              type="button"
              className="add-target"
              onClick={() =>
                update({
                  routes: [
                    ...routes,
                    {
                      name: `route-${routes.length + 1}`,
                      target: chatAliases[0]?.id || "",
                      utterances: [],
                    },
                  ],
                })
              }
            >
              + Add route
            </button>
          )}
          {saved && tuning && saved.strategy !== "trajectory" && (
            <ModelRouteTuning
              model={model}
              saved={saved}
              csrf={csrf}
              onApply={(next) => {
                // The one-per-line boxes show what was typed: drop it so
                // an added example or keyword appears in them.
                setLines({});
                update(next);
              }}
            />
          )}
          {saved && (
            <div className="auto-route-test">
              <label>
                Test a prompt against the saved routes
                <input
                  value={sample}
                  onChange={(e) => setSample(e.target.value)}
                  placeholder="Write a Python function that…"
                />
              </label>
              {(saved.strategy === "trajectory" || saved.stall_escalation) && (
                <label>
                  Or test a conversation{" "}
                  <small>
                    (Chat Completions messages as JSON, with the tool calls and
                    their results)
                  </small>
                  <textarea
                    rows={6}
                    aria-label="Conversation to test"
                    value={conversation}
                    placeholder={sampleConversation}
                    onChange={(e) => setConversation(e.target.value)}
                  />
                </label>
              )}
              {saved.modality_routing && (
                <fieldset aria-label="Input to test with">
                  <legend>
                    As if the request carried{" "}
                    <small>(no content is sent)</small>
                  </legend>
                  {inputKinds.map((kind) => (
                    <label key={kind}>
                      <input
                        type="checkbox"
                        checked={testKinds.includes(kind)}
                        onChange={(e) =>
                          setTestKinds(
                            inputKinds.filter((k) =>
                              k === kind
                                ? e.target.checked
                                : testKinds.includes(k),
                            ),
                          )
                        }
                      />
                      {kind}
                    </label>
                  ))}
                </fieldset>
              )}
              {saved.session && (
                <label>
                  As a session holding{" "}
                  <small>(nothing is written to a real session)</small>
                  <select
                    aria-label="Session hold to test with"
                    value={testHold}
                    onChange={(e) => setTestHold(e.target.value)}
                  >
                    <option value="">
                      Nothing (a session's first request)
                    </option>
                    {(saved.strategy === "complexity"
                      ? tiers.filter((tier) => saved.tiers?.[tier])
                      : (saved.routes || []).map((r) => r.name)
                    ).map((name) => (
                      <option key={name}>{name}</option>
                    ))}
                  </select>
                </label>
              )}
              <button
                type="button"
                className="secondary"
                disabled={!sample.trim() && !conversation.trim()}
                onClick={() => void test()}
              >
                Test routing
              </button>
              {error && <p role="alert">{error}</p>}
              {decision && (
                <div aria-label="Routing decision">
                  <p>
                    <strong>{decision.route}</strong> → {decision.target} ·{" "}
                    {reasons[decision.reason] || decision.reason}
                  </p>
                  {(decision.tier || decision.detail) && (
                    <p>
                      {decision.tier ? `Tier ${decision.tier} · ` : ""}score{" "}
                      {decision.score} ·{" "}
                      {decision.signals?.join(", ") || "no signals"}
                      {decision.override || decision.detail
                        ? ` · ${details[decision.override || decision.detail || ""] || decision.override || decision.detail}`
                        : ""}
                      {decision.direction
                        ? ` · one tier ${decision.direction}`
                        : ""}
                    </p>
                  )}
                  {decision.classifier && (
                    <p>{classifierOutcome(decision.classifier)}</p>
                  )}
                  {decision.session_hold && (
                    <p aria-label="Session hold">
                      Session hold ({decision.session_hold.mode}):{" "}
                      {decision.session_hold.held
                        ? `the session holds ${decision.session_hold.held}; ${decision.session_hold.applied ? "the hold chose the alias" : "this request's own decision serves"}`
                        : "the session holds nothing yet; this request decides"}
                    </p>
                  )}
                  {decision.modality && (
                    <div aria-label="Input check">
                      <p>
                        Input: {decision.modality.input.join(", ")}
                        {decision.modality.from
                          ? ` · moved from ${decision.modality.from}`
                          : ""}
                        {decision.modality.refused === "not_permitted"
                          ? " · refused: only aliases the key may not call take it (403)"
                          : decision.modality.refused
                            ? " · refused: no alias takes it (422)"
                            : ""}
                      </p>
                      <ul>
                        {decision.modality.checked.map((c) => (
                          <li key={c.route + c.target}>
                            {c.route} → {c.target}:{" "}
                            {c.accepts ? "takes it" : "does not take it"} (
                            {modalitySources[c.source] || c.source})
                            {c.permitted ? "" : " · not allowed for the key"}
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                  {decision.dimensions && (
                    <table aria-label="Score by dimension">
                      <thead>
                        <tr>
                          <th scope="col">Dimension</th>
                          <th scope="col">Value</th>
                          <th scope="col">Weight</th>
                          <th scope="col">Adds</th>
                        </tr>
                      </thead>
                      <tbody>
                        {decision.dimensions.map((d) => (
                          <tr key={d.name}>
                            <td>{dimensionDefaults[d.name]?.[0] || d.name}</td>
                            <td>{d.value}</td>
                            <td>{d.weight}</td>
                            <td>{d.contribution}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  )}
                  <ul>
                    {decision.scores.map((s) => (
                      <li key={s.route}>
                        {s.route}: {s.score.toFixed(3)} / {s.threshold}
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </div>
          )}
        </>
      )}
    </fieldset>
  );
}
