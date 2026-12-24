import { Modal } from "./Modal";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
import { useEffect, useMemo, useRef, useState } from "react";
import { Play, Plus, X } from "lucide-react";
import { ReviewNotes } from "./EvalsReviewNotes";
import {
  AddToQueue,
  CopyQueueLink,
  LabelLegend,
  ReviewAutomations,
  ReviewCalibration,
  ReviewMyItems,
  ReviewQueueItems,
  ReviewRunner,
} from "./Review";
import {
  parseReviewHash,
  type ReviewHash,
  type ReviewQueue,
} from "./reviewModel";
import { MentionsInbox } from "./mentions";
import { formatCategories, parseCategories } from "./scoreCategories";
import {
  handoffFromMessages,
  openInPlayground,
  type PlaygroundHandoffOwner,
} from "./playgroundHandoff";
import {
  api,
  can,
  time,
  type Config,
  type ConsoleUser,
  type Team,
} from "./api";
import { ChatMessages } from "./ChatMessages";
import { EvalsAction, EvalsDocs, EvalsEmpty, EvalsHeader } from "./EvalsEmpty";
import { EvaluatorsScreen } from "./EvaluatorsScreen";
import { parseEvaluatorHash } from "./evaluators.ts";
import { featureAvailable } from "./featureAccess";
import { FormerTeamOptions, formerTeamLabel } from "./formerTeams";
import { Identifier } from "./Identifier";
import { formatUSD } from "./format";
import { ListView, type ViewColumn } from "./ListView";
import { TabStrip } from "./TabStrip";
import {
  formatLedgerCost,
  ledgerCostCSV,
  ledgerCostTitle,
  type LedgerCost,
} from "./format";
import { RunComparison, ScoreAnalytics, runSource } from "./EvalsInsights";
import {
  compareHash,
  latestRuns,
  parseCompareHash,
  type CompareView,
} from "./evalsCompareLink";
import { AgentScorecardPanel } from "./AgentScorecard";
import { MonitorsPanel } from "./MonitorsPanel";
import { RouteExperimentsPanel } from "./RouteExperimentsPanel";
import {
  DatasetItemHistory,
  DatasetVersionsPanel,
  ExperimentsTrend,
  RemoteEndpointsPanel,
  RunSessionsPanel,
  RunTrialsPanel,
  type RemoteEndpoint,
  RunEvaluationDialog,
  SuitesPanel,
  traceHref,
  type DatasetStat,
  type DatasetVersion,
} from "./ExperimentTraces";
import {
  type MonitorList,
  type MonitorSeed,
  type MonitorType,
} from "./monitors.ts";
import "./mcpServers.css";
import "./evals.css";
import "./evaluations.css";
import {
  customVariables,
  pathError,
  previewValue,
  resolvePath,
  syncVariables,
  type JudgeVariables,
  type VariableSource,
} from "./judgeVariables";

type Tab =
  | "experiments"
  | "datasets"
  | "evaluators"
  | "live"
  | "annotation"
  | "analytics"
  | "scores"
  | "configs"
  | "mentions"
  | "monitors"
  | "route_experiments"
  | "suites";
type Dataset = {
  id: string;
  team_id: string;
  name: string;
  description?: string;
  input_schema?: unknown;
  item_count: number;
  created_at: string;
};
type Item = {
  id: string;
  input: unknown;
  expected_output?: unknown;
  metadata?: unknown;
  valid_from: string;
  // Provenance (experiment_traces).
  source?: string;
  source_trace_id?: string;
  source_span_id?: string;
  created_by?: string;
};
type Output = {
  data_type: "numeric" | "boolean" | "categorical";
  min?: number;
  max?: number;
  categories?: string[];
};
type Evaluator = {
  id: string;
  team_id: string;
  name: string;
  judge_model: string;
  prompt: string;
  output: Output;
  variables?: JudgeVariables;
  // Code evaluators check the answer without a model.
  rule?: CodeRule;
  // A system prompt and few-shot turns before the prompt.
  messages?: { role: "system" | "user" | "assistant"; content: string }[];
  multimodal?: boolean;
  // The judge also reads the model's reasoning, captured apart.
  include_reasoning?: boolean;
  version: number;
  // Health and 7-day cost (evaluation_tracing), merged from the
  // list's health map; absent when the flag is off for the team.
  health?: EvaluatorHealth;
};
export type EvaluatorHealth = {
  state: "ok" | "degraded" | "blocked";
  reason?: string;
  window_hours: number;
  results: number;
  errors: number;
  skipped: number;
  error_rate?: number;
  last_result_at?: string;
  cost_window_days: number;
  results_7d: number;
  errors_7d: number;
  skipped_7d: number;
  cost_7d?: {
    state: "known" | "partial" | "unknown";
    known_usd: string;
    requests: number;
    unvalued_requests: number;
  };
  input_tokens_7d?: number;
  output_tokens_7d?: number;
  cost_per_result_usd?: string;
};
const healthLabels = {
  ok: "Healthy",
  degraded: "Degraded",
  blocked: "Blocked",
};
export const healthClasses = {
  ok: "is-pass",
  degraded: "is-skipped",
  blocked: "is-error",
};
// healthText is the chip's text: Degraded carries the error rate of the
// health window.
export function healthText(h: EvaluatorHealth) {
  if (h.state === "degraded" && h.error_rate !== undefined)
    return `Degraded · ${(h.error_rate * 100).toFixed(1)}% errors`;
  return healthLabels[h.state] ?? h.state;
}
export function healthDetail(h: EvaluatorHealth) {
  if (h.state === "blocked") return h.reason ?? "";
  return `${plural(h.results, "result")}, ${plural(h.errors, "error")}, ${h.skipped} skipped in ${h.window_hours} h`;
}
// plural is "1 result", "2 results".
function plural(n: number, word: string) {
  return `${n} ${word}${n === 1 ? "" : "s"}`;
}
export function costText(h: EvaluatorHealth) {
  const c = h.cost_7d;
  if (!c) return "";
  if (c.state === "unknown") return "Unknown";
  return formatUSD(c.known_usd) + (c.state === "partial" ? " (partial)" : "");
}
type CodeRule = {
  type: string;
  value?: string;
  pattern?: string;
  path?: string;
  min?: number;
  max?: number;
  case_insensitive?: boolean;
};
export const codeRuleTypes: Record<string, string> = {
  exact_match: "Equals the value (or the expected output)",
  contains: "Contains the value (or the expected output)",
  not_contains: "Does not contain the value",
  regex: "Matches a regular expression (RE2)",
  json_valid: "Is valid JSON",
  json_field_equals: "JSON field at a path equals the value",
  length_between: "Length between min and max characters",
};
type Score = {
  id: string;
  team_id: string;
  name: string;
  data_type: string;
  value?: number;
  string_value?: string;
  comment?: string;
  source: string;
  target_type: string;
  target_id: string;
  created_at: string;
};
type Run = {
  id: string;
  team_id: string;
  name: string;
  dataset_id: string;
  model: string;
  origin?: string;
  description?: string;
  prompt_id?: string;
  prompt_revision?: number;
  status: string;
  total: number;
  done: number;
  failed: number;
  // API runs: the size of the pinned dataset version (total counts the
  // items linked so far).
  dataset_items?: number;
  error?: string;
  created_at: string;
  input_tokens: number;
  output_tokens: number;
  average_latency_ms?: number;
  // labels: the count of each label of a categorical score.
  score_aggregates?: Record<
    string,
    {
      avg: number | null;
      count: number;
      labels?: Record<string, number>;
      // Results assessed pass, and pass or fail.
      passed?: number;
      assessed?: number;
    }
  >;
  // experiment_traces: each item one trace, its judges nested.
  traced?: boolean;
  // Trials per item of a run.
  trials?: number;
  sessions?: boolean;
  remote_endpoint_id?: string;
  task_cost?: LedgerCost;
  judge_cost?: LedgerCost;
  suite_id?: string;
  dataset_as_of?: string;
  evaluators?: { id: string; name: string; version: number }[];
  metadata?: Record<string, unknown>;
  // The ledger cost of the run's model and judge calls.
  cost?: LedgerCost;
  // Scores of the whole experiment (target "run"), kept apart from items.
  run_scores?: {
    id: string;
    name: string;
    value?: number | null;
    string_value?: string | null;
    comment?: string | null;
    source: string;
  }[];
};
type RunItem = {
  item_id: string;
  status: string;
  input: unknown;
  expected_output?: unknown;
  output?: string;
  error?: string;
  latency_ms: number;
  input_tokens?: number;
  output_tokens?: number;
  // The item's model call; its judges are <request_id>.judge.<evaluator>.<n>.
  request_id?: string;
  // The ledger cost of the item's model call and its judge calls.
  cost?: LedgerCost;
  scores: Score[];
  // The cost's two parts, the session and trial.
  task_cost?: LedgerCost;
  judge_cost?: LedgerCost;
  session_id?: string;
  trial?: number;
  // A traced run: the item's trace, its request span and the
  // dataset item version it ran.
  trace_id?: string;
  span_id?: string;
  item_version?: string;
};
type ScoreConfig = {
  id: string;
  team_id: string;
  name: string;
  data_type: string;
  min?: number;
  max?: number;
  categories?: string[];
  category_values?: number[] | null;
  description?: string;
  archived?: boolean;
};

const short = (v: unknown) => {
  const text = typeof v === "string" ? v : JSON.stringify(v);
  return text && text.length > 140 ? `${text.slice(0, 140)}…` : text || "";
};
const scoreText = (s: Score) =>
  s.string_value ??
  (s.data_type === "boolean"
    ? s.value === 1
      ? "true"
      : "false"
    : String(s.value));

function parseJSON(text: string, field: string) {
  try {
    return JSON.parse(text);
  } catch {
    throw new Error(`${field} is not valid JSON`);
  }
}

// An evaluator another screen drafted for the form.
export type EvaluatorSeed = {
  team_id?: string;
  name: string;
  prompt: string;
  output: { data_type: string };
  // The query the draft targets (a topic term); evaluators put it in
  // the evaluator's own filter.
  filter?: string;
};

// Evals: datasets, LLM-as-judge evaluators, experiment runs that
// go through the gateway itself, and scores on requests and sessions.
const splitList = (text: string) =>
  text
    .split(",")
    .map((x) => x.trim())
    .filter(Boolean);

export function EvalsPage({
  config,
  csrf,
  handoffOwner = null,
  evaluatorSeed,
  onEvaluatorSeedTaken,
  onOpenTrace,
}: {
  config: Config;
  csrf: string;
  handoffOwner?: PlaygroundHandoffOwner | null;
  // A judge another screen drafted (Topics): the evaluator form
  // opens with it, and nothing is saved until the person saves.
  evaluatorSeed?: EvaluatorSeed;
  onEvaluatorSeedTaken?: () => void;
  // Opens a trace over the page (trace_explorer), from review items,
  // calibration and an evaluator's results (evaluators).
  onOpenTrace?: (traceID: string, spanID?: string) => void;
  // Opens the request log with a query (trace_query): the traffic a
  // rule's filter reads.
}) {
  // "Open in Playground" needs the Playground itself.
  const canPlay =
    !!handoffOwner &&
    !!config.features.playground &&
    can(config, "playground:use");
  const canManage = can(config, "evals:manage");
  // Evaluators: evaluators carry their scope, filter and
  // versions, rules are folded into them, and the evaluator screens keep
  // their own address (#/evals/evaluators…).
  const evaluatorsOn = featureAvailable(config, "evaluators");
  // Experiments as traces and regression suites.
  const tracesOn = featureAvailable(config, "experiment_traces");
  const suitesOn = tracesOn && featureAvailable(config, "regression_suites");
  // Evaluation monitors: their own flag and permission.
  const monitorsOn =
    !!config.features.evaluation_monitors && can(config, "monitors:read");
  // Route experiments: their own flag and permission.
  const routeExperimentsOn =
    featureAvailable(config, "route_experiments") &&
    can(config, "route_experiments:read");
  // #/evals?tab=monitors&state=alert opens the Monitors tab, filtered.
  const linked = new URLSearchParams(
    window.location.hash.startsWith("#/evals?")
      ? window.location.hash.slice("#/evals?".length)
      : "",
  );
  // Run experiment from a prompt revision: #/evals?tab=
  // experiments&prompt_id=…&prompt_revision=…&team=… opens a new
  // experiment of that revision. Read once: the address is dropped below.
  const [experimentSeed] = useState<ExperimentSeed | null>(() =>
    linked.get("tab") === "experiments" &&
    /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(linked.get("prompt_id") ?? "")
      ? {
          prompt_id: linked.get("prompt_id")!,
          prompt_revision: Math.max(
            0,
            Math.min(
              100,
              Math.trunc(Number(linked.get("prompt_revision")) || 0),
            ),
          ),
          team: linked.get("team") ?? "",
          // A Playground variant names the model it ran.
          model: /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,255}$/.test(
            linked.get("model") ?? "",
          )
            ? linked.get("model")!
            : undefined,
        }
      : null,
  );
  // Links into experiments and datasets: a run, a dataset's
  // experiments, a dataset and one of its items. Read once.
  const [linkedRun] = useState(() =>
    linked.get("tab") === "experiments" ? (linked.get("run") ?? "") : "",
  );
  const [linkedDatasetFilter] = useState(() =>
    linked.get("tab") === "experiments" ? (linked.get("dataset") ?? "") : "",
  );
  const [linkedDataset] = useState(() =>
    linked.get("tab") === "datasets"
      ? { dataset: linked.get("dataset") ?? "", item: linked.get("item") ?? "" }
      : null,
  );
  const [experimentsDataset, setExperimentsDataset] =
    useState(linkedDatasetFilter);
  const [versionSeed, setVersionSeed] = useState<{
    dataset_id: string;
    at: string;
  } | null>(null);
  // A queue's review, a section of Review or "Automate this query" in the
  // address (#/evals/review?…).
  const [reviewHash, setReviewHash] = useState<ReviewHash | null>(() =>
    parseReviewHash(window.location.hash),
  );
  const [tab, setTabState] = useState<Tab>(() =>
    evaluatorSeed || (evaluatorsOn && parseEvaluatorHash(window.location.hash))
      ? "evaluators"
      : reviewHash
        ? "annotation"
        : monitorsOn && linked.get("tab") === "monitors"
          ? "monitors"
          : linked.get("tab") === "datasets"
            ? "datasets"
            : suitesOn && linked.get("tab") === "suites"
              ? "suites"
              : "experiments",
  );
  const setTab = (next: Tab) => {
    // Leaving the evaluator screens leaves their address too.
    if (next !== "evaluators" && parseEvaluatorHash(window.location.hash))
      window.history.replaceState(null, "", "#/evals");
    setTabState(next);
  };
  useEffect(() => {
    if (evaluatorSeed) setTabState("evaluators");
  }, [evaluatorSeed]);
  const reviewV2 = !!config.features.review_multi_annotator;
  const [myItems, setMyItems] = useState(0);
  // The Monitors tab is in the address, so a link or a reload opens it
  // and leaving it drops it; a link followed while Evals is open (from
  // the Traces or the Quality strip) switches to it.
  useEffect(() => {
    const onHash = () => {
      if (
        monitorsOn &&
        /^#\/evals\?(.*&)?tab=monitors(&|$)/.test(window.location.hash)
      )
        setTabState("monitors");
    };
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, [monitorsOn]);
  useEffect(() => {
    const hash = window.location.hash;
    if (tab === "monitors") {
      if (!hash.startsWith("#/evals?tab=monitors"))
        window.history.replaceState(null, "", "#/evals?tab=monitors");
    } else if (hash.startsWith("#/evals?")) {
      window.history.replaceState(null, "", "#/evals");
    }
  }, [tab]);
  const [monitors, setMonitors] = useState<MonitorList | null>(null);
  const [monitorSeed, setMonitorSeed] = useState<
    (MonitorSeed & { type: MonitorType }) | null
  >(null);
  // A failed read is said where the monitors are shown, never drawn as
  // "no monitor".
  const [monitorsFailed, setMonitorsFailed] = useState(false);
  const loadMonitors = () => {
    if (!monitorsOn) return;
    api<MonitorList>("/monitors")
      .then((list) => {
        setMonitors(list);
        setMonitorsFailed(false);
      })
      .catch(() => {
        setMonitors(null);
        setMonitorsFailed(true);
      });
  };
  useEffect(loadMonitors, [monitorsOn, config.version]);
  // The comparison in the address (#/evals/compare?…): opened
  // from a link or a reload, and kept there while it changes.
  const [compareView, setCompareView] = useState<CompareView | null>(() =>
    parseCompareHash(window.location.hash),
  );
  useEffect(() => {
    const onHash = () => {
      const next = parseCompareHash(window.location.hash);
      setCompareView(next);
      if (next) setTab("experiments");
      // Back or a pasted link to an evaluator screen opens its tab.
      else if (evaluatorsOn && parseEvaluatorHash(window.location.hash))
        setTabState("evaluators");
      const review = parseReviewHash(window.location.hash);
      if (review) {
        setReviewHash(review);
        setTabState("annotation");
      }
    };
    window.addEventListener("hashchange", onHash);
    window.addEventListener("popstate", onHash);
    return () => {
      window.removeEventListener("hashchange", onHash);
      window.removeEventListener("popstate", onHash);
    };
  }, []);
  // Opening a comparison goes into history (Back closes it); a changed
  // baseline or filter replaces the entry.
  const showCompare = (next: CompareView | null, push: boolean) => {
    setCompareView(next);
    const hash = next ? compareHash(next) : "#/evals";
    if (window.location.hash === hash) return;
    if (push) window.history.pushState(null, "", hash);
    else window.history.replaceState(null, "", hash);
  };
  const viewer = config.admin_user_id || config.admin_role || "";
  const costVisible =
    !!config.features.usage_valuation && can(config, "analytics:read");
  const docsRoot =
    config.features.docs_site !== false ? config.docs_site_url : undefined;
  // The score count of the tab: the list's total, never its first page.
  const [scoreTotal, setScoreTotal] = useState(0);
  const [teams, setTeams] = useState<Team[]>([]);
  const [datasets, setDatasets] = useState<Dataset[]>([]);
  // Versions, experiments and last run per dataset (experiment_traces).
  const [datasetStats, setDatasetStats] = useState<Record<string, DatasetStat>>(
    {},
  );
  const [evaluators, setEvaluators] = useState<Evaluator[]>([]);
  const [runs, setRuns] = useState<Run[]>([]);
  const [scores, setScores] = useState<Score[]>([]);
  const [configs, setConfigs] = useState<ScoreConfig[]>([]);
  // The review queues whose form holds each score config, by config ID.
  const [configQueues, setConfigQueues] = useState<Record<string, string[]>>(
    {},
  );
  // Queue assignees are picked from the console users, which only global
  // admins can list; the server validates every assignee either way.
  const [users, setUsers] = useState<ConsoleUser[]>([]);
  // Unread mentions of the session user, shown on the tab.
  const [unread, setUnread] = useState(0);
  useEffect(() => {
    let current = true;
    api<{ unread: number }>("/evals/mentions?unread=true")
      .then((r) => current && setUnread(r.unread || 0))
      .catch(() => current && setUnread(0));
    return () => {
      current = false;
    };
  }, []);
  useEffect(() => {
    if (config.admin_role !== "admin") return setUsers([]);
    let current = true;
    api<{ data: ConsoleUser[] }>("/users")
      .then((r) => current && setUsers(r.data.filter((u) => !u.disabled_at)))
      .catch(() => current && setUsers([]));
    return () => {
      current = false;
    };
  }, [config.admin_role]);
  const [message, setMessageState] = useState({ text: "", ok: true });
  const setMessage = (text: string, ok = false) =>
    setMessageState({ text, ok });
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  // An organization administrator still reads what a team recorded before
  // it left the organization. Only that session gets the selector; it
  // narrows the lists of recorded results (experiments, scores, captures)
  // to one team, and "" keeps every team the session reads.
  const offersRecordedTeam = (config.former_teams || []).length > 0;
  const [recordedTeam, setRecordedTeam] = useState("");
  // The statistics of one team (score analytics, agreement) read what a
  // team that left recorded here, too: those teams follow the session's
  // own in their team selectors, marked with the day they left.
  const statisticTeams = useMemo(
    () => [
      ...teams,
      ...(config.former_teams || [])
        .filter((former) => !teams.some((t) => t.id === former.id))
        .map((former) => ({
          id: former.id,
          name: formerTeamLabel(former),
          source: "",
          version: 0,
        })),
    ],
    [teams, config.former_teams],
  );
  const ofRecordedTeam = recordedTeam
    ? `team_id=${encodeURIComponent(recordedTeam)}`
    : "";
  const chatModels = config.models.filter(
    (m) =>
      !m.disabled &&
      (!m.capabilities?.length || m.capabilities.includes("chat")),
  );
  // Judges may also be decision models: System One aliases.
  const judgeModels = config.models.filter(
    (m) =>
      !m.disabled &&
      (!m.capabilities?.length ||
        m.capabilities.includes("chat") ||
        (!!config.features.systemone_decisions &&
          m.capabilities.includes("systemone"))),
  );
  async function load() {
    const id = ++request.current;
    try {
      const [t, d, e, r, s, c] = await Promise.all([
        api<{ data: Team[] }>("/teams"),
        api<{ data: Dataset[]; stats?: Record<string, DatasetStat> }>(
          "/evals/datasets",
        ),
        api<{
          data: Evaluator[];
          health?: Record<string, EvaluatorHealth>;
        }>("/evals/evaluators"),
        api<{ data: Run[] }>(
          "/evals/runs" + (ofRecordedTeam ? "?" + ofRecordedTeam : ""),
        ),
        api<{ data: Score[]; total?: number }>(
          "/evals/scores?limit=200" +
            (ofRecordedTeam ? "&" + ofRecordedTeam : ""),
        ),
        api<{ data: ScoreConfig[]; queues?: Record<string, string[]> }>(
          "/evals/score-configs",
        ),
      ]);
      if (id !== request.current) return;
      setTeams(t.data || []);
      setDatasets(d.data || []);
      setDatasetStats(d.stats || {});
      setEvaluators(
        (e.data || []).map((ev) => ({ ...ev, health: e.health?.[ev.id] })),
      );
      setRuns(r.data || []);
      setScores(s.data || []);
      setScoreTotal(s.total ?? (s.data || []).length);
      setConfigs(c.data || []);
      setConfigQueues(c.queues || {});
    } catch (err) {
      if (id === request.current) setMessage((err as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version, recordedTeam]);
  // The scores list reads its own pages: a changed team is a new list.
  const scoresVersion = useMemo(() => ({}), [scores, recordedTeam]);
  // Runs execute in the background; refresh while any is in flight.
  useEffect(() => {
    if (!runs.some((r) => r.status === "queued" || r.status === "running"))
      return;
    const timer = window.setTimeout(() => void load(), 2000);
    return () => window.clearTimeout(timer);
  }, [runs]);
  async function run<T>(action: () => Promise<T>, done: (r: T) => string) {
    setBusy(true);
    setMessage("");
    try {
      const result = await action();
      setMessage(done(result), true);
      await load();
      return result;
    } catch (err) {
      setMessage((err as Error).message);
    } finally {
      setBusy(false);
    }
  }
  // A string with a content type goes as is (CSV import); anything else is
  // JSON.
  const send = (
    path: string,
    method: string,
    body?: unknown,
    contentType?: string,
  ) =>
    api(
      path,
      {
        method,
        ...(body === undefined
          ? {}
          : contentType
            ? { body: body as string, headers: { "Content-Type": contentType } }
            : { body: JSON.stringify(body) }),
      },
      csrf,
    );
  // A team that left is not among the session's teams any more; its name
  // comes from the session's list of departed teams.
  const teamName = (id: string) =>
    teams.find((t) => t.id === id)?.name ||
    config.former_teams?.find((t) => t.id === id)?.name ||
    id;
  const datasetName = (id: string) =>
    datasets.find((d) => d.id === id)?.name || id;
  const tabs: [Tab, string, number][] = [
    ["experiments", "Experiments", runs.length],
    ["datasets", "Datasets", datasets.length],
    ["evaluators", "Evaluators", evaluators.length],
    ...(config.features.eval_capture
      ? ([
          [
            "live",
            // The captured requests evaluators read.
            "Captures",
            -1,
          ],
        ] as [Tab, string, number][])
      : []),
    reviewV2
      ? ["annotation", "Review", myItems || -1]
      : ["annotation", "Annotation", -1],
    ["analytics", "Analytics", -1],
    ["scores", "Scores", scoreTotal],
    ["configs", "Score configs", configs.length],
    ...(monitorsOn
      ? ([["monitors", "Monitors", monitors?.monitors.length ?? -1]] as [
          Tab,
          string,
          number,
        ][])
      : []),
    ...(routeExperimentsOn
      ? ([["route_experiments", "Route experiments", -1]] as [
          Tab,
          string,
          number,
        ][])
      : []),
    ...(suitesOn
      ? ([["suites", "Suites", -1]] as [Tab, string, number][])
      : []),
    ["mentions", "Mentions", unread],
  ];
  const [header, setHeader] = useState<HTMLDivElement | null>(null);
  return (
    <EvalsDocs.Provider value={docsRoot}>
      <EvalsHeader.Provider value={header}>
        <div className="mcp-servers-page evals-page">
          <div className="page-heading">
            <div>
              <PageTitle title="Evals">
                Run a prompt and model over a versioned dataset, score every
                answer with LLM judges, and compare runs. Calls go through this
                gateway as the dataset&apos;s team, so routing, quotas and costs
                apply.
              </PageTitle>
            </div>
            <div ref={setHeader} />
          </div>
          {offersRecordedTeam && (
            <div className="list-toolbar">
              <label className="evals-recorded-team">
                Recorded by team
                <select
                  aria-label="Recorded by team"
                  value={recordedTeam}
                  onChange={(e) => setRecordedTeam(e.target.value)}
                >
                  <option value="">All teams</option>
                  {config.viewer_team_ids.map((id) => (
                    <option key={id} value={id}>
                      {teams.find((t) => t.id === id)?.name || id}
                    </option>
                  ))}
                  <FormerTeamOptions config={config} />
                </select>
              </label>
            </div>
          )}
          <TabStrip
            label="Evals sections"
            tabs={tabs.map(([id, label, count]) => ({ id, label, count }))}
            value={tab}
            onChange={setTab}
          />
          {message.text && (
            <div
              className={message.ok ? "success-banner" : "identity-message"}
              role="status"
            >
              {message.text}
            </div>
          )}
          {tab === "experiments" && (
            <Experiments
              formError={!message.ok ? message.text : ""}
              {...{ runs, datasets, evaluators, chatModels, canManage, busy }}
              datasetName={datasetName}
              run={run}
              send={send}
              publicApi={!!config.features.evals_public_api}
              configs={configs}
              viewer={viewer}
              costVisible={costVisible}
              compareView={compareView}
              onCompare={showCompare}
              reviewQueues={reviewV2 && can(config, "review_queues:manage")}
              seed={experimentSeed}
              tracesOn={tracesOn}
              linkedRun={linkedRun}
              linkedDataset={experimentsDataset}
              versionSeed={versionSeed}
              onVersionSeedTaken={() => setVersionSeed(null)}
              teams={teams}
              remoteOn={
                tracesOn && featureAvailable(config, "remote_experiments")
              }
              simulationOn={
                tracesOn && featureAvailable(config, "agent_simulation")
              }
              summary={
                tracesOn && featureAvailable(config, "experiment_summaries")
                  ? { csrf }
                  : undefined
              }
            />
          )}
          {tab === "datasets" && (
            <Datasets
              formError={!message.ok ? message.text : ""}
              {...{ datasets, teams, canManage, busy, viewer }}
              teamName={teamName}
              run={run}
              send={send}
              tracesOn={tracesOn}
              stats={datasetStats}
              linked={linkedDataset}
              onRunVersion={(dataset_id, at) => {
                setVersionSeed({ dataset_id, at });
                setTab("experiments");
              }}
              onShowExperiments={(id) => {
                setExperimentsDataset(id);
                setTab("experiments");
              }}
            />
          )}
          {tab === "suites" && suitesOn && (
            <SuitesPanel
              {...{ datasets, evaluators, chatModels, canManage, busy }}
              run={run}
              send={send}
            />
          )}
          {tab === "evaluators" && evaluatorsOn && (
            <EvaluatorsScreen
              {...{ config, csrf, teams, viewer }}
              judgeModels={judgeModels}
              teamName={teamName}
              onChanged={() => void load()}
              onOpenTrace={onOpenTrace}
              seed={canManage ? evaluatorSeed : undefined}
              onSeedTaken={onEvaluatorSeedTaken}
              monitoring={
                monitorsOn
                  ? {
                      monitors: monitors?.monitors ?? [],
                      state: monitors
                        ? "ready"
                        : monitorsFailed
                          ? "failed"
                          : "loading",
                      canMonitor: (team) =>
                        !!monitors?.can_manage &&
                        (monitors.manage_all ||
                          monitors.manage_teams.includes(team)),
                      onMonitor: (type, ev) => {
                        setMonitorSeed({
                          type,
                          team_id: ev.team_id,
                          evaluation: ev.name,
                          evaluator_id: ev.id,
                        });
                        setTab("monitors");
                      },
                      onShowMonitors: () => setTab("monitors"),
                    }
                  : null
              }
              automations={
                config.features.review_automations && can(config, "evals:read")
                  ? { canManage: can(config, "review_queues:manage") }
                  : null
              }
            />
          )}
          {tab === "evaluators" && !evaluatorsOn && (
            <EvalsEmpty title="Evaluators are off" anchor="#concepts">
              Evaluators judge your traffic and your experiments. Turn on the
              evaluators feature (with span_store, trace_query,
              evaluation_tracing and eval_capture) to create and run them.
            </EvalsEmpty>
          )}
          {tab === "monitors" && monitorsOn && (
            <MonitorsPanel
              csrf={csrf}
              teams={teams}
              evaluators={evaluators}
              teamName={teamName}
              docsRoot={docsRoot}
              seed={monitorSeed}
              onSeedUsed={() => setMonitorSeed(null)}
              onChanged={loadMonitors}
              initialState={linked.get("state") ?? ""}
            />
          )}
          {tab === "route_experiments" && routeExperimentsOn && (
            <RouteExperimentsPanel
              config={config}
              csrf={csrf}
              teams={teams}
              evaluators={evaluators}
              teamName={teamName}
            />
          )}
          {tab === "live" && (
            <Live
              formError={!message.ok ? message.text : ""}
              {...{ teams, canManage, busy, datasets, recordedTeam }}
              policyInContentCapture={
                !!config.features.content_capture_evaluation
              }
              canPlay={canPlay}
              handoffOwner={handoffOwner}
              teamName={teamName}
              run={run}
              send={send}
            />
          )}
          {tab === "annotation" && (
            <Annotation
              formError={!message.ok ? message.text : ""}
              {...{ teams, configs, users, busy, config, csrf, datasets }}
              canManage={can(config, "review_queues:manage")}
              reviewHash={reviewHash}
              onOpenTrace={onOpenTrace}
              onMyItems={setMyItems}
              canPlay={canPlay}
              handoffOwner={handoffOwner}
              teamName={teamName}
              run={run}
              send={send}
            />
          )}
          {tab === "analytics" && (
            <>
              <ScoreAnalytics
                teams={statisticTeams}
                names={(team) =>
                  [
                    ...new Set([
                      ...scores
                        .filter((s) => s.team_id === team)
                        .map((s) => s.name),
                      ...configs
                        .filter((c) => c.team_id === team)
                        .map((c) => c.name),
                      ...evaluators
                        .filter((e) => e.team_id === team)
                        .map((e) => e.name),
                    ]),
                  ].sort()
                }
              />
              <details className="feature-group">
                <summary>Score agreement and calibration</summary>
                <Agreement teams={statisticTeams} scores={scores} />
              </details>
            </>
          )}
          {tab === "mentions" && (
            <MentionsInbox
              csrf={csrf}
              teamName={teamName}
              onUnread={setUnread}
              empty={(unreadOnly) => (
                <EvalsEmpty
                  title={
                    unreadOnly
                      ? "No unread mentions."
                      : "Nobody has mentioned you yet."
                  }
                  anchor="#evaluating-real-traffic-eval_capture"
                >
                  A mention is a comment that names you with @ in a review
                  thread: on a captured request, a session, an experiment item
                  or a prompt. It lands here until you mark it read.
                </EvalsEmpty>
              )}
            />
          )}
          {tab === "scores" && (
            <Scores
              teamName={teamName}
              viewer={viewer}
              team={recordedTeam}
              version={scoresVersion}
              onTotal={setScoreTotal}
            />
          )}
          {tab === "configs" && (
            <Configs
              formError={!message.ok ? message.text : ""}
              {...{ configs, teams, canManage, busy, viewer }}
              usedBy={configQueues}
              evaluators={reviewV2 ? evaluators : []}
              teamName={teamName}
              run={run}
              send={send}
            />
          )}
        </div>
      </EvalsHeader.Provider>
    </EvalsDocs.Provider>
  );
}

type Runner = <T>(
  action: () => Promise<T>,
  done: (r: T) => string,
) => Promise<T | undefined>;
type Sender = (
  path: string,
  method: string,
  body?: unknown,
  contentType?: string,
) => Promise<unknown>;

export function TeamSelect({
  teams,
  value,
  onChange,
}: {
  teams: Team[];
  value: string;
  onChange: (v: string) => void;
}) {
  // With exactly one team there is nothing to choose.
  useEffect(() => {
    if (!value && teams.length === 1) onChange(teams[0].id);
  }, [value, teams, onChange]);
  return (
    <label>
      Team
      <select value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">Choose a team</option>
        {teams.map((t) => (
          <option key={t.id} value={t.id}>
            {t.name}
          </option>
        ))}
      </select>
    </label>
  );
}

// The experiment as a whole (the run): its description,
// metadata and run-level scores, and a score for the run itself.
function RunOverview({
  run,
  canManage,
  busy,
  onScore,
}: {
  run: Run;
  canManage: boolean;
  busy: boolean;
  onScore: (name: string, value: number, comment: string) => Promise<void>;
}) {
  const [name, setName] = useState("");
  const [value, setValue] = useState("");
  const [comment, setComment] = useState("");
  const meta =
    run.metadata && Object.keys(run.metadata).length ? run.metadata : null;
  const numeric = value.trim() !== "" && Number.isFinite(Number(value));
  return (
    <section className="run-overview" aria-label="Run overview">
      {run.description && <p>{run.description}</p>}
      {meta && (
        <dl className="run-metadata" aria-label="Run metadata">
          {Object.entries(meta).map(([k, v]) => (
            <div key={k}>
              <dt>{k}</dt>
              <dd>{typeof v === "string" ? v : JSON.stringify(v)}</dd>
            </div>
          ))}
        </dl>
      )}
      <div aria-label="Run scores">
        <b>Run scores</b>
        {!run.run_scores?.length ? (
          <EvalsEmpty
            compact
            title="No score on the run itself yet."
            anchor="#how-an-experiment-runs"
          >
            A run score grades the experiment as a whole (for example a
            reviewer&apos;s verdict), apart from its items&apos; scores. Add one
            below, or send it with <code>POST /v1/scores</code> and the target
            type <code>run</code>.
          </EvalsEmpty>
        ) : (
          <ul className="run-scores">
            {run.run_scores.map((s) => (
              <li key={s.id}>
                <strong>{s.name}</strong> {s.string_value ?? s.value ?? "—"}
                {s.comment ? <small> · {s.comment}</small> : null}
              </li>
            ))}
          </ul>
        )}
      </div>
      {canManage && (
        <div className="run-score-form">
          <input
            aria-label="Run score name"
            placeholder="Score name"
            maxLength={80}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <input
            aria-label="Run score value"
            placeholder="Value"
            inputMode="decimal"
            value={value}
            onChange={(e) => setValue(e.target.value)}
          />
          <input
            aria-label="Run score comment"
            placeholder="Comment (optional)"
            maxLength={2000}
            value={comment}
            onChange={(e) => setComment(e.target.value)}
          />
          <button
            className="identity-button"
            disabled={busy || !name.trim() || !numeric}
            onClick={() => {
              // Clear at once: what is typed while this one is sent stays.
              const sent = [
                name.trim(),
                Number(value),
                comment.trim(),
              ] as const;
              setName("");
              setValue("");
              setComment("");
              void onScore(...sent);
            }}
          >
            Score run
          </button>
        </div>
      )}
    </section>
  );
}

export function JudgeRoles({
  system,
  examples,
  onChange,
}: {
  system: string;
  examples: { user: string; assistant: string }[];
  onChange: (
    system: string,
    examples: { user: string; assistant: string }[],
  ) => void;
}) {
  const set = (i: number, field: "user" | "assistant", value: string) =>
    onChange(
      system,
      examples.map((ex, j) => (j === i ? { ...ex, [field]: value } : ex)),
    );
  return (
    <fieldset className="judge-roles" aria-label="Judge roles">
      <legend>System prompt and few-shot examples (optional)</legend>
      <label>
        System prompt — the judge&apos;s role; the JSON rule is added after it
        <textarea
          rows={2}
          value={system}
          onChange={(e) => onChange(e.target.value, examples)}
        />
      </label>
      {examples.map((ex, i) => (
        <div className="judge-example" key={i}>
          <label>
            Example {i + 1}: what the judge sees
            <textarea
              rows={2}
              value={ex.user}
              onChange={(e) => set(i, "user", e.target.value)}
            />
          </label>
          <label>
            Ideal verdict (JSON)
            <textarea
              rows={2}
              value={ex.assistant}
              placeholder='{"explanation":"...","score":true}'
              onChange={(e) => set(i, "assistant", e.target.value)}
            />
          </label>
          <button
            className="identity-link"
            aria-label={`Remove example ${i + 1}`}
            onClick={() =>
              onChange(
                system,
                examples.filter((_, j) => j !== i),
              )
            }
          >
            Remove
          </button>
        </div>
      ))}
      {examples.length < 10 && (
        <button
          className="identity-link"
          onClick={() =>
            onChange(system, [...examples, { user: "", assistant: "" }])
          }
        >
          Add example
        </button>
      )}
    </fieldset>
  );
}

type ScoreAggregate = NonNullable<Run["score_aggregates"]>[string];

// "billing 10 · other 30 · support 20": every label of a categorical score,
// in label order, each with its count (the list read "topic —
// (60)").
function labelCounts(labels: Record<string, number>): string {
  return Object.entries(labels)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([l, n]) => `${l} ${n}`)
    .join(" · ");
}

function runStatus(r: Run): { label: string; detail: string; ok: boolean } {
  const partial =
    r.origin === "api" &&
    (r.dataset_items || 0) > r.total &&
    r.status === "completed";
  return {
    label: partial ? "incomplete" : r.status,
    ok: r.status === "completed" && !r.failed && !partial,
    detail:
      (partial
        ? `${r.total} of ${r.dataset_items} items linked`
        : `${r.done}/${r.total} done`) +
      (r.failed ? ` · ${r.failed} failed` : ""),
  };
}

// ExperimentSeed is a new experiment of one prompt revision.
type ExperimentSeed = {
  prompt_id: string;
  prompt_revision: number;
  team: string;
  // The model a Playground variant ran, when it is a chat model.
  model?: string;
};

function Experiments({
  formError,
  seed,
  runs,
  datasets,
  evaluators,
  chatModels,
  canManage,
  busy,
  datasetName,
  run,
  send,
  publicApi,
  configs = [],
  viewer,
  costVisible,
  compareView,
  onCompare,
  reviewQueues,
  tracesOn = false,
  linkedRun = "",
  linkedDataset = "",
  versionSeed = null,
  onVersionSeedTaken,
  teams = [],
  remoteOn = false,
  simulationOn = false,
  summary,
}: {
  formError: string;
  // The items are scenarios played by a simulated user.
  simulationOn?: boolean;
  // Teams for remote endpoints, the remote flag and summaries.
  teams?: Team[];
  remoteOn?: boolean;
  summary?: { csrf: string };
  // experiment_traces: runs are traced, a dataset version is
  // chosen, past runs are judged again.
  tracesOn?: boolean;
  linkedRun?: string;
  linkedDataset?: string;
  versionSeed?: { dataset_id: string; at: string } | null;
  onVersionSeedTaken?: () => void;
  runs: Run[];
  datasets: Dataset[];
  evaluators: Evaluator[];
  chatModels: Config["models"];
  canManage: boolean;
  busy: boolean;
  publicApi: boolean;
  datasetName: (id: string) => string;
  run: Runner;
  send: Sender;
  configs?: ScoreConfig[];
  viewer: string;
  costVisible: boolean;
  // Review v2 and review_queues:manage: a compared cell can be sent to a
  // review queue.
  reviewQueues: boolean;
  compareView: CompareView | null;
  onCompare: (v: CompareView | null, push: boolean) => void;
  seed?: ExperimentSeed | null;
}) {
  const [draft, setDraft] = useState<{
    name: string;
    dataset_id: string;
    model: string;
    prompt_id: string;
    prompt_revision?: number;
    evaluator_ids: string[];
    // An older version of the dataset.
    dataset_as_of?: string;
    // Trials, per-session judges, a remote endpoint.
    trials?: number;
    session_evaluator_ids?: string[];
    sessions?: boolean;
    remote_endpoint_id?: string;
    // A simulated user per scenario.
    simulation?: {
      user_model: string;
      max_turns?: number;
      temperature?: number;
      seed?: number;
      max_cost_usd?: number;
      concurrency?: number;
    };
  } | null>(null);
  const [remoteOpen, setRemoteOpen] = useState(false);
  const remoteFold = useRef<HTMLDetailsElement>(null);
  const [endpoints, setEndpoints] = useState<RemoteEndpoint[]>([]);
  useEffect(() => {
    if (!remoteOn) return;
    api<{ data: RemoteEndpoint[] }>("/evals/remote-endpoints")
      .then((r) => setEndpoints(r.data || []))
      .catch(() => setEndpoints([]));
  }, [remoteOn]);
  const [runToken, setRunToken] = useState("");
  // The versions of the draft's dataset, for its version picker.
  const [draftVersions, setDraftVersions] = useState<DatasetVersion[]>([]);
  useEffect(() => {
    if (!tracesOn || !draft?.dataset_id) return setDraftVersions([]);
    const abort = new AbortController();
    api<{ versions: DatasetVersion[] }>(
      `/evals/datasets/${encodeURIComponent(draft.dataset_id)}/versions?limit=100`,
      { signal: abort.signal },
    )
      .then((r) => setDraftVersions(r.versions || []))
      .catch(() => setDraftVersions([]));
    return () => abort.abort();
  }, [tracesOn, draft?.dataset_id]);
  // Run experiment on a version of the dataset's history.
  useEffect(() => {
    if (!versionSeed || !canManage || !chatModels.length) return;
    onVersionSeedTaken?.();
    setDraft({
      name: "",
      dataset_id: versionSeed.dataset_id,
      model: chatModels[0]?.id || "",
      prompt_id: "",
      evaluator_ids: [],
      dataset_as_of: versionSeed.at || undefined,
    });
  }, [versionSeed, canManage, chatModels.length]);
  const [evaluating, setEvaluating] = useState<Run[] | null>(null);
  // Items of the open run chosen to judge again.
  const [itemPick, setItemPick] = useState<string[]>([]);
  // The dry run of the draft.
  const [precheck, setPrecheck] = useState<{
    items: number;
    valid: number;
    invalid: { item_id: string; error: string }[];
    judge_estimate?: {
      estimated_usd?: string;
      state: string;
      judge_calls: number;
    };
  } | null>(null);
  const [datasetFilter, setDatasetFilter] = useState(linkedDataset);
  // A seed opens the new experiment once the datasets and models are read:
  // a dataset of the prompt's team first.
  const [seeded, setSeeded] = useState(false);
  useEffect(() => {
    if (seeded || !seed || !canManage || !datasets.length || !chatModels.length)
      return;
    setSeeded(true);
    // Only a dataset of the prompt's team can run its prompt: with none,
    // the draft opens without one (Start stays disabled until one is made).
    const dataset = datasets.find((d) => d.team_id === seed.team);
    setDraft({
      name: `${seed.prompt_id} r${seed.prompt_revision || "published"}`,
      dataset_id: dataset?.id ?? "",
      model:
        chatModels.find((m) => m.id === seed.model)?.id ||
        chatModels[0]?.id ||
        "",
      prompt_id: seed.prompt_id,
      prompt_revision: seed.prompt_revision || undefined,
      evaluator_ids: [],
    });
  }, [seed, seeded, canManage, datasets, chatModels]);
  const [open, setOpen] = useState<{
    run: Run;
    items: RunItem[];
    simulation?: { ends: Record<string, number> };
  } | null>(null);
  const [compare, setCompare] = useState<{
    base: string;
    summary: Record<
      string,
      {
        improved: number;
        regressed: number;
        unchanged: number;
        changed: number;
      }
    >;
  } | null>(null);
  const team = datasets.find((d) => d.id === draft?.dataset_id)?.team_id;
  // Runs picked for comparison: one dataset, at most five.
  const [picked, setPicked] = useState<string[]>(() => compareView?.runs || []);
  // A comparison opened from a link shows its runs as picked.
  const compared = compareView?.runs.join(",") || "";
  useEffect(() => {
    if (compareView) setPicked(compareView.runs);
  }, [compared]);
  const pickedDataset = runs.find((r) => r.id === picked[0])?.dataset_id;
  async function show(r: Run) {
    const detail = await api<{
      run: Run;
      items: RunItem[];
      simulation?: { ends: Record<string, number> };
    }>(`/evals/runs/${encodeURIComponent(r.id)}`);
    setOpen(detail);
    setCompare(null);
    setItemPick([]);
  }
  // A linked run (a trace's experiment item, an alias's Used by) opens.
  const [linkedShown, setLinkedShown] = useState(false);
  useEffect(() => {
    if (linkedShown || !linkedRun || !runs.length) return;
    setLinkedShown(true);
    const r = runs.find((x) => x.id === linkedRun);
    if (r) void show(r);
  }, [linkedRun, runs, linkedShown]);
  // One column per evaluator: its pass rate when it has pass
  // criteria, else its mean, else its top label; at most eight.
  const evaluatorNames = [
    ...new Set(runs.flatMap((r) => Object.keys(r.score_aggregates || {}))),
  ].slice(0, 8);
  const evaluatorCell = (a?: ScoreAggregate) =>
    !a
      ? "—"
      : a.assessed
        ? `${Math.round(((a.passed ?? 0) / a.assessed) * 100)}% pass (${a.passed}/${a.assessed})`
        : a.labels && Object.keys(a.labels).length
          ? labelCounts(a.labels)
          : a.avg === null || a.avg === undefined
            ? "—"
            : `${a.avg.toFixed(2)} mean (${a.count})`;
  const shownRuns = datasetFilter
    ? runs.filter((r) => r.dataset_id === datasetFilter)
    : runs;
  // Chips of the run list: the newest run of each dataset, and
  // the baseline of the open comparison (or, while picking, the oldest
  // picked run, which becomes the default baseline).
  const latest = latestRuns(runs);
  const baselineID =
    compareView?.baseline ||
    runs
      .filter((r) => picked.includes(r.id))
      .sort((x, y) => x.created_at.localeCompare(y.created_at))[0]?.id;
  const aggregateText = (name: string, a: ScoreAggregate) =>
    a.labels && Object.keys(a.labels).length
      ? `${name}: ${labelCounts(a.labels)}`
      : `${name} ${a.avg === null || a.avg === undefined ? "—" : a.avg.toFixed(2)} (${a.count})`;
  const experimentColumns: ViewColumn<Run>[] = [
    {
      id: "run",
      label: "RUN",
      width: "1.7fr",
      required: true,
      csv: (r) => r.name,
      cell: (r) => (
        <div className="evals-run-name">
          <input
            type="checkbox"
            aria-label={`Select run ${r.name} for comparison`}
            checked={picked.includes(r.id)}
            disabled={
              !picked.includes(r.id) &&
              ((pickedDataset !== undefined &&
                pickedDataset !== r.dataset_id) ||
                picked.length >= 5)
            }
            onChange={(e) =>
              setPicked(
                e.target.checked
                  ? [...picked, r.id]
                  : picked.filter((x) => x !== r.id),
              )
            }
          />
          <span>
            <strong>
              {r.name}
              {latest.has(r.id) && (
                <span
                  className="evals-chip latest"
                  title="The most recent run of this dataset"
                >
                  latest
                </span>
              )}
              {r.id === baselineID && (
                <span
                  className="evals-chip baseline"
                  title={
                    compareView
                      ? "The baseline of the open comparison"
                      : "The baseline when you compare the picked runs"
                  }
                >
                  baseline
                </span>
              )}
            </strong>
            <small>
              {datasetName(r.dataset_id)} · {runSource(r)}
              {r.prompt_id
                ? ` · prompt ${r.prompt_id}@${r.prompt_revision || "yaml"}`
                : ""}
              {r.traced && r.dataset_as_of
                ? " · data of " + time(r.dataset_as_of)
                : ""}{" "}
              · {time(r.created_at)}
            </small>
          </span>
        </div>
      ),
    },
    {
      id: "dataset",
      label: "DATASET",
      // Dataset and creation time repeat the run's subtitle: on demand.
      defaultHidden: true,
      width: "1fr",
      csv: (r) => datasetName(r.dataset_id),
      cell: (r) => <span>{datasetName(r.dataset_id)}</span>,
    },
    {
      id: "status",
      label: "STATUS",
      width: "0.8fr",
      csv: (r) => runStatus(r).label,
      cell: (r) => {
        const s = runStatus(r);
        return (
          <span>
            <span className={s.ok ? "status-on" : "status-off"}>{s.label}</span>
            <small>{s.detail}</small>
          </span>
        );
      },
    },
    ...(tracesOn
      ? ([
          {
            id: "items",
            label: "ITEMS",
            width: "0.7fr",
            numeric: true,
            csv: (r: Run) => `${r.done}/${r.total}`,
            cell: (r: Run) => (
              <span className="data-num" aria-label={`Items of ${r.name}`}>
                {r.total}
                {r.failed ? (
                  <small className="status-off"> · {r.failed} errors</small>
                ) : null}
              </span>
            ),
          },
          {
            id: "latency",
            label: "LATENCY",
            width: "0.7fr",
            numeric: true,
            csv: (r: Run) => r.average_latency_ms ?? "",
            cell: (r: Run) => (
              <span className="data-num">
                {r.average_latency_ms
                  ? `${Math.round(r.average_latency_ms)} ms`
                  : "—"}
              </span>
            ),
          },
          ...evaluatorNames.map((name): ViewColumn<Run> => ({
            id: `ev:${name}`,
            // The evaluator's name exactly as defined.
            label: name,
            width: "0.9fr",
            csv: (r) => evaluatorCell(r.score_aggregates?.[name]),
            cell: (r) => (
              <span aria-label={`${name} of ${r.name}`}>
                {evaluatorCell(r.score_aggregates?.[name])}
              </span>
            ),
          })),
        ] as ViewColumn<Run>[])
      : []),
    {
      id: "scores",
      label: "SCORES",
      defaultHidden: tracesOn,
      width: "1.3fr",
      csv: (r) =>
        Object.entries(r.score_aggregates || {})
          .map(([name, a]) => aggregateText(name, a))
          .join("; "),
      cell: (r) => {
        const entries = Object.entries(r.score_aggregates || {});
        return (
          <span className="identity-scopes evals-score-aggs">
            {!entries.length
              ? "—"
              : entries.map(([name, a], i) => (
                  <span
                    key={name}
                    className={a.labels ? "evals-label-dist" : undefined}
                    aria-label={
                      a.labels ? `${name} labels of ${r.name}` : undefined
                    }
                  >
                    {a.labels && Object.keys(a.labels).length ? (
                      <>
                        <b>{name}</b> {labelCounts(a.labels)}
                      </>
                    ) : (
                      aggregateText(name, a)
                    )}
                    {i < entries.length - 1 ? " · " : ""}
                  </span>
                ))}
          </span>
        );
      },
    },
    {
      id: "usage",
      label: "USAGE",
      width: "0.9fr",
      csv: (r) => r.input_tokens + r.output_tokens,
      cell: (r) => (
        <span>
          {r.input_tokens + r.output_tokens} tokens
          {r.average_latency_ms
            ? ` · ${Math.round(r.average_latency_ms)} ms avg`
            : ""}
        </span>
      ),
    },
    {
      id: "cost",
      label: "COST",
      width: "0.8fr",
      numeric: true,
      csv: (r) => ledgerCostCSV(r.cost),
      cell: (r) => (
        <span
          className="data-num"
          aria-label={`Cost of ${r.name}`}
          title={ledgerCostTitle(r.cost)}
        >
          {formatLedgerCost(r.cost)}
        </span>
      ),
    },
    ...(tracesOn
      ? ([
          {
            id: "task_cost",
            label: "TASK COST",
            width: "0.8fr",
            numeric: true,
            csv: (r: Run) => ledgerCostCSV(r.task_cost),
            cell: (r: Run) => (
              <span
                className="data-num"
                aria-label={`Task cost of ${r.name}`}
                title={ledgerCostTitle(r.task_cost)}
              >
                {r.task_cost ? formatLedgerCost(r.task_cost) : "—"}
              </span>
            ),
          },
          {
            id: "judge_cost",
            label: "JUDGE COST",
            width: "0.8fr",
            numeric: true,
            csv: (r: Run) => ledgerCostCSV(r.judge_cost),
            cell: (r: Run) => (
              <span
                className="data-num"
                aria-label={`Judge cost of ${r.name}`}
                title={ledgerCostTitle(r.judge_cost)}
              >
                {r.judge_cost ? formatLedgerCost(r.judge_cost) : "—"}
              </span>
            ),
          },
        ] as ViewColumn<Run>[])
      : []),
    {
      id: "created",
      label: "CREATED",
      defaultHidden: true,
      width: "0.9fr",
      csv: (r) => r.created_at,
      cell: (r) => <span title={r.created_at}>{time(r.created_at)}</span>,
    },
    {
      id: "actions",
      label: "ACTIONS",
      width: "0.6fr",
      required: true,
      cell: (r) => (
        <RowMenu label={`Manage ${r.name}`}>
          <button
            className="identity-link"
            aria-label={`Open run ${r.name}`}
            onClick={() => void show(r)}
          >
            Open
          </button>
          {canManage && (r.status === "queued" || r.status === "running") && (
            <button
              className="identity-link"
              disabled={busy}
              onClick={() =>
                void run(
                  () =>
                    send(
                      `/evals/runs/${encodeURIComponent(r.id)}/cancel`,
                      "POST",
                    ),
                  () => `${r.name} canceled`,
                )
              }
            >
              Cancel
            </button>
          )}
        </RowMenu>
      ),
    },
  ];
  return (
    <>
      {canManage && (
        <EvalsAction>
          <button
            className="identity-button primary"
            disabled={!datasets.length || !chatModels.length}
            onClick={() =>
              setDraft({
                name: "",
                dataset_id: datasets[0]?.id || "",
                model: chatModels[0]?.id || "",
                prompt_id: "",
                evaluator_ids: [],
              })
            }
          >
            <Play size={16} /> New experiment
          </button>
        </EvalsAction>
      )}
      {picked.length > 0 && (
        <div className="identity-actions" data-records-filter>
          <button
            className="identity-button"
            disabled={picked.length < 2}
            onClick={() => {
              // Oldest first: the default baseline is the earlier run.
              const ids = runs
                .filter((r) => picked.includes(r.id))
                .sort((x, y) => x.created_at.localeCompare(y.created_at))
                .map((r) => r.id);
              onCompare(
                { runs: ids, baseline: ids[0], items: "all", score: null },
                true,
              );
              setOpen(null);
            }}
          >
            Compare runs ({picked.length})
          </button>
          {tracesOn && canManage && (
            <button
              className="identity-button"
              onClick={() =>
                setEvaluating(runs.filter((r) => picked.includes(r.id)))
              }
            >
              Run evaluator ({picked.length})
            </button>
          )}
        </div>
      )}
      {runToken && (
        <p className="success-banner" role="status" aria-label="Run token">
          The run's callback token, shown once:{" "}
          <code className="secret-once">{runToken}</code>
        </p>
      )}
      {datasetFilter && (
        <p className="evals-filter-chip" role="status">
          Experiments of dataset {datasetName(datasetFilter)}{" "}
          <button
            className="identity-link"
            onClick={() => setDatasetFilter("")}
          >
            Show all
          </button>
        </p>
      )}
      {evaluating && (
        <RunEvaluationDialog
          runs={evaluating}
          itemIDs={
            evaluating.length === 1 && open?.run.id === evaluating[0].id
              ? itemPick
              : undefined
          }
          evaluators={evaluators}
          costVisible={costVisible}
          busy={busy}
          run={run}
          send={send}
          onClose={() => setEvaluating(null)}
        />
      )}
      {draft && (
        <Modal
          title="New experiment"
          onClose={() => setDraft(null)}
          busy={busy}
          wide
        >
          {formError && (
            <p role="alert" className="identity-message">
              {formError}
            </p>
          )}
          <div className="identity-form">
            <div className="identity-grid">
              <label>
                Name
                <input
                  value={draft.name}
                  maxLength={120}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label>
                Dataset
                <select
                  value={draft.dataset_id}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      dataset_id: e.target.value,
                      evaluator_ids: [],
                    })
                  }
                >
                  {datasets.map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.name} ({d.item_count} items)
                    </option>
                  ))}
                </select>
              </label>
              {remoteOn && (
                <label>
                  Executed by
                  <select
                    aria-label="Executed by"
                    value={draft.remote_endpoint_id || ""}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        remote_endpoint_id: e.target.value || undefined,
                      })
                    }
                  >
                    <option value="">A model alias (below)</option>
                    {endpoints
                      .filter((ep) => ep.team_id === team)
                      .map((ep) => (
                        <option key={ep.id} value={ep.id}>
                          Remote endpoint {ep.name} ({ep.mode})
                        </option>
                      ))}
                  </select>
                </label>
              )}
              {tracesOn && (
                <label>
                  Trials per item
                  <input
                    type="number"
                    min={1}
                    max={10}
                    aria-label="Trials per item"
                    value={draft.trials || 1}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        trials:
                          Math.max(
                            1,
                            Math.min(10, Number(e.target.value) || 1),
                          ) || undefined,
                      })
                    }
                  />
                </label>
              )}
              {tracesOn && (
                <label>
                  Dataset version
                  <select
                    aria-label="Dataset version"
                    value={draft.dataset_as_of || ""}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        dataset_as_of: e.target.value || undefined,
                      })
                    }
                  >
                    <option value="">Latest</option>
                    {draftVersions.slice(1).map((v) => (
                      <option key={v.at} value={v.at}>
                        v{v.version} · {time(v.at)} · {v.items} items
                        {v.note ? ` · ${v.note}` : ""}
                      </option>
                    ))}
                    {draft.dataset_as_of &&
                      !draftVersions.some(
                        (v) => v.at === draft.dataset_as_of,
                      ) && (
                        <option value={draft.dataset_as_of}>
                          {time(draft.dataset_as_of)}
                        </option>
                      )}
                  </select>
                </label>
              )}
              <label>
                Model
                <select
                  value={draft.model}
                  onChange={(e) =>
                    setDraft({ ...draft, model: e.target.value })
                  }
                >
                  {chatModels.map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.id}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Prompt ID (optional)
                <input
                  value={draft.prompt_id}
                  placeholder="Item input is the message when empty"
                  onChange={(e) =>
                    setDraft({ ...draft, prompt_id: e.target.value.trim() })
                  }
                />
              </label>
              {(draft.prompt_revision !== undefined || !!seed) && (
                <label>
                  Prompt revision
                  <input
                    type="number"
                    min={1}
                    max={100}
                    aria-label="Prompt revision"
                    value={draft.prompt_revision || ""}
                    placeholder="Published"
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        prompt_revision:
                          Math.trunc(Number(e.target.value)) || undefined,
                      })
                    }
                  />
                </label>
              )}
            </div>
            <fieldset className="mcp-review-tool">
              <legend>Evaluators</legend>
              <div className="identity-checks">
                {evaluators
                  .filter((ev) => ev.team_id === team)
                  .map((ev) => (
                    <label key={ev.id}>
                      <input
                        type="checkbox"
                        aria-label={`Use evaluator ${ev.name}`}
                        checked={draft.evaluator_ids.includes(ev.id)}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            evaluator_ids: e.target.checked
                              ? [...draft.evaluator_ids, ev.id]
                              : draft.evaluator_ids.filter((x) => x !== ev.id),
                          })
                        }
                      />
                      {ev.name}
                      {tracesOn && (
                        <small>
                          {" "}
                          v{ev.version}
                          {ev.health ? " · " + healthText(ev.health) : ""}
                        </small>
                      )}
                    </label>
                  ))}
              </div>
            </fieldset>
            {simulationOn && (
              <fieldset className="mcp-review-tool">
                <legend>Agent simulation (items are scenarios)</legend>
                <label>
                  <input
                    type="checkbox"
                    aria-label="Simulate users"
                    checked={!!draft.simulation}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        simulation: e.target.checked
                          ? {
                              user_model:
                                chatModels.find((m) => m.id !== draft.model)
                                  ?.id ||
                                chatModels[0]?.id ||
                                "",
                              max_turns: 8,
                            }
                          : undefined,
                        sessions: e.target.checked ? false : draft.sessions,
                        session_evaluator_ids: e.target.checked
                          ? []
                          : draft.session_evaluator_ids,
                      })
                    }
                  />
                  Simulate users: each item is a scenario (goal, persona,
                  guidelines, success, max_turns) played against the model or
                  endpoint above, and each conversation is judged as a whole
                </label>
                {draft.simulation && (
                  <div className="identity-checks">
                    <label>
                      Simulated user
                      <select
                        aria-label="Simulated user model"
                        value={draft.simulation.user_model}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            simulation: {
                              ...draft.simulation!,
                              user_model: e.target.value,
                            },
                          })
                        }
                      >
                        {chatModels.map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.id}
                          </option>
                        ))}
                      </select>
                    </label>
                    <label>
                      Turn limit
                      <input
                        type="number"
                        min={1}
                        max={30}
                        aria-label="Turn limit"
                        value={draft.simulation.max_turns ?? 8}
                        onChange={(e) =>
                          setDraft({
                            ...draft,
                            simulation: {
                              ...draft.simulation!,
                              max_turns: Number(e.target.value) || 8,
                            },
                          })
                        }
                      />
                    </label>
                    {(
                      [
                        ["temperature", "Simulator temperature", 0, 2, 0.1],
                        ["seed", "Simulator seed", 0, undefined, 1],
                        [
                          "max_cost_usd",
                          "Spend ceiling (USD)",
                          0,
                          undefined,
                          0.01,
                        ],
                        ["concurrency", "Conversations at once", 1, 4, 1],
                      ] as const
                    ).map(([key, label, min, max, step]) => (
                      <label key={key}>
                        {label}
                        <input
                          type="number"
                          min={min}
                          max={max}
                          step={step}
                          aria-label={label}
                          placeholder={key === "concurrency" ? "2" : "not set"}
                          value={draft.simulation![key] ?? ""}
                          onChange={(e) =>
                            setDraft({
                              ...draft,
                              simulation: {
                                ...draft.simulation!,
                                [key]:
                                  e.target.value === ""
                                    ? undefined
                                    : Number(e.target.value),
                              },
                            })
                          }
                        />
                      </label>
                    ))}
                  </div>
                )}
              </fieldset>
            )}
            {tracesOn && !draft.remote_endpoint_id && !draft.simulation && (
              <fieldset className="mcp-review-tool">
                <legend>Sessions (items with metadata.session_id)</legend>
                <label>
                  <input
                    type="checkbox"
                    aria-label="Run sessions as conversations"
                    checked={
                      !!draft.sessions ||
                      (draft.session_evaluator_ids || []).length > 0
                    }
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        sessions: e.target.checked,
                        session_evaluator_ids: e.target.checked
                          ? draft.session_evaluator_ids
                          : [],
                      })
                    }
                  />
                  Run sessions as conversations
                </label>
                <div className="identity-checks">
                  {evaluators
                    .filter((ev) => ev.team_id === team)
                    .map((ev) => (
                      <label key={ev.id}>
                        <input
                          type="checkbox"
                          aria-label={`Judge sessions with ${ev.name}`}
                          checked={(draft.session_evaluator_ids || []).includes(
                            ev.id,
                          )}
                          onChange={(e) => {
                            const cur = draft.session_evaluator_ids || [];
                            setDraft({
                              ...draft,
                              session_evaluator_ids: e.target.checked
                                ? [...cur, ev.id]
                                : cur.filter((x) => x !== ev.id),
                            });
                          }}
                        />
                        {ev.name}
                      </label>
                    ))}
                </div>
              </fieldset>
            )}
            {tracesOn && (
              <p className="experiment-review" aria-label="Review">
                <b>Review</b>{" "}
                {draft.prompt_id
                  ? `prompt ${draft.prompt_id} ${draft.prompt_revision ? `r${draft.prompt_revision}` : "published"}`
                  : "item input as the message"}{" "}
                · {draft.model} · {datasetName(draft.dataset_id)}{" "}
                {draft.dataset_as_of
                  ? `v${draftVersions.find((v) => v.at === draft.dataset_as_of)?.version ?? "?"} (${draftVersions.find((v) => v.at === draft.dataset_as_of)?.items ?? "?"} items)`
                  : `latest (${datasets.find((d) => d.id === draft.dataset_id)?.item_count ?? 0} items)`}{" "}
                · {draft.evaluator_ids.length} evaluator
                {draft.evaluator_ids.length === 1 ? "" : "s"} · name{" "}
                {draft.name.trim() ||
                  `${datasetName(draft.dataset_id)} · <UTC time>`}
                . Each item is one trace with its judges nested.{" "}
                <button
                  className="identity-link"
                  disabled={!draft.dataset_id}
                  onClick={async () => {
                    try {
                      setPrecheck(
                        (await send("/evals/runs", "POST", {
                          ...draft,
                          name: draft.name.trim(),
                          prompt_revision: draft.prompt_revision || undefined,
                          dataset_as_of: draft.dataset_as_of || undefined,
                          dry_run: true,
                        })) as NonNullable<typeof precheck>,
                      );
                    } catch (e) {
                      setPrecheck({
                        items: 0,
                        valid: 0,
                        invalid: [{ item_id: "", error: (e as Error).message }],
                      });
                    }
                  }}
                >
                  Check items
                </button>
              </p>
            )}
            {tracesOn && precheck && (
              <div className="experiment-precheck" aria-label="Item check">
                <b>
                  {precheck.valid}/{precheck.items} items match the prompt
                  variables
                </b>
                {precheck.judge_estimate && costVisible
                  ? precheck.judge_estimate.estimated_usd
                    ? " · judges about $" +
                      Number(precheck.judge_estimate.estimated_usd).toFixed(6) +
                      (precheck.judge_estimate.state !== "known"
                        ? " (partial)"
                        : "")
                    : precheck.judge_estimate.judge_calls
                      ? " · judge cost estimate unavailable"
                      : ""
                  : ""}
                {precheck.invalid.length > 0 && (
                  <ul>
                    {precheck.invalid.map((b) => (
                      <li key={b.item_id || b.error}>
                        {b.item_id ? <strong>{b.item_id}</strong> : null}{" "}
                        {b.error}
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            )}
            <div className="identity-form-foot">
              <span>
                Items missing a prompt variable fail without calling the model
              </span>
              <button
                className="identity-button primary"
                disabled={
                  busy || (!draft.name.trim() && !tracesOn) || !draft.dataset_id
                }
                onClick={async () => {
                  const ok = await run(
                    () =>
                      send("/evals/runs", "POST", {
                        ...draft,
                        name: draft.name.trim(),
                        // A revision only when one was chosen.
                        prompt_revision: draft.prompt_revision || undefined,
                        dataset_as_of: draft.dataset_as_of || undefined,
                        // Asked for: an item's metadata.trials and
                        // session_id count only then.
                        trials: draft.trials || undefined,
                        sessions:
                          !draft.remote_endpoint_id &&
                          (draft.sessions ||
                            !!draft.session_evaluator_ids?.length)
                            ? true
                            : undefined,
                        session_evaluator_ids:
                          !draft.remote_endpoint_id &&
                          draft.session_evaluator_ids?.length
                            ? draft.session_evaluator_ids
                            : undefined,
                        remote_endpoint_id:
                          draft.remote_endpoint_id || undefined,
                      }) as Promise<Run & { run_token?: string }>,
                    (r) => {
                      if (r.run_token) setRunToken(r.run_token);
                      return `${r.name} started on ${r.total} items`;
                    },
                  );
                  if (ok) setDraft(null);
                }}
              >
                <Play size={15} /> Start
              </button>
            </div>
          </div>
        </Modal>
      )}
      {publicApi && (
        <div className="heading-with-help" data-records-filter>
          <h2 className="evals-subhead">Experiment results</h2>
          <Help label="Experiments API">
            Code and CI open runs here too: read a dataset with a key holding{" "}
            <code>evals:read</code> (
            <code>{"GET /v1/datasets/{name}/items"}</code>), run the
            application, then link each output with <code>evals:write</code> (
            <code>POST /v1/dataset-run-items</code>) and score it with{" "}
            <code>POST /v1/scores</code>. Those runs are marked API and compare
            like any other.
          </Help>
        </div>
      )}
      <ListView
        label="Experiment results"
        list="evals.experiments"
        viewer={viewer}
        rows={shownRuns}
        rowKey={(r) => r.id}
        exportName="m7gtw-experiments.csv"
        filters={[
          {
            id: "q",
            label: "Search experiments",
            placeholder: "Search by run, dataset or model",
            match: (r, v) =>
              [r.name, datasetName(r.dataset_id), runSource(r), r.id].some(
                (t) => t.toLowerCase().includes(v.toLowerCase()),
              ),
          },
          {
            id: "status",
            label: "Status",
            options: [
              ["", "Any status"],
              ["completed", "Completed"],
              ["running", "Running"],
              ["queued", "Queued"],
              ["failed", "Failed"],
              ["canceled", "Canceled"],
            ],
            match: (r, v) => r.status === v,
          },
        ]}
        empty={
          <EvalsEmpty
            title="No experiments yet"
            anchor="#how-an-experiment-runs"
          >
            An experiment runs every item of a dataset through a model and a
            prompt, then scores each answer with the evaluators you pick. Create
            a dataset and an evaluator first, then start one with New
            experiment; runs of the same dataset can be compared.
          </EvalsEmpty>
        }
        columns={experimentColumns}
      />
      {compareView && (
        <RunComparison
          key={compareView.runs.join(",")}
          view={compareView}
          onView={(v) => onCompare(v, false)}
          onClose={() => onCompare(null, true)}
          allRuns={runs}
          summary={
            summary
              ? {
                  csrf: summary.csrf,
                  chatModels,
                  canManage,
                  team:
                    runs.find((r) => r.id === compareView.runs[0])?.team_id ||
                    "",
                }
              : undefined
          }
          costVisible={costVisible}
          cellAction={
            reviewQueues
              ? (r, item) => (
                  <AddToQueue
                    target={{ type: "run_item", id: `${r.id}/${item}` }}
                    label={`Annotate ${item} of ${r.name}`}
                    send={send}
                  />
                )
              : undefined
          }
        />
      )}
      {open && (
        <div className="panel identity-form" aria-label="Run detail">
          <div className="panel-head">
            <h3>
              {open.run.name} · {runSource(open.run)}
            </h3>
            <button
              className="icon-button"
              aria-label="Close run"
              onClick={() => setOpen(null)}
            >
              <X size={16} />
            </button>
          </div>
          {open.simulation && (
            <p className="identity-note" aria-label="Simulation ends">
              Conversations ended:{" "}
              {Object.entries(open.simulation.ends)
                .map(([end, n]) => `${end.replace(/_/g, " ")} ${n}`)
                .join(" · ") || "none yet"}
            </p>
          )}
          <RunOverview
            run={open.run}
            canManage={canManage}
            busy={busy}
            onScore={async (name, value, comment) => {
              await run(
                () =>
                  send("/evals/scores", "POST", {
                    team_id: open.run.team_id,
                    name,
                    value,
                    // A config of that name sets the type; otherwise a
                    // number, since the API never guesses one.
                    ...(configs.some(
                      (c) =>
                        c.team_id === open.run.team_id &&
                        c.name === name &&
                        !c.archived,
                    )
                      ? {}
                      : { data_type: "numeric" }),
                    ...(comment ? { comment } : {}),
                    target: { type: "run", id: open.run.id },
                  }),
                () => `${name} recorded on ${open.run.name}`,
              );
              await show(open.run);
            }}
          />
          <div className="identity-actions">
            <label>
              Compare with baseline
              <select
                aria-label="Baseline run"
                value={compare?.base || ""}
                onChange={async (e) => {
                  if (!e.target.value) return setCompare(null);
                  const r = await api<{
                    summary: NonNullable<typeof compare>["summary"];
                  }>(
                    `/evals/runs/${encodeURIComponent(open.run.id)}/compare/${encodeURIComponent(e.target.value)}`,
                  );
                  setCompare({ base: e.target.value, summary: r.summary });
                }}
              >
                <option value="">No baseline</option>
                {runs
                  .filter(
                    (r) =>
                      r.id !== open.run.id &&
                      r.dataset_id === open.run.dataset_id,
                  )
                  .map((r) => (
                    <option key={r.id} value={r.id}>
                      {r.name} · {runSource(r)}
                    </option>
                  ))}
              </select>
            </label>
          </div>
          {compare && (
            <div className="evals-compare" aria-label="Comparison">
              {Object.entries(compare.summary).map(([name, t]) => (
                <span key={name}>
                  <strong>{name}</strong> ↗ {t.improved} improved · ↘{" "}
                  {t.regressed} regressed · {t.unchanged} unchanged
                  {t.changed ? ` · ${t.changed} changed` : ""}
                </span>
              ))}
            </div>
          )}
          {typeof open.run.metadata?.agent_eval_id === "string" && (
            <AgentScorecardPanel
              agentEvalID={open.run.metadata.agent_eval_id}
              runID={open.run.id}
            />
          )}
          {(open.run.trials ?? 1) > 1 && <RunTrialsPanel runID={open.run.id} />}
          {open.run.sessions && <RunSessionsPanel runID={open.run.id} />}
          {open.run.task_cost && (
            <p className="run-cost" aria-label="Run cost split">
              <b>Task</b> {formatLedgerCost(open.run.task_cost)} · <b>Judges</b>{" "}
              {formatLedgerCost(open.run.judge_cost)}
            </p>
          )}
          {open.run.traced && (
            <div className="identity-actions run-trace-actions">
              <a
                className="identity-button"
                href={`#/traces?q=${encodeURIComponent(`origin:experiment request_id:"eval.${open.run.id}."*`)}`}
              >
                Traces of this run
              </a>
              {canManage &&
                ["completed", "failed", "canceled"].includes(
                  open.run.status,
                ) && (
                  <button
                    className="identity-button"
                    onClick={() => setEvaluating([open.run])}
                  >
                    {itemPick.length
                      ? "Run evaluator on " +
                        itemPick.length +
                        (itemPick.length === 1 ? " item" : " items")
                      : "Run evaluator"}
                  </button>
                )}
              <small>
                Dataset as of {time(open.run.dataset_as_of || "")}
                {open.run.evaluators?.length
                  ? ` · evaluators ${open.run.evaluators.map((e) => `${e.name} v${e.version}`).join(", ")}`
                  : ""}
                {open.run.failed ? ` · ${open.run.failed} errors` : ""}
              </small>
            </div>
          )}
          <p className="run-cost" aria-label="Run cost">
            <b>Cost</b>{" "}
            <span title={ledgerCostTitle(open.run.cost)}>
              {formatLedgerCost(open.run.cost)}
            </span>{" "}
            <small>
              model and judge calls, from the request log
              {open.run.cost?.unvalued_requests
                ? ` · ${open.run.cost.unvalued_requests} of ${open.run.cost.requests} requests without a known price`
                : ""}
            </small>
          </p>
          <div className="evals-items">
            {open.items.map((it) => (
              <div
                key={it.item_id}
                className={`evals-item ${it.status}`}
                aria-label={`Run item ${it.item_id}`}
              >
                <div className="evals-item-head">
                  {tracesOn && canManage && it.status === "completed" && (
                    <input
                      type="checkbox"
                      aria-label={"Select item " + it.item_id}
                      checked={itemPick.includes(it.item_id)}
                      onChange={(e) =>
                        setItemPick(
                          e.target.checked
                            ? [...itemPick, it.item_id]
                            : itemPick.filter((x) => x !== it.item_id),
                        )
                      }
                    />
                  )}
                  <small>
                    {it.item_id} · {it.status}
                    {it.latency_ms ? ` · ${it.latency_ms} ms` : ""}
                    {it.cost?.requests ? (
                      <>
                        {" · "}
                        <span
                          aria-label={`Cost of item ${it.item_id}`}
                          title={ledgerCostTitle(it.cost)}
                        >
                          {formatLedgerCost(it.cost)}
                        </span>
                      </>
                    ) : null}
                  </small>
                  {it.request_id && (
                    <Identifier value={it.request_id} request max={36} />
                  )}
                  {it.trace_id && (
                    <a
                      className="identity-link"
                      href={traceHref(it.trace_id, it.span_id)}
                      aria-label={`Trace of item ${it.item_id}`}
                    >
                      Trace
                    </a>
                  )}
                </div>
                <p>
                  <b>Input</b> {short(it.input)}
                </p>
                {it.expected_output !== undefined &&
                  it.expected_output !== null && (
                    <p>
                      <b>Expected</b> {short(it.expected_output)}
                    </p>
                  )}
                <p>
                  <b>Output</b> {it.output || it.error}
                </p>
                <div className="evals-scores">
                  {it.scores.map((s) => (
                    <span key={s.id} title={s.comment}>
                      {s.name}: {scoreText(s)}
                    </span>
                  ))}
                </div>
              </div>
            ))}
          </div>
        </div>
      )}
      {tracesOn && shownRuns.length > 1 && (
        <details className="feature-group">
          <summary>Experiment trends</summary>
          <ExperimentsTrend runs={shownRuns} costVisible={costVisible} />
        </details>
      )}
      {remoteOn && (canManage || remoteOpen) && (
        <details
          className="feature-group"
          ref={remoteFold}
          onToggle={(e) => setRemoteOpen(e.currentTarget.open)}
        >
          <summary>Remote endpoints</summary>
          {remoteOpen && (
            <RemoteEndpointsPanel
              formError={formError}
              teams={teams}
              canManage={canManage}
              busy={busy}
              run={run}
              send={send}
              onClose={() => {
                setRemoteOpen(false);
                if (remoteFold.current) remoteFold.current.open = false;
              }}
              onChanged={setEndpoints}
            />
          )}
        </details>
      )}
    </>
  );
}

function Datasets({
  formError,
  datasets,
  teams,
  canManage,
  busy,
  teamName,
  run,
  send,
  viewer,
  tracesOn = false,
  stats = {},
  linked = null,
  onRunVersion,
  onShowExperiments,
}: {
  formError: string;
  datasets: Dataset[];
  teams: Team[];
  canManage: boolean;
  busy: boolean;
  teamName: (id: string) => string;
  run: Runner;
  send: Sender;
  viewer: string;
  // experiment_traces: versions, provenance, history.
  tracesOn?: boolean;
  stats?: Record<string, DatasetStat>;
  linked?: { dataset: string; item: string } | null;
  onRunVersion?: (datasetID: string, at: string) => void;
  onShowExperiments?: (datasetID: string) => void;
}) {
  const [draft, setDraft] = useState<{
    team_id: string;
    name: string;
    description: string;
    schema: string;
  } | null>(null);
  const [open, setOpen] = useState<{ dataset: Dataset; items: Item[] } | null>(
    null,
  );
  const [itemForm, setItemForm] = useState<"new" | "edit" | null>(null);
  const [item, setItem] = useState({
    id: "",
    input: "",
    expected: "",
    metadata: "",
  });
  // The version the items are shown as of (undefined: the latest), the
  // history panel and the open item.
  const [viewingAt, setViewingAt] = useState<string | undefined>();
  const [historyOpen, setHistoryOpen] = useState(false);
  const [itemOpen, setItemOpen] = useState("");
  const [itemQuery, setItemQuery] = useState("");
  const [missing, setMissing] = useState("");
  async function show(d: Dataset, at?: string) {
    // Another dataset closes the panels of the one before.
    if (d.id !== open?.dataset.id) {
      setHistoryOpen(false);
      setItemOpen("");
      setItemQuery("");
    }
    setViewingAt(at);
    setOpen(
      await api<{ dataset: Dataset; items: Item[] }>(
        `/evals/datasets/${encodeURIComponent(d.id)}${at ? `?as_of=${encodeURIComponent(at)}` : ""}`,
      ),
    );
  }
  // A link to a dataset (and an item) opens it, or says it is not there.
  const [linkedShown, setLinkedShown] = useState(false);
  useEffect(() => {
    if (linkedShown || !linked?.dataset || !datasets.length) return;
    setLinkedShown(true);
    const d = datasets.find((x) => x.id === linked.dataset);
    if (!d) {
      setMissing(
        `Dataset ${linked.dataset} is not among the datasets you can read.`,
      );
      return;
    }
    void show(d);
    if (linked.item && tracesOn) setItemOpen(linked.item);
  }, [linked, datasets, linkedShown]);
  // Search items by content or by a metadata value (metadata.region:eu).
  const itemMatches = (it: Item) => {
    const q = itemQuery.trim();
    if (!q) return true;
    const m = /^metadata\.([A-Za-z0-9_.-]+):(.*)$/.exec(q);
    if (m) {
      let v: unknown = it.metadata;
      for (const k of m[1].split("."))
        v =
          v && typeof v === "object"
            ? (v as Record<string, unknown>)[k]
            : undefined;
      return (
        v !== undefined && String(v).toLowerCase() === m[2].trim().toLowerCase()
      );
    }
    return [
      it.id,
      JSON.stringify(it.input),
      JSON.stringify(it.expected_output ?? ""),
      JSON.stringify(it.metadata ?? ""),
    ].some((t) => t.toLowerCase().includes(q.toLowerCase()));
  };
  // Export the items shown: the JSON array imports back as is;
  // the CSV has the import's columns, JSON cells as JSON.
  function exportItems(
    o: { dataset: Dataset; items: Item[] },
    format: "csv" | "json",
  ) {
    const rows = o.items.map((it) => ({
      id: it.id,
      input: it.input,
      ...(it.expected_output !== undefined && it.expected_output !== null
        ? { expected_output: it.expected_output }
        : {}),
      ...(it.metadata !== undefined && it.metadata !== null
        ? { metadata: it.metadata }
        : {}),
    }));
    const cell = (v: unknown) => {
      if (v === undefined) return "";
      const t = JSON.stringify(v);
      return '"' + t.replace(/"/g, '""') + '"';
    };
    const text =
      format === "json"
        ? JSON.stringify(rows, null, 1)
        : "id,input,expected_output,metadata\n" +
          rows
            .map((r) =>
              [
                r.id,
                cell(r.input),
                cell((r as { expected_output?: unknown }).expected_output),
                cell((r as { metadata?: unknown }).metadata),
              ].join(","),
            )
            .join("\n") +
          "\n";
    const a = document.createElement("a");
    a.href = URL.createObjectURL(
      new Blob([text], {
        type: format === "json" ? "application/json" : "text/csv",
      }),
    );
    a.download = o.dataset.name + (viewingAt ? "-as-of" : "") + "." + format;
    a.click();
    URL.revokeObjectURL(a.href);
  }
  // One column per metadata key, at most six.
  const metadataKeys = open
    ? [
        ...new Set(
          open.items.flatMap((it) =>
            it.metadata &&
            typeof it.metadata === "object" &&
            !Array.isArray(it.metadata)
              ? Object.keys(it.metadata as Record<string, unknown>)
              : [],
          ),
        ),
      ].slice(0, 6)
    : [];
  return (
    <>
      {canManage && (
        <div className="identity-actions">
          <EvalsAction>
            <button
              className="identity-button primary"
              onClick={() =>
                setDraft({ team_id: "", name: "", description: "", schema: "" })
              }
            >
              <Plus size={16} /> New dataset
            </button>
          </EvalsAction>
        </div>
      )}
      {draft && (
        <Modal title="New dataset" onClose={() => setDraft(null)} busy={busy}>
          {formError && (
            <p role="alert" className="identity-message">
              {formError}
            </p>
          )}
          <div className="identity-form">
            <div className="identity-grid">
              <TeamSelect
                teams={teams}
                value={draft.team_id}
                onChange={(team_id) => setDraft({ ...draft, team_id })}
              />
              <label>
                Name
                <input
                  value={draft.name}
                  maxLength={120}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
            </div>
            <More summary="Input validation">
              <label className="identity-wide">
                Input JSON Schema (optional, enforced on every item)
                <textarea
                  rows={3}
                  value={draft.schema}
                  placeholder='{"type":"object","properties":{"country":{"type":"string"}},"required":["country"]}'
                  onChange={(e) =>
                    setDraft({ ...draft, schema: e.target.value })
                  }
                />
              </label>
            </More>
            <div className="identity-form-foot">
              <Help>Every item change is a new version.</Help>
              <div className="identity-actions">
                <button
                  className="identity-button"
                  onClick={() => setDraft(null)}
                >
                  Cancel
                </button>
                <button
                  className="identity-button primary"
                  disabled={busy || !draft.team_id || !draft.name.trim()}
                  onClick={async () => {
                    const ok = await run(
                      () =>
                        send("/evals/datasets", "POST", {
                          team_id: draft.team_id,
                          name: draft.name.trim(),
                          description: draft.description,
                          ...(draft.schema.trim()
                            ? {
                                input_schema: parseJSON(draft.schema, "Schema"),
                              }
                            : {}),
                        }) as Promise<Dataset>,
                      (d) => `${d.name} created`,
                    );
                    if (ok) setDraft(null);
                  }}
                >
                  Create dataset
                </button>
              </div>
            </div>
          </div>
        </Modal>
      )}
      {missing && (
        <p className="identity-message" role="alert">
          {missing}
        </p>
      )}
      <ListView
        label="Dataset results"
        list="evals.datasets"
        viewer={viewer}
        rows={datasets}
        rowKey={(d) => d.id}
        exportName="m7gtw-datasets.csv"
        filters={[
          {
            id: "q",
            label: "Search datasets",
            placeholder: "Search by name, ID or team",
            match: (d, v) =>
              [d.name, d.id, teamName(d.team_id), d.description || ""].some(
                (t) => t.toLowerCase().includes(v.toLowerCase()),
              ),
          },
        ]}
        empty={
          <EvalsEmpty title="No datasets yet" anchor="#concepts">
            A dataset is a versioned list of test items, each with an input, an
            optional expected output and metadata. Experiments run over a
            dataset; add items one by one, from a CSV file or from captured
            traffic.
          </EvalsEmpty>
        }
        columns={[
          {
            id: "dataset",
            label: "DATASET",
            width: "1.7fr",
            required: true,
            csv: (d) => d.name,
            cell: (d) => (
              <div>
                <strong>{d.name}</strong>
                <small>
                  {d.id} · {time(d.created_at)}
                  {d.input_schema ? " · schema enforced" : ""}
                </small>
              </div>
            ),
          },
          {
            id: "id",
            label: "ID",
            width: "1fr",
            defaultHidden: true,
            csv: (d) => d.id,
            cell: (d) => <Identifier value={d.id} max={24} />,
          },
          {
            id: "team",
            label: "TEAM",
            width: "0.9fr",
            csv: (d) => teamName(d.team_id),
            cell: (d) => <span title={d.team_id}>{teamName(d.team_id)}</span>,
          },
          {
            id: "items",
            label: "ITEMS",
            width: "0.5fr",
            numeric: true,
            csv: (d) => d.item_count,
            cell: (d) => <span className="data-num">{d.item_count}</span>,
          },
          ...(tracesOn
            ? ([
                {
                  id: "versions",
                  label: "VERSIONS",
                  width: "0.6fr",
                  numeric: true,
                  csv: (d: Dataset) => stats[d.id]?.versions ?? "",
                  cell: (d: Dataset) => (
                    <span className="data-num">
                      {stats[d.id]?.versions ?? "—"}
                    </span>
                  ),
                },
                {
                  id: "experiments",
                  label: "EXPERIMENTS",
                  width: "0.7fr",
                  numeric: true,
                  csv: (d: Dataset) => stats[d.id]?.experiments ?? "",
                  cell: (d: Dataset) => (
                    <span className="data-num">
                      {stats[d.id]?.experiments ?? "—"}
                    </span>
                  ),
                },
                {
                  id: "last_run",
                  label: "LAST RUN",
                  width: "1fr",
                  csv: (d: Dataset) => stats[d.id]?.last_run_at ?? "",
                  cell: (d: Dataset) =>
                    stats[d.id]?.last_run_at ? (
                      <span title={stats[d.id]!.last_run_name}>
                        {time(stats[d.id]!.last_run_at!)}
                      </span>
                    ) : (
                      <span>—</span>
                    ),
                },
              ] as ViewColumn<Dataset>[])
            : []),
          {
            id: "created",
            label: "CREATED",
            width: "0.9fr",
            defaultHidden: true,
            csv: (d) => d.created_at,
            cell: (d) => <span title={d.created_at}>{time(d.created_at)}</span>,
          },
          {
            id: "actions",
            label: "ACTIONS",
            width: "0.6fr",
            required: true,
            cell: (d) => (
              <RowMenu label={`Manage ${d.name}`}>
                <button
                  className="identity-link"
                  aria-label={`Open dataset ${d.name}`}
                  onClick={() => void show(d)}
                >
                  Items
                </button>
              </RowMenu>
            ),
          },
        ]}
      />
      {open && (
        <div className="panel identity-form" aria-label="Dataset items">
          <div className="panel-head">
            <h3>
              {open.dataset.name}
              {tracesOn && stats[open.dataset.id] && (
                <span
                  className={`evals-chip ${viewingAt ? "baseline" : "latest"}`}
                  title={viewingAt || "The current version"}
                >
                  {viewingAt
                    ? `as of ${time(viewingAt)}`
                    : `v${stats[open.dataset.id].versions} latest`}
                </span>
              )}
            </h3>
            <button
              className="icon-button"
              aria-label="Close dataset"
              onClick={() => {
                setOpen(null);
                setHistoryOpen(false);
                setItemOpen("");
              }}
            >
              <X size={16} />
            </button>
          </div>
          {tracesOn && (
            <div className="identity-actions dataset-actions">
              <button
                className="identity-button"
                aria-expanded={historyOpen}
                onClick={() => setHistoryOpen(!historyOpen)}
              >
                Version history
              </button>
              {onShowExperiments && (
                <button
                  className="identity-button"
                  onClick={() => onShowExperiments(open.dataset.id)}
                >
                  Experiments ({stats[open.dataset.id]?.experiments ?? 0})
                </button>
              )}
              {canManage && onRunVersion && (
                <button
                  className="identity-button"
                  onClick={() => onRunVersion(open.dataset.id, viewingAt || "")}
                >
                  Run experiment{viewingAt ? " on this version" : ""}
                </button>
              )}
              {viewingAt && (
                <button
                  className="identity-button"
                  onClick={() => void show(open.dataset)}
                >
                  Back to latest
                </button>
              )}
            </div>
          )}
          {historyOpen && tracesOn && (
            <DatasetVersionsPanel
              key={open.dataset.id}
              datasetID={open.dataset.id}
              canManage={canManage}
              busy={busy}
              run={run}
              send={send}
              viewing={viewingAt}
              onView={(at) => void show(open.dataset, at)}
              onRunVersion={
                onRunVersion
                  ? (at) => onRunVersion(open.dataset.id, at)
                  : undefined
              }
              onClose={() => setHistoryOpen(false)}
            />
          )}
          {itemOpen && tracesOn && (
            <DatasetItemHistory
              key={open.dataset.id + "/" + itemOpen}
              datasetID={open.dataset.id}
              itemID={itemOpen}
              canManage={canManage}
              busy={busy}
              run={run}
              send={send}
              onChanged={() => void show(open.dataset)}
              onClose={() => setItemOpen("")}
            />
          )}
          {canManage && (
            <div className="dataset-import">
              <div className="field-with-help">
                <label className="identity-button">
                  Import CSV
                  <input
                    type="file"
                    accept=".csv,text/csv,.json,application/json"
                    aria-label="Import CSV"
                    disabled={busy}
                    onChange={async (e) => {
                      const file = e.target.files?.[0];
                      e.target.value = "";
                      if (!file) return;
                      const text = await file.text();
                      // A .json file is an array of items (the export's
                      // format); anything else is a CSV.
                      const json = file.name.toLowerCase().endsWith(".json");
                      const ok = await run(
                        () =>
                          send(
                            `/evals/datasets/${encodeURIComponent(open.dataset.id)}/items/import`,
                            "POST",
                            text,
                            json ? "application/json" : "text/csv",
                          ) as Promise<{ imported: number }>,
                        (r) => `${r.imported} items imported`,
                      );
                      if (ok) await show(open.dataset);
                    }}
                  />
                </label>
                <Help>
                  Columns: input (required), expected_output, metadata, id. JSON
                  cells keep their type; other text becomes a string. One bad
                  line rejects the whole file.
                  {tracesOn
                    ? " A .json file is an array of {id, input, expected_output, metadata}."
                    : ""}
                </Help>
              </div>

              {tracesOn && (
                <span className="dataset-export">
                  <button
                    className="identity-button"
                    onClick={() => exportItems(open, "csv")}
                  >
                    Export CSV
                  </button>
                  <button
                    className="identity-button"
                    onClick={() => exportItems(open, "json")}
                  >
                    Export JSON
                  </button>
                </span>
              )}
            </div>
          )}
          {canManage && (
            <button
              className="identity-button"
              onClick={() => {
                setItem({ id: "", input: "", expected: "", metadata: "" });
                setItemForm("new");
              }}
            >
              New item
            </button>
          )}
          {canManage && itemForm && (
            <Modal
              title={
                itemForm === "new" ? "New dataset item" : "Edit dataset item"
              }
              onClose={() => setItemForm(null)}
              busy={busy}
            >
              {formError && <p role="alert">{formError}</p>}
              <div className="identity-grid evals-item-form">
                <label className="identity-wide">
                  Item ID
                  <input
                    value={item.id}
                    maxLength={64}
                    onChange={(e) => setItem({ ...item, id: e.target.value })}
                  />
                </label>
                <label className="identity-wide">
                  Input (JSON: text, {"{"}"messages": [...]{"}"} or prompt
                  variables)
                  <textarea
                    rows={2}
                    value={item.input}
                    onChange={(e) =>
                      setItem({ ...item, input: e.target.value })
                    }
                  />
                </label>
                <label className="identity-wide">
                  Expected output (JSON, optional)
                  <textarea
                    rows={2}
                    value={item.expected}
                    onChange={(e) =>
                      setItem({ ...item, expected: e.target.value })
                    }
                  />
                </label>
                <label className="identity-wide">
                  Metadata (JSON object, optional; judges read it as metadata)
                  <textarea
                    rows={2}
                    value={item.metadata}
                    placeholder='{"source": "support", "difficulty": "hard"}'
                    onChange={(e) =>
                      setItem({ ...item, metadata: e.target.value })
                    }
                  />
                </label>
                <button
                  className="identity-button primary evals-grid-button"
                  disabled={busy || !item.id || !item.input.trim()}
                  onClick={async () => {
                    const ok = await run(
                      () =>
                        send(
                          `/evals/datasets/${encodeURIComponent(open.dataset.id)}/items/${encodeURIComponent(item.id)}`,
                          "PUT",
                          {
                            input: parseJSON(item.input, "Input"),
                            ...(item.expected.trim()
                              ? {
                                  expected_output: parseJSON(
                                    item.expected,
                                    "Expected output",
                                  ),
                                }
                              : {}),
                            ...(item.metadata.trim()
                              ? {
                                  metadata: parseJSON(
                                    item.metadata,
                                    "Metadata",
                                  ),
                                }
                              : {}),
                          },
                        ),
                      () => `${item.id} saved`,
                    );
                    if (ok) {
                      setItemForm(null);
                      setItem({
                        id: "",
                        input: "",
                        expected: "",
                        metadata: "",
                      });
                      await show(open.dataset);
                    }
                  }}
                >
                  Save item
                </button>
              </div>
            </Modal>
          )}
          {tracesOn && (
            <label className="dataset-item-search">
              Search items
              <input
                aria-label="Search items"
                placeholder="refund policy, or metadata.region:eu"
                value={itemQuery}
                onChange={(e) => setItemQuery(e.target.value)}
              />
            </label>
          )}
          <div className="evals-items">
            {open.items.filter(itemMatches).map((it) => (
              <div className="evals-item" key={it.id}>
                <small>
                  {it.id} · version of {time(it.valid_from)}
                  {it.source ? ` · ${it.source}` : ""}
                  {it.created_by ? ` · by ${it.created_by}` : ""}
                </small>
                {tracesOn && metadataKeys.length > 0 && (
                  <div className="dataset-item-keys">
                    {metadataKeys.map((k) => (
                      <span key={k}>
                        <b>{k}</b>{" "}
                        {String(
                          (
                            it.metadata as Record<string, unknown> | undefined
                          )?.[k] ?? "—",
                        )}
                      </span>
                    ))}
                  </div>
                )}
                <p>
                  <b>Input</b> {short(it.input)}
                </p>
                {it.expected_output !== undefined &&
                  it.expected_output !== null && (
                    <p>
                      <b>Expected</b> {short(it.expected_output)}
                    </p>
                  )}
                {it.metadata !== undefined && it.metadata !== null && (
                  <p>
                    <b>Metadata</b> {short(it.metadata)}
                  </p>
                )}
                {tracesOn && it.source_trace_id && (
                  <a
                    className="identity-link"
                    href={traceHref(it.source_trace_id, it.source_span_id)}
                  >
                    Source span
                  </a>
                )}
                {tracesOn && (
                  <button
                    className="identity-link"
                    aria-label={`History of ${it.id}`}
                    onClick={() => setItemOpen(it.id)}
                  >
                    History
                  </button>
                )}
                {canManage && !viewingAt && (
                  <button
                    className="identity-link"
                    onClick={() => {
                      setItemForm("edit");
                      setItem({
                        id: it.id,
                        input: JSON.stringify(it.input),
                        expected:
                          it.expected_output === undefined ||
                          it.expected_output === null
                            ? ""
                            : JSON.stringify(it.expected_output),
                        metadata:
                          it.metadata === undefined || it.metadata === null
                            ? ""
                            : JSON.stringify(it.metadata),
                      });
                    }}
                  >
                    Edit
                  </button>
                )}
              </div>
            ))}
          </div>
        </div>
      )}
    </>
  );
}

// "Map variables to data": each of the prompt's own variables picks a source
// and a path, and the preview uses the test sample.
export function VariableMapping({
  prompt,
  variables,
  sample,
  onChange,
}: {
  prompt: string;
  variables: JudgeVariables;
  sample: { input: string; output: string; expected: string; metadata: string };
  onChange: (variables: JudgeVariables) => void;
}) {
  const current = syncVariables(prompt, variables);
  const parse = (text: string) => {
    try {
      return text.trim() ? JSON.parse(text) : undefined;
    } catch {
      return undefined;
    }
  };
  const docs: Record<VariableSource, unknown> = {
    input: parse(sample.input),
    output: sample.output || undefined,
    expected: parse(sample.expected),
    metadata: parse(sample.metadata),
  };
  return (
    <fieldset className="evals-variables" aria-label="Map variables to data">
      <legend>Map variables to data</legend>
      {customVariables(prompt).map((name) => {
        const v = current[name];
        const error = pathError(v.path || "");
        const value =
          error || docs[v.from] === undefined
            ? undefined
            : resolvePath(docs[v.from], v.path || "");
        return (
          <div className="evals-variable" key={name}>
            <code>{`{{${name}}}`}</code>
            <span>maps to</span>
            <select
              aria-label={`Source of ${name}`}
              value={v.from}
              onChange={(e) =>
                onChange({
                  ...current,
                  [name]: { ...v, from: e.target.value as VariableSource },
                })
              }
            >
              <option value="input">Input</option>
              <option value="output">Output</option>
              <option value="expected">Expected output</option>
              <option value="metadata">Metadata</option>
            </select>
            <input
              aria-label={`JSONPath of ${name}`}
              placeholder="$ (whole value) or $.messages[-1].content"
              value={v.path || ""}
              onChange={(e) =>
                onChange({
                  ...current,
                  [name]: { ...v, path: e.target.value.trim() || undefined },
                })
              }
            />
            <small className={error ? "form-error" : "muted"}>
              {error ||
                (value === undefined
                  ? "Fill the sample below to preview this value"
                  : "Preview: " + previewValue(value).slice(0, 160))}
            </small>
          </div>
        );
      })}
    </fieldset>
  );
}

function Scores({
  teamName,
  viewer,
  team,
  version,
  onTotal,
}: {
  teamName: (id: string) => string;
  viewer: string;
  // The team the page is narrowed to ("" for every team of the session).
  team: string;
  // Reloads the page after a write elsewhere on the screen.
  version: unknown;
  onTotal: (n: number) => void;
}) {
  return (
    <>
      <ListView<Score>
        label="Score results"
        list="evals.scores"
        viewer={viewer}
        rowKey={(s) => s.id}
        exportName="m7gtw-scores.csv"
        server={{
          version,
          onTotal,
          load: async ({ offset, limit, filters }) => {
            const q = new URLSearchParams({
              limit: String(limit),
              offset: String(offset),
            });
            if (filters.name) q.set("name", filters.name.trim());
            if (filters.source) q.set("source", filters.source);
            if (filters.target_type) q.set("target_type", filters.target_type);
            if (team) q.set("team_id", team);
            const r = await api<{ data: Score[]; total?: number }>(
              `/evals/scores?${q}`,
            );
            return {
              rows: r.data || [],
              total: r.total ?? (r.data || []).length,
            };
          },
        }}
        filters={[
          {
            id: "name",
            label: "Score name",
            placeholder: "Score name (exact)",
          },
          {
            id: "source",
            label: "Source",
            options: [
              ["", "All sources"],
              ["eval", "Judges"],
              ["annotation", "Annotation"],
              ["api", "API feedback"],
            ],
          },
          {
            id: "target_type",
            label: "Target",
            options: [
              ["", "All targets"],
              ["request", "Requests"],
              ["session", "Sessions"],
              ["run_item", "Experiment items"],
              ["run", "Experiments"],
            ],
          },
        ]}
        empty={
          <EvalsEmpty
            title="No scores yet"
            anchor="#feedback-from-applications"
          >
            A score is a value on a request, a session or an experiment item: a
            judge&apos;s verdict, a reviewer&apos;s annotation or your
            application&apos;s feedback (thumbs up, a rating). Judges add them
            when experiments and live rules run.
          </EvalsEmpty>
        }
        columns={[
          {
            id: "score",
            label: "SCORE",
            width: "1.4fr",
            required: true,
            csv: (s) => s.name,
            cell: (s) => (
              <div>
                <strong>{s.name}</strong>
                <small>
                  {teamName(s.team_id)} · {time(s.created_at)}
                </small>
              </div>
            ),
          },
          {
            id: "value",
            label: "VALUE",
            width: "0.6fr",
            numeric: true,
            csv: (s) => scoreText(s),
            cell: (s) => (
              <span className="data-num" title={s.comment}>
                {scoreText(s)}
              </span>
            ),
          },
          {
            id: "type",
            label: "TYPE",
            width: "0.7fr",
            defaultHidden: true,
            csv: (s) => s.data_type,
            cell: (s) => <span>{s.data_type}</span>,
          },
          {
            id: "target",
            label: "TARGET",
            width: "1.6fr",
            csv: (s) => `${s.target_type} ${s.target_id}`,
            cell: (s) => (
              <span className="identity-scopes evals-target">
                <small>{s.target_type}</small>
                <Identifier
                  value={s.target_id}
                  request={s.target_type === "request"}
                  max={34}
                />
              </span>
            ),
          },
          {
            id: "source",
            label: "SOURCE",
            width: "0.6fr",
            csv: (s) => s.source,
            cell: (s) => <span>{s.source}</span>,
          },
          {
            id: "team",
            label: "TEAM",
            width: "0.9fr",
            defaultHidden: true,
            csv: (s) => teamName(s.team_id),
            cell: (s) => <span title={s.team_id}>{teamName(s.team_id)}</span>,
          },
          {
            id: "created",
            label: "CREATED",
            width: "0.9fr",
            defaultHidden: true,
            csv: (s) => s.created_at,
            cell: (s) => <span title={s.created_at}>{time(s.created_at)}</span>,
          },
        ]}
      />
      <details className="feature-group">
        <summary>Sending scores</summary>
        <p className="mcp-review-hint">
          Applications send feedback with <code>POST /v1/scores</code> (key
          scope <code>scores:write</code>) on a request ID or session of their
          team; judges add scores to experiment items.
        </p>
      </details>
    </>
  );
}

// "numeric 0–5", "categorical: kind=1, rude=0".
function configType(c: ScoreConfig): string {
  return (
    c.data_type +
    (c.data_type === "numeric" ? ` ${c.min ?? "−∞"}–${c.max ?? "∞"}` : "") +
    (c.categories?.length
      ? `: ${formatCategories(c.categories, c.category_values)}`
      : "")
  );
}

function Configs({
  formError,
  configs,
  teams,
  canManage,
  busy,
  teamName,
  run,
  send,
  viewer,
  usedBy,
  evaluators,
}: {
  formError: string;
  configs: ScoreConfig[];
  // The review queues whose form holds each config, by config ID.
  usedBy: Record<string, string[]>;
  // Evaluators a label may be created from (review v2): same name, type
  // and categories, so reviewers' answers calibrate that judge.
  evaluators: Evaluator[];
  teams: Team[];
  canManage: boolean;
  busy: boolean;
  teamName: (id: string) => string;
  run: Runner;
  send: Sender;
  viewer: string;
}) {
  const [creating, setCreating] = useState(false);
  const [draft, setDraft] = useState({
    team_id: "",
    name: "",
    data_type: "numeric",
    min: "0",
    max: "5",
    categories: "",
  });
  // The config whose description is being edited, and the draft text.
  const [editing, setEditing] = useState<{ id: string; text: string } | null>(
    null,
  );
  return (
    <>
      {canManage && (
        <EvalsAction>
          <button
            className="identity-button primary"
            onClick={() => setCreating(true)}
          >
            New score config
          </button>
        </EvalsAction>
      )}
      {canManage && creating && (
        <Modal
          title="New score config"
          onClose={() => setCreating(false)}
          busy={busy}
        >
          {formError && (
            <p role="alert" className="identity-message">
              {formError}
            </p>
          )}
          <div className="identity-form">
            <div className="identity-grid">
              <TeamSelect
                teams={teams}
                value={draft.team_id}
                onChange={(team_id) => setDraft({ ...draft, team_id })}
              />
              <label>
                Name
                <input
                  value={draft.name}
                  maxLength={80}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label>
                Type
                <select
                  value={draft.data_type}
                  onChange={(e) =>
                    setDraft({ ...draft, data_type: e.target.value })
                  }
                >
                  <option value="numeric">Numeric</option>
                  <option value="boolean">Boolean</option>
                  <option value="categorical">Categorical</option>
                  <option value="text">Text</option>
                </select>
              </label>
              {draft.data_type === "numeric" && (
                <>
                  <label>
                    Min
                    <input
                      type="number"
                      value={draft.min}
                      onChange={(e) =>
                        setDraft({ ...draft, min: e.target.value })
                      }
                    />
                  </label>
                  <label>
                    Max
                    <input
                      type="number"
                      value={draft.max}
                      onChange={(e) =>
                        setDraft({ ...draft, max: e.target.value })
                      }
                    />
                  </label>
                </>
              )}
              {draft.data_type === "categorical" && (
                <label>
                  Categories (comma separated; label=number gives each a value)
                  <input
                    value={draft.categories}
                    onChange={(e) =>
                      setDraft({ ...draft, categories: e.target.value })
                    }
                  />
                </label>
              )}
              {evaluators.some((e) => e.team_id === draft.team_id) && (
                <label>
                  Start from an evaluator
                  <select
                    aria-label="Start from an evaluator"
                    value=""
                    onChange={(e) => {
                      const ev = evaluators.find(
                        (x) => x.id === e.target.value,
                      );
                      if (!ev) return;
                      setDraft({
                        ...draft,
                        name: ev.name,
                        data_type: ev.output.data_type,
                        min: String(ev.output.min ?? 0),
                        max: String(ev.output.max ?? 5),
                        categories: (ev.output.categories || []).join(", "),
                      });
                    }}
                  >
                    <option value="">Choose an evaluator</option>
                    {evaluators
                      .filter((e) => e.team_id === draft.team_id)
                      .map((e) => (
                        <option key={e.id} value={e.id}>
                          {e.name}
                        </option>
                      ))}
                  </select>
                </label>
              )}
            </div>
            <div className="identity-form-foot">
              <Help>
                Scores with this name are validated against the config.
              </Help>
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => setCreating(false)}
              >
                Cancel
              </button>
              <button
                className="identity-button primary"
                disabled={busy || !draft.team_id || !draft.name.trim()}
                onClick={async () => {
                  const saved = await run(
                    () =>
                      send("/evals/score-configs", "POST", {
                        team_id: draft.team_id,
                        name: draft.name.trim(),
                        data_type: draft.data_type,
                        ...(draft.data_type === "numeric"
                          ? { min: Number(draft.min), max: Number(draft.max) }
                          : {}),
                        ...(draft.data_type === "categorical"
                          ? parseCategories(draft.categories)
                          : {}),
                      }),
                    () => `${draft.name} created`,
                  );
                  if (saved) setCreating(false);
                }}
              >
                Create config
              </button>
            </div>
          </div>
        </Modal>
      )}
      <ListView
        label="Score config results"
        list="evals.score-configs"
        viewer={viewer}
        rows={configs}
        rowKey={(c) => c.id}
        rowClass={(c) => (c.archived ? "archived" : "")}
        exportName="m7gtw-score-configs.csv"
        filters={[
          {
            id: "q",
            label: "Search score configs",
            placeholder: "Search by name, team or description",
            match: (c, v) =>
              [c.name, teamName(c.team_id), c.description || ""].some((t) =>
                t.toLowerCase().includes(v.toLowerCase()),
              ),
          },
          {
            id: "archived",
            label: "Archived",
            options: [
              ["", "Active and archived"],
              ["active", "Active only"],
              ["archived", "Archived only"],
            ],
            match: (c, v) => (v === "archived") === !!c.archived,
          },
        ]}
        empty={
          <EvalsEmpty title="No score configs yet" anchor="#concepts">
            A score config defines a score by name and type (numeric with a
            range, boolean, categorical labels or text), so every score of that
            name, from judges, reviewers or applications, is validated the same
            way. Annotation queues use them as their fields.
          </EvalsEmpty>
        }
        columns={[
          {
            id: "config",
            label: "CONFIG",
            width: "1.3fr",
            required: true,
            csv: (c) => c.name + (c.archived ? " (archived)" : ""),
            cell: (c) => (
              <strong>
                {c.name}
                {c.archived && <small> · archived</small>}
                {usedBy[c.id]?.length ? (
                  <small
                    title={`Reviewers answer this label in ${usedBy[c.id].join(", ")}: a change shows on their next item`}
                  >
                    {" "}
                    · in {usedBy[c.id].length} review queue
                    {usedBy[c.id].length === 1 ? "" : "s"}
                  </small>
                ) : null}
              </strong>
            ),
          },
          {
            id: "team",
            label: "TEAM",
            width: "0.8fr",
            csv: (c) => teamName(c.team_id),
            cell: (c) => <span title={c.team_id}>{teamName(c.team_id)}</span>,
          },
          {
            id: "type",
            label: "TYPE",
            width: "1fr",
            csv: (c) => configType(c),
            cell: (c) => <span>{configType(c)}</span>,
          },
          {
            id: "description",
            label: "DESCRIPTION",
            width: "1.3fr",
            csv: (c) => c.description || "",
            cell: (c) => (
              <>
                <span className="muted">{c.description || ""}</span>
                {editing?.id === c.id && (
                  <Modal
                    title={`Edit description of ${c.name}`}
                    onClose={() => setEditing(null)}
                    busy={busy}
                  >
                    {formError && <p role="alert">{formError}</p>}
                    <div className="config-description-edit">
                      <input
                        aria-label={`Description of ${c.name}`}
                        maxLength={1000}
                        value={editing.text}
                        onChange={(e) =>
                          setEditing({ id: c.id, text: e.target.value })
                        }
                      />
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={async () => {
                          const text = editing.text;
                          const saved = await run(
                            async () => {
                              await send(
                                `/evals/score-configs/${encodeURIComponent(c.id)}`,
                                "PATCH",
                                {
                                  description: text,
                                },
                              );
                              return true;
                            },
                            () => `${c.name} updated`,
                          );
                          if (saved !== undefined) setEditing(null);
                        }}
                      >
                        Save
                      </button>
                      <button
                        className="identity-link"
                        onClick={() => setEditing(null)}
                      >
                        Cancel
                      </button>
                    </div>
                  </Modal>
                )}
              </>
            ),
          },
          {
            id: "actions",
            label: "ACTIONS",
            width: "0.8fr",
            required: true,
            // The cell is there even without actions, so the row keeps the
            // header's columns.
            cell: (c) =>
              canManage && editing?.id !== c.id ? (
                <RowMenu label={`Manage ${c.name}`}>
                  <button
                    className="identity-link"
                    aria-label={`Edit description of ${c.name}`}
                    disabled={busy}
                    onClick={() =>
                      setEditing({ id: c.id, text: c.description || "" })
                    }
                  >
                    Edit
                  </button>
                  <button
                    className="identity-link"
                    aria-label={`${c.archived ? "Unarchive" : "Archive"} ${c.name}`}
                    disabled={busy}
                    onClick={() => {
                      const queues = usedBy[c.id] || [];
                      if (
                        !c.archived &&
                        queues.length &&
                        !window.confirm(
                          `${c.name} is a field of ${queues.join(", ")}. Reviewers keep seeing it there until the queue is edited. Archive it?`,
                        )
                      )
                        return;
                      void run(
                        () =>
                          c.archived
                            ? send(
                                `/evals/score-configs/${encodeURIComponent(c.id)}`,
                                "PATCH",
                                {
                                  archived: false,
                                },
                              )
                            : send(
                                `/evals/score-configs/${encodeURIComponent(c.id)}`,
                                "DELETE",
                              ),
                        () =>
                          `${c.name} ${c.archived ? "unarchived" : "archived"}`,
                      );
                    }}
                  >
                    {c.archived ? "Unarchive" : "Archive"}
                  </button>
                </RowMenu>
              ) : (
                <span />
              ),
          },
        ]}
      />
    </>
  );
}

type Policy = {
  team_id: string;
  enabled: boolean;
  sample_rate: number;
  models: string[];
  retention_days: number;
};
type Capture = {
  request_id: string;
  team_id: string;
  model: string;
  created_at: string;
  expires_at: string;
};

// Two teams may each hold a capture of the same client-chosen request ID,
// so a capture is named by its team and request ID together.
const captureKey = (c: Capture) => c.team_id + "/" + c.request_id;

function Live({
  formError,
  datasets,
  teams,
  recordedTeam,
  policyInContentCapture,
  canManage,
  canPlay,
  handoffOwner,
  busy,
  teamName,
  run,
  send,
}: {
  formError: string;
  datasets: Dataset[];
  teams: Team[];
  // The team the page is narrowed to ("" for every team of the session):
  // it narrows the recent captures, never the policies or the rules.
  recordedTeam: string;
  // content_capture_evaluation: the capture policy is the team's
  // content capture policy, set under Content capture; this tab lists it.
  policyInContentCapture: boolean;
  canManage: boolean;
  canPlay: boolean;
  handoffOwner: PlaygroundHandoffOwner | null;
  busy: boolean;
  teamName: (id: string) => string;
  run: Runner;
  send: Sender;
}) {
  const [editingPolicy, setEditingPolicy] = useState(false);
  const handoffGeneration = useRef(0);
  useEffect(
    () => () => {
      handoffGeneration.current++;
    },
    [],
  );
  const [policies, setPolicies] = useState<Policy[]>([]);
  // "Add to dataset": the chosen captures become items of a
  // dataset of the same team, as an "add to dataset".
  const [picked, setPicked] = useState<string[]>([]);
  const [target, setTarget] = useState("");
  const [keepOutput, setKeepOutput] = useState(true);
  const [captures, setCaptures] = useState<Capture[]>([]);
  // Captures are shown 25 at a time (19 captures were a 5,800 px
  // stack on a phone).
  const [capturePage, setCapturePage] = useState(0);
  const policyDefaults = {
    enabled: true,
    sample_rate: "0.1",
    retention_days: "14",
    models: "",
  };
  const [policy, setPolicy] = useState({ team_id: "", ...policyDefaults });
  // The saved policies arrive after the form is drawn. With one
  // team the form chose it at once, before the policies loaded, so it
  // showed the defaults (10 %, 14 days) while the saved policy said
  // 100 %, 7 days, and saving silently replaced the real policy. The form
  // now applies the chosen team's saved policy whenever both are known, and
  // cannot be saved before.
  const [policiesLoaded, setPoliciesLoaded] = useState(false);
  const [policyFor, setPolicyFor] = useState("");
  useEffect(() => {
    if (!policiesLoaded || !policy.team_id || policyFor === policy.team_id)
      return;
    const saved = policies.find((x) => x.team_id === policy.team_id);
    setPolicy({
      team_id: policy.team_id,
      ...(saved
        ? {
            enabled: saved.enabled,
            sample_rate: String(saved.sample_rate),
            retention_days: String(saved.retention_days),
            models: (saved.models || []).join(", "),
          }
        : policyDefaults),
    });
    setPolicyFor(policy.team_id);
  }, [policiesLoaded, policies, policy.team_id, policyFor]);
  async function load() {
    const [p, c] = await Promise.all([
      api<{ data: Policy[] }>("/evals/capture-policies"),
      api<{ data: Capture[] }>(
        "/evals/captures?limit=200" +
          (recordedTeam ? "&team_id=" + encodeURIComponent(recordedTeam) : ""),
      ),
    ]);
    setPolicies(p.data || []);
    setPoliciesLoaded(true);
    setCaptures(c.data || []);
  }
  useEffect(() => {
    // Another team's captures are another list: back to its first page,
    // with nothing picked.
    setCapturePage(0);
    setPicked([]);
    void load();
  }, [recordedTeam]);
  return (
    <>
      <h3 className="evals-subhead" data-records-filter>
        Recent captures
      </h3>
      {!captures.length ? (
        <EvalsEmpty
          title="No captures yet"
          anchor="#evaluating-real-traffic-eval_capture"
        >
          A capture keeps a sampled request&apos;s input and answer, encrypted,
          for the retention you set, so evaluators can judge it and reviewers
          can annotate it. Captures appear once a team&apos;s capture policy is
          on and its chat traffic is sampled.
        </EvalsEmpty>
      ) : (
        <div className="panel identity-list" aria-label="Captures" data-records>
          {canManage && (
            <div className="capture-actions">
              <span>{picked.length} selected</span>
              <select
                aria-label="Target dataset"
                value={target}
                onChange={(e) => setTarget(e.target.value)}
              >
                <option value="">Choose a dataset</option>
                {datasets
                  .filter(
                    (d) =>
                      !picked.length ||
                      captures
                        .filter((c) => picked.includes(captureKey(c)))
                        .every((c) => c.team_id === d.team_id),
                  )
                  .map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.name} · {teamName(d.team_id)}
                    </option>
                  ))}
              </select>
              <label className="identity-check">
                <input
                  type="checkbox"
                  checked={keepOutput}
                  onChange={(e) => setKeepOutput(e.target.checked)}
                />
                Captured answer as expected output
              </label>
              <button
                className="identity-button primary"
                disabled={busy || !picked.length || !target}
                onClick={async () => {
                  const ok = await run(
                    () =>
                      send(
                        `/evals/datasets/${encodeURIComponent(target)}/items/from-captures`,
                        "POST",
                        {
                          request_ids: [
                            ...new Set(
                              captures
                                .filter((c) => picked.includes(captureKey(c)))
                                .map((c) => c.request_id),
                            ),
                          ],
                          include_output: keepOutput,
                        },
                      ) as Promise<{ added: number }>,
                    (r) => `${r.added} captures added to the dataset`,
                  );
                  if (ok) setPicked([]);
                }}
              >
                Add to dataset
              </button>
            </div>
          )}
          {captures.slice(capturePage * 25, capturePage * 25 + 25).map((c) => (
            <div className="identity-row capture-row" key={captureKey(c)}>
              {!canManage && <span aria-hidden="true" />}
              {canManage && (
                <input
                  type="checkbox"
                  aria-label={"Select capture " + c.request_id}
                  checked={picked.includes(captureKey(c))}
                  onChange={(e) =>
                    setPicked(
                      e.target.checked
                        ? [...picked, captureKey(c)]
                        : picked.filter((id) => id !== captureKey(c)),
                    )
                  }
                />
              )}
              <Identifier value={c.request_id} request max={30} />
              <span title={c.team_id}>{teamName(c.team_id)}</span>
              <span>{c.model}</span>
              <span>expires {time(c.expires_at)}</span>
              <RowMenu label={`Manage ${c.request_id}`}>
                {canManage && canPlay && (
                  <button
                    className="identity-link"
                    aria-label={`Open ${c.request_id} in Playground`}
                    disabled={busy}
                    onClick={() => {
                      const generation = ++handoffGeneration.current;
                      void run(
                        async () => {
                          const got = await api<{
                            content: { input: unknown };
                          }>(
                            `/evals/captures/${encodeURIComponent(c.request_id)}?team=${encodeURIComponent(c.team_id)}`,
                          );
                          if (generation !== handoffGeneration.current)
                            throw new Error("Capture handoff was cancelled");
                          const h = handoffFromMessages(
                            got.content.input,
                            c.model,
                            c.request_id,
                          );
                          if (!h || !openInPlayground(h, handoffOwner))
                            throw new Error(
                              "This capture has no chat turns to open",
                            );
                        },
                        () => "Opened in Playground",
                      );
                    }}
                  >
                    Open in Playground
                  </button>
                )}
              </RowMenu>
            </div>
          ))}
          {captures.length > 25 && (
            <div className="capture-pages" aria-label="Capture pages">
              <span>
                {capturePage * 25 + 1}–
                {Math.min(captures.length, capturePage * 25 + 25)} of{" "}
                {captures.length}
              </span>
              <button
                className="identity-button"
                disabled={capturePage === 0}
                onClick={() => setCapturePage(capturePage - 1)}
              >
                Previous
              </button>
              <button
                className="identity-button"
                disabled={(capturePage + 1) * 25 >= captures.length}
                onClick={() => setCapturePage(capturePage + 1)}
              >
                Next
              </button>
            </div>
          )}
        </div>
      )}
      <details className="feature-group">
        <summary>Capture policies</summary>
        {policyInContentCapture ? (
          <Help label="About capture policy">
            What is captured for evaluation is part of each team's content
            capture policy: an administrator adds the{" "}
            <strong>evaluation</strong> purpose under Governance → Content
            capture. Evaluators then judge chat, Messages, Responses and
            generateContent requests, streamed ones included, from the request
            as it was sent on (after input guardrail masking) and the answer. A
            request kept for audit alone is reported as skipped, content not
            captured. Evaluation traffic itself is never captured.
          </Help>
        ) : (
          <Help label="About capture policy">
            A team opts in to capturing a sample of its chat requests (after
            guardrail masking, encrypted, deleted after the retention).
            Evaluators judge captured requests; evaluation traffic itself is
            never captured.
          </Help>
        )}
        {canManage && !policyInContentCapture && (
          <button
            className="identity-button"
            onClick={() => setEditingPolicy(true)}
          >
            Edit capture policy
          </button>
        )}
        {canManage && !policyInContentCapture && editingPolicy && (
          <Modal
            title="Capture policy"
            onClose={() => setEditingPolicy(false)}
            busy={busy}
          >
            {formError && <p role="alert">{formError}</p>}
            <div className="identity-form">
              <div className="identity-grid">
                <TeamSelect
                  teams={teams}
                  value={policy.team_id}
                  onChange={(team_id) => setPolicy((x) => ({ ...x, team_id }))}
                />
                <label>
                  Sample rate (0-1]
                  <input
                    value={policy.sample_rate}
                    onChange={(e) =>
                      setPolicy({ ...policy, sample_rate: e.target.value })
                    }
                  />
                </label>
                <label>
                  Retention (days, 1-90)
                  <input
                    value={policy.retention_days}
                    onChange={(e) =>
                      setPolicy({ ...policy, retention_days: e.target.value })
                    }
                  />
                </label>
                <label className="identity-wide">
                  Models (optional; empty captures every chat alias)
                  <input
                    value={policy.models}
                    placeholder="chat-default, chat-alt"
                    onChange={(e) =>
                      setPolicy({ ...policy, models: e.target.value })
                    }
                  />
                </label>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={policy.enabled}
                    onChange={(e) =>
                      setPolicy({ ...policy, enabled: e.target.checked })
                    }
                  />{" "}
                  Capture enabled
                </label>
              </div>
              <div className="identity-form-foot">
                <span>Content is readable only by evals administrators</span>
                <button
                  className="identity-button primary"
                  disabled={
                    busy || !policy.team_id || policyFor !== policy.team_id
                  }
                  onClick={async () => {
                    const saved = await run(
                      async () => {
                        await send(
                          `/evals/capture-policies/${encodeURIComponent(policy.team_id)}`,
                          "PUT",
                          {
                            enabled: policy.enabled,
                            sample_rate: Number(policy.sample_rate),
                            retention_days: Number(policy.retention_days),
                            models: splitList(policy.models),
                          },
                        );
                        return true;
                      },
                      () => "Capture policy saved",
                    );
                    if (saved !== undefined) setEditingPolicy(false);
                    await load();
                  }}
                >
                  Save policy
                </button>
              </div>
            </div>
          </Modal>
        )}
        <div className="panel identity-list" aria-label="Capture policies">
          {policies.map((p) => (
            <div className="identity-row" key={p.team_id}>
              <strong>{teamName(p.team_id)}</strong>
              <span>
                {p.enabled
                  ? policyInContentCapture
                    ? "Captured for evaluation"
                    : "Capturing"
                  : "Off"}
              </span>
              <span>
                {(p.sample_rate * 100).toFixed(1)}% · {p.retention_days} days
                {p.models.length ? ` · ${p.models.join(", ")}` : ""}
              </span>
            </div>
          ))}
        </div>
      </details>
    </>
  );
}

type Queue = ReviewQueue;
type QueueItem = {
  target_type: string;
  target_id: string;
  status: "pending" | "completed";
  locked_by?: string;
  completed_by?: string;
  completed_at?: string;
  created_at?: string;
};
type SessionTurn = {
  request_id: string;
  model: string;
  input: unknown;
  output: string;
};
type NextItem = {
  item: { target_type: string; target_id: string } | null;
  content?: {
    model?: string;
    input?: unknown;
    output?: string;
    expected_output?: unknown;
    error?: string;
    summary?: {
      requests: number;
      errors: number;
      duration_ms: number;
      input_tokens: number;
      output_tokens: number;
      models: string[];
    };
    turns?: SessionTurn[];
    requests?: number;
  };
  score_configs?: ScoreConfig[];
};
const emptyQueue = {
  id: "",
  team_id: "",
  name: "",
  description: "",
  fields: [] as string[],
  assignees: [] as string[],
  // Review v2: empty numbers take the server's defaults.
  scope: "any",
  instructions: "",
  annotators: "",
  lockMinutes: "",
  comments: true,
  required: [] as string[],
};
type ReviewSection = "queues" | "mine" | "automations" | "calibration";
const labelIcon: Record<string, string> = {
  numeric: "#",
  boolean: "B",
  categorical: "C",
  text: "T",
};
const targetTypes = ["request", "session", "run_item"] as const;

// Who the server would accept as an assignee of a team's queue; it checks
// again.
function canAnnotateTeam(u: ConsoleUser, team: string) {
  if (u.role === "admin") return true;
  if (u.role !== "team_admin") return false;
  const teams = u.admin_team_ids?.length ? u.admin_team_ids : u.team_ids;
  return teams.includes(team);
}

function Annotation({
  formError,
  config,
  csrf,
  teams,
  configs,
  users,
  datasets,
  canManage,
  canPlay,
  handoffOwner,
  busy,
  reviewHash,
  onOpenTrace,
  onMyItems,
  teamName,
  run,
  send,
}: {
  formError: string;
  config: Config;
  csrf: string;
  teams: Team[];
  configs: ScoreConfig[];
  users: ConsoleUser[];
  datasets: Dataset[];
  reviewHash: ReviewHash | null;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
  onMyItems: (n: number) => void;
  canManage: boolean;
  canPlay: boolean;
  handoffOwner: PlaygroundHandoffOwner | null;
  busy: boolean;
  teamName: (id: string) => string;
  run: Runner;
  send: Sender;
}) {
  const [queues, setQueues] = useState<Queue[]>([]);
  const [queueForm, setQueueForm] = useState(false);
  const [draft, setDraft] = useState(emptyQueue);
  const [managed, setManaged] = useState<Queue | null>(null);
  const [active, setActive] = useState<{ queue: Queue; next: NextItem } | null>(
    null,
  );
  const annotationRequest = useRef(0);
  const [values, setValues] = useState<Record<string, string>>({});
  // Review v2 (review_multi_annotator): sections, the full-screen runner
  // and the people who may be named on a queue or an item.
  const reviewV2 = !!config.features.review_multi_annotator;
  const automationsOn = !!config.features.review_automations;
  const canCalibrate = can(config, "reviews:calibrate");
  const [section, setSection] = useState<ReviewSection>(
    reviewHash?.section ?? "queues",
  );
  const [runner, setRunner] = useState<{
    queue: Queue;
    start?: { target_type: string; target_id: string };
  } | null>(null);
  const [people, setPeople] = useState<
    Record<string, { id: string; name: string }[]>
  >({});
  const linked = useRef("");
  const peopleOf = (team: string) => people[team] || [];
  const userName = (id: string) =>
    users.find((u) => u.id === id)?.name ||
    Object.values(people)
      .flat()
      .find((p) => p.id === id)?.name ||
    id;
  // One read per team, whatever asks for it and however often.
  const asked = useRef(new Set<string>());
  const needPeople = (team: string) => {
    if (!reviewV2 || !team || asked.current.has(team)) return;
    asked.current.add(team);
    api<{ data: { id: string; name: string }[] }>(
      `/evals/mentionable?team_id=${encodeURIComponent(team)}`,
    )
      .then((r) => setPeople((p) => ({ ...p, [team]: r.data || [] })))
      .catch(() => setPeople((p) => ({ ...p, [team]: [] })));
  };
  async function load() {
    const list = (await api<{ data: Queue[] }>("/evals/queues")).data || [];
    setQueues(list);
    setManaged((m) => (m ? list.find((q) => q.id === m.id) || null : null));
    return list;
  }
  useEffect(() => {
    void load();
  }, []);
  // A link to a queue's review opens its runner once the queues are in.
  useEffect(() => {
    if (reviewHash?.section) setSection(reviewHash.section);
    const id = reviewHash?.queue;
    if (!reviewV2 || !id || linked.current === id || !queues.length) return;
    const q = queues.find((x) => x.id === id);
    linked.current = id;
    if (q?.can_annotate) setRunner({ queue: q });
  }, [reviewHash, queues]);
  useEffect(() => {
    if (managed) needPeople(managed.team_id);
  }, [managed?.id]);
  // The lists name reviewers of every queue's team.
  useEffect(() => {
    for (const q of queues) needPeople(q.team_id);
  }, [queues.map((q) => q.team_id).join(",")]);
  async function next(queue: Queue) {
    const request = ++annotationRequest.current;
    const n = (await send(
      `/evals/queues/${encodeURIComponent(queue.id)}/next`,
      "POST",
    )) as NextItem;
    if (request !== annotationRequest.current) return;
    setActive({ queue, next: n });
    setValues({});
  }
  function closeAnnotation() {
    annotationRequest.current++;
    setActive(null);
  }
  async function submit() {
    if (!active?.next.item || busy) return;
    const request = annotationRequest.current;
    const fields = active.next.score_configs || [];
    const ok = await run(
      () =>
        send(
          `/evals/queues/${encodeURIComponent(active.queue.id)}/complete`,
          "POST",
          {
            target_type: active.next.item!.target_type,
            target_id: active.next.item!.target_id,
            scores: fields
              .filter(
                (f) => values[f.name] !== undefined && values[f.name] !== "",
              )
              .map((f) =>
                f.data_type === "numeric" || f.data_type === "boolean"
                  ? { name: f.name, value: Number(values[f.name]) }
                  : { name: f.name, string_value: values[f.name] },
              ),
          },
        ),
      () => "Saved",
    );
    if (ok && request === annotationRequest.current) await next(active.queue);
    await load();
  }
  async function save() {
    const body = {
      name: draft.name.trim(),
      description: draft.description.trim(),
      score_names: draft.fields,
      assignees: draft.assignees,
      ...(reviewV2
        ? {
            scope: draft.scope,
            instructions: draft.instructions.trim(),
            comments_enabled: draft.comments,
            required_names: draft.required.filter((r) =>
              draft.fields.includes(r),
            ),
            ...(draft.annotators
              ? { annotators_per_item: Number(draft.annotators) }
              : {}),
            ...(draft.lockMinutes
              ? { lock_timeout_seconds: Number(draft.lockMinutes) * 60 }
              : {}),
          }
        : {}),
    };
    const done = await run(
      () =>
        draft.id
          ? send(`/evals/queues/${encodeURIComponent(draft.id)}`, "PUT", body)
          : send("/evals/queues", "POST", { ...body, team_id: draft.team_id }),
      () => `${body.name} ${draft.id ? "saved" : "created"}`,
    );
    if (done) {
      setDraft(emptyQueue);
      setQueueForm(false);
    }
    await load();
  }
  async function remove(q: Queue) {
    if (
      !window.confirm(
        `Delete queue ${q.name}? Its scores stay with their targets.`,
      )
    )
      return;
    await run(
      () => send(`/evals/queues/${encodeURIComponent(q.id)}`, "DELETE"),
      () => `${q.name} deleted`,
    );
    if (managed?.id === q.id) setManaged(null);
    if (active?.queue.id === q.id) closeAnnotation();
    await load();
  }
  useEffect(() => {
    needPeople(draft.team_id);
  }, [draft.team_id]);
  // With review v2 anyone of the team who holds reviews:annotate may be
  // named; the server checks each one.
  const eligible: { id: string; name: string }[] = reviewV2
    ? peopleOf(draft.team_id)
    : users.filter((u) => canAnnotateTeam(u, draft.team_id));
  const content = active?.next.content;
  const draftFields = configs.filter(
    (c) => c.team_id === draft.team_id && draft.fields.includes(c.name),
  );
  const queuesView = (
    <>
      {canManage && reviewV2 && (
        <p className="review-narrow-only review-hint" role="note">
          Create and edit queues on a wider screen (≥ 768 px). Reviewing works
          here.
        </p>
      )}
      {canManage && (
        <EvalsAction>
          <button
            className={`identity-button primary${reviewV2 ? " review-wide-only" : ""}`}
            onClick={() => {
              setDraft(emptyQueue);
              setQueueForm(true);
            }}
          >
            New queue
          </button>
        </EvalsAction>
      )}
      {canManage && queueForm && (
        <Modal
          title={draft.id ? `Edit ${draft.name}` : "New queue"}
          onClose={() => setQueueForm(false)}
          busy={busy}
        >
          {formError && (
            <p role="alert" className="identity-message">
              {formError}
            </p>
          )}
          <div
            className={`panel identity-form${reviewV2 ? " review-wide-only" : ""}`}
          >
            <div className="identity-grid">
              {draft.id ? (
                <label>
                  Team
                  <input value={teamName(draft.team_id)} disabled />
                </label>
              ) : (
                <TeamSelect
                  teams={teams}
                  value={draft.team_id}
                  onChange={(team_id) =>
                    setDraft({ ...draft, team_id, fields: [], assignees: [] })
                  }
                />
              )}
              <label>
                Queue name
                <input
                  value={draft.name}
                  maxLength={80}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label className="identity-wide">
                Description
                <textarea
                  rows={2}
                  maxLength={1000}
                  placeholder="What reviewers should look for"
                  value={draft.description}
                  onChange={(e) =>
                    setDraft({ ...draft, description: e.target.value })
                  }
                />
              </label>
              {reviewV2 && (
                <>
                  <label className="identity-wide">
                    Instructions for reviewers
                    <textarea
                      rows={3}
                      maxLength={4000}
                      placeholder="Shown before the first item and beside every item"
                      value={draft.instructions}
                      onChange={(e) =>
                        setDraft({ ...draft, instructions: e.target.value })
                      }
                    />
                  </label>
                  <label>
                    Holds
                    <select
                      aria-label="Queue scope"
                      value={draft.scope}
                      onChange={(e) =>
                        setDraft({ ...draft, scope: e.target.value })
                      }
                    >
                      <option value="any">Any item</option>
                      <option value="trace">Traces</option>
                      <option value="span">Spans</option>
                      <option value="session">Sessions</option>
                    </select>
                  </label>
                  <label>
                    Reviewers per item
                    <input
                      aria-label="Reviewers per item"
                      type="number"
                      min={1}
                      max={10}
                      placeholder="1"
                      value={draft.annotators}
                      onChange={(e) =>
                        setDraft({ ...draft, annotators: e.target.value })
                      }
                    />
                  </label>
                  <label>
                    Lock, minutes
                    <input
                      aria-label="Lock timeout in minutes"
                      type="number"
                      min={1}
                      max={1440}
                      placeholder="10"
                      value={draft.lockMinutes}
                      onChange={(e) =>
                        setDraft({ ...draft, lockMinutes: e.target.value })
                      }
                    />
                  </label>
                  <label className="identity-check">
                    <input
                      type="checkbox"
                      checked={draft.comments}
                      onChange={(e) =>
                        setDraft({ ...draft, comments: e.target.checked })
                      }
                    />
                    Comments on items
                  </label>
                </>
              )}
            </div>
            <div className="identity-checks" aria-label="Queue fields">
              {configs
                .filter((c) => c.team_id === draft.team_id)
                .map((c) => (
                  <label key={c.id}>
                    <input
                      type="checkbox"
                      checked={draft.fields.includes(c.name)}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          fields: e.target.checked
                            ? [...draft.fields, c.name]
                            : draft.fields.filter((f) => f !== c.name),
                        })
                      }
                    />
                    {c.name}
                  </label>
                ))}
            </div>
            {reviewV2 && draft.fields.length > 0 && (
              <div className="identity-checks" aria-label="Required fields">
                <span>Required</span>
                {draft.fields.map((name) => (
                  <label key={name}>
                    <input
                      type="checkbox"
                      checked={draft.required.includes(name)}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          required: e.target.checked
                            ? [...draft.required, name]
                            : draft.required.filter((r) => r !== name),
                        })
                      }
                    />
                    {name}
                  </label>
                ))}
              </div>
            )}
            {reviewV2 && draftFields.length > 0 && (
              <div className="review-preview" aria-label="Form preview">
                <h4>What the reviewer will answer</h4>
                <LabelLegend fields={draftFields} />
              </div>
            )}
            {draft.team_id && eligible.length > 0 && (
              <div className="identity-checks" aria-label="Queue assignees">
                <span>Assigned to</span>
                {eligible.map((u) => (
                  <label key={u.id}>
                    <input
                      type="checkbox"
                      checked={draft.assignees.includes(u.id)}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          assignees: e.target.checked
                            ? [...draft.assignees, u.id]
                            : draft.assignees.filter((a) => a !== u.id),
                        })
                      }
                    />
                    {u.name}
                  </label>
                ))}
              </div>
            )}
            <div className="identity-form-foot">
              <Help>
                Each field is a score config of the team. With nobody assigned,
                anyone who can write to the team reviews; with assignees, only
                they and global admins do.
                {reviewV2
                  ? " An item is done when as many people reviewed it as Reviewers per item says; the number applies to items added from now on."
                  : ""}
              </Help>
              <button
                className="identity-button"
                onClick={() => setQueueForm(false)}
              >
                Cancel
              </button>
              <button
                className="identity-button primary"
                disabled={
                  busy ||
                  !draft.team_id ||
                  !draft.name.trim() ||
                  !draft.fields.length
                }
                onClick={() => void save()}
              >
                {draft.id ? "Save queue" : "Create queue"}
              </button>
            </div>
          </div>
        </Modal>
      )}
      {!reviewV2 && active && (
        <Modal title="Annotate" onClose={closeAnnotation} wide>
          <div
            className="panel identity-form"
            onKeyDown={(e) => {
              if ((e.metaKey || e.ctrlKey) && e.key === "Enter") void submit();
            }}
          >
            <div className="panel-head">
              <h3>{active.queue.name}</h3>
            </div>
            {active.queue.description && (
              <p className="evals-queue-description">
                {active.queue.description}
              </p>
            )}
            {!active.next.item ? (
              <p>Nothing left to review in this queue.</p>
            ) : (
              <>
                <small className="evals-target">
                  {active.next.item.target_type} ·{" "}
                  <Identifier
                    value={active.next.item.target_id}
                    request={active.next.item.target_type === "request"}
                    max={40}
                  />
                </small>
                {canPlay &&
                  !content?.summary &&
                  (() => {
                    const h = handoffFromMessages(
                      content?.input,
                      content?.model || "",
                      active.next.item.target_id,
                    );
                    return (
                      h && (
                        <button
                          className="identity-link"
                          onClick={() => openInPlayground(h, handoffOwner)}
                        >
                          Open in Playground
                        </button>
                      )
                    );
                  })()}
                {content?.summary ? (
                  <div className="evals-item" aria-label="Session">
                    <p>
                      <b>Session</b> {content.summary.requests} requests ·{" "}
                      {content.summary.errors} errors ·{" "}
                      {Math.round(content.summary.duration_ms / 1000)} s ·{" "}
                      {content.summary.input_tokens}/
                      {content.summary.output_tokens} tokens ·{" "}
                      {content.summary.models.join(", ")}
                    </p>
                    <small>
                      {content.turns?.length || 0} of {content.requests || 0}{" "}
                      turns captured
                    </small>
                    <ol className="evals-turns">
                      {(content.turns || []).map((t) => (
                        <li key={t.request_id}>
                          <Identifier value={t.request_id} request max={40} />
                          <ChatMessages value={t.input} />
                          <p>
                            <b>Output</b> {t.output}
                          </p>
                        </li>
                      ))}
                    </ol>
                  </div>
                ) : (
                  <div className="evals-item">
                    <ChatMessages value={content?.input} />
                    {content?.expected_output !== undefined &&
                      content?.expected_output !== null && (
                        <p>
                          <b>Expected</b> {short(content?.expected_output)}
                        </p>
                      )}
                    <p>
                      <b>Output</b> {content?.output || content?.error}
                    </p>
                  </div>
                )}
                <ReviewNotes
                  key={`${active.next.item.target_type}/${active.next.item.target_id}`}
                  teamId={active.queue.team_id}
                  targetType={active.next.item.target_type}
                  targetId={active.next.item.target_id}
                  original={content?.summary ? "" : content?.output || ""}
                  {...{ busy, run, send }}
                />
                <div className="identity-grid">
                  {(active.next.score_configs || []).map((f) => (
                    <label key={f.id}>
                      {f.name}
                      {f.data_type === "boolean" ? (
                        <select
                          aria-label={`Score ${f.name}`}
                          value={values[f.name] ?? ""}
                          onChange={(e) =>
                            setValues({ ...values, [f.name]: e.target.value })
                          }
                        >
                          <option value="">—</option>
                          <option value="1">Yes</option>
                          <option value="0">No</option>
                        </select>
                      ) : f.data_type === "categorical" ? (
                        <select
                          aria-label={`Score ${f.name}`}
                          value={values[f.name] ?? ""}
                          onChange={(e) =>
                            setValues({ ...values, [f.name]: e.target.value })
                          }
                        >
                          <option value="">—</option>
                          {(f.categories || []).map((c) => (
                            <option key={c} value={c}>
                              {c}
                            </option>
                          ))}
                        </select>
                      ) : (
                        <input
                          aria-label={`Score ${f.name}`}
                          type={f.data_type === "numeric" ? "number" : "text"}
                          min={f.min}
                          max={f.max}
                          value={values[f.name] ?? ""}
                          onChange={(e) =>
                            setValues({ ...values, [f.name]: e.target.value })
                          }
                        />
                      )}
                    </label>
                  ))}
                </div>
                <div className="identity-form-foot">
                  <span>Ctrl/⌘ + Enter saves and opens the next item</span>
                  <button
                    className="identity-button primary"
                    disabled={busy}
                    onClick={() => void submit()}
                  >
                    Save and next
                  </button>
                </div>
              </>
            )}
          </div>
        </Modal>
      )}
      {!queues.length ? (
        <EvalsEmpty
          title="No annotation queues"
          anchor="#evaluating-real-traffic-eval_capture"
        >
          An annotation queue lists requests, sessions or experiment items for
          people to review and score with the team&apos;s score configs. Create
          a queue, add targets, then click Review to work through them.
          {reviewV2
            ? " A queue also takes traces and spans: open Traces, select rows or a span and choose Add to a review queue."
            : ""}
        </EvalsEmpty>
      ) : (
        <div
          className="panel identity-list"
          aria-label="Queue results"
          data-records
        >
          {queues.map((q) => (
            <div className="identity-row" key={q.id}>
              <div>
                <strong>{q.name}</strong>
                <small>
                  {teamName(q.team_id)} · {q.score_names.join(", ")}
                </small>
                {q.description && <small>{q.description}</small>}
                <small>
                  {q.assignees.length
                    ? `Assigned to ${q.assignees.map(userName).join(", ")}`
                    : "Open to the team"}
                </small>
                {reviewV2 && (
                  <span className="review-queue-meta">
                    {q.score_names.map((name) => {
                      const c = configs.find(
                        (x) => x.team_id === q.team_id && x.name === name,
                      );
                      return (
                        <span className="review-label-chip" key={name}>
                          <b>{labelIcon[c?.data_type || ""] || "?"}</b>
                          {name}
                          {(q.required_names || []).includes(name) ? " *" : ""}
                        </span>
                      );
                    })}
                    <span className="review-badge">
                      {q.scope === "any" || !q.scope
                        ? "Any item"
                        : `${q.scope[0].toUpperCase()}${q.scope.slice(1)}s`}
                    </span>
                    <span className="review-badge">
                      {q.annotators_per_item || 1} reviewer
                      {(q.annotators_per_item || 1) === 1 ? "" : "s"} per item
                    </span>
                    <span
                      className={`review-badge${q.automations ? " is-ok" : ""}`}
                    >
                      Automation {q.automations ? "on" : "off"}
                    </span>
                    {q.disagreements > 0 && (
                      <span className="review-badge is-warn">
                        {q.disagreements} disagreement
                        {q.disagreements === 1 ? "" : "s"}
                        {q.unresolved ? `, ${q.unresolved} not settled` : ""}
                      </span>
                    )}
                  </span>
                )}
              </div>
              <span>
                {q.pending} pending · {q.completed} done
              </span>
              <span>
                <RowMenu label={`Manage ${q.name}`}>
                  {q.can_annotate && (
                    <button
                      className="identity-link"
                      aria-label={`Review ${q.name}`}
                      onClick={() =>
                        reviewV2 ? setRunner({ queue: q }) : void next(q)
                      }
                    >
                      Review
                    </button>
                  )}
                  {reviewV2 && q.can_annotate && <CopyQueueLink queue={q} />}
                  <button
                    className="identity-link"
                    aria-label={`Items of ${q.name}`}
                    onClick={() => setManaged(q)}
                  >
                    Items
                  </button>
                  {canManage && (
                    <>
                      <button
                        className="identity-link"
                        aria-label={`Edit ${q.name}`}
                        onClick={() => {
                          setQueueForm(true);
                          setDraft({
                            id: q.id,
                            team_id: q.team_id,
                            name: q.name,
                            description: q.description,
                            fields: q.score_names,
                            assignees: q.assignees,
                            scope: q.scope || "any",
                            instructions: q.instructions || "",
                            annotators: String(q.annotators_per_item || 1),
                            lockMinutes: String(
                              Math.round((q.lock_timeout_seconds || 600) / 60),
                            ),
                            comments: q.comments_enabled !== false,
                            required: q.required_names || [],
                          });
                        }}
                      >
                        Edit
                      </button>
                      <button
                        className="identity-link danger"
                        aria-label={`Delete ${q.name}`}
                        onClick={() => void remove(q)}
                      >
                        Delete
                      </button>
                    </>
                  )}
                </RowMenu>
              </span>
            </div>
          ))}
        </div>
      )}
    </>
  );
  const sections: [ReviewSection, string, number][] = [
    ["queues", "Queues", queues.length],
    ["mine", "My items", -1],
    ...(automationsOn
      ? ([["automations", "Automations", -1]] as [
          ReviewSection,
          string,
          number,
        ][])
      : []),
    ...(canCalibrate
      ? ([["calibration", "Calibration", -1]] as [
          ReviewSection,
          string,
          number,
        ][])
      : []),
  ];
  if (!reviewV2)
    return (
      <>
        {queuesView}
        {managed && (
          <QueueItems
            key={managed.id}
            queue={managed}
            {...{ canManage, busy, run, send, userName }}
            onClose={() => setManaged(null)}
            onChange={async () => {
              await load();
            }}
          />
        )}
      </>
    );
  if (runner)
    return (
      <ReviewRunner
        key={runner.queue.id + (runner.start?.target_id || "")}
        config={config}
        csrf={csrf}
        queue={runner.queue}
        start={runner.start}
        userName={userName}
        onOpenTrace={onOpenTrace}
        onClose={() => {
          setRunner(null);
          void load();
        }}
      />
    );
  return (
    <>
      <div
        className="review-sections"
        role="tablist"
        aria-label="Review sections"
      >
        {sections.map(([id, label, count]) => (
          <button
            key={id}
            type="button"
            role="tab"
            aria-selected={section === id}
            className={section === id ? "is-on" : ""}
            onClick={() => setSection(id)}
          >
            {label}
            {count >= 0 && <span>{count}</span>}
          </button>
        ))}
      </div>
      {section === "queues" && queuesView}
      {section === "mine" && (
        <ReviewMyItems
          queues={queues}
          teamName={teamName}
          onCount={onMyItems}
          onReview={(queue, start) => setRunner({ queue, start })}
        />
      )}
      {section === "automations" && automationsOn && (
        <ReviewAutomations
          config={config}
          teams={teams}
          queues={queues}
          datasets={datasets}
          busy={busy}
          seedQuery={reviewHash?.automate ?? null}
          teamName={teamName}
          userName={userName}
          run={run}
          send={send}
        />
      )}
      {section === "calibration" && canCalibrate && (
        <ReviewCalibration
          teams={teams}
          userName={userName}
          onTeam={needPeople}
          onOpenTrace={onOpenTrace}
        />
      )}
      {managed && (
        <ReviewQueueItems
          key={managed.id}
          config={config}
          queue={managed}
          fields={configs.filter(
            (c) =>
              c.team_id === managed.team_id &&
              managed.score_names.includes(c.name),
          )}
          people={peopleOf(managed.team_id)}
          {...{ busy, run, send, userName }}
          onOpenTrace={onOpenTrace}
          onReview={(start) => setRunner({ queue: managed, start })}
          onClose={() => setManaged(null)}
          onChange={async () => {
            await load();
          }}
        />
      )}
    </>
  );
}

function QueueItems({
  queue,
  canManage,
  busy,
  run,
  send,
  userName,
  onClose,
  onChange,
}: {
  queue: Queue;
  canManage: boolean;
  busy: boolean;
  run: Runner;
  send: Sender;
  userName: (id: string) => string;
  onClose: () => void;
  onChange: () => Promise<void>;
}) {
  const [status, setStatus] = useState<"" | "pending" | "completed">("pending");
  const [items, setItems] = useState<QueueItem[]>([]);
  const [type, setType] = useState<(typeof targetTypes)[number]>("request");
  const [targets, setTargets] = useState("");
  const base = `/evals/queues/${encodeURIComponent(queue.id)}/items`;
  // Reloads go through the effect, so a removal never reloads with the
  // filter it started under; only the newest request sets the list.
  const [reloads, setReloads] = useState(0);
  const latest = useRef(0);
  async function load() {
    const id = ++latest.current;
    const q = status ? `?status=${status}&limit=200` : "?limit=200";
    const data = (await api<{ data: QueueItem[] }>(base + q)).data || [];
    if (id === latest.current) setItems(data);
  }
  useEffect(() => {
    void load();
  }, [status, reloads, queue.pending, queue.completed]);
  async function add() {
    const list = targets
      .split("\n")
      .map((t) => t.trim())
      .filter(Boolean)
      .map((id) => ({ type, id }));
    const r = await run(
      () => send(base, "POST", { targets: list }) as Promise<{ added: number }>,
      (r) => `${r.added} item(s) added to ${queue.name}`,
    );
    if (r) setTargets("");
    await onChange();
  }
  async function drop(it: QueueItem) {
    const q = new URLSearchParams({
      target_type: it.target_type,
      target_id: it.target_id,
    });
    await run(
      () => send(`${base}?${q}`, "DELETE"),
      () => `${it.target_id} removed`,
    );
    setReloads((n) => n + 1);
    await onChange();
  }
  return (
    <Modal title="Queue items" onClose={onClose} wide>
      <h3>{queue.name}: items</h3>
      <div className="identity-grid">
        <label>
          Status
          <select
            aria-label="Item status"
            value={status}
            onChange={(e) => setStatus(e.target.value as typeof status)}
          >
            <option value="pending">Pending</option>
            <option value="completed">Completed</option>
            <option value="">All</option>
          </select>
        </label>
      </div>
      {!items.length ? (
        <EvalsEmpty
          compact
          title="No items"
          anchor="#evaluating-real-traffic-eval_capture"
        >
          Items are the targets this queue holds for review. Add requests,
          sessions or experiment items to the queue; completed ones stay listed
          because they record the annotation.
        </EvalsEmpty>
      ) : (
        <div className="identity-list" aria-label="Queue item results">
          {items.map((it) => (
            <div
              className="identity-row"
              key={`${it.target_type}/${it.target_id}`}
            >
              <div>
                <strong>
                  <Identifier
                    value={it.target_id}
                    request={it.target_type === "request"}
                    max={34}
                  />
                </strong>
                <small>
                  {it.target_type}
                  {it.created_at ? ` · added ${time(it.created_at)}` : ""}
                </small>
              </div>
              <span>
                {it.status === "completed"
                  ? `done by ${userName(it.completed_by || "")}`
                  : it.locked_by
                    ? `in review by ${userName(it.locked_by)}`
                    : "pending"}
              </span>
              <span>
                {canManage && it.status === "pending" && (
                  <button
                    className="identity-link danger"
                    aria-label={`Remove ${it.target_id}`}
                    disabled={busy}
                    onClick={() => void drop(it)}
                  >
                    Remove
                  </button>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
      {canManage && (
        <div className="identity-grid">
          <label>
            Target type
            <select
              aria-label="Target type"
              value={type}
              onChange={(e) => setType(e.target.value as typeof type)}
            >
              <option value="request">Request (captured)</option>
              <option value="session">Session</option>
              <option value="run_item">Experiment item (run/item)</option>
            </select>
          </label>
          <label className="identity-wide">
            Targets, one per line
            <textarea
              rows={2}
              value={targets}
              onChange={(e) => setTargets(e.target.value)}
            />
          </label>
          <button
            className="identity-button"
            disabled={busy || !targets.trim()}
            onClick={() => void add()}
          >
            Add to {queue.name}
          </button>
        </div>
      )}
    </Modal>
  );
}

function Agreement({ teams, scores }: { teams: Team[]; scores: Score[] }) {
  const [team, setTeam] = useState("");
  const [a, setA] = useState("");
  const [b, setB] = useState("");
  const [result, setResult] = useState<Record<string, unknown> | null>(null);
  const names = [
    ...new Set(scores.filter((s) => s.team_id === team).map((s) => s.name)),
  ];
  useEffect(() => {
    if (!a && names.length === 1) setA(names[0]);
    else if (!b && names.length === 1 && a !== names[0]) setB(names[0]);
  }, [a, b, names.join("\u0000")]);
  const fmt = (v: unknown) =>
    typeof v === "number"
      ? v.toFixed(3)
      : v === null || v === undefined
        ? "—"
        : String(v);
  return (
    <section aria-label="Score agreement">
      <h3 className="evals-subhead" aria-label="Agreement">
        Agreement
        <Help>
          Compare two scores on the same targets — a judge against people, or
          two judges — before trusting an automatic score. Score A is the
          reference.
        </Help>
      </h3>

      <div className="identity-grid">
        <TeamSelect teams={teams} value={team} onChange={setTeam} />
        <label>
          Score A
          <select
            value={a}
            onChange={(e) => setA(e.target.value)}
            aria-label="Score A"
          >
            <option value="">—</option>
            {names.map((n) => (
              <option key={n}>{n}</option>
            ))}
          </select>
        </label>
        <label>
          Score B
          <select
            value={b}
            onChange={(e) => setB(e.target.value)}
            aria-label="Score B"
          >
            <option value="">—</option>
            {names.map((n) => (
              <option key={n}>{n}</option>
            ))}
          </select>
        </label>
        <button
          className="identity-button primary evals-grid-button"
          disabled={!team || !a || !b || a === b}
          onClick={async () =>
            setResult(
              await api<Record<string, unknown>>(
                `/evals/agreement?team_id=${encodeURIComponent(team)}&a=${encodeURIComponent(a)}&b=${encodeURIComponent(b)}`,
              ),
            )
          }
        >
          Compare
        </button>
      </div>
      {result && (
        <div className="evals-compare" aria-label="Agreement result">
          <span>Pairs: {String(result.pairs ?? "—")}</span>
          {"accuracy" in result && (
            <span>Accuracy: {fmt(result.accuracy)}</span>
          )}
          {"cohen_kappa" in result && (
            <span>Cohen&apos;s κ: {fmt(result.cohen_kappa)}</span>
          )}
          {"pearson" in result && <span>Pearson: {fmt(result.pearson)}</span>}
          {"spearman" in result && (
            <span>Spearman: {fmt(result.spearman)}</span>
          )}
          {"mae" in result && (
            <span>Mean absolute error: {fmt(result.mae)}</span>
          )}
          {"rmse" in result && <span>RMSE: {fmt(result.rmse)}</span>}
          {"macro_f1" in result && (
            <span>Macro F1: {fmt(result.macro_f1)}</span>
          )}
        </div>
      )}
      {result && "heatmap" in result && (
        <AgreementHeatmap a={a} b={b} heatmap={result.heatmap as Heatmap} />
      )}
    </section>
  );
}

type Heatmap = {
  a_bins: { lower: number; upper: number }[];
  b_bins: { lower: number; upper: number }[];
  counts: number[][];
};

// 10x10 agreement heatmap: score A by row, score B by column,
// each over its own range; agreement sits on the diagonal when both use the
// same scale. One hue, darker with more pairs, and the count in every cell.
function AgreementHeatmap({
  a,
  b,
  heatmap,
}: {
  a: string;
  b: string;
  heatmap: Heatmap;
}) {
  const max = Math.max(1, ...heatmap.counts.flat());
  const range = (bin: { lower: number; upper: number }) =>
    `${+bin.lower.toFixed(2)}–${+bin.upper.toFixed(2)}`;
  return (
    <figure className="agreement-heatmap" aria-label="Agreement heatmap">
      <figcaption>
        {a} (rows) × {b} (columns): pairs per range
      </figcaption>
      <table>
        <thead>
          <tr>
            <th scope="col">
              <span className="sr-only">{a} range</span>
            </th>
            {heatmap.b_bins.map((bin, j) => (
              <th scope="col" key={j}>
                {range(bin)}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {heatmap.counts.map((row, i) => (
            <tr key={i}>
              <th scope="row">{range(heatmap.a_bins[i])}</th>
              {row.map((count, j) => (
                <td
                  key={j}
                  title={`${a} ${range(heatmap.a_bins[i])}, ${b} ${range(heatmap.b_bins[j])}: ${count}`}
                  className={count / max > 0.55 ? "strong" : ""}
                  style={{
                    background: count
                      ? `color-mix(in srgb, var(--color-chart-agreement-base) ${Math.round(12 + (43 * count) / max)}%, transparent)`
                      : undefined,
                  }}
                >
                  {count || ""}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </figure>
  );
}
