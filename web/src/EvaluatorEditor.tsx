import { Modal } from "./Modal";
import { Help } from "./Help";
import { useEffect, useMemo, useRef, useState } from "react";
import { api, can, type Config, type Team } from "./api";
import {
  JudgeRoles,
  TeamSelect,
  VariableMapping,
  codeRuleTypes,
} from "./EvalsPage";
import type { EvaluationSettingsView } from "./EvaluationSettings";
import { Dialog } from "./EvaluatorParts";
import {
  CodeField,
  DecisionBuilder,
  TemplateGallery,
} from "./EvaluatorGallery";
import type { LibraryTemplate, TemplateCategory } from "./evaluatorLibrary.ts";
import { EvaluatorTestPane } from "./EvaluatorTestPane";
import { QueryBar } from "./QueryBar";
import { featureAvailable } from "./featureAccess";
import { customVariables, type JudgeVariables } from "./judgeVariables";
import type { QueryCatalogue } from "./queryLanguage.ts";
import {
  blankDraft,
  costBasisLabel,
  defaultFilter,
  draftOf,
  draftProblem,
  evaluatorPayload,
  insertAt,
  noModel,
  pathVariablesFor,
  queryScopeOf,
  routePriceText,
  runsOnLabels,
  scopeHelp,
  scopeLabels,
  tracesHref,
  typeHelp,
  typeLabels,
  weeklyCostText,
  type CostEstimate,
  type EvaluatorDraft,
  type EvaluatorOutput,
  type EvaluatorScope,
  type EvaluatorType,
  type EvaluatorRecord,
  type PassOp,
  type RunsOn,
  type TestTarget,
} from "./evaluators.ts";

// The evaluator editor: the definition on the left, a test on
// real traffic on the right. Save draft writes a new version that runs on
// nothing; Publish saves and makes that version the one live traffic
// runs, after saying what it is expected to judge and cost in a week.

// A template of the library, or a draft another screen made
// (Topics), which names its team and the query it targets.
export type EvaluatorTemplate = LibraryTemplate;

type Preview = {
  scope: string;
  unit: string;
  matches: Record<string, number>;
  matching_traces?: Record<string, number>;
  targets: TestTarget[];
  query_scope: string;
  matching_query: string;
  truncated?: boolean;
  sampled_weekly: number;
  captured_7d?: number;
  cost?: CostEstimate;
  warnings: string[];
};

const passOps: [PassOp, string][] = [
  ["gte", "≥"],
  ["gt", ">"],
  ["lte", "≤"],
  ["lt", "<"],
  ["eq", "="],
];

// applyTemplate fills a draft from a template: every field stays
// editable afterwards. A copy of one of the team's evaluators keeps its
// filter; a template's filter joins the draft's default.
export function applyTemplate(
  draft: EvaluatorDraft,
  t: EvaluatorTemplate,
  judges: { llm?: string; decision?: string } = {},
): EvaluatorDraft {
  const kind = t.kind ?? "llm_judge";
  const out = t.output as EvaluatorOutput;
  const pass = out.pass;
  const scope = kind === "rule" ? "span" : (t.scope ?? draft.scope);
  const judge =
    kind === "decision"
      ? (judges.decision ?? draft.judge_model)
      : kind === "llm_judge"
        ? (judges.llm ?? draft.judge_model)
        : draft.judge_model;
  const filter = t.copy_of
    ? (t.filter ?? draft.filter)
    : t.filter
      ? `${draft.filter} ${t.filter}`.trim()
      : scope !== draft.scope
        ? scope === "span"
          ? draft.filter
          : "origin:app"
        : draft.filter;
  return {
    ...draft,
    kind,
    scope,
    team_id: t.team_id ?? draft.team_id,
    filter,
    name: t.name,
    description: t.copy_of ? (t.description ?? "") : draft.description,
    judge_model: judge,
    prompt: t.prompt ?? draft.prompt,
    code: t.code ?? draft.code,
    rule: t.rule ?? draft.rule,
    multimodal: !!t.multimodal,
    question: out.question ?? "",
    options: out.options ?? {},
    data_type: out.data_type,
    min: String(out.min ?? 0),
    max: String(out.max ?? 1),
    categories: (out.categories || []).join(", "),
    pass_op: pass?.labels?.length
      ? ""
      : (pass?.op ?? (out.data_type === "boolean" ? "eq" : "")),
    pass_value:
      pass?.value !== undefined
        ? String(pass.value)
        : out.data_type === "boolean"
          ? "1"
          : "",
    pass_labels: (pass?.labels || []).join(", "),
  };
}

export function EvaluatorEditor({
  id,
  template,
  config,
  csrf,
  teams,
  judgeModels,
  settings,
  canPublish,
  canTest,
  onCancel,
  onSaved,
  onPublished,
  onOpenTrace,
  sample,
}: {
  // A span the new evaluator is tested on first.
  sample?: { trace_id: string; span_id: string; team?: string };
  // The evaluator being edited; empty for a new one.
  id: string;
  // A template the new evaluator starts from (the empty state's choice).
  template?: EvaluatorTemplate;
  config: Config;
  csrf: string;
  teams: Team[];
  judgeModels: Config["models"];
  settings: EvaluationSettingsView | null;
  canPublish: boolean;
  canTest: boolean;
  onCancel: () => void;
  // A draft was saved: the editor stays open on it.
  onSaved: (ev: EvaluatorRecord, publishing?: boolean) => void;
  onPublished: (ev: EvaluatorRecord) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  // A decision model answers without a chat reply: an alias that offers
  // systemone and not chat.
  const decisionModels = judgeModels.filter(
    (m) =>
      !!m.capabilities?.length &&
      m.capabilities.includes("systemone") &&
      !m.capabilities.includes("chat"),
  );
  const llmModels = judgeModels.filter((m) => !decisionModels.includes(m));
  const [draft, setDraftState] = useState<EvaluatorDraft | null>(() =>
    id
      ? null
      : template
        ? applyTemplate(blankDraft(llmModels[0]?.id || ""), template, {
            llm: llmModels[0]?.id,
            decision: decisionModels[0]?.id,
          })
        : blankDraft(llmModels[0]?.id || ""),
  );
  // The filter as the query bar last received it from outside (a new
  // scope's default, a loaded evaluator); what is typed lives in the draft.
  const [filterSeed, setFilterSeed] = useState(() => draft?.filter ?? "");
  const [loadError, setLoadError] = useState("");
  const [saved, setSaved] = useState<EvaluatorRecord | null>(null);
  useEffect(() => {
    if (!id || draft?.id === id) return;
    let live = true;
    setLoadError("");
    api<EvaluatorRecord>(`/evals/evaluators/${encodeURIComponent(id)}`)
      .then((ev) => {
        if (!live) return;
        setSaved(ev);
        setDraftState(draftOf(ev));
        setFilterSeed(ev.filter ?? "");
      })
      .catch((e: Error) => live && setLoadError(e.message));
    return () => {
      live = false;
    };
  }, [id]);
  const [templates, setTemplates] = useState<EvaluatorTemplate[]>([]);
  const [categories, setCategories] = useState<TemplateCategory[]>([]);
  const [templateID, setTemplateID] = useState(template?.id ?? "");
  // The library: its categories, and the team's own evaluators
  // to start from.
  const codeOn = featureAvailable(config, "code_evaluators");
  const [gallery, setGallery] = useState(false);
  const [own, setOwn] = useState<EvaluatorRecord[]>([]);
  useEffect(() => {
    if (id) return;
    let live = true;
    api<{ data: EvaluatorTemplate[]; categories?: TemplateCategory[] }>(
      "/evals/evaluator-templates",
    )
      .then((r) => {
        if (!live) return;
        setTemplates(r.data || []);
        setCategories(r.categories || []);
      })
      .catch(() => live && setTemplates([]));
    return () => {
      live = false;
    };
  }, [id]);
  useEffect(() => {
    if (!gallery) return;
    let live = true;
    api<{ data: EvaluatorRecord[] }>("/evals/evaluators")
      .then((r) => live && setOwn(r.data || []))
      .catch(() => live && setOwn([]));
    return () => {
      live = false;
    };
  }, [gallery]);
  const [notice, setNotice] = useState({ text: "", ok: true });
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const promptBox = useRef<HTMLTextAreaElement>(null);
  const pendingCaret = useRef<number | null>(null);
  useEffect(() => {
    if (pendingCaret.current === null || !promptBox.current) return;
    const at = pendingCaret.current;
    pendingCaret.current = null;
    promptBox.current.focus();
    promptBox.current.setSelectionRange(at, at);
  });

  const payload = useMemo(
    () => (draft ? evaluatorPayload(draft) : {}),
    [draft],
  );
  const payloadKey = JSON.stringify(payload);
  const problem = draft ? draftProblem(draft) : "Loading…";

  // The live preview: what the filter matches and what running on it is
  // expected to cost, asked after a pause in typing.
  const [preview, setPreview] = useState<{
    key: string;
    data?: Preview;
    error?: string;
  }>({ key: "" });
  const previewKey = draft?.team_id ? payloadKey : "";
  useEffect(() => {
    if (!previewKey) return;
    const controller = new AbortController();
    const timer = window.setTimeout(() => {
      api<Preview>(
        "/evals/evaluators/preview",
        {
          method: "POST",
          body: JSON.stringify({ evaluator: JSON.parse(previewKey) }),
          signal: controller.signal,
        },
        csrf,
      )
        .then((data) => setPreview({ key: previewKey, data }))
        .catch((e: Error) => {
          if (!controller.signal.aborted)
            setPreview({ key: previewKey, error: e.message });
        });
    }, 450);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [previewKey, csrf]);
  // The last answer stays on screen while the next one is asked.
  const shown = preview.data;
  const stale = preview.key !== previewKey;

  // The field catalogue of the filter's scope, for the query bar.
  const full = featureAvailable(config, "trace_query");
  const queryScope = queryScopeOf(
    draft?.kind === "rule" ? "span" : (draft?.scope ?? "span"),
  );
  const [catalogue, setCatalogue] = useState<QueryCatalogue | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    api<QueryCatalogue>(
      full ? `/query/fields?scope=${queryScope}` : "/traces/fields",
      { signal: controller.signal },
    )
      // A catalogue without its fields is no catalogue: the query bar
      // completes nothing rather than failing.
      .then((r) => setCatalogue(Array.isArray(r?.fields) ? r : null))
      .catch(() => undefined);
    return () => controller.abort();
  }, [full, queryScope]);

  if (loadError || !draft)
    return (
      <Modal title={id ? "Edit evaluator" : "New evaluator"} onClose={onCancel}>
        {loadError ? (
          <p className="identity-message" role="alert">
            {loadError}
          </p>
        ) : (
          <p role="status">Loading the evaluator…</p>
        )}
      </Modal>
    );

  const set = (patch: Partial<EvaluatorDraft>) =>
    setDraftState((d) => (d ? { ...d, ...patch } : d));
  const isNew = !draft.id;
  const managed = saved?.managed_by === "yaml";
  const scope: EvaluatorScope = draft.kind === "rule" ? "span" : draft.scope;
  // A new scope or type moves an untouched default filter with it; a
  // filter someone wrote is kept.
  const moveFilter = (nextScope: EvaluatorScope, nextKind: EvaluatorType) => {
    const untouched =
      draft.filter.trim() === "" ||
      (["span", "trace", "session"] as EvaluatorScope[]).some((s) =>
        (["llm_judge", "rule", "code"] as EvaluatorType[]).some(
          (k) => defaultFilter(s, k) === draft.filter.trim(),
        ),
      );
    if (!untouched) return {};
    const filter = defaultFilter(nextScope, nextKind);
    setFilterSeed(filter);
    return { filter };
  };
  const judgeDefaults = {
    llm: llmModels[0]?.id,
    decision: decisionModels[0]?.id,
  };
  const setKind = (kind: EvaluatorType) => {
    const nextScope = kind === "rule" ? "span" : draft.scope;
    set({
      kind,
      scope: nextScope,
      judge_model:
        kind === "decision"
          ? decisionModels[0]?.id || ""
          : kind === "llm_judge"
            ? llmModels.find((m) => m.id === draft.judge_model)?.id ||
              llmModels[0]?.id ||
              ""
            : draft.judge_model,
      data_type:
        kind === "rule" && draft.data_type === "categorical"
          ? "boolean"
          : draft.data_type,
      ...moveFilter(nextScope, kind),
    });
  };

  async function save(): Promise<EvaluatorRecord | undefined> {
    const ev = await api<EvaluatorRecord>(
      draft!.id
        ? `/evals/evaluators/${encodeURIComponent(draft!.id)}`
        : "/evals/evaluators",
      { method: draft!.id ? "PUT" : "POST", body: JSON.stringify(payload) },
      csrf,
    );
    setSaved(ev);
    setDraftState((d) => (d ? { ...d, id: ev.id } : d));
    return ev;
  }
  async function act(action: () => Promise<void>) {
    setBusy(true);
    setNotice({ text: "", ok: true });
    try {
      await action();
    } catch (e) {
      setNotice({ text: (e as Error).message, ok: false });
    } finally {
      setBusy(false);
    }
  }
  const saveDraft = () =>
    act(async () => {
      const ev = await save();
      if (!ev) return;
      setNotice({
        text: `${ev.name} saved as version ${ev.version}. It runs on live traffic once published.`,
        ok: true,
      });
      onSaved(ev);
    });
  const publish = () =>
    act(async () => {
      setConfirm(false);
      const ev = await save();
      if (!ev) return;
      // The draft is saved even when the publication is refused.
      onSaved(ev, true);
      const out = await api<EvaluatorRecord>(
        `/evals/evaluators/${encodeURIComponent(ev.id)}/publish`,
        { method: "POST", body: "{}" },
        csrf,
      );
      onPublished(out);
    });
  const rule = draft.rule;
  const maxTargets = settings?.evaluation.test_max_targets ?? 10;
  const idleDefault =
    scope === "trace"
      ? settings?.seconds?.trace_idle
      : settings?.seconds?.session_idle;
  const models = draft.kind === "decision" ? decisionModels : llmModels;

  return (
    <Modal
      title={isNew ? "New evaluator" : `Edit ${draft.name || "evaluator"}`}
      onClose={onCancel}
      busy={busy}
      wide
      help={
        <Help>
          {isNew
            ? "Saving creates version 1 as a draft; nothing runs until a version is published."
            : `Version ${saved?.version ?? "—"}${saved?.published_version !== undefined ? ` · published version ${saved.published_version}` : " · not published"}. Saving creates a new version.`}
        </Help>
      }
    >
      <div className="evaluator-editor">
        <header className="evaluator-head">
          <div className="identity-actions" aria-label="Editor actions">
            <button
              type="button"
              className="identity-button"
              onClick={onCancel}
            >
              Cancel
            </button>
            <button
              type="button"
              className="identity-button"
              disabled={busy || !!problem || managed}
              onClick={() => void saveDraft()}
            >
              Save draft
            </button>
            {canPublish && (
              <button
                type="button"
                className="identity-button primary"
                disabled={busy || !!problem || managed}
                onClick={() => setConfirm(true)}
              >
                Publish
              </button>
            )}
          </div>
        </header>
        {managed && (
          <p className="evaluator-note" role="note">
            This evaluator is declared in the configuration file and is
            read-only here.
          </p>
        )}
        {!canPublish && (
          <p className="evaluator-note" role="note">
            Publishing needs the <code>evaluators:publish</code> permission: you
            can save drafts, and someone with it publishes them.
          </p>
        )}
        {notice.text && (
          <div
            className={notice.ok ? "success-banner" : "identity-message"}
            role="status"
          >
            {notice.text}
          </div>
        )}
        {problem && (
          <p className="muted" role="status" aria-label="What is missing">
            {problem}
          </p>
        )}
        <div className="evaluator-editor-columns">
          <div className="panel identity-form" aria-label="Evaluator form">
            <div className="identity-grid">
              {isNew && templates.length > 0 && (
                <label className="identity-wide evals-template">
                  Start from a template
                  <select
                    value={templateID}
                    onChange={(e) => {
                      setTemplateID(e.target.value);
                      const t = templates.find((x) => x.id === e.target.value);
                      if (t)
                        setDraftState(applyTemplate(draft, t, judgeDefaults));
                    }}
                  >
                    <option value="">Blank evaluator</option>
                    {templates
                      .filter((t) => codeOn || t.kind !== "code")
                      .map((t) => (
                        <option key={t.id} value={t.id}>
                          {t.name}
                        </option>
                      ))}
                  </select>
                  {codeOn && (
                    <button
                      type="button"
                      className="link-button"
                      onClick={() => setGallery(true)}
                    >
                      Browse the library
                    </button>
                  )}
                  {templates.find((t) => t.id === templateID) && (
                    <small>
                      {templates.find((t) => t.id === templateID)!.description}
                    </small>
                  )}
                </label>
              )}
              {isNew ? (
                <TeamSelect
                  teams={teams}
                  value={draft.team_id}
                  onChange={(team_id) => set({ team_id })}
                />
              ) : (
                <label>
                  Team
                  <input
                    value={
                      teams.find((t) => t.id === draft.team_id)?.name ||
                      draft.team_id
                    }
                    readOnly
                  />
                </label>
              )}
              <div className="field-with-help">
                <label>
                  Name
                  <input
                    aria-label="Name"
                    value={draft.name}
                    maxLength={80}
                    onChange={(e) => set({ name: e.target.value })}
                  />
                </label>
                <Help>
                  Also the result name and the query field{" "}
                  <code>evaluation.{draft.name.trim() || "<name>"}</code>.
                </Help>
              </div>
              <label className="identity-wide">
                Description
                <input
                  aria-label="Description"
                  value={draft.description}
                  maxLength={500}
                  onChange={(e) => set({ description: e.target.value })}
                />
              </label>
            </div>
            {isNew ? (
              <fieldset
                className="evaluator-choices"
                aria-label="Evaluator type"
              >
                <legend>Type</legend>
                {(
                  (codeOn
                    ? ["llm_judge", "decision", "code", "rule"]
                    : ["llm_judge", "decision", "rule"]) as EvaluatorType[]
                ).map((kind) => (
                  <label key={kind}>
                    <input
                      type="radio"
                      name="evaluator-type"
                      checked={draft.kind === kind}
                      disabled={
                        (kind === "decision" && !decisionModels.length) ||
                        (kind === "llm_judge" && !llmModels.length)
                      }
                      onChange={() => setKind(kind)}
                    />
                    <span>
                      <strong>{typeLabels[kind]}</strong>
                      <small>
                        {typeHelp[kind]}
                        {kind === "decision" && !decisionModels.length
                          ? " No decision model is configured."
                          : ""}
                      </small>
                    </span>
                  </label>
                ))}
              </fieldset>
            ) : (
              <p className="muted">Type: {typeLabels[draft.kind]}</p>
            )}
            <div className="identity-grid">
              {draft.kind === "rule" ? (
                <>
                  <label>
                    Rule
                    <select
                      aria-label="Rule"
                      value={rule.type}
                      onChange={(e) => set({ rule: { type: e.target.value } })}
                    >
                      {Object.entries(codeRuleTypes).map(([type, label]) => (
                        <option key={type} value={type}>
                          {label}
                        </option>
                      ))}
                    </select>
                  </label>
                  {[
                    "exact_match",
                    "contains",
                    "not_contains",
                    "json_field_equals",
                  ].includes(rule.type) && (
                    <label>
                      Value
                      <input
                        aria-label="Rule value"
                        value={rule.value ?? ""}
                        maxLength={2000}
                        onChange={(e) =>
                          set({ rule: { ...rule, value: e.target.value } })
                        }
                      />
                    </label>
                  )}
                  {rule.type === "regex" && (
                    <label>
                      Pattern
                      <input
                        aria-label="Rule pattern"
                        value={rule.pattern ?? ""}
                        maxLength={500}
                        onChange={(e) =>
                          set({ rule: { ...rule, pattern: e.target.value } })
                        }
                      />
                    </label>
                  )}
                  {rule.type === "json_field_equals" && (
                    <label>
                      Path
                      <input
                        aria-label="Rule path"
                        value={rule.path ?? ""}
                        placeholder="user.country"
                        onChange={(e) =>
                          set({ rule: { ...rule, path: e.target.value } })
                        }
                      />
                    </label>
                  )}
                  {rule.type === "length_between" &&
                    (["min", "max"] as const).map((f) => (
                      <label key={f}>
                        {f === "min" ? "Min characters" : "Max characters"}
                        <input
                          type="number"
                          min={0}
                          value={rule[f] ?? ""}
                          onChange={(e) =>
                            set({
                              rule: { ...rule, [f]: Number(e.target.value) },
                            })
                          }
                        />
                      </label>
                    ))}
                  {!["json_valid", "length_between"].includes(rule.type) && (
                    <label className="identity-check-inline">
                      <input
                        type="checkbox"
                        checked={!!rule.case_insensitive}
                        onChange={(e) =>
                          set({
                            rule: {
                              ...rule,
                              case_insensitive: e.target.checked,
                            },
                          })
                        }
                      />
                      Ignore case
                    </label>
                  )}
                </>
              ) : draft.kind === "code" ? null : (
                <label>
                  Judge route
                  <select
                    aria-label="Judge route"
                    value={draft.judge_model}
                    onChange={(e) => set({ judge_model: e.target.value })}
                  >
                    {!models.some((m) => m.id === draft.judge_model) && (
                      <option value={draft.judge_model}>
                        {draft.judge_model || "Choose a route"}
                      </option>
                    )}
                    {models.map((m) => (
                      <option key={m.id} value={m.id}>
                        {m.id}
                      </option>
                    ))}
                  </select>
                  <small>A model alias of this gateway.</small>
                  {routePriceText(preview.data?.cost) && (
                    <small
                      className={
                        preview.data?.cost?.basis === "unknown"
                          ? "evaluator-field-warning"
                          : undefined
                      }
                      role="note"
                      aria-label="Judge route price"
                    >
                      {routePriceText(preview.data?.cost)}
                    </small>
                  )}
                </label>
              )}
              <label>
                Output
                <select
                  aria-label="Output"
                  value={draft.data_type}
                  onChange={(e) => {
                    const data_type = e.target
                      .value as EvaluatorDraft["data_type"];
                    set({
                      data_type,
                      pass_op: data_type === "boolean" ? "eq" : "",
                      pass_value: data_type === "boolean" ? "1" : "",
                      pass_labels: "",
                    });
                  }}
                >
                  <option value="boolean">Boolean</option>
                  <option value="numeric">Numeric range</option>
                  {draft.kind !== "rule" && (
                    <option value="categorical">Categories</option>
                  )}
                </select>
              </label>
              {draft.data_type === "numeric" && (
                <>
                  <label>
                    Min
                    <input
                      type="number"
                      value={draft.min}
                      onChange={(e) => set({ min: e.target.value })}
                    />
                  </label>
                  <label>
                    Max
                    <input
                      type="number"
                      value={draft.max}
                      onChange={(e) => set({ max: e.target.value })}
                    />
                  </label>
                </>
              )}
              {draft.data_type === "categorical" && (
                <label className="identity-wide">
                  Categories (comma separated)
                  <input
                    aria-label="Categories"
                    value={draft.categories}
                    onChange={(e) => set({ categories: e.target.value })}
                  />
                </label>
              )}
              {draft.data_type === "boolean" && (
                <label>
                  Pass criteria
                  <select
                    aria-label="Pass criteria"
                    value={draft.pass_op === "eq" ? draft.pass_value : ""}
                    onChange={(e) =>
                      set({
                        pass_op: e.target.value ? "eq" : "",
                        pass_value: e.target.value,
                      })
                    }
                  >
                    <option value="1">true passes</option>
                    <option value="0">false passes</option>
                    <option value="">None (no pass or fail)</option>
                  </select>
                </label>
              )}
              {draft.data_type === "numeric" && (
                <>
                  <label>
                    Pass criteria
                    <select
                      aria-label="Pass criteria"
                      value={draft.pass_op}
                      onChange={(e) =>
                        set({ pass_op: e.target.value as "" | PassOp })
                      }
                    >
                      <option value="">None (no pass or fail)</option>
                      {passOps.map(([op, sign]) => (
                        <option key={op} value={op}>
                          score {sign}
                        </option>
                      ))}
                    </select>
                  </label>
                  {draft.pass_op && (
                    <label>
                      Pass value
                      <input
                        aria-label="Pass value"
                        type="number"
                        value={draft.pass_value}
                        onChange={(e) => set({ pass_value: e.target.value })}
                      />
                    </label>
                  )}
                </>
              )}
              {draft.data_type === "categorical" && (
                <label className="identity-wide">
                  Passing categories (comma separated; empty for no pass or
                  fail)
                  <input
                    aria-label="Passing categories"
                    value={draft.pass_labels}
                    onChange={(e) => set({ pass_labels: e.target.value })}
                  />
                </label>
              )}
              {!noModel(draft.kind) && (
                <label className="identity-wide">
                  {draft.kind === "decision" ? "State" : "Prompt"} —{" "}
                  {"{{input}}"}, {"{{output}}"} and {"{{expected}}"} work as
                  they are; a path such as {"{{span.model}}"} reads the target;
                  any other {"{{name}}"} is mapped below
                  <textarea
                    ref={promptBox}
                    aria-label="Prompt"
                    rows={7}
                    value={draft.prompt}
                    onChange={(e) => set({ prompt: e.target.value })}
                  />
                </label>
              )}
            </div>
            {draft.kind === "code" && (
              <CodeField
                code={draft.code}
                scope={scope}
                onChange={(code) => set({ code })}
              />
            )}
            {draft.kind === "decision" && (
              <DecisionBuilder
                question={draft.question}
                options={draft.options}
                categories={
                  draft.data_type === "categorical"
                    ? draft.categories
                        .split(",")
                        .map((c) => c.trim())
                        .filter(Boolean)
                    : []
                }
                prompt={draft.prompt}
                onChange={(patch) => set(patch)}
              />
            )}
            {!noModel(draft.kind) && (
              <details className="evaluator-paths">
                <summary>
                  Path variables of a {scopeLabels[scope].toLowerCase()}{" "}
                  evaluator
                </summary>
                <p className="muted">
                  Click one to insert it at the prompt&apos;s cursor. The server
                  reads each from the target when the evaluator runs.
                </p>
                <ul aria-label="Path variables">
                  {pathVariablesFor(scope).map((p) => (
                    <li key={p.path}>
                      <button
                        type="button"
                        className="trace-chip trace-chip-link"
                        aria-label={`Insert ${p.path}`}
                        onClick={() => {
                          const box = promptBox.current;
                          const next = insertAt(
                            draft.prompt,
                            box?.selectionStart ?? draft.prompt.length,
                            box?.selectionEnd ?? draft.prompt.length,
                            p.path,
                          );
                          pendingCaret.current = next.caret;
                          set({ prompt: next.text });
                        }}
                      >
                        {`{{${p.path}}}`}
                      </button>
                      <span>{p.help}</span>
                    </li>
                  ))}
                </ul>
              </details>
            )}
            {!noModel(draft.kind) && (
              <>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={draft.multimodal}
                    onChange={(e) => set({ multimodal: e.target.checked })}
                  />
                  Multimodal: send the images in the input to the judge (up to
                  5; the judge model must accept images)
                </label>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={draft.include_reasoning}
                    onChange={(e) =>
                      set({ include_reasoning: e.target.checked })
                    }
                  />
                  Include the model&apos;s reasoning: the judge also reads the
                  reasoning captured apart from the answer (needs
                  content_capture_reasoning)
                </label>
                <JudgeRoles
                  system={draft.system}
                  examples={draft.examples}
                  onChange={(system, examples) => set({ system, examples })}
                />
                {customVariables(draft.prompt).length > 0 && (
                  <VariableMapping
                    prompt={draft.prompt}
                    variables={draft.variables as JudgeVariables}
                    sample={{
                      input: "",
                      output: "",
                      expected: "",
                      metadata: "",
                    }}
                    onChange={(variables) => set({ variables })}
                  />
                )}
              </>
            )}
            <fieldset className="evaluator-choices" aria-label="Scope">
              <legend>Scope</legend>
              {(["span", "trace", "session"] as EvaluatorScope[]).map((s) => (
                <label key={s}>
                  <input
                    type="radio"
                    name="evaluator-scope"
                    checked={scope === s}
                    disabled={draft.kind === "rule" && s !== "span"}
                    onChange={() =>
                      set({
                        scope: s,
                        idle_seconds: "",
                        ...moveFilter(s, draft.kind),
                      })
                    }
                  />
                  <span>
                    <strong>{scopeLabels[s]}</strong>
                    <small>{scopeHelp[s]}</small>
                  </span>
                </label>
              ))}
              {draft.kind === "rule" && (
                <small>A rule checks one answer: its scope is the span.</small>
              )}
            </fieldset>
            <fieldset className="evaluator-filter-field" aria-label="Filter">
              <legend>
                Filter — which {queryScope} the evaluator runs on (query
                language)
              </legend>
              {scope === "span" && (
                <small className="muted" role="note" aria-label="Filter scope">
                  A span evaluator filters the span itself: <code>child.</code>{" "}
                  and <code>parent.</code> terms are for trace and session
                  evaluators.
                </small>
              )}
              <QueryBar
                scope={queryScope}
                value={filterSeed}
                catalogue={catalogue}
                full={full}
                csrf={csrf}
                placeholder={defaultFilter(scope, draft.kind)}
                runLabel="Apply"
                onDraft={(filter) => set({ filter })}
                onRun={(filter) => {
                  setFilterSeed(filter);
                  set({ filter });
                }}
              />
              <section
                className="evaluator-preview"
                aria-label="Filter preview"
                aria-busy={stale}
              >
                {!draft.team_id ? (
                  <p className="muted">
                    Choose a team to see what this filter matches.
                  </p>
                ) : preview.key === previewKey && preview.error ? (
                  <p className="identity-message" role="alert">
                    {preview.error}
                  </p>
                ) : !shown ? (
                  <p className="muted">Counting the matching traffic…</p>
                ) : (
                  <>
                    <dl>
                      <div>
                        <dt>Matches · 24 h</dt>
                        <dd>
                          {(shown.matches["24h"] ?? 0).toLocaleString("en")}{" "}
                          {shown.unit}
                        </dd>
                      </div>
                      <div>
                        <dt>Matches · 7 d</dt>
                        <dd>
                          {(shown.matches["7d"] ?? 0).toLocaleString("en")}{" "}
                          {shown.unit}
                          {shown.truncated ? " or more" : ""}
                        </dd>
                      </div>
                      <div>
                        <dt>Sampled weekly volume</dt>
                        <dd>
                          {shown.sampled_weekly.toLocaleString("en")} runs
                        </dd>
                      </div>
                      <div>
                        <dt>Weekly cost</dt>
                        <dd>
                          {weeklyCostText(shown.cost)}
                          {shown.cost && costBasisLabel(shown.cost) && (
                            <small>{costBasisLabel(shown.cost)}</small>
                          )}
                        </dd>
                      </div>
                      {shown.captured_7d !== undefined && (
                        <div>
                          <dt>Captured for evaluation · 7 d</dt>
                          <dd>
                            {shown.captured_7d.toLocaleString("en")} of{" "}
                            {(shown.matches["7d"] ?? 0).toLocaleString("en")}{" "}
                            spans
                          </dd>
                        </div>
                      )}
                    </dl>
                    {shown.warnings.map((w) => (
                      <p key={w} className="evaluator-warning" role="note">
                        {w}
                      </p>
                    ))}
                    <a
                      className="link-button"
                      href={tracesHref(shown.query_scope, shown.matching_query)}
                      target="_blank"
                      rel="noreferrer"
                    >
                      View matching traffic
                    </a>
                  </>
                )}
              </section>
            </fieldset>
            <div className="identity-grid">
              <label>
                Sampling (%)
                <input
                  aria-label="Sampling percent"
                  type="number"
                  min={0.01}
                  max={100}
                  step="any"
                  value={draft.sample_percent}
                  onChange={(e) => set({ sample_percent: e.target.value })}
                />
              </label>
              <label>
                Runs on
                <select
                  aria-label="Runs on"
                  value={draft.runs_on}
                  onChange={(e) => set({ runs_on: e.target.value as RunsOn })}
                >
                  {(Object.keys(runsOnLabels) as RunsOn[]).map((r) => (
                    <option key={r} value={r}>
                      {runsOnLabels[r]}
                    </option>
                  ))}
                </select>
              </label>
              {draft.kind === "llm_judge" && (
                <>
                  <label>
                    Temperature (0–2)
                    <input
                      aria-label="Temperature"
                      type="number"
                      min={0}
                      max={2}
                      step="0.1"
                      placeholder="0"
                      value={draft.temperature}
                      onChange={(e) => set({ temperature: e.target.value })}
                    />
                  </label>
                  <label>
                    Max tokens (16–8192)
                    <input
                      aria-label="Max tokens"
                      type="number"
                      min={16}
                      max={8192}
                      placeholder="Default"
                      value={draft.max_tokens}
                      onChange={(e) => set({ max_tokens: e.target.value })}
                    />
                  </label>
                </>
              )}
              {!noModel(draft.kind) && (
                <div className="field-with-help">
                  <label>
                    Daily cost ceiling (USD)
                    <input
                      aria-label="Daily cost ceiling"
                      inputMode="decimal"
                      placeholder="None"
                      value={draft.max_daily_cost_usd}
                      onChange={(e) =>
                        set({ max_daily_cost_usd: e.target.value })
                      }
                    />
                  </label>
                  <Help>
                    Past it the evaluator pauses until the next UTC day.
                  </Help>
                </div>
              )}
              {scope !== "span" && (
                <div className="field-with-help">
                  <label>
                    Idle window (seconds)
                    <input
                      aria-label="Idle window"
                      type="number"
                      min={5}
                      max={86400}
                      placeholder={
                        idleDefault === undefined
                          ? "Default"
                          : `${idleDefault} (default)`
                      }
                      value={draft.idle_seconds}
                      onChange={(e) => set({ idle_seconds: e.target.value })}
                    />
                  </label>
                  <Help>
                    How long the {scope} must be quiet before it is judged.
                  </Help>
                </div>
              )}
            </div>
            <label className="identity-check-inline">
              <input
                type="checkbox"
                checked={draft.tracing}
                onChange={(e) => set({ tracing: e.target.checked })}
              />
              Tracing: store a judge span for each run, linked to what it judged
            </label>
          </div>
          <EvaluatorTestPane
            evaluatorID={draft.id}
            payload={payload}
            problem={problem}
            scope={scope}
            targets={shown?.targets ?? []}
            maxTargets={maxTargets}
            canTest={canTest}
            canListTargets={can(config, "logs:read")}
            csrf={csrf}
            onOpenTrace={onOpenTrace}
            sample={sample}
          />
        </div>
        {gallery && (
          <TemplateGallery
            templates={templates}
            categories={categories}
            own={own.filter(
              (e) => !draft.team_id || e.team_id === draft.team_id,
            )}
            codeOn={codeOn}
            onClose={() => setGallery(false)}
            onScratch={(kind) => {
              setGallery(false);
              setTemplateID("");
              setKind(kind);
            }}
            onPick={(t) => {
              setGallery(false);
              setTemplateID(t.copy_of ? "" : t.id);
              setDraftState(applyTemplate(draft, t, judgeDefaults));
              if (t.filter || t.copy_of)
                setFilterSeed(applyTemplate(draft, t, judgeDefaults).filter);
            }}
          />
        )}
        {confirm && (
          <Dialog
            label={`Publish ${draft.name.trim()}`}
            onClose={() => setConfirm(false)}
          >
            <p>
              The draft is saved as a new version and that version starts
              running on {runsOnLabels[draft.runs_on].toLowerCase()}.
            </p>
            <dl
              className="evaluator-publish-facts"
              aria-label="Expected volume"
            >
              <div>
                <dt>Expected weekly volume</dt>
                <dd>
                  {shown && !stale
                    ? `${shown.sampled_weekly.toLocaleString("en")} runs (${(shown.matches["7d"] ?? 0).toLocaleString("en")} matching ${shown.unit} × ${draft.sample_percent}% sampling)`
                    : "Not measured yet"}
                </dd>
              </div>
              <div>
                <dt>Expected weekly cost</dt>
                <dd>
                  {shown && !stale
                    ? weeklyCostText(shown.cost)
                    : "Not measured yet"}
                </dd>
              </div>
            </dl>
            <div className="evaluator-dialog-foot">
              <button
                type="button"
                className="identity-button"
                onClick={() => setConfirm(false)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="identity-button primary"
                disabled={busy}
                onClick={() => void publish()}
              >
                Save and publish
              </button>
            </div>
          </Dialog>
        )}
      </div>
    </Modal>
  );
}
