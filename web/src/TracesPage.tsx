import { RowMenu } from "./RowMenu";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Columns3, Filter, MessageSquare, RefreshCw } from "lucide-react";
import { api, can, type Config } from "./api";
import { MonitorsStrip } from "./MonitorsStrip";
import { featureAvailable } from "./featureAccess";
import { AddToDashboard } from "./AddToDashboard";
import { insightsHref } from "./routeExperiments.ts";
import { FormerTeamOptions } from "./formerTeams";
import { formatTokens, formatUSD, localTime, utcTitle } from "./format";
import { Identifier } from "./Identifier";
import {
  TraceDetail,
  kindLabels,
  type DetailTab,
  type DetailView,
} from "./TraceDetail";
import {
  detailHref,
  formatMicros,
  hasTerm,
  parseDetailHash,
  presetRange,
  quoteValue,
  rangePresets,
  namesOrigin,
  removeTerm,
  splitTerms,
  termValue,
  toggleTerm,
} from "./traceModel.ts";
import { BulkDialog } from "./TraceBulkDialog";
import { EvaluateDialog } from "./EvaluatorGallery";
import { runTargetsOf } from "./evaluatorLibrary.ts";
import { automateLink } from "./reviewModel";
import {
  ChartControls,
  TraceChart,
  defaultChartChoice,
  plainChart,
  type ChartChoice,
} from "./TraceChart";
import { tabKeys } from "./tabKeys";
import { QueryBar } from "./QueryBar";
import { ScopeTabs, TracesHeading } from "./SessionsPage";
import { SavedViewsMenu } from "./SavedViews";
import {
  catalogueOf,
  type Completion,
  type QueryCatalogue,
  type ViewDefinition,
  type ViewPreset,
} from "./queryLanguage.ts";
import "./traces.css";

// The trace explorer (trace_explorer): traces and spans over one
// query bar, with lenses, facets, a time range and cursor pages. The
// server filters by the reader's teams and decides every column; this
// screen only asks and draws.

type Scope = "traces" | "spans";
type Lens = "overview" | "evaluations" | "feedback";

type RowResult = {
  id: string;
  name: string;
  source: string;
  scope?: string;
  span_id?: string;
  assessment?: string;
  status?: string;
  metric_type?: string;
  value?: number;
  string_value?: string;
};
type RowEvaluations = {
  failed: number;
  passed: number;
  neutral: number;
  pending: number;
  errors: number;
  results: RowResult[];
  more?: number;
};
type RowContent = { input?: string; output?: string; state: string };
type Row = {
  team_id: string;
  trace_id: string;
  // A trace row.
  first_at?: string;
  root_span_id?: string;
  root_request_id?: string;
  root_name?: string;
  spans?: number;
  requests?: number;
  llm_calls?: number;
  tool_calls?: number;
  errors?: number;
  fell_back?: boolean;
  cache_hits?: number;
  guardrail_flags?: number;
  models?: string[];
  // A span row.
  span_id?: string;
  kind?: string;
  name?: string;
  started_at?: string;
  status?: string;
  model?: string;
  provider?: string;
  request_id?: string;
  http_status?: number;
  // Both.
  duration_us: number;
  cost_state?: string;
  cost_usd?: string;
  input_tokens?: number;
  output_tokens?: number;
  session_id?: string;
  end_user?: string;
  origin?: string;
  evaluations?: RowEvaluations;
  content?: RowContent;
  // Comments on the row's request, for a reader of evaluations.
  comments?: number;
};
type Stats = {
  rows: number;
  duration_p50_us: number;
  duration_p95_us: number;
  duration_avg_us: number;
  cost_usd?: string;
  input_tokens: number;
  output_tokens: number;
  errors: number;
};
type Card = {
  name: string;
  source: string;
  pass: number;
  fail: number;
  none: number;
  total: number;
  mean?: number;
  labels?: { value: string; count: number }[];
};
type ListPage = {
  data: Row[];
  has_more: boolean;
  next_cursor?: string;
  engine: string;
  valuation_shown: boolean;
  evaluations_shown: boolean;
  evaluation_filter_truncated: boolean;
  evaluations_truncated?: boolean;
  evaluations_unavailable?: boolean;
  content_shown: boolean;
  cards?: Card[];
};
type FacetsView = {
  total: number;
  facets: Record<string, { value: string; count: number }[]>;
  max: Record<string, number>;
  fields: string[];
  evaluators?: Card[];
  histogram?: { at: string; ok: number; errors: number }[];
  histogram_step_seconds?: number;
  stats?: Stats;
  // What a text term read (trace_query).
  text_search?: {
    scanned: number;
    limit: number;
    truncated: boolean;
    matched: number;
  };
};
type FieldsView = QueryCatalogue;

const facetLabels: Record<string, string> = {
  status: "Status",
  "span.kind": "Kind",
  origin: "Origin",
  model: "Model",
  provider: "Provider",
  team: "Team",
  fell_back: "Fell back",
  cache: "Cache",
  "guardrail.flagged": "Guardrail flagged",
  "trace.errors": "Span errors in trace",
};

const facetValueLabels: Record<string, Record<string, string>> = {
  fell_back: { true: "Yes", false: "No" },
  "guardrail.flagged": { true: "Yes", false: "No" },
  cache: { hit: "Hit", none: "None" },
  "span.kind": kindLabels,
};

type ColumnDef = { id: string; label: string; group: string; scopes: Scope[] };
const both: Scope[] = ["traces", "spans"];
// The chooser lists the columns by group. One column per evaluator comes
// with the Evaluations and Feedback lenses.
const columnDefs: ColumnDef[] = [
  { id: "status", label: "Status", group: "Core", scopes: both },
  { id: "duration", label: "Duration", group: "Core", scopes: both },
  { id: "models", label: "Model", group: "Core", scopes: both },
  { id: "counts", label: "Spans / calls", group: "Core", scopes: ["traces"] },
  { id: "cost", label: "Cost", group: "Cost and tokens", scopes: both },
  { id: "tokens", label: "Tokens", group: "Cost and tokens", scopes: both },
  {
    id: "facts",
    label: "Gateway facts",
    group: "Gateway facts",
    scopes: ["traces"],
  },
  { id: "origin", label: "Origin", group: "Gateway facts", scopes: both },
  { id: "session", label: "Session", group: "Identity", scopes: both },
  { id: "end_user", label: "End user", group: "Identity", scopes: both },
  { id: "team", label: "Team", group: "Identity", scopes: both },
  { id: "ids", label: "Trace ID", group: "Identity", scopes: both },
  {
    id: "evaluations",
    label: "Evaluations",
    group: "Evaluations",
    scopes: both,
  },
];
const defaultColumns = [
  "status",
  "duration",
  "cost",
  "tokens",
  "models",
  "counts",
  "session",
  "evaluations",
];

function stored<T>(key: string, fallback: T): T {
  try {
    const raw = window.localStorage.getItem(key);
    return raw ? (JSON.parse(raw) as T) : fallback;
  } catch {
    return fallback;
  }
}
function store(key: string, value: unknown) {
  try {
    window.localStorage.setItem(key, JSON.stringify(value));
  } catch {
    // A full or blocked storage only loses the preference.
  }
}

type Address = {
  scope: Scope;
  lens: Lens;
  q: string;
  range: string;
  from: string;
  to: string;
  // The gateway's own calls (judges, helpers) are listed too.
  internal: boolean;
};

function readAddress(seed?: string): Address {
  const hash = window.location.hash;
  const i = hash.indexOf("?");
  const p = new URLSearchParams(
    hash.startsWith("#/traces?") && i >= 0 ? hash.slice(i + 1) : "",
  );
  const scope = p.get("scope") === "spans" ? "spans" : "traces";
  const lens = (["overview", "evaluations", "feedback"] as Lens[]).includes(
    p.get("lens") as Lens,
  )
    ? (p.get("lens") as Lens)
    : "overview";
  return {
    scope,
    lens,
    q: seed ?? p.get("q") ?? "",
    range: p.get("from") && p.get("to") ? "custom" : (p.get("range") ?? "24h"),
    from: p.get("from") ?? "",
    to: p.get("to") ?? "",
    internal: p.get("internal") === "1",
  };
}

function writeAddress(a: Address) {
  const p = new URLSearchParams();
  if (a.scope !== "traces") p.set("scope", a.scope);
  if (a.lens !== "overview") p.set("lens", a.lens);
  if (a.q) p.set("q", a.q);
  if (a.range === "custom") {
    p.set("from", a.from);
    p.set("to", a.to);
  } else if (a.range !== "24h") p.set("range", a.range);
  if (a.internal) p.set("internal", "1");
  const q = p.toString();
  const next = `#/traces${q ? `?${q}` : ""}`;
  if (window.location.hash !== next)
    window.history.replaceState(null, "", next);
}

// exportLimit bounds an export of a whole query.
const exportLimit = 5000;

function rowKey(r: Row) {
  return `${r.team_id}:${r.trace_id}:${r.span_id ?? ""}`;
}

function resultText(r: RowResult) {
  if (r.status && r.status !== "ok") return r.status;
  if (r.assessment && r.assessment !== "none") return r.assessment;
  if (r.string_value) return r.string_value;
  if (r.value !== undefined) return String(Number(r.value.toFixed(3)));
  return "none";
}
function resultClass(r: RowResult) {
  if (r.status === "error") return "is-error";
  if (r.assessment === "fail") return "is-fail";
  if (r.assessment === "pass") return "is-pass";
  return "is-none";
}
const isFeedbackSource = (s: string) => s === "feedback" || s === "human";

function toLocalInput(iso: string) {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function download(name: string, type: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function csvCell(v: unknown) {
  const s = v === undefined || v === null ? "" : String(v);
  // A leading =, +, - or @ would run as a formula in a spreadsheet.
  const safe = /^\s*[=+\-@]/.test(s) ? `'${s}` : s;
  return /[",\n\r]/.test(safe) ? `"${safe.replace(/"/g, '""')}"` : safe;
}

export function TracesPage({
  config,
  csrf,
  seedQuery,
  onCreateAlert,
  onOpenRequest,
  onOpenEvaluators,
  onOpenPage,
}: {
  config: Config;
  csrf: string;
  // A query another screen opens the explorer with.
  seedQuery?: string;
  // Opens a new alert rule on the spans this query matches (alert_rules).
  onCreateAlert?: (seed: { signal: "spans"; query: string }) => void;
  onOpenRequest?: (requestID: string) => void;
  onOpenEvaluators?: () => void;
  onOpenPage?: (page: "durability" | "audit" | "alert_inbox") => void;
}) {
  const [address, setAddress] = useState<Address>(() => readAddress(seedQuery));
  // The whole query language (trace_query): OR, NOT, groups, text, a facet
  // of any field and saved views. Without it the bar reads terms joined
  // by AND.
  const full = featureAvailable(config, "trace_query");
  const arrivedBare = useRef(
    seedQuery === undefined && !window.location.hash.includes("?"),
  );
  const [extraFacets, setExtraFacets] = useState<string[]>(() =>
    stored("traces.facets", []),
  );
  const [extraValues, setExtraValues] = useState<
    Record<string, { value: string; count: number }[]>
  >({});
  const [tagSuggestions, setTagSuggestions] = useState<Completion[]>([]);
  const tagsAsked = useRef("");
  const [rows, setRows] = useState<Row[]>([]);
  const [page, setPage] = useState<ListPage | null>(null);
  // Team facets show team names, not IDs (the rows record the ID).
  const [, setTeamNamesLoaded] = useState(false);
  useEffect(() => {
    if (!can(config, "teams:read")) return;
    let live = true;
    void api<{ data: { id: string; name: string }[] }>("/teams")
      .then((r) => {
        if (!live) return;
        facetValueLabels.team = Object.fromEntries(
          r.data.map((t) => [t.id, t.name]),
        );
        setTeamNamesLoaded(true);
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [config]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [facets, setFacets] = useState<FacetsView | null>(null);
  const [fields, setFields] = useState<FieldsView | null>(null);
  const [columnsOpen, setColumnsOpen] = useState(false);
  const [filtersOpen, setFiltersOpen] = useState(false);
  const [columns, setColumns] = useState<string[]>(() =>
    stored("traces.columns", defaultColumns),
  );
  const [compact, setCompact] = useState<boolean>(() =>
    stored("traces.compact", true),
  );
  const [chart, setChart] = useState<boolean>(() =>
    stored("traces.chart", true),
  );
  const [chartChoice, setChartChoice] = useState<ChartChoice>(() => ({
    ...defaultChartChoice,
    ...stored<Partial<ChartChoice>>("traces.chart.choice", {}),
  }));
  const [question, setQuestion] = useState("");
  const [content, setContent] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const [tick, setTick] = useState(0);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [cursor, setCursor] = useState(-1);
  const [open, setOpen] = useState<{ traceID: string; spanID?: string } | null>(
    null,
  );
  const [detail, setDetail] = useState(() =>
    parseDetailHash(window.location.hash),
  );
  const [bulk, setBulk] = useState<"" | "queue" | "dataset">("");
  // Evaluate selection (code_evaluators): the chosen traces of
  // one team, judged by the evaluators picked in the dialog.
  const [evaluating, setEvaluating] = useState(false);
  const [notice, setNotice] = useState("");
  const rangeRef = useRef({ from: "", to: "" });

  useEffect(() => {
    const onHash = () => {
      setDetail(parseDetailHash(window.location.hash));
      if (window.location.hash.startsWith("#/traces?"))
        setAddress(readAddress());
    };
    window.addEventListener("hashchange", onHash);
    window.addEventListener("popstate", onHash);
    return () => {
      window.removeEventListener("hashchange", onHash);
      window.removeEventListener("popstate", onHash);
    };
  }, []);
  useEffect(() => {
    if (seedQuery !== undefined) setAddress((a) => ({ ...a, q: seedQuery }));
  }, [seedQuery]);
  useEffect(() => {
    if (!detail) writeAddress(address);
  }, [address, detail]);
  useEffect(() => {
    const controller = new AbortController();
    // With the whole language on, the catalogue of the scope in use (it
    // lists the span fields a trace is matched through).
    api<FieldsView>(
      full ? `/query/fields?scope=${address.scope}` : "/traces/fields",
      { signal: controller.signal },
    )
      .then((r) => setFields(catalogueOf(r)))
      .catch(() => undefined);
    return () => controller.abort();
  }, [full, address.scope]);
  useEffect(() => store("traces.facets", extraFacets), [extraFacets]);
  // The query searches captured content (the facets read says so).
  const hasTextTerm = !!facets?.text_search;
  // Auto-refresh is suspended while Content is on: every preview is an
  // audited read of a record, and a timer must not write audit rows.
  useEffect(() => {
    // The same holds for a text search: each one is an audited read.
    if (!refresh || content || hasTextTerm) return;
    const id = window.setInterval(() => setTick((n) => n + 1), refresh * 1000);
    return () => window.clearInterval(id);
  }, [refresh, content, hasTextTerm]);
  // A list read that is no longer the current one (the question changed
  // while it was in flight) is dropped.
  const generation = useRef(0);

  const params = useCallback(
    (range: { from: string; to: string }) => {
      const p = new URLSearchParams({
        scope: address.scope,
        from: range.from,
        to: range.to,
      });
      if (address.q) p.set("q", address.q);
      // The gateway's own calls are left out by a separate filter: the
      // reader's query is sent as written, never rewritten.
      if (!address.internal && !namesOrigin(address.q))
        p.set("internal", "false");
      return p;
    },
    [address.scope, address.q, address.internal],
  );

  // The first page and the facets, whenever the question changes.
  useEffect(() => {
    if (detail) return;
    const controller = new AbortController();
    const range =
      address.range === "custom" && address.from && address.to
        ? { from: address.from, to: address.to }
        : presetRange(address.range);
    rangeRef.current = range;
    generation.current++;
    setLoading(true);
    setError("");
    const p = params(range);
    const list = new URLSearchParams(p);
    list.set("lens", address.lens);
    list.set("limit", "50");
    if (content) list.set("content", "true");
    api<ListPage>(`/traces?${list}`, { signal: controller.signal })
      .then((r) => {
        setPage(r);
        setRows(r.data ?? []);
        // A refresh keeps the selection of the rows still listed.
        const keys = new Set((r.data ?? []).map(rowKey));
        setSelected((prev) => new Set([...prev].filter((k) => keys.has(k))));
        setCursor((i) => (i < (r.data ?? []).length ? i : -1));
      })
      .catch((e: Error) => {
        if (controller.signal.aborted) return;
        setError(e.message);
        setRows([]);
        setPage(null);
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    setQuestion(p.toString());
    const f = new URLSearchParams(p);
    f.set("histogram", "true");
    f.set("stats", "true");
    api<FacetsView>(`/traces/facets?${f}`, { signal: controller.signal })
      .then(setFacets)
      .catch(() => {
        if (!controller.signal.aborted) setFacets(null);
      });
    // The facets the reader added: one read each, of the same question.
    setExtraValues({});
    if (full)
      for (const field of extraFacets) {
        const one = new URLSearchParams(p);
        one.set("field", field);
        api<FacetsView>(`/traces/facets?${one}`, { signal: controller.signal })
          .then((r) =>
            setExtraValues((v) => ({ ...v, [field]: r.facets[field] ?? [] })),
          )
          .catch(() => undefined);
      }
    return () => controller.abort();
  }, [address, content, tick, detail, params, full, extraFacets]);

  const loadMore = async () => {
    if (!page?.next_cursor || loading) return;
    const asked = generation.current;
    setLoading(true);
    try {
      const list = params(rangeRef.current);
      list.set("lens", address.lens);
      list.set("limit", "50");
      list.set("cursor", page.next_cursor);
      if (content) list.set("content", "true");
      const r = await api<ListPage>(`/traces?${list}`);
      if (asked !== generation.current) return;
      setRows((prev) => [...prev, ...(r.data ?? [])]);
      setPage({ ...r, cards: page.cards });
    } catch (e) {
      if (asked === generation.current) setError((e as Error).message);
    } finally {
      if (asked === generation.current) setLoading(false);
    }
  };

  const setQuery = (q: string) => setAddress((a) => ({ ...a, q }));
  // An organization administrator still reads the traces of a team that
  // left the organization, so the explorer offers a team to narrow to. The
  // choice is the query's team: term, so the bar, the address and a saved
  // view all carry it; every other session has no selector.
  const formerTeams = config.former_teams || [];
  const teamChoices = [
    ...(config.viewer_team_ids || []),
    ...formerTeams.map((t) => t.id),
  ];
  const teamTerm = termValue(address.q, "team");
  const chooseTeam = (team: string) =>
    // Adding replaces the term in place; "All teams" removes it.
    setQuery(toggleTerm(address.q, "team", team || teamTerm));
  // Ready-made questions: the slow one is the slowest twentieth of the
  // rows on screen when their figures are known.
  const p95 = facets?.stats?.duration_p95_us;
  const slow = p95 && p95 >= 1000 ? `${Math.round(p95 / 1000)}ms` : "2s";
  const presets: ViewPreset[] = [
    { name: "Errors", query: "status:error", hint: "With a span in error" },
    {
      name: "Slow",
      query: `duration>=${slow}`,
      hint: p95 ? "At or above the p95 of these rows" : "Longer than 2 s",
    },
    ...(page?.valuation_shown
      ? [{ name: "Costly", query: "cost>=0.01", hint: "One cent or more" }]
      : []),
    {
      name: "Fell back",
      query: "fell_back:true",
      hint: "Moved to another target",
    },
    {
      name: "Guardrail flagged",
      query: "guardrail.flagged:true",
      hint: "Flagged, masked or blocked",
    },
    ...(page?.evaluations_shown
      ? [
          {
            name: "Failed evaluations",
            query: "evaluation.any.assessment:fail",
            hint: "A result judged fail",
          },
        ]
      : []),
  ];
  // Suggestions from the rows on screen, for an empty bar: a frequent
  // value of each default facet, the slow tail, a failing evaluator, and
  // a tag in use.
  const suggestions: Completion[] = !full
    ? []
    : [
        ...["status", "model", "origin"].flatMap((f) =>
          (facets?.facets[f] ?? [])
            .filter((v) => v.value && !(f === "status" && v.value === "ok"))
            .slice(0, 1)
            .map((v) => ({
              label: `${f}:${v.value}`,
              insert: `${f}:${quoteValue(v.value)} `,
              help: `${v.count.toLocaleString()} of these rows`,
            })),
        ),
        ...(p95
          ? [
              {
                label: `duration>=${slow}`,
                insert: `duration>=${slow} `,
                help: "The slowest twentieth of these rows",
              },
            ]
          : []),
        ...(facets?.evaluators ?? [])
          .filter((c) => c.fail > 0)
          .slice(0, 2)
          .map((c) => ({
            label: `evaluation.${c.name}.assessment:fail`,
            insert: `evaluation.${c.name}.assessment:fail `,
            help: `${c.fail.toLocaleString()} failed results in the time range`,
          })),
        ...tagSuggestions,
      ];
  // The tags in use, read when the bar is first focused in a time range:
  // the most frequent tag name of the range's spans and its top value.
  const loadTagSuggestions = () => {
    const range = rangeRef.current;
    const key = `${range.from}|${range.to}`;
    if (!full || !range.from || tagsAsked.current === key) return;
    tagsAsked.current = key;
    const base = new URLSearchParams({
      scope: "spans",
      from: range.from,
      to: range.to,
    });
    const names = new URLSearchParams(base);
    names.set("field", "tag");
    api<FacetsView>(`/traces/facets?${names}`)
      .then(async (r) => {
        const out: Completion[] = [];
        for (const name of (r.facets.tag ?? []).slice(0, 2)) {
          const values = new URLSearchParams(base);
          values.set("field", `tag.${name.value}`);
          const v = await api<FacetsView>(`/traces/facets?${values}`);
          const top = (v.facets[`tag.${name.value}`] ?? [])[0];
          if (top)
            out.push({
              label: `tag.${name.value}:${top.value}`,
              insert: `tag.${name.value}:${quoteValue(top.value)} `,
              help: `${top.count.toLocaleString()} spans in the time range`,
            });
        }
        setTagSuggestions(out);
      })
      .catch(() => undefined);
  };
  // What a saved view keeps of this screen.
  const viewDefinition: ViewDefinition = {
    schema: 1,
    scope: address.scope,
    query: address.q,
    range: address.range,
    ...(address.range === "custom" && address.from && address.to
      ? { from: address.from, to: address.to }
      : {}),
    lens: address.lens,
    ...(address.internal ? { internal: true } : {}),
    columns,
    ...(extraFacets.length ? { facets: extraFacets } : {}),
    ...(chart
      ? {
          chart: {
            metric: chartChoice.metric,
            by: chartChoice.by || "none",
            form: chartChoice.view,
          },
        }
      : {}),
  };
  const terms = splitTerms(address.q);
  const shownColumns = columnDefs.filter(
    (c) =>
      c.scopes.includes(address.scope) &&
      columns.includes(c.id) &&
      (c.id !== "cost" || page?.valuation_shown !== false),
  );
  const has = (id: string) => shownColumns.some((c) => c.id === id);
  // In a lens, one column per evaluator or label seen on the page.
  const lensNames = useMemo(() => {
    if (address.lens === "overview") return [];
    const names: string[] = [];
    for (const r of rows)
      for (const e of r.evaluations?.results ?? [])
        if (
          isFeedbackSource(e.source) === (address.lens === "feedback") &&
          !names.includes(e.name)
        )
          names.push(e.name);
    return names.slice(0, 6);
  }, [rows, address.lens]);

  const openRow = (i: number) => {
    const r = rows[i];
    if (!r) return;
    setCursor(i);
    setOpen({ traceID: r.trace_id, spanID: r.span_id ?? r.root_span_id });
  };
  const step = (d: number) => {
    const next = Math.min(rows.length - 1, Math.max(0, cursor + d));
    if (open) openRow(next);
    else setCursor(next);
  };
  const chosen = rows.filter((r) => selected.has(rowKey(r)));
  // The export is the selection or, with none, every row of the query:
  // the pages not yet listed are read first, up to exportLimit rows.
  const [exporting, setExporting] = useState(false);
  const exportRows = async (format: "json" | "jsonl" | "csv") => {
    let list = chosen.length ? chosen : rows;
    if (!chosen.length && page?.has_more && page.next_cursor) {
      setExporting(true);
      try {
        let cursor: string | undefined = page.next_cursor;
        const all = [...rows];
        while (cursor && all.length < exportLimit) {
          const more = params(rangeRef.current);
          more.set("limit", "200");
          more.set("cursor", cursor);
          const r: ListPage = await api<ListPage>("/traces?" + more);
          all.push(...(r.data ?? []));
          cursor = r.has_more ? r.next_cursor : undefined;
        }
        list = all.slice(0, exportLimit);
        if (cursor)
          setNotice(
            "The export holds the first " +
              exportLimit.toLocaleString() +
              " rows of the query; narrow it to export the rest.",
          );
      } catch (e) {
        setError((e as Error).message);
        return;
      } finally {
        setExporting(false);
      }
    }
    const flat = list.map((r) => ({
      time: r.first_at ?? r.started_at,
      trace_id: r.trace_id,
      span_id: r.span_id ?? "",
      team_id: r.team_id,
      name: r.root_name ?? r.name ?? "",
      kind: r.kind ?? "trace",
      status: r.status ?? ((r.errors ?? 0) > 0 ? "error" : "ok"),
      duration_us: r.duration_us,
      cost_usd: r.cost_usd ?? "",
      cost_state: r.cost_state ?? "",
      input_tokens: r.input_tokens ?? "",
      output_tokens: r.output_tokens ?? "",
      models: (r.models ?? (r.model ? [r.model] : [])).join(" "),
      request_id: r.root_request_id ?? r.request_id ?? "",
      session_id: r.session_id ?? "",
      end_user: r.end_user ?? "",
      origin: r.origin ?? "",
      failed_evaluations: r.evaluations?.failed ?? 0,
      passed_evaluations: r.evaluations?.passed ?? 0,
    }));
    if (format === "json")
      download(
        `${address.scope}.json`,
        "application/json",
        JSON.stringify(flat, null, 2),
      );
    else if (format === "jsonl")
      download(
        `${address.scope}.jsonl`,
        "application/x-ndjson",
        flat.map((row) => JSON.stringify(row)).join("\n") + "\n",
      );
    else {
      const keys = Object.keys(flat[0] ?? { trace_id: "" });
      download(
        `${address.scope}.csv`,
        "text/csv",
        [
          keys.join(","),
          ...flat.map((row) =>
            keys
              .map((k) => csvCell((row as Record<string, unknown>)[k]))
              .join(","),
          ),
        ].join("\n"),
      );
    }
  };

  if (detail)
    return (
      <TraceDetail
        // A navigation to another address of the same trace (a pasted link,
        // Back) opens that span, view and tab; the detail's own selection
        // changes replace the address without a navigation.
        key={`${detail.traceID}:${detail.span ?? ""}:${detail.view ?? ""}:${detail.tab ?? ""}`}
        config={config}
        csrf={csrf}
        traceID={detail.traceID}
        focusSpanID={detail.span}
        initialView={detail.view as DetailView | undefined}
        initialTab={detail.tab as DetailTab | undefined}
        mode="page"
        onClose={() => {
          window.location.hash = "#/traces";
        }}
        onOpenRequest={onOpenRequest}
        onOpenTrace={(traceID, span) => {
          window.location.hash = detailHref({ traceID, span });
        }}
        onOpenEvaluators={onOpenEvaluators}
        onOpenPage={onOpenPage}
        onFilter={(q) => {
          setQuery(q);
          window.location.hash = `#/traces?q=${encodeURIComponent(q)}`;
        }}
        onAddress={(a) => {
          const next = detailHref(a);
          if (window.location.hash !== next)
            window.history.replaceState(null, "", next);
        }}
      />
    );

  const facetRail = (
    <FacetRail
      scope={address.scope}
      facets={facets}
      query={address.q}
      onToggle={(field, value) => setQuery(toggleTerm(address.q, field, value))}
      onQuery={setQuery}
      extra={full ? extraFacets : []}
      extraValues={extraValues}
      choices={
        full
          ? (fields?.fields ?? [])
              .filter(
                (f) =>
                  f.scopes.includes(address.scope) &&
                  ["text", "enum", "bool"].includes(f.type),
              )
              .map((f) => f.name)
          : []
      }
      onExtra={setExtraFacets}
    />
  );
  // Cost is a metric only for a reader who sees cost.
  const chartMetrics = ["count", "errors", "duration", "tokens"].concat(
    page?.valuation_shown ? ["cost"] : [],
  );
  const bars = facets?.histogram ?? [];
  const peak = Math.max(1, ...bars.map((b) => b.ok + b.errors));

  return (
    <div
      className="traces-page"
      onKeyDown={(e) => {
        const t = e.target as HTMLElement;
        if (["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName) || open) return;
        if (e.key === "j") step(1);
        else if (e.key === "k") step(-1);
        else if (e.key === "Enter" && cursor >= 0 && t.tagName !== "BUTTON")
          openRow(cursor);
      }}
    >
      <TracesHeading />
      <div className="traces-head" data-records-filter>
        <ScopeTabs
          config={config}
          scope={address.scope}
          onScope={(s) => setAddress((a) => ({ ...a, scope: s }))}
        />
        <div
          className="traces-lenses"
          role="tablist"
          aria-label="Lens"
          onKeyDown={tabKeys}
        >
          {(["overview", "evaluations", "feedback"] as Lens[]).map((l) => (
            <button
              key={l}
              type="button"
              role="tab"
              aria-selected={address.lens === l}
              onClick={() => setAddress((a) => ({ ...a, lens: l }))}
            >
              {l[0].toUpperCase() + l.slice(1)}
            </button>
          ))}
        </div>
        {full && (
          <SavedViewsMenu
            config={config}
            csrf={csrf}
            surface="traces"
            current={viewDefinition}
            applyDefault={arrivedBare.current}
            linkBase="#/traces"
            presets={presets}
            onPreset={(p) => setQuery(p.query)}
            onApply={(view) => {
              const d = view.definition;
              setAddress((a) => ({
                ...a,
                scope: d.scope === "spans" ? "spans" : "traces",
                lens: (d.lens as Lens) || "overview",
                q: d.query,
                range: d.range,
                from: d.from ?? "",
                to: d.to ?? "",
                internal: !!d.internal,
              }));
              if (d.columns?.length) setColumns(d.columns);
              setExtraFacets(d.facets ?? []);
              if (d.chart)
                setChartChoice({
                  metric: d.chart.metric,
                  by: d.chart.by,
                  view: d.chart.form === "top" ? "top" : "time",
                });
            }}
          />
        )}
        <div className="traces-range">
          {formerTeams.length > 0 && (
            <select
              aria-label="Team"
              value={teamTerm}
              onChange={(e) => chooseTeam(e.target.value)}
            >
              <option value="">All teams</option>
              {(config.viewer_team_ids || []).map((id) => (
                <option key={id} value={id}>
                  {id}
                </option>
              ))}
              {teamTerm && !teamChoices.includes(teamTerm) && (
                <option value={teamTerm}>{teamTerm}</option>
              )}
              <FormerTeamOptions config={config} />
            </select>
          )}
          <select
            aria-label="Time range"
            value={address.range}
            onChange={(e) => {
              const range = e.target.value;
              setAddress((a) =>
                range === "custom"
                  ? {
                      ...a,
                      range,
                      from: a.from || rangeRef.current.from,
                      to: a.to || rangeRef.current.to,
                    }
                  : { ...a, range },
              );
            }}
          >
            {rangePresets.map((p) => (
              <option key={p.id} value={p.id}>
                {p.label}
              </option>
            ))}
            <option value="custom">Custom range</option>
          </select>
          {address.range === "custom" && (
            <>
              <input
                type="datetime-local"
                aria-label="From"
                value={toLocalInput(address.from)}
                onChange={(e) => {
                  const d = new Date(e.target.value);
                  if (!Number.isNaN(d.getTime()))
                    setAddress((a) => ({ ...a, from: d.toISOString() }));
                }}
              />
              <input
                type="datetime-local"
                aria-label="To"
                value={toLocalInput(address.to)}
                onChange={(e) => {
                  const d = new Date(e.target.value);
                  if (!Number.isNaN(d.getTime()))
                    setAddress((a) => ({ ...a, to: d.toISOString() }));
                }}
              />
            </>
          )}
          <select
            aria-label="Auto-refresh"
            disabled={content || hasTextTerm}
            title={
              content
                ? "Suspended while Content is on: each preview is an audited read"
                : hasTextTerm
                  ? "Suspended while the query searches text: each search is an audited read"
                  : undefined
            }
            value={refresh}
            onChange={(e) => setRefresh(Number(e.target.value))}
          >
            <option value={0}>Refresh: off</option>
            <option value={10}>Every 10 s</option>
            <option value={30}>Every 30 s</option>
            <option value={60}>Every minute</option>
          </select>
          <button
            type="button"
            className="icon-button"
            aria-label="Refresh"
            title="Refresh"
            onClick={() => setTick((n) => n + 1)}
          >
            <RefreshCw size={15} />
          </button>
          {featureAvailable(config, "failure_insights") &&
            featureAvailable(config, "usage_valuation") &&
            can(config, "analytics:read") &&
            can(config, "logs:read") && (
              <a
                className="identity-link"
                href={insightsHref(
                  address.range === "custom" && address.from && address.to
                    ? { from: address.from, to: address.to }
                    : presetRange(address.range),
                )}
              >
                Failure insights
              </a>
            )}
        </div>
      </div>
      <QueryBar
        scope={address.scope}
        value={address.q}
        onRun={setQuery}
        catalogue={fields}
        full={full}
        csrf={csrf}
        placeholder={
          full
            ? "status:error (model:chat* OR fell_back:true) -origin:evaluation"
            : "status:error model:chat* duration>2s"
        }
        suggestions={suggestions}
        onFocusBar={loadTagSuggestions}
      >
        {full && onCreateAlert && address.scope === "spans" && address.q && (
          <button
            type="button"
            className="identity-button"
            title="Open a new scheduled alert rule that counts the spans this query matches"
            onClick={() =>
              onCreateAlert({
                signal: "spans",
                // The reader's query as written: a rule filters on origin
                // itself when it should leave the gateway's calls out.
                query: address.q,
              })
            }
          >
            Create alert rule
          </button>
        )}
        {full &&
          address.q &&
          !!config.features.review_automations &&
          can(config, "review_queues:manage") && (
            <button
              type="button"
              className="identity-button"
              title="Open a new automation that sends what this query matches from now on to a review queue or a dataset"
              onClick={() => {
                window.location.hash = automateLink(address.q, address.scope);
              }}
            >
              Automate this query
            </button>
          )}
        <button
          type="button"
          className="identity-button traces-filters-button"
          onClick={() => setFiltersOpen(true)}
        >
          <Filter size={14} /> Filters ({terms.length})
        </button>
      </QueryBar>
      {error && (
        <div className="journey-error" role="alert">
          {error}
        </div>
      )}
      {facets?.text_search && (
        <p className="drawer-intro" role="note">
          Text search read the newest{" "}
          {facets.text_search.scanned.toLocaleString()} captured records of the
          time range you may read
          {facets.text_search.truncated
            ? `; older ones were not read (the bound is ${facets.text_search.limit.toLocaleString()}). Shorten the time range to search them.`
            : "."}
        </p>
      )}
      {page?.evaluation_filter_truncated && (
        <p className="drawer-intro" role="note">
          The evaluation filter matched more traces than one query holds; the
          2,000 most recently judged are used. Shorten the time range to see the
          rest.
        </p>
      )}
      {page?.evaluations_truncated && (
        <p className="drawer-intro" role="note">
          These rows have more evaluation results than one page reads; the
          badges count the newest 1,000. Open a trace for all of its results.
        </p>
      )}
      <div className="traces-body">
        <aside
          className="traces-rail"
          aria-label="Facets"
          data-layout-panel
          data-records-filter
        >
          {facetRail}
        </aside>
        <div className="traces-main" data-layout-panel>
          {address.lens !== "overview" && (
            <div
              className="traces-cards"
              data-records-filter
              aria-label={
                address.lens === "feedback" ? "Feedback labels" : "Evaluators"
              }
            >
              {(page?.cards ?? []).map((c) => {
                const counted = c.pass + c.fail;
                return (
                  <button
                    key={`${c.name}:${c.source}`}
                    type="button"
                    className="traces-card"
                    title="Filter to the traces this judged"
                    onClick={() =>
                      setQuery(
                        toggleTerm(
                          address.q,
                          `${address.lens === "feedback" ? "feedback" : "evaluation"}.${c.name}`,
                          "*",
                        ).replace('"*"', "*"),
                      )
                    }
                  >
                    <strong>{c.name}</strong>
                    <span className="traces-card-rate">
                      {counted
                        ? `${Math.round((c.pass / counted) * 100)}% pass`
                        : c.mean !== undefined
                          ? `mean ${Number(c.mean.toFixed(2))}`
                          : `${c.total} results`}
                    </span>
                    <span className="traces-card-bar" aria-hidden="true">
                      <span
                        className="is-pass"
                        style={{
                          width: `${(c.pass / Math.max(1, c.total)) * 100}%`,
                        }}
                      />
                      <span
                        className="is-fail"
                        style={{
                          width: `${(c.fail / Math.max(1, c.total)) * 100}%`,
                        }}
                      />
                    </span>
                    <small>
                      {c.pass} pass · {c.fail} fail · {c.none} neutral
                      {c.labels?.length
                        ? ` · ${c.labels
                            .slice(0, 3)
                            .map((l) => `${l.value} ${l.count}`)
                            .join(", ")}`
                        : ""}
                    </small>
                  </button>
                );
              })}
              {page && !(page.cards ?? []).length && (
                <p className="drawer-intro">
                  {page.evaluations_shown
                    ? `No ${address.lens === "feedback" ? "feedback" : "evaluation result"} in this time range.`
                    : "Evaluation results are not available to you here."}
                </p>
              )}
            </div>
          )}
          <div className="traces-toolbar" data-records-filter>
            <span className="traces-count" aria-live="polite">
              {facets ? (
                <>
                  <strong>{facets.total.toLocaleString()}</strong>{" "}
                  {address.scope === "traces" ? "traces" : "spans"}
                </>
              ) : (
                "Counting…"
              )}
              {rows.length > 0 && ` · ${rows.length} listed`}
              {page
                ? ` · ${page.engine === "analytics_store" ? "analytics store" : "database"}`
                : ""}
            </span>
            {!!config.features.content_capture &&
              can(config, "content_sent:read") && (
                <label
                  className="trace-check"
                  title="Reads the first input and the answer of each listed request; every read is recorded in the audit log"
                >
                  <input
                    type="checkbox"
                    checked={content}
                    onChange={(e) => setContent(e.target.checked)}
                  />
                  Content
                </label>
              )}
            <label
              className="trace-check"
              title={
                namesOrigin(address.q)
                  ? "The query names origin, so it decides which calls are listed"
                  : "Judge calls and the gateway's helper calls (topic and comparison summaries, prompt suggestions) are hidden unless this is ticked"
              }
            >
              <input
                type="checkbox"
                checked={address.internal && !namesOrigin(address.q)}
                disabled={namesOrigin(address.q)}
                onChange={(e) =>
                  setAddress((a) => ({ ...a, internal: e.target.checked }))
                }
              />
              Internal calls
            </label>
            <label className="trace-check">
              <input
                type="checkbox"
                checked={compact}
                onChange={(e) => {
                  setCompact(e.target.checked);
                  store("traces.compact", e.target.checked);
                }}
              />
              Compact
            </label>
            <span className="traces-columns">
              <button
                type="button"
                className="identity-button"
                aria-expanded={columnsOpen}
                onClick={() => setColumnsOpen((v) => !v)}
              >
                <Columns3 size={14} /> Columns ({shownColumns.length}/
                {
                  columnDefs.filter((c) => c.scopes.includes(address.scope))
                    .length
                }
                )
              </button>
              {columnsOpen && (
                <div className="traces-columns-menu" role="group">
                  {columnDefs
                    .filter((c) => c.scopes.includes(address.scope))
                    .map((c, i, list) => (
                      <label key={c.id}>
                        {(i === 0 || list[i - 1].group !== c.group) && (
                          <span className="traces-columns-group">
                            {c.group}
                          </span>
                        )}
                        <span>
                          <input
                            type="checkbox"
                            checked={columns.includes(c.id)}
                            onChange={(e) => {
                              const next = e.target.checked
                                ? [...columns, c.id]
                                : columns.filter((x) => x !== c.id);
                              setColumns(next);
                              store("traces.columns", next);
                            }}
                          />{" "}
                          {c.label}
                        </span>
                      </label>
                    ))}
                  <button
                    type="button"
                    className="link-button"
                    onClick={() => {
                      setColumns(defaultColumns);
                      store("traces.columns", defaultColumns);
                    }}
                  >
                    Reset
                  </button>
                </div>
              )}
            </span>
            {/* One Export menu instead of three buttons. */}
            <RowMenu
              label="Export traces"
              buttonText={exporting ? "Exporting…" : "Export"}
            >
              <button
                type="button"
                className="identity-link"
                disabled={!rows.length}
                onClick={() => exportRows("csv")}
              >
                CSV
              </button>
              <button
                type="button"
                className="identity-link"
                disabled={!rows.length || exporting}
                onClick={() => exportRows("json")}
              >
                JSON
              </button>
              <button
                type="button"
                className="identity-link"
                disabled={!rows.length || exporting}
                title="One JSON object per line"
                onClick={() => exportRows("jsonl")}
              >
                JSONL
              </button>
            </RowMenu>
          </div>
          {chosen.length > 0 && (
            <div
              className="traces-bulk"
              data-records-filter
              role="toolbar"
              aria-label="Selection"
            >
              <strong>{chosen.length} selected</strong>
              {featureAvailable(config, "evals") &&
                can(config, "evals:manage") && (
                  <>
                    <button
                      type="button"
                      className="identity-button"
                      onClick={() => setBulk("dataset")}
                    >
                      Add to dataset
                    </button>
                    <button
                      type="button"
                      className="identity-button"
                      onClick={() => setBulk("queue")}
                    >
                      Add to review queue
                    </button>
                  </>
                )}
              {featureAvailable(config, "code_evaluators") &&
                can(config, "evaluators:publish") && (
                  <button
                    type="button"
                    className="identity-button"
                    disabled={new Set(chosen.map((r) => r.team_id)).size !== 1}
                    title={
                      new Set(chosen.map((r) => r.team_id)).size !== 1
                        ? "Choose traces of one team to evaluate them"
                        : undefined
                    }
                    onClick={() => setEvaluating(true)}
                  >
                    Evaluate
                  </button>
                )}
              <button
                type="button"
                className="identity-button"
                onClick={() => exportRows("json")}
              >
                Export selection
              </button>
              <button
                type="button"
                className="link-button"
                onClick={() => setSelected(new Set())}
              >
                Clear selection
              </button>
            </div>
          )}
          {notice && (
            <p className="span-content-note" role="status">
              {notice}
            </p>
          )}
          <div className="traces-table-wrap" data-records>
            <div
              className={`traces-table${compact ? " is-compact" : ""}`}
              role="table"
              aria-label={address.scope === "traces" ? "Traces" : "Spans"}
              aria-busy={loading}
              tabIndex={0}
            >
              <div className="traces-tr traces-th" role="row">
                <span role="columnheader" className="traces-td-check">
                  <input
                    type="checkbox"
                    aria-label="Select all listed"
                    checked={rows.length > 0 && selected.size === rows.length}
                    onChange={(e) =>
                      setSelected(
                        e.target.checked
                          ? new Set(rows.map(rowKey))
                          : new Set(),
                      )
                    }
                  />
                </span>
                <span role="columnheader" className="traces-td-time">
                  Time
                </span>
                <span role="columnheader" className="traces-td-name">
                  {address.scope === "traces" ? "Trace" : "Span"}
                </span>
                {shownColumns.map((c) => (
                  <span
                    key={c.id}
                    role="columnheader"
                    className={`traces-td-${c.id}`}
                  >
                    {c.label}
                  </span>
                ))}
                {lensNames.map((n) => (
                  <span key={n} role="columnheader" className="traces-td-lens">
                    {n}
                  </span>
                ))}
              </div>
              {rows.map((r, i) => {
                const at = r.first_at ?? r.started_at ?? "";
                const failed = (r.errors ?? 0) > 0 || r.status === "error";
                const name = r.root_name ?? r.name ?? "";
                const ev = r.evaluations;
                return (
                  <div
                    key={rowKey(r)}
                    role="row"
                    className={`traces-tr${i === cursor ? " is-cursor" : ""}${failed ? " is-error" : ""}`}
                    data-trace-id={r.trace_id}
                    onClick={() => openRow(i)}
                  >
                    <span
                      role="cell"
                      className="traces-td-check"
                      onClick={(e) => e.stopPropagation()}
                    >
                      <input
                        type="checkbox"
                        aria-label={`Select ${name}`}
                        checked={selected.has(rowKey(r))}
                        onChange={(e) => {
                          const next = new Set(selected);
                          if (e.target.checked) next.add(rowKey(r));
                          else next.delete(rowKey(r));
                          setSelected(next);
                        }}
                      />
                    </span>
                    <span role="cell" className="traces-td-time">
                      <time dateTime={at} title={utcTitle(at)}>
                        {localTime(at)}
                      </time>
                    </span>
                    <span role="cell" className="traces-td-name">
                      <button
                        type="button"
                        className="traces-open"
                        onClick={(e) => {
                          e.stopPropagation();
                          openRow(i);
                        }}
                      >
                        {r.kind && (
                          <span className={`trace-kind trace-kind-${r.kind}`}>
                            <span
                              className={`trace-legend-swatch trace-kind-fill-${r.kind}`}
                              aria-hidden="true"
                            />
                            {kindLabels[r.kind] ?? r.kind}
                          </span>
                        )}
                        {name || r.trace_id}
                      </button>
                      {!!r.comments && (
                        <span
                          className="traces-comments"
                          title={`${r.comments} comment${r.comments === 1 ? "" : "s"} on this request`}
                        >
                          <MessageSquare size={12} aria-hidden="true" />
                          {r.comments}
                          <span className="sr-only">
                            {r.comments === 1 ? " comment" : " comments"}
                          </span>
                        </span>
                      )}
                      {r.content?.state === "shown" ? (
                        <span className="traces-content">
                          <span>
                            <b>In</b> {r.content.input || "—"}
                          </span>
                          <span>
                            <b>Out</b> {r.content.output || "—"}
                          </span>
                        </span>
                      ) : (
                        <span className="traces-sub">
                          {r.content?.state === "withheld"
                            ? "Content captured; not shown with your permissions"
                            : [
                                r.models?.join(", ") || r.model,
                                r.root_request_id ?? r.request_id,
                              ]
                                .filter(Boolean)
                                .join(" · ")}
                        </span>
                      )}
                    </span>
                    {has("status") && (
                      <span
                        role="cell"
                        className="traces-td-status"
                        data-label="Status"
                      >
                        <span className={failed ? "trace-error" : "trace-ok"}>
                          {failed ? "Error" : "OK"}
                        </span>
                        {r.http_status ? ` ${r.http_status}` : ""}
                      </span>
                    )}
                    {has("duration") && (
                      <span
                        role="cell"
                        className="traces-td-duration"
                        data-label="Duration"
                      >
                        {formatMicros(r.duration_us)}
                      </span>
                    )}
                    {has("cost") && (
                      <span
                        role="cell"
                        className="traces-td-cost"
                        data-label="Cost"
                      >
                        {r.cost_usd !== undefined
                          ? formatUSD(r.cost_usd)
                          : r.cost_state === "unknown"
                            ? "unknown"
                            : "—"}
                        {r.cost_state === "estimated" && (
                          <small>Estimated</small>
                        )}
                        {r.cost_state === "partial" && (
                          <span
                            className="trace-partial"
                            title="Some provider attempts have no known price"
                          >
                            partial
                          </span>
                        )}
                      </span>
                    )}
                    {has("tokens") && (
                      <span
                        role="cell"
                        className="traces-td-tokens"
                        data-label="Tokens"
                      >
                        {r.input_tokens === undefined &&
                        r.output_tokens === undefined
                          ? "—"
                          : `${r.input_tokens ?? "?"} / ${r.output_tokens ?? "?"}`}
                      </span>
                    )}
                    {has("facts") && (
                      <span
                        role="cell"
                        className="traces-td-facts"
                        data-label="Gateway facts"
                      >
                        {r.fell_back && (
                          <span className="trace-chip">Fell back</span>
                        )}
                        {!!r.cache_hits && (
                          <span className="trace-chip">Cache hit</span>
                        )}
                        {!!r.guardrail_flags && (
                          <span className="trace-chip">Guardrail</span>
                        )}
                        {!r.fell_back && !r.cache_hits && !r.guardrail_flags
                          ? "—"
                          : ""}
                      </span>
                    )}
                    {has("models") && (
                      <span
                        role="cell"
                        className="traces-td-models"
                        data-label="Model"
                      >
                        {(r.models ?? (r.model ? [r.model] : [])).map((m) => (
                          <span key={m} className="trace-chip trace-chip-model">
                            {m}
                          </span>
                        ))}
                      </span>
                    )}
                    {has("counts") && (
                      <span
                        role="cell"
                        className="traces-td-counts"
                        data-label="Spans / calls"
                      >
                        {r.spans} spans · {r.llm_calls} model
                        {r.tool_calls ? ` · ${r.tool_calls} tool` : ""}
                      </span>
                    )}
                    {has("session") && (
                      <span
                        role="cell"
                        className="traces-td-session"
                        data-label="Session"
                      >
                        {r.session_id ? (
                          <button
                            type="button"
                            className="link-button"
                            title="Filter to this session"
                            onClick={(e) => {
                              e.stopPropagation();
                              setQuery(
                                toggleTerm(address.q, "session", r.session_id!),
                              );
                            }}
                          >
                            {r.session_id}
                          </button>
                        ) : (
                          "—"
                        )}
                      </span>
                    )}
                    {has("end_user") && (
                      <span
                        role="cell"
                        className="traces-td-end_user"
                        data-label="End user"
                      >
                        {r.end_user || "—"}
                      </span>
                    )}
                    {has("team") && (
                      <span
                        role="cell"
                        className="traces-td-team"
                        data-label="Team"
                      >
                        <Identifier value={r.team_id} max={14} copy={false} />
                      </span>
                    )}
                    {has("origin") && (
                      <span
                        role="cell"
                        className="traces-td-origin"
                        data-label="Origin"
                      >
                        {r.origin}
                      </span>
                    )}
                    {has("evaluations") && (
                      <span
                        role="cell"
                        className={`traces-td-evaluations${ev ? "" : " is-empty"}`}
                        data-label="Evaluations"
                        onClick={(e) => e.stopPropagation()}
                      >
                        {ev ? (
                          <details className="traces-evals">
                            <summary
                              className={
                                ev.failed
                                  ? "is-fail"
                                  : ev.errors
                                    ? "is-error"
                                    : "is-pass"
                              }
                            >
                              {ev.failed
                                ? `${ev.failed} failed`
                                : `${ev.results.length + (ev.more ?? 0)} result${ev.results.length + (ev.more ?? 0) === 1 ? "" : "s"}`}
                            </summary>
                            <ul>
                              {ev.results.map((x) => (
                                <li key={x.id} className={resultClass(x)}>
                                  {x.name}: {resultText(x)}
                                </li>
                              ))}
                              {ev.more ? <li>+{ev.more} more</li> : null}
                            </ul>
                          </details>
                        ) : (
                          "—"
                        )}
                      </span>
                    )}
                    {has("ids") && (
                      <span
                        role="cell"
                        className="traces-td-ids"
                        data-label="Trace ID"
                        onClick={(e) => e.stopPropagation()}
                      >
                        <Identifier value={r.trace_id} max={14} />
                      </span>
                    )}
                    {lensNames.map((n) => {
                      const hits = (ev?.results ?? []).filter(
                        (x) => x.name === n,
                      );
                      return (
                        <span
                          key={n}
                          role="cell"
                          className="traces-td-lens"
                          data-label={n}
                        >
                          {hits.length
                            ? hits.map((x) => (
                                <span
                                  key={x.id}
                                  className={`traces-lens-value ${resultClass(x)}`}
                                  title={
                                    x.name +
                                    ", on the " +
                                    (x.scope || "request")
                                  }
                                >
                                  {resultText(x)}
                                </span>
                              ))
                            : "—"}
                        </span>
                      );
                    })}
                  </div>
                );
              })}
            </div>
          </div>
          {!loading && !error && rows.length === 0 && (
            <p className="traces-empty">
              No {address.scope === "traces" ? "trace" : "span"} matches in this
              time range.
              {address.q ? " Remove a filter or widen the range." : ""}
              {!address.internal && !namesOrigin(address.q) && (
                <>
                  {" "}
                  Judge and helper calls are hidden.{" "}
                  <button
                    type="button"
                    className="link-button"
                    onClick={() =>
                      setAddress((a) => ({ ...a, internal: true }))
                    }
                  >
                    Show internal calls
                  </button>
                </>
              )}
            </p>
          )}
          {page?.has_more && (
            <button
              type="button"
              className="identity-button traces-more"
              disabled={loading}
              onClick={loadMore}
            >
              {loading ? "Loading…" : "Load more"}
            </button>
          )}
        </div>
      </div>
      <details className="feature-group">
        <summary>Query figures and chart</summary>
        <div className="traces-toolbar">
          <label className="trace-check">
            <input
              type="checkbox"
              checked={chart}
              onChange={(e) => {
                setChart(e.target.checked);
                store("traces.chart", e.target.checked);
              }}
            />
            Chart
          </label>
          {chart && (
            <ChartControls
              choice={
                chartMetrics.includes(chartChoice.metric)
                  ? chartChoice
                  : { ...chartChoice, metric: "count" }
              }
              metrics={chartMetrics}
              onChange={(next) => {
                setChartChoice(next);
                store("traces.chart.choice", next);
              }}
            />
          )}
          {chart &&
            (address.scope === "traces" || address.scope === "spans") &&
            featureAvailable(config, "custom_dashboards") &&
            can(config, "dashboards:save") && (
              <AddToDashboard
                csrf={csrf}
                widget={() => {
                  const metric = chartMetrics.includes(chartChoice.metric)
                    ? chartChoice.metric
                    : "count";
                  const by = chartChoice.by === "none" ? "" : chartChoice.by;
                  return {
                    type: "time_series",
                    title: `${metric === "count" ? (address.scope === "spans" ? "Spans" : "Traces") : metric[0].toUpperCase() + metric.slice(1)}${by ? ` by ${by}` : ""}`,
                    size: "medium",
                    source: "traces",
                    metric,
                    scope: address.scope as "traces" | "spans",
                    query: address.q,
                    chart: "bar",
                    ...(by ? { group_by: by } : {}),
                  };
                }}
              />
            )}
        </div>
        {facets?.stats && facets.stats.rows > 0 && (
          <dl className="traces-stats" aria-label="Figures of this query">
            <div>
              <dt>p50</dt>
              <dd>{formatMicros(facets.stats.duration_p50_us)}</dd>
            </div>
            <div>
              <dt>p95</dt>
              <dd>{formatMicros(facets.stats.duration_p95_us)}</dd>
            </div>
            <div>
              <dt>Errors</dt>
              <dd>{facets.stats.errors.toLocaleString()}</dd>
            </div>
            <div>
              <dt>Tokens in / out</dt>
              <dd>
                {formatTokens(facets.stats.input_tokens)} /{" "}
                {formatTokens(facets.stats.output_tokens)}
              </dd>
            </div>
            {facets.stats.cost_usd !== undefined && (
              <div>
                <dt>Cost</dt>
                <dd>{formatUSD(facets.stats.cost_usd)}</dd>
              </div>
            )}
          </dl>
        )}
        {chart && !plainChart(chartChoice) && question && (
          <TraceChart
            choice={
              chartMetrics.includes(chartChoice.metric)
                ? chartChoice
                : { ...chartChoice, metric: "count" }
            }
            question={question}
            tick={tick}
            onTerm={(field, value) =>
              setQuery(toggleTerm(address.q, field, value))
            }
          />
        )}
        {chart && plainChart(chartChoice) && bars.length > 0 && (
          <div
            className="traces-histogram"
            role="img"
            aria-label={`Count over time: ${facets?.total ?? 0} ${address.scope}, ${bars.reduce((n, b) => n + b.errors, 0)} in error`}
          >
            {bars.map((b) => (
              <span
                key={b.at}
                className="traces-histogram-bar"
                title={`${localTime(b.at)}: ${b.ok} ok, ${b.errors} error`}
              >
                <span
                  className="is-error"
                  style={{ height: `${(b.errors / peak) * 100}%` }}
                />
                <span
                  className="is-ok"
                  style={{ height: `${(b.ok / peak) * 100}%` }}
                />
              </span>
            ))}
          </div>
        )}
      </details>
      {!!config.features.evaluation_monitors &&
        can(config, "monitors:read") && (
          <MonitorsStrip version={config.version} />
        )}
      {filtersOpen && (
        <div
          className="modal-backdrop traces-sheet-backdrop"
          onClick={() => setFiltersOpen(false)}
        >
          <div
            className="traces-sheet"
            role="dialog"
            aria-label="Filters"
            onClick={(e) => e.stopPropagation()}
          >
            <header>
              <h3>Filters</h3>
              <button
                type="button"
                className="identity-button primary"
                onClick={() => setFiltersOpen(false)}
              >
                Apply
              </button>
            </header>
            {facetRail}
          </div>
        </div>
      )}
      {evaluating && chosen.length > 0 && (
        <EvaluateDialog
          team={chosen[0].team_id}
          csrf={csrf}
          targets={runTargetsOf(
            chosen.map((r) => ({
              trace_id: r.trace_id ?? "",
              span_id: address.scope === "spans" ? r.span_id : undefined,
            })),
          )}
          onClose={() => setEvaluating(false)}
          onOpenEvaluator={(id) => {
            setEvaluating(false);
            window.location.hash = `#/evals/evaluators/${encodeURIComponent(id)}?tab=runs`;
          }}
        />
      )}
      {bulk && (
        <BulkDialog
          kind={bulk}
          csrf={csrf}
          reviewV2={!!config?.features.review_multi_annotator}
          spanItems={!!config && featureAvailable(config, "experiment_traces")}
          rows={chosen}
          onClose={(message) => {
            setBulk("");
            if (message) setNotice(message);
          }}
        />
      )}
      {open && (
        <TraceDetail
          key={open.traceID}
          config={config}
          csrf={csrf}
          traceID={open.traceID}
          focusSpanID={open.spanID}
          mode="drawer"
          onClose={() => setOpen(null)}
          onOpenRequest={
            onOpenRequest
              ? (id) => {
                  setOpen(null);
                  onOpenRequest(id);
                }
              : undefined
          }
          onOpenTrace={(traceID, spanID) => setOpen({ traceID, spanID })}
          onOpenEvaluators={onOpenEvaluators}
          onOpenPage={onOpenPage}
          onFilter={(q) => {
            setOpen(null);
            setQuery(q);
          }}
          onPrev={cursor > 0 ? () => step(-1) : undefined}
          onNext={cursor < rows.length - 1 ? () => step(1) : undefined}
        />
      )}
    </div>
  );
}

function FacetRail({
  scope,
  facets,
  query,
  onToggle,
  onQuery,
  extra,
  extraValues,
  choices,
  onExtra,
}: {
  scope: Scope;
  facets: FacetsView | null;
  query: string;
  onToggle: (field: string, value: string) => void;
  onQuery: (q: string) => void;
  // Facets the reader added (trace_query), their counts, and the fields
  // one may still add.
  extra: string[];
  extraValues: Record<string, { value: string; count: number }[]>;
  choices: string[];
  onExtra: (fields: string[]) => void;
}) {
  const [more, setMore] = useState<Set<string>>(new Set());
  const [tagName, setTagName] = useState("");
  if (!facets) return <p className="drawer-intro">Loading facets…</p>;
  // A tag is counted where tags are: on spans.
  const tagsHere = choices.length > 0 && scope === "spans";
  const added = extra.filter(
    (f) =>
      (choices.includes(f) || (tagsHere && f.startsWith("tag."))) &&
      !facets.fields.includes(f),
  );
  const order = [
    ...facets.fields.filter((f) => f !== "trace.errors"),
    ...added,
  ];
  const valuesOf = (field: string) =>
    facets.facets[field] ?? extraValues[field] ?? [];
  const addable = choices.filter(
    (f) => !facets.fields.includes(f) && !extra.includes(f),
  );
  const maxErrors = facets.max?.["trace.errors"] ?? 0;
  const evaluators = (facets.evaluators ?? []).filter(
    (c) => c.source !== "feedback" && c.source !== "human",
  );
  const labels = (facets.evaluators ?? []).filter(
    (c) => c.source === "feedback" || c.source === "human",
  );
  const terms = splitTerms(query);
  // An assessment term reads results of any source, feedback included.
  const evalTerm = (name: string, value: string) =>
    `evaluation.${name}.assessment:${value}`;
  const toggleRaw = (term: string, field: string) =>
    onQuery(
      terms.includes(term)
        ? removeTerm(query, term)
        : [
            ...terms.filter((t) => !t.startsWith(field + ".assessment:")),
            term,
          ].join(" "),
    );
  return (
    <div className="facets">
      {order.map((field) => {
        const values = valuesOf(field);
        const isAdded = added.includes(field);
        if (!values.length && !isAdded) return null;
        const all = more.has(field);
        const top = Math.max(1, ...values.map((v) => v.count));
        return (
          <section
            key={field}
            className="facet"
            aria-label={facetLabels[field] ?? field}
          >
            <h4>
              {facetLabels[field] ?? field}
              {isAdded && (
                <button
                  type="button"
                  className="link-button"
                  aria-label={`Remove the ${field} facet`}
                  onClick={() => onExtra(extra.filter((f) => f !== field))}
                >
                  Remove
                </button>
              )}
            </h4>
            {isAdded && !values.length && (
              <p className="drawer-intro">No value in these rows.</p>
            )}
            <ul>
              {(all ? values : values.slice(0, 6)).map((v) => (
                <li key={v.value}>
                  <button
                    type="button"
                    aria-pressed={hasTerm(query, field, v.value)}
                    onClick={() => onToggle(field, v.value)}
                  >
                    <span
                      className="facet-bar"
                      style={{ width: `${(v.count / top) * 100}%` }}
                      aria-hidden="true"
                    />
                    <span className="facet-value" title={v.value}>
                      {facetValueLabels[field]?.[v.value] ??
                        (v.value || "(none)")}
                    </span>
                    <span className="facet-count">
                      {v.count.toLocaleString()}
                    </span>
                  </button>
                </li>
              ))}
            </ul>
            {values.length > 6 && (
              <button
                type="button"
                className="link-button"
                onClick={() =>
                  setMore((m) => {
                    const n = new Set(m);
                    if (all) n.delete(field);
                    else n.add(field);
                    return n;
                  })
                }
              >
                {all ? "Show fewer" : `Show ${values.length - 6} more`}
              </button>
            )}
          </section>
        );
      })}
      {addable.length > 0 && (
        <label className="facet-add">
          <span>Add a facet</span>
          <select
            aria-label="Add a facet"
            value=""
            onChange={(e) => {
              if (e.target.value)
                onExtra([...extra, e.target.value].slice(-12));
            }}
          >
            <option value="">Count by a field…</option>
            {addable.map((f) => (
              <option key={f} value={f}>
                {f}
              </option>
            ))}
          </select>
        </label>
      )}
      {tagsHere && (
        <form
          className="facet-add-tag"
          aria-label="Add a tag facet"
          onSubmit={(e) => {
            e.preventDefault();
            const name = tagName.trim().replace(/^tag\./, "");
            if (/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(name)) {
              const field = `tag.${name}`;
              if (!extra.includes(field)) onExtra([...extra, field].slice(-12));
              setTagName("");
            }
          }}
        >
          <input
            aria-label="Tag name"
            placeholder="Count by a tag: env"
            value={tagName}
            onChange={(e) => setTagName(e.target.value)}
          />
          <button type="submit" className="identity-button">
            Add
          </button>
        </form>
      )}
      {scope === "traces" && maxErrors > 0 && (
        <section className="facet" aria-label="Span errors in trace">
          <h4>Span errors in trace</h4>
          <ul className="facet-range">
            {[1, 2, 5]
              .filter((n) => n <= maxErrors)
              .map((n) => {
                const term = `trace.errors>=${n}`;
                return (
                  <li key={n}>
                    <button
                      type="button"
                      aria-pressed={terms.includes(term)}
                      onClick={() =>
                        onQuery(
                          terms.includes(term)
                            ? removeTerm(query, term)
                            : [
                                ...terms.filter(
                                  (t) => !t.startsWith("trace.errors"),
                                ),
                                term,
                              ].join(" "),
                        )
                      }
                    >
                      <span className="facet-value">
                        {n} or more (max {maxErrors})
                      </span>
                    </button>
                  </li>
                );
              })}
          </ul>
        </section>
      )}
      {facets.evaluators !== undefined && (
        <section className="facet" aria-label="Failed evaluations in trace">
          <h4>Failed evaluations in trace</h4>
          <ul className="facet-range">
            {[1, 2].map((n) => {
              const term = `trace.failed_evaluations>=${n}`;
              return (
                <li key={n}>
                  <button
                    type="button"
                    aria-pressed={terms.includes(term)}
                    onClick={() =>
                      onQuery(
                        terms.includes(term)
                          ? removeTerm(query, term)
                          : [
                              ...terms.filter(
                                (t) =>
                                  !t.startsWith("trace.failed_evaluations"),
                              ),
                              term,
                            ].join(" "),
                      )
                    }
                  >
                    <span className="facet-value">{n} or more</span>
                  </button>
                </li>
              );
            })}
          </ul>
        </section>
      )}
      {[
        { title: "Evaluators", list: evaluators },
        { title: "Feedback", list: labels },
      ].map(
        (group) =>
          group.list.length > 0 && (
            <section
              key={group.title}
              className="facet facet-evaluators"
              aria-label={group.title}
            >
              <h4>{group.title}</h4>
              <ul>
                {group.list.slice(0, 12).map((c) => (
                  <li key={`${c.name}:${c.source}`}>
                    <span className="facet-value" title={c.name}>
                      {c.name}
                    </span>
                    {(["pass", "fail"] as const).map((v) => {
                      const term = evalTerm(c.name, v);
                      return (
                        <button
                          key={v}
                          type="button"
                          className={`facet-eval is-${v}`}
                          aria-pressed={terms.includes(term)}
                          aria-label={`${c.name} ${v}: ${c[v]}`}
                          onClick={() =>
                            toggleRaw(term, `evaluation.${c.name}`)
                          }
                        >
                          {v} {c[v].toLocaleString()}
                        </button>
                      );
                    })}
                  </li>
                ))}
              </ul>
              <small>Results written in the time range.</small>
            </section>
          ),
      )}
    </div>
  );
}
