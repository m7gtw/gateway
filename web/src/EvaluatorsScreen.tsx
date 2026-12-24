import { RowMenu } from "./RowMenu";
import { Help } from "./Help";
import { useEffect, useState } from "react";
import { Plus } from "lucide-react";
import { api, can, time, type Config, type Team } from "./api";
import {
  costText,
  healthClasses,
  healthDetail,
  healthText,
  type EvaluatorHealth,
  type EvaluatorSeed,
} from "./EvalsPage";
import { EvalsAction, EvalsEmpty } from "./EvalsEmpty";
import {
  EvaluationSettings,
  useEvaluationSettings,
} from "./EvaluationSettings";
import { EvaluatorEditor, type EvaluatorTemplate } from "./EvaluatorEditor";
import { RecommendedTemplates, TemplateGallery } from "./EvaluatorGallery";
import { featureAvailable } from "./featureAccess";
import {
  recommendedTemplates,
  type TemplateCategory,
} from "./evaluatorLibrary.ts";
import {
  MonitorsCount,
  type EvaluatorAutomations,
  type EvaluatorMonitoring,
} from "./EvaluatorMonitors";
import { EvaluatorPage } from "./EvaluatorPage";
import { EvaluatorChips, Sparkline, useNarrow } from "./EvaluatorParts";
import { ListView, type ViewColumn } from "./ListView";
import { monitorsOfEvaluator } from "./monitors.ts";
import {
  evaluatorHash,
  evaluatorType,
  parseEvaluatorHash,
  percentText,
  statusLabels,
  typeLabels,
  type EvaluatorFigures,
  type EvaluatorRoute,
  type EvaluatorStatus,
  type EvaluatorRecord,
} from "./evaluators.ts";

// Evaluators (flag evaluators): the evaluator list, and
// from it the evaluator page and the editor, each with its own address
// under #/evals/evaluators so a reload stays where it was. With the flag
// off the Evals screen keeps its earlier evaluator list and rules.

type ExternalEvaluator = {
  team_id: string;
  name: string;
  metric_type: string;
  scopes: string[];
  sources: string[];
  results: number;
  errors: number;
  pass_rate?: number;
};
// What the published version runs on live traffic; the row itself is the
// latest definition, which may be a draft ahead of it.
type LiveConfiguration = {
  version: number;
  scope: string;
  filter: string;
  sample_rate: number;
  runs_on: string;
};
type Row = EvaluatorRecord & {
  health?: EvaluatorHealth;
  figures?: EvaluatorFigures;
  live?: LiveConfiguration;
};
const liveFilter = (ev: Row) => (ev.live ? ev.live.filter : ev.filter) || "";
const liveSampling = (ev: Row) =>
  (ev.live ? ev.live.sample_rate : ev.sample_rate) ?? 1;
type Listing = {
  data: EvaluatorRecord[];
  health?: Record<string, EvaluatorHealth>;
  figures?: Record<string, EvaluatorFigures>;
  live?: Record<string, LiveConfiguration>;
  external?: ExternalEvaluator[];
};

export function EvaluatorsScreen({
  config,
  csrf,
  teams,
  judgeModels,
  viewer,
  teamName,
  onChanged,
  onOpenTrace,
  monitoring = null,
  automations = null,
  seed,
  onSeedTaken,
}: {
  config: Config;
  csrf: string;
  teams: Team[];
  judgeModels: Config["models"];
  viewer: string;
  teamName: (id: string) => string;
  // A write happened: the Evals screen reads its lists again.
  onChanged: () => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
  // Evaluation monitors, when on and readable.
  monitoring?: EvaluatorMonitoring | null;
  // Review automations, when on and readable.
  automations?: EvaluatorAutomations | null;
  // A judge another screen drafted (Topics): the editor opens
  // with it, as a new evaluator, and nothing is saved until the person
  // saves.
  seed?: EvaluatorSeed;
  onSeedTaken?: () => void;
}) {
  const canManage = can(config, "evals:manage");
  const canPublish = can(config, "evaluators:publish");
  const canTest = can(config, "evaluators:test");
  const narrow = useNarrow();
  const settings = useEvaluationSettings();
  const [route, setRoute] = useState<EvaluatorRoute>(
    () => parseEvaluatorHash(window.location.hash) ?? { view: "list" },
  );
  // The screen's address follows the route: opening goes into history
  // (Back returns), a tab or a saved draft replaces the entry.
  const go = (next: EvaluatorRoute, push = true) => {
    setRoute(next);
    const hash = evaluatorHash(next);
    if (window.location.hash === hash) return;
    if (push) window.history.pushState(null, "", hash);
    else window.history.replaceState(null, "", hash);
  };
  useEffect(() => {
    if (!parseEvaluatorHash(window.location.hash))
      window.history.replaceState(null, "", evaluatorHash(route));
    const onHash = () => {
      const next = parseEvaluatorHash(window.location.hash);
      if (next) setRoute(next);
    };
    window.addEventListener("hashchange", onHash);
    window.addEventListener("popstate", onHash);
    return () => {
      window.removeEventListener("hashchange", onHash);
      window.removeEventListener("popstate", onHash);
    };
  }, []);
  // The Automations & monitors tab exists only with evaluation monitors or
  // review automations: an address that names it without them says the
  // Results tab it shows.
  useEffect(() => {
    if (
      route.view === "page" &&
      route.tab === "automations" &&
      !monitoring &&
      !automations
    )
      go({ view: "page", id: route.id, tab: "results" }, false);
  }, [route, monitoring, automations]);
  // Bumped by every write, so the list and the open page read again.
  const [version, setVersion] = useState(0);
  const changed = () => {
    setVersion((n) => n + 1);
    onChanged();
  };
  const [listing, setListing] = useState<Listing | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  useEffect(() => {
    let live = true;
    api<Listing>("/evals/evaluators")
      .then((r) => {
        if (!live) return;
        setListing(r);
        setError("");
      })
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [version, config.version]);
  const [template, setTemplate] = useState<EvaluatorTemplate>();
  const [templates, setTemplates] = useState<EvaluatorTemplate[]>([]);
  const [categories, setCategories] = useState<TemplateCategory[]>([]);
  // The template library (code_evaluators): New evaluator opens
  // the gallery, an empty page recommends three starting points.
  const codeOn = featureAvailable(config, "code_evaluators");
  const [gallery, setGallery] = useState(false);
  useEffect(() => {
    if (!seed) return;
    setTemplate({
      id: "",
      name: seed.name,
      description: "",
      prompt: seed.prompt,
      output: seed.output as EvaluatorTemplate["output"],
      variables: [],
      team_id: seed.team_id,
      filter: seed.filter,
    });
    go({ view: "new" });
    onSeedTaken?.();
  }, [seed]);
  const empty = !!listing && !listing.data.length;
  useEffect(() => {
    if ((!empty && !gallery) || !canManage) return;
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
  }, [empty, canManage, gallery]);

  const editing = route.view === "new" || route.view === "edit";
  const editor =
    editing && !narrow && canManage ? (
      <EvaluatorEditor
        key="editor"
        id={route.view === "edit" ? route.id : ""}
        template={
          route.view === "new"
            ? (template ??
              (route.sample?.team
                ? {
                    id: "",
                    name: "",
                    description: "",
                    team_id: route.sample.team,
                    output: {
                      data_type: "boolean",
                      pass: { op: "eq", value: 1 },
                    },
                    variables: [],
                  }
                : undefined))
            : undefined
        }
        sample={route.view === "new" ? route.sample : undefined}
        config={config}
        csrf={csrf}
        teams={teams}
        judgeModels={judgeModels}
        settings={settings}
        canPublish={canPublish}
        canTest={canTest}
        onOpenTrace={onOpenTrace}
        onCancel={() =>
          go(
            route.view === "edit"
              ? { view: "page", id: route.id, tab: "configuration" }
              : { view: "list" },
          )
        }
        onSaved={(ev, publishing) => {
          changed();
          if (publishing) return;
          setNotice(
            `${ev.name} saved as version ${ev.version}. It runs on live traffic once published.`,
          );
          go({ view: "page", id: ev.id, tab: "configuration" }, false);
        }}
        onPublished={(ev) => {
          changed();
          setNotice("");
          go({ view: "page", id: ev.id, tab: "results" });
        }}
      />
    ) : null;
  const detail =
    route.view === "page" || route.view === "edit" ? (
      <EvaluatorPage
        key={route.id}
        id={route.id}
        // The edit address on a narrow screen shows the configuration.
        // The Automations & monitors tab exists only with monitors or automations.
        tab={
          route.view === "edit"
            ? "configuration"
            : (route.tab === "automations" && !monitoring && !automations) ||
                (route.tab === "runs" && !codeOn)
              ? "results"
              : route.tab
        }
        editNote={route.view === "edit"}
        csrf={csrf}
        canManage={canManage}
        canPublish={canPublish}
        narrow={narrow}
        version={version}
        teamName={teamName}
        onTab={(tab) => go({ view: "page", id: route.id, tab }, false)}
        onEdit={() => go({ view: "edit", id: route.id })}
        onBack={() => go({ view: "list" })}
        onChanged={changed}
        onDeleted={() => {
          setNotice("Evaluator deleted");
          go({ view: "list" }, false);
        }}
        onOpenTrace={onOpenTrace}
        monitoring={monitoring}
        automations={automations}
        codeOn={codeOn}
      />
    ) : null;

  const rows: Row[] = (listing?.data ?? []).map((ev) => ({
    ...ev,
    health: listing?.health?.[ev.id],
    figures: listing?.figures?.[ev.id],
    live: listing?.live?.[ev.id],
  }));
  const columns: ViewColumn<Row>[] = [
    {
      id: "evaluator",
      label: "EVALUATOR",
      width: "2fr",
      required: true,
      csv: (ev) => ev.name,
      cell: (ev) => (
        <div className="evaluator-name-cell">
          <button
            type="button"
            className="evaluator-open"
            aria-label={`Open evaluator ${ev.name}`}
            onClick={() => go({ view: "page", id: ev.id, tab: "results" })}
          >
            {ev.name}
          </button>
          <EvaluatorChips ev={ev} />
          <small title={ev.team_id}>
            {teamName(ev.team_id)} · version {ev.version}
            {ev.published_version !== undefined
              ? ` · published ${ev.published_version}`
              : ""}
          </small>
        </div>
      ),
    },
    {
      id: "filter",
      label: "FILTER · SAMPLING",
      width: "1.5fr",
      csv: (ev) =>
        `${liveFilter(ev) || "(everything)"} @ ${percentText(liveSampling(ev))}`,
      cell: (ev) => (
        <div className="evaluator-filter-cell">
          <code
            className="evaluator-filter"
            title={liveFilter(ev) || undefined}
          >
            {liveFilter(ev) || "(everything)"}
          </code>
          <small>
            sampling {percentText(liveSampling(ev))}
            {ev.live ? "" : " · draft"}
          </small>
        </div>
      ),
    },
    {
      id: "results",
      label: "RESULTS 7 D",
      width: "1.1fr",
      csv: (ev) => ev.figures?.results_7d ?? "",
      cell: (ev) =>
        ev.figures ? (
          <div className="evaluator-figure">
            <span className="data-num">
              {ev.figures.results_7d.toLocaleString("en")}
            </span>
            <Sparkline daily={ev.figures.daily ?? []} />
          </div>
        ) : (
          <span className="muted">—</span>
        ),
    },
    {
      id: "pass_rate",
      label: "PASS RATE",
      width: "0.7fr",
      numeric: true,
      csv: (ev) =>
        ev.figures?.pass_rate === undefined
          ? ""
          : percentText(ev.figures.pass_rate),
      cell: (ev) => (
        <span className="data-num">{percentText(ev.figures?.pass_rate)}</span>
      ),
    },
    {
      id: "judge",
      label: "JUDGE ROUTE",
      width: "0.9fr",
      csv: (ev) =>
        evaluatorType(ev) === "rule" || evaluatorType(ev) === "code"
          ? `none (${evaluatorType(ev)})`
          : (ev.judge_model ?? ""),
      cell: (ev) =>
        evaluatorType(ev) === "rule" || evaluatorType(ev) === "code" ? (
          <span className="muted">none ({evaluatorType(ev)})</span>
        ) : (
          <span className="evaluator-route">{ev.judge_model}</span>
        ),
    },
    {
      id: "health",
      label: "COST 7 D · HEALTH",
      width: "1.2fr",
      csv: (ev) =>
        ev.health
          ? `${costText(ev.health) || "—"} · ${healthText(ev.health)}`
          : "",
      cell: (ev) =>
        ev.health ? (
          <div className="evaluator-health">
            <span
              className={`evaluation-state ${healthClasses[ev.health.state] ?? ""}`}
              title={healthDetail(ev.health)}
            >
              {healthText(ev.health)}
            </span>
            <small>
              {ev.health.cost_7d
                ? `cost ${costText(ev.health)}`
                : "cost not shown"}
            </small>
          </div>
        ) : (
          <span className="muted">—</span>
        ),
    },
    ...(monitoring
      ? ([
          {
            id: "monitors",
            label: "MONITORS",
            width: "1fr",
            csv: (ev) =>
              String(monitorsOfEvaluator(monitoring.monitors, ev).length),
            cell: (ev) => <MonitorsCount monitoring={monitoring} ev={ev} />,
          },
        ] as ViewColumn<Row>[])
      : []),
    {
      id: "updated",
      label: "UPDATED",
      width: "0.9fr",
      csv: (ev) => ev.updated_at ?? ev.created_at ?? "",
      cell: (ev) => (
        <div>
          <span>
            {ev.updated_at || ev.created_at
              ? time((ev.updated_at ?? ev.created_at)!)
              : "—"}
          </span>
          {ev.updated_by && <small>{ev.updated_by}</small>}
        </div>
      ),
    },
    {
      id: "actions",
      label: "ACTIONS",
      width: "0.7fr",
      required: true,
      cell: (ev) => (
        <RowMenu label={`Manage ${ev.name}`}>
          <button
            className="identity-link"
            onClick={() => go({ view: "page", id: ev.id, tab: "results" })}
          >
            Open results
          </button>
        </RowMenu>
      ),
    },
  ];
  return (
    <>
      {editor}
      {detail ? (
        <>
          {notice && (
            <p role="status" className="success-banner">
              {notice}
            </p>
          )}
          {detail}
        </>
      ) : (
        <div className="evaluators">
          {canManage && !narrow && (
            <div className="identity-actions">
              <EvalsAction>
                <button
                  type="button"
                  className="identity-button primary"
                  onClick={() => {
                    setTemplate(undefined);
                    if (codeOn) setGallery(true);
                    else go({ view: "new" });
                  }}
                >
                  <Plus size={16} aria-hidden="true" /> New evaluator
                </button>
              </EvalsAction>
            </div>
          )}
          {narrow && (editing || canManage) && (
            <p className="evaluator-note" role="note">
              Edit on a wider screen (≥ 768 px): evaluators are created and
              edited there. This screen shows them and their results.
            </p>
          )}
          {notice && (
            <div className="success-banner" role="status">
              {notice}
            </div>
          )}
          {error && (
            <p className="identity-message" role="alert">
              {error}
            </p>
          )}
          {!listing && !error && <p className="muted">Loading evaluators…</p>}
          {listing && (
            <ListView<Row>
              label="Evaluator results"
              list="evals.evaluators"
              viewer={viewer}
              rows={rows}
              rowKey={(ev) => ev.id}
              onRowClick={(ev) =>
                go({ view: "page", id: ev.id, tab: "results" })
              }
              exportName="m7gtw-evaluators.csv"
              className="evaluators-list"
              filters={[
                {
                  id: "q",
                  label: "Search evaluators",
                  placeholder: "Search by name, team, filter or judge",
                  match: (ev, v) =>
                    [
                      ev.name,
                      teamName(ev.team_id),
                      ev.filter || "",
                      ev.judge_model || "",
                      ev.id,
                    ].some((t) => t.toLowerCase().includes(v.toLowerCase())),
                },
                {
                  id: "type",
                  label: "Type",
                  options: [
                    ["", "All types"],
                    ["llm_judge", typeLabels.llm_judge],
                    ["decision", typeLabels.decision],
                    ...(codeOn
                      ? [["code", typeLabels.code] as [string, string]]
                      : []),
                    ["rule", typeLabels.rule],
                  ],
                  match: (ev, v) => evaluatorType(ev) === v,
                },
                {
                  id: "status",
                  label: "Status",
                  options: [
                    ["", "Any status"],
                    ...(Object.keys(statusLabels) as EvaluatorStatus[]).map(
                      (s) => [s, statusLabels[s]] as [string, string],
                    ),
                  ],
                  match: (ev, v) => (ev.status ?? "draft") === v,
                },
              ]}
              empty={
                <>
                  <EvalsEmpty title="No evaluators yet" anchor="#concepts">
                    An evaluator judges your traffic as it flows: an LLM judge,
                    a decision model, a rule
                    {codeOn ? " or your own JavaScript" : ""} reads a span, a
                    whole trace or a session that its filter selects, at the
                    sampling rate you set, and writes a result on it. Results
                    show on traces, in queries (evaluation.&lt;name&gt;) and in
                    metrics.
                    {canManage && !narrow ? " Start from a template:" : ""}
                  </EvalsEmpty>
                  {canManage && !narrow && codeOn && templates.length > 0 && (
                    <RecommendedTemplates
                      templates={recommendedTemplates(templates)}
                      onPick={(t) => {
                        setTemplate(t);
                        go({ view: "new" });
                      }}
                      onBrowse={() => setGallery(true)}
                    />
                  )}
                  {canManage && !narrow && !codeOn && templates.length > 0 && (
                    <ul
                      className="evaluator-templates"
                      aria-label="Evaluator templates"
                    >
                      {templates.map((t) => (
                        <li key={t.id}>
                          <button
                            type="button"
                            className="identity-button"
                            onClick={() => {
                              setTemplate(t);
                              go({ view: "new" });
                            }}
                          >
                            {t.name}
                          </button>
                          <small>{t.description}</small>
                        </li>
                      ))}
                    </ul>
                  )}
                </>
              }
              columns={columns}
            />
          )}
          {!!listing?.external?.length && (
            <section
              className="panel evaluator-panel"
              aria-label="External evaluators"
            >
              <h3 aria-label="External evaluators">
                External evaluators
                <Help>
                  Result names your applications and SDKs send that no evaluator
                  of this gateway produces.
                </Help>
              </h3>

              <ul className="evaluator-facts">
                {listing.external.map((x) => (
                  <li key={x.team_id + x.name}>
                    <strong>{x.name}</strong>
                    <span>
                      {teamName(x.team_id)} · {x.metric_type} ·{" "}
                      {x.sources.join(", ")}
                    </span>
                    <span className="data-num">
                      {x.results.toLocaleString("en")} results
                      {x.pass_rate !== undefined
                        ? ` · ${percentText(x.pass_rate)} pass`
                        : ""}
                    </span>
                  </li>
                ))}
              </ul>
            </section>
          )}
          <EvaluationSettings part="evaluators" settings={settings} />
          {gallery && (
            <TemplateGallery
              templates={templates}
              categories={categories}
              own={listing?.data ?? []}
              codeOn={codeOn}
              onClose={() => setGallery(false)}
              onScratch={(kind) => {
                setGallery(false);
                setTemplate({
                  id: "",
                  name: "",
                  description: "",
                  kind,
                  output: {
                    data_type: "boolean",
                    pass: { op: "eq", value: 1 },
                  },
                  variables: [],
                });
                go({ view: "new" });
              }}
              onPick={(t) => {
                setGallery(false);
                setTemplate(t);
                go({ view: "new" });
              }}
            />
          )}
        </div>
      )}
    </>
  );
}
