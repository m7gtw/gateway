import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { FormerTeamOptions } from "./formerTeams";
import { originOptions } from "./requestOrigin";
import { ReadSourceNote } from "./AnalyticsStoreStatus";
import { featureAvailable, featureAccessKey } from "./featureAccess";
import { RequestLogTable } from "./RequestLogTable";
import { SpanStorePanel } from "./SpanStorePanel";
import { OTLPIngestPanel } from "./OTLPIngestPanel";
import { SessionSummaryCard } from "./SessionSummaryCard";
import { useJudgedBy, useRequestEvaluations } from "./Evaluations";
import { AgentSessionGraph } from "./AgentSessionGraph";
import {
  defaultLogColumns,
  logColumnCatalog,
  selectedLogColumns,
  validRequestLogPage,
  type LogColumn,
} from "./logColumns";
import { inventoryAccessKey } from "./identityInventory";
import { UsageTagFields } from "./UsageTagFields";
import "./usageTags.css";
import {
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import {
  subscribeToTestCalls,
  testCalls,
  testCallLifetimeMS,
} from "./testCallHint";
import { Clock3, Download, RefreshCw, Search } from "lucide-react";
import { api, can, type Config, type Event, type LogPage } from "./api";
import { Empty, EventTable } from "./components";
import {
  buildLogQuery,
  defaultLogFilters,
  requestOrigins,
  type LogFilters,
} from "./logQuery";
import { FilterPanel } from "./FilterPanel";
import { QueryBar } from "./QueryBar";
import { SavedViewsMenu } from "./SavedViews";
import {
  catalogueOf,
  joinQuery,
  logFilterTerms,
  type QueryCatalogue,
  type ViewDefinition,
} from "./queryLanguage.ts";
import { toggleTerm } from "./traceModel.ts";

const rangeLabels: Record<LogFilters["range"], string> = {
  "15m": "Last 15 minutes",
  "1h": "Last hour",
  "24h": "Last 24 hours",
  "7d": "Last 7 days",
  "30d": "Last 30 days",
  custom: "Custom range",
};

// Period and sort order do not count: they are always set.
function activeFilterCount(filters: LogFilters) {
  return (Object.keys(defaultLogFilters) as (keyof LogFilters)[]).filter(
    (key) =>
      !["sort", "order", "range", "from", "to"].includes(key) &&
      filters[key] !== defaultLogFilters[key],
  ).length;
}

// The filters behind "More filters": everything but the six most used
// (time range, status, team, model, provider, request ID).
const moreFilterKeys: (keyof LogFilters)[] = [
  "end_user",
  "session_id",
  "origin",
  "client_ip",
  "organization",
  "project_id",
  "owner",
  "status_code",
  "principal",
  "key_id",
  "operation",
  "trace_id",
  "tags",
  "sort",
  "order",
];
function hiddenFilterCount(filters: LogFilters) {
  return moreFilterKeys.filter(
    (key) => (filters[key] || "") !== (defaultLogFilters[key] || ""),
  ).length;
}
const moreFiltersKey = "filters-more:Request log filters";

export function LogsPage({
  config,
  csrf = "",
  onSelect,
  onOpenRequest,
  onOpenTrace,
  onCreateAlert,
  seed,
}: {
  config: Config;
  csrf?: string;
  seed?: Partial<LogFilters>;
  onSelect: (event: Event) => void;
  // Opens a request's journey by ID (request_journey); absent when off.
  onOpenRequest?: (id: string) => void;
  // Opens a request's stored trace (span_store); absent when off.
  onOpenTrace?: (traceID: string) => void;
  // Opens a new alert rule on the screen's query (alert_rules); absent
  // when the session cannot manage rules.
  onCreateAlert?: (seed: { signal: "requests"; query: string }) => void;
}) {
  // Global roles filter by stored client address; team roles see
  // addresses only in the request journey, when the operator allows it.
  const clientSourceFilter =
    featureAvailable(config, "client_source_metadata") &&
    !["team_viewer", "team_admin", "user"].includes(config.admin_role);
  // A team role and an organization administrator read one team. A
  // drill-down that names one of the teams the form offers (the session's
  // teams, and for an organization administrator the teams that left) opens
  // on it. An organization administrator may name any team: the server
  // answers with what that team recorded in its organization, and nothing
  // for a team that was never there. Anything else opens on the first team,
  // as the server would.
  const listedTeam = (team?: string) =>
    !!team &&
    (config.viewer_team_ids.includes(team) ||
      (config.former_teams || []).some((t) => t.id === team));
  const organizationFilter =
    !!config.admin_organization_id || featureAvailable(config, "organizations");
  const offeredTeam = (team?: string) =>
    listedTeam(team) ||
    (!!config.admin_organization_id &&
      /^[a-z][a-z0-9_-]{1,63}$/.test(team || ""));
  const initialFilters = () => ({
    ...defaultLogFilters,
    ...seed,
    team: ["team_viewer", "team_admin", "user"].includes(config.admin_role)
      ? offeredTeam(seed?.team)
        ? (seed?.team as string)
        : config.viewer_team_ids[0] || ""
      : seed?.team || "",
  });
  const localTime = (raw: string) => {
    const date = new Date(raw);
    return Number.isFinite(date.getTime())
      ? new Date(date.getTime() - date.getTimezoneOffset() * 60000)
          .toISOString()
          .slice(0, -1)
      : raw;
  };
  const [draft, setDraft] = useState<LogFilters>(() => {
    const value = initialFilters();
    return value.range === "custom"
      ? { ...value, from: localTime(value.from), to: localTime(value.to) }
      : value;
  });
  const [active, setActive] = useState<LogFilters>(initialFilters);
  // "More filters" opens on its own when one of its filters is already set
  // (a link from another screen), and remembers the user's choice otherwise.
  const moreFiltersId = useId();
  const [moreFilters, setMoreFilters] = useState(() => {
    if (hiddenFilterCount(initialFilters()) > 0) return true;
    try {
      return window.localStorage.getItem(moreFiltersKey) === "1";
    } catch {
      return false;
    }
  });
  const hiddenActive = hiddenFilterCount(draft);
  // A folded filter set from elsewhere (a click on a session or an end user
  // in the table, a saved view, a query term) opens the group, so no filter
  // narrows the rows out of sight.
  const hiddenApplied = hiddenFilterCount(active);
  useEffect(() => {
    if (hiddenApplied > 0) setMoreFilters(true);
  }, [hiddenApplied]);
  function toggleMoreFilters() {
    const next = !moreFilters;
    setMoreFilters(next);
    try {
      if (next) window.localStorage.setItem(moreFiltersKey, "1");
      else window.localStorage.removeItem(moreFiltersKey);
    } catch {
      // Without storage, the group comes back folded on reload.
    }
  }
  // The query language on the request log (trace_query): a query
  // bar beside the form, the form's filters shown as the terms they are,
  // facet counts of a field, and saved views.
  const queryLanguage = featureAvailable(config, "trace_query");
  const [catalogue, setCatalogue] = useState<QueryCatalogue | null>(null);
  const [facetField, setFacetField] = useState("");
  const [facetValues, setFacetValues] = useState<
    { value: string; count: number }[] | null
  >(null);
  const [facetTags, setFacetTags] = useState<string[]>([]);
  const [facetError, setFacetError] = useState("");
  const [offset, setOffset] = useState(0);
  const [pageResult, setPageResult] = useState<{
    signature: string;
    page: LogPage;
  } | null>(null);
  const accessKey = inventoryAccessKey(config);
  const columnsEnabled = featureAvailable(config, "request_log_columns");
  // The span store's settings (and the OTLP ingest's, which writes to it)
  // are for global readers of the configuration.
  const spanSettings =
    featureAvailable(config, "span_store") &&
    can(config, "config:read") &&
    !["team_viewer", "team_admin", "user"].includes(config.admin_role);
  const evaluationsShown =
    featureAvailable(config, "evaluation_results") && can(config, "evals:read");
  const readable =
    featureAvailable(config, "request_logs") &&
    config.permissions.includes("logs:read");
  const [columnSelection, setColumnSelection] = useState<{
    accessKey: string;
    columns: LogColumn[];
  }>({ accessKey, columns: defaultLogColumns });
  const columns =
    columnSelection.accessKey === accessKey
      ? selectedLogColumns(
          columnSelection.columns,
          !!config.features.usage_tags,
        )
      : defaultLogColumns;
  const scopeSignature = JSON.stringify([
    accessKey,
    featureAccessKey(config),
    columnsEnabled,
    featureAvailable(config, "request_log_export"),
    featureAvailable(config, "request_logs"),
    readable,
  ]);
  const currentScope = useRef(scopeSignature);
  currentScope.current = scopeSignature;
  const exportAbort = useRef<AbortController | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [exporting, setExporting] = useState(false);
  const [exportNotice, setExportNotice] = useState("");
  const [refresh, setRefresh] = useState(0);
  const [anchor, setAnchor] = useState(() => new Date());
  const [live, setLive] = useState(false);
  const liveAvailable =
    featureAvailable(config, "request_log_live_tail") &&
    offset === 0 &&
    active.range !== "custom";
  // Live tail re-reads the first page of the applied filters every five
  // seconds while visible. It never changes filters or authorization.
  useEffect(() => {
    if (!live || !liveAvailable) return;
    const timer = window.setInterval(() => {
      if (document.visibilityState !== "visible") return;
      setAnchor(new Date());
      setRefresh((n) => n + 1);
    }, 5000);
    return () => window.clearInterval(timer);
  }, [live, liveAvailable]);
  const querySignature = JSON.stringify([
    active,
    offset,
    anchor,
    refresh,
    scopeSignature,
    config.version,
    config.features.usage_tags,
    featureAvailable(config, "request_log_status_code"),
    config.features.identity_ownership,
    config.features.end_user_tracking,
    config.features.session_tracking,
    clientSourceFilter,
  ]);
  const currentQuery = useRef(querySignature);
  currentQuery.current = querySignature;
  const page =
    pageResult?.signature === querySignature ? pageResult.page : null;
  const calls = useSyncExternalStore(subscribeToTestCalls, testCalls);
  const now = Date.now();
  const recentTestIDs = new Set(
    calls.filter(({ at }) => now - at < testCallLifetimeMS).map(({ id }) => id),
  );
  const pendingTestID = calls.find(
    ({ id }) =>
      recentTestIDs.has(id) &&
      (!active.request_id || active.request_id === id) &&
      !page?.items.some((event) => event.request_id === id),
  )?.id;
  const latestTestID = calls[0]?.id;
  const testRetries = useRef({ id: "", count: 0 });
  // A test can finish before its log row is visible. Refresh the existing
  // query briefly without moving the reader to another team or filter.
  useEffect(() => {
    if (
      !latestTestID ||
      !pendingTestID ||
      !page ||
      (live && liveAvailable) ||
      offset ||
      active.range === "custom"
    )
      return;
    if (testRetries.current.id !== latestTestID)
      testRetries.current = { id: latestTestID, count: 0 };
    if (testRetries.current.count >= 4) return;
    const timer = window.setTimeout(
      () => {
        testRetries.current.count++;
        setAnchor(new Date());
      },
      500 * 2 ** testRetries.current.count,
    );
    return () => window.clearTimeout(timer);
  }, [
    latestTestID,
    pendingTestID,
    page,
    live,
    liveAvailable,
    offset,
    active.range,
  ]);
  // The evaluation results of the requests on this page.
  const evaluations = useRequestEvaluations(
    page?.items.map((e) => e.request_id) ?? [],
    evaluationsShown,
  );
  // What the judge requests on this page judged: one read of
  // the results their judge traces produced.
  const judgedBy = useJudgedBy(
    page?.items
      .filter((e) => e.origin === "evaluation" || e.origin === "experiment")
      .map((e) => e.trace_id ?? "") ?? [],
    evaluationsShown && featureAvailable(config, "evaluation_tracing"),
  );
  // The anchor is fixed per query, so the string is stable across renders.
  function safeQuery() {
    try {
      return queryFor(0);
    } catch {
      return "";
    }
  }
  function queryFor(offset: number) {
    return buildLogQuery(
      {
        ...active,
        status_code: featureAvailable(config, "request_log_status_code")
          ? active.status_code
          : "",
        tags: config.features.usage_tags ? active.tags : "",
        organization: organizationFilter ? active.organization : "",
        owner: config.features.identity_ownership ? active.owner : "",
        end_user: config.features.end_user_tracking ? active.end_user : "",
        session_id: config.features.session_tracking ? active.session_id : "",
        client_ip: clientSourceFilter ? active.client_ip : "",
        origin: featureAvailable(config, "evaluation_tracing")
          ? active.origin
          : "",
        q: queryLanguage ? active.q : "",
      },
      offset,
      anchor,
      columnsEnabled,
    );
  }
  useEffect(() => {
    if (!queryLanguage) return;
    const controller = new AbortController();
    api<QueryCatalogue>("/query/fields?scope=logs", {
      signal: controller.signal,
    })
      .then((r) => setCatalogue(catalogueOf(r)))
      .catch(() => undefined);
    return () => controller.abort();
  }, [queryLanguage]);
  useEffect(() => {
    setExporting(false);
    setExportNotice("");
    setError("");
    setColumnSelection({ accessKey, columns: defaultLogColumns });
    return () => {
      exportAbort.current?.abort();
    };
  }, [scopeSignature]);
  useEffect(() => {
    setExporting(false);
    setExportNotice("");
    return () => exportAbort.current?.abort();
  }, [querySignature]);
  function set<K extends keyof LogFilters>(key: K, value: LogFilters[K]) {
    setDraft((v) => ({ ...v, [key]: value }));
  }
  function apply() {
    setOffset(0);
    setAnchor(new Date());
    setActive({ ...draft });
    setRefresh((n) => n + 1);
  }
  // applyWith applies a whole set of filters in one step (the query bar, a
  // chip, a saved view).
  function applyWith(next: LogFilters) {
    setDraft(next);
    setOffset(0);
    setAnchor(new Date());
    setActive(next);
    setRefresh((n) => n + 1);
  }
  // The form's filters as the terms they equal, and one move that writes
  // them into the query and clears the form.
  // A team role and an organization administrator always read one team,
  // the one the form names (a team that left its organization included):
  // for them the team is not a term to move into the query, where it could
  // only narrow the team the form falls back to.
  const teamInForm = ["team_viewer", "team_admin", "user"].includes(
    config.admin_role,
  );
  const formTerms = queryLanguage
    ? logFilterTerms(
        active as unknown as Record<string, string | undefined>,
      ).filter((t) => !(teamInForm && t.key === "team"))
    : [];
  const clearedFilter = (key: string): Partial<LogFilters> =>
    key === "status" ? { status: "all" } : { [key]: "" };
  const viewDefinition: ViewDefinition = {
    schema: 1,
    scope: "logs",
    query: active.q ?? "",
    range: active.range,
    // Only a range that parses: an unfinished custom range is reported by
    // the page, and a view of it is refused by the server.
    ...(active.range === "custom" &&
    !Number.isNaN(new Date(active.from).getTime()) &&
    !Number.isNaN(new Date(active.to).getTime())
      ? {
          from: new Date(active.from).toISOString(),
          to: new Date(active.to).toISOString(),
        }
      : {}),
    sort: { field: active.sort ?? "at", order: active.order ?? "desc" },
    columns,
    filters: Object.fromEntries(
      (Object.keys(defaultLogFilters) as (keyof LogFilters)[])
        .filter(
          (key) =>
            !["sort", "order", "range", "from", "to", "q", "team"].includes(
              key,
            ) &&
            !!active[key] &&
            active[key] !== defaultLogFilters[key],
        )
        .map((key) => [key, String(active[key])]),
    ),
  };
  // filterBy applies one exact filter from a table value in a single step.
  function filterBy(key: "session_id" | "end_user", value: string) {
    const next = { ...draft, [key]: value };
    setDraft(next);
    setOffset(0);
    setAnchor(new Date());
    setActive(next);
    setRefresh((n) => n + 1);
  }
  async function exportLogs(format: "csv" | "json") {
    if (!readable || !featureAvailable(config, "request_log_export")) return;
    const scope = scopeSignature;
    const queryVersion = querySignature;
    const controller = new AbortController();
    exportAbort.current?.abort();
    exportAbort.current = controller;
    setExporting(true);
    setExportNotice("");
    try {
      const query = new URLSearchParams(queryFor(0));
      query.delete("limit");
      query.delete("offset");
      if (format === "json") query.set("format", format);
      const response = await fetch(`/api/v1/admin/logs/export?${query}`, {
        credentials: "same-origin",
        signal: controller.signal,
      });
      if (!response.ok)
        throw new Error(`Export unavailable (${response.status})`);
      const blob = await response.blob();
      if (
        controller.signal.aborted ||
        currentScope.current !== scope ||
        currentQuery.current !== queryVersion
      )
        return;
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      link.href = url;
      link.download = `m7gtw-requests.${format}`;
      document.body.appendChild(link);
      link.click();
      link.remove();
      window.setTimeout(() => URL.revokeObjectURL(url), 30_000);
      setExportNotice(
        response.headers.get("X-Export-Truncated") === "true"
          ? "Export limited to the first 10,000 matching requests."
          : "Filtered request metadata exported.",
      );
    } catch (cause) {
      if (
        !controller.signal.aborted &&
        currentScope.current === scope &&
        currentQuery.current === queryVersion
      ) {
        setPageResult(null);
        setError((cause as Error).message);
      }
    } finally {
      if (
        currentScope.current === scope &&
        currentQuery.current === queryVersion
      )
        setExporting(false);
    }
  }
  useEffect(() => {
    const controller = new AbortController();
    setPageResult(null);
    if (!readable) {
      setLoading(false);
      setError("Request logs are unavailable for this session.");
      return () => controller.abort();
    }
    setError("");
    try {
      const query = queryFor(offset);
      setLoading(true);
      api<LogPage>("/logs?" + query, { signal: controller.signal })
        .then((result) => {
          if (controller.signal.aborted) return;
          if (!validRequestLogPage(result))
            throw new Error("Invalid request log response");
          setPageResult({ signature: querySignature, page: result });
          setError("");
        })
        .catch((e) => {
          if (!controller.signal.aborted) setError((e as Error).message);
        })
        .finally(() => {
          if (!controller.signal.aborted) setLoading(false);
        });
    } catch (e) {
      setError((e as Error).message);
      setLoading(false);
      setPageResult(null);
    }
    return () => controller.abort();
  }, [querySignature]);
  // The tag names in use in the time range, as facet choices.
  useEffect(() => {
    if (!queryLanguage || !readable || !config.features.usage_tags) return;
    const controller = new AbortController();
    try {
      const query = new URLSearchParams(queryFor(0));
      const range = new URLSearchParams({
        from: query.get("from") ?? "",
        to: query.get("to") ?? "",
        field: "tag",
      });
      for (const field of ["team", "organization", "project_id"]) {
        const value = query.get(field);
        if (value) range.set(field, value);
      }
      api<{ values: { value: string; count: number }[] }>(
        "/logs/facets?" + range,
        { signal: controller.signal },
      )
        .then((r) => setFacetTags((r.values ?? []).map((v) => v.value)))
        .catch(() => undefined);
    } catch {
      // An invalid range is reported by the page itself.
    }
    return () => controller.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [
    queryLanguage,
    active.range,
    active.from,
    active.to,
    active.team,
    active.organization,
    active.project_id,
  ]);
  // The facet of the chosen field, over the same rows as the page.
  useEffect(() => {
    if (!queryLanguage || !facetField || !readable) return;
    const controller = new AbortController();
    try {
      const query = new URLSearchParams(queryFor(0));
      for (const name of ["limit", "offset", "sort", "order"])
        query.delete(name);
      query.set("field", facetField);
      api<{ values: { value: string; count: number }[] }>(
        "/logs/facets?" + query,
        { signal: controller.signal },
      )
        .then((r) => {
          setFacetError("");
          setFacetValues(r.values ?? []);
        })
        .catch((e) => {
          if (controller.signal.aborted) return;
          setFacetError((e as Error).message);
          setFacetValues(null);
        });
    } catch {
      setFacetValues([]);
    }
    return () => controller.abort();
    // The page's own signature covers every filter and the anchor.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [querySignature, facetField, queryLanguage]);
  const options = (values: string[]) =>
    [...new Set(values.filter(Boolean))].sort();
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">OBSERVABILITY / EXPLORER</div>
          <PageTitle title="Request logs">
            Investigate persisted request metadata across time, identity and
            provider.
          </PageTitle>
        </div>
        <div className="log-header-actions">
          {featureAvailable(config, "request_log_live_tail") && (
            <button
              className={
                "secondary" + (live && liveAvailable ? " live-on" : "")
              }
              aria-pressed={live && liveAvailable}
              disabled={!liveAvailable}
              title={
                liveAvailable
                  ? "Refresh the first page every 5 seconds"
                  : "Live tail needs the first page and a relative range"
              }
              onClick={() => setLive((v) => !v)}
            >
              <span className="live-dot" aria-hidden="true" />
              {live && liveAvailable ? "Live" : "Live tail"}
            </button>
          )}
          {featureAvailable(config, "request_log_export") && (
            <button
              className="secondary"
              disabled={!readable || exporting}
              onClick={() => void exportLogs("csv")}
            >
              <Download size={15} /> {exporting ? "Exporting…" : "Export CSV"}
            </button>
          )}
          {featureAvailable(config, "request_log_export") && (
            <button
              className="secondary"
              disabled={!readable || exporting}
              onClick={() => void exportLogs("json")}
            >
              Export JSON
            </button>
          )}
          <button
            className="icon-button"
            title="Refresh logs"
            onClick={() => {
              setAnchor(new Date());
              setRefresh((n) => n + 1);
            }}
          >
            <RefreshCw size={18} className={loading ? "spinning" : ""} />
          </button>
        </div>
      </div>
      {queryLanguage && (
        <section
          className="logs-query"
          aria-label="Request log query"
          data-records-filter
        >
          <div className="logs-query-tools">
            <SavedViewsMenu
              config={config}
              csrf={csrf}
              surface="logs"
              current={viewDefinition}
              applyDefault={!seed || Object.keys(seed).length === 0}
              linkBase="#/logs"
              presets={[
                {
                  name: "Errors",
                  query: "status:error",
                  hint: "Failed requests",
                },
                { name: "Slow", query: "duration>5s", hint: "Longer than 5 s" },
                {
                  name: "Rate limited",
                  query: "error_code:rate_limited",
                  hint: "Refused by a rate limit",
                },
                {
                  name: "Timeouts",
                  query: "timeout:*",
                  hint: "Ended by a timeout",
                },
                {
                  name: "Guardrail blocked",
                  query: "guardrail.blocked:true",
                  hint: "Blocked by a guardrail",
                },
                ...(evaluationsShown
                  ? [
                      {
                        name: "Failed evaluations",
                        query: "evaluation.any.assessment:fail",
                        hint: "A result judged fail",
                      },
                    ]
                  : []),
              ]}
              onPreset={(p) => applyWith({ ...active, q: p.query })}
              onApply={(view) => {
                const d = view.definition;
                const range = (
                  ["15m", "1h", "24h", "7d", "30d", "custom"].includes(d.range)
                    ? d.range
                    : "24h"
                ) as LogFilters["range"];
                applyWith({
                  ...initialFilters(),
                  ...(d.filters as Partial<LogFilters>),
                  q: d.query,
                  range,
                  from: range === "custom" && d.from ? localTime(d.from) : "",
                  to: range === "custom" && d.to ? localTime(d.to) : "",
                  sort: (d.sort?.field as LogFilters["sort"]) ?? "at",
                  order: d.sort?.order ?? "desc",
                });
                if (d.columns?.length)
                  setColumnSelection({
                    accessKey,
                    columns: d.columns as LogColumn[],
                  });
              }}
            />
            {onCreateAlert && (active.q ?? "").trim() !== "" && (
              <button
                type="button"
                className="secondary"
                title="Open a new scheduled alert rule that counts the requests this query matches"
                onClick={() =>
                  onCreateAlert({ signal: "requests", query: active.q ?? "" })
                }
              >
                Create alert rule
              </button>
            )}
            {formTerms.length > 0 && (
              <span className="traces-terms" aria-label="Form filters as terms">
                {formTerms.map((t) => (
                  <span key={t.key} className="trace-chip query-chip">
                    <span className="query-chip-text">{t.term}</span>
                    <button
                      type="button"
                      aria-label={`Clear the filter ${t.term}`}
                      onClick={() =>
                        applyWith({ ...active, ...clearedFilter(t.key) })
                      }
                    >
                      ×
                    </button>
                  </span>
                ))}
                <button
                  type="button"
                  className="link-button"
                  title="The form's filters and these terms select the same rows"
                  onClick={() => {
                    let next: LogFilters = {
                      ...active,
                      q: joinQuery(
                        active.q ?? "",
                        formTerms.map((t) => t.term),
                      ),
                    };
                    for (const t of formTerms)
                      next = { ...next, ...clearedFilter(t.key) };
                    applyWith(next);
                  }}
                >
                  Move into the query
                </button>
              </span>
            )}
          </div>
          <QueryBar
            scope="logs"
            value={active.q ?? ""}
            onRun={(q) => applyWith({ ...active, q })}
            catalogue={catalogue}
            full
            csrf={csrf}
            placeholder="status:error (http_status:429 OR timeout:*) model:chat*"
          />
          <div className="logs-facet" aria-label="Facet counts">
            <label>
              Count these rows by
              <select
                aria-label="Facet field"
                value={facetField}
                onChange={(e) => {
                  setFacetField(e.target.value);
                  setFacetValues(null);
                }}
              >
                <option value="">a field…</option>
                {(catalogue?.fields ?? [])
                  .filter(
                    (f) =>
                      f.scopes.includes("logs") &&
                      ["text", "enum", "bool"].includes(f.type),
                  )
                  .map((f) => (
                    <option key={f.name} value={f.name}>
                      {f.name}
                    </option>
                  ))}
                {facetTags.map((name) => (
                  <option key={`tag.${name}`} value={`tag.${name}`}>
                    tag.{name}
                  </option>
                ))}
              </select>
            </label>
            {facetField && facetError && (
              <span role="alert"> {facetError}</span>
            )}
            {facetField && facetValues && facetValues.length === 0 && (
              <span> No value in these rows.</span>
            )}
            {facetField && facetValues && facetValues.length > 0 && (
              <ul>
                {facetValues.slice(0, 20).map((v) => (
                  <li key={v.value}>
                    <button
                      type="button"
                      className="trace-chip trace-chip-link"
                      title={`Add ${facetField}:${v.value} to the query`}
                      onClick={() =>
                        applyWith({
                          ...active,
                          q: toggleTerm(active.q ?? "", facetField, v.value),
                        })
                      }
                    >
                      {v.value} · {v.count.toLocaleString()}
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </div>
        </section>
      )}
      <FilterPanel
        className="log-filters"
        label="Request log filters"
        active={activeFilterCount(active)}
        summary={rangeLabels[active.range] + " · filters run on stored history"}
        onSubmit={apply}
      >
        <div className="log-filter-grid">
          <label>
            Time range
            <select
              aria-label="Time range"
              value={draft.range}
              onChange={(e) =>
                set("range", e.target.value as LogFilters["range"])
              }
            >
              <option value="15m">Last 15 minutes</option>
              <option value="1h">Last hour</option>
              <option value="24h">Last 24 hours</option>
              <option value="7d">Last 7 days</option>
              <option value="30d">Last 30 days</option>
              <option value="custom">Custom range</option>
            </select>
          </label>
          {draft.range === "custom" && (
            <>
              <label>
                From
                <input
                  aria-label="From"
                  type="datetime-local"
                  value={draft.from}
                  onChange={(e) => set("from", e.target.value)}
                />
              </label>
              <label>
                To
                <input
                  aria-label="To"
                  type="datetime-local"
                  value={draft.to}
                  onChange={(e) => set("to", e.target.value)}
                />
              </label>
            </>
          )}
          <label>
            Status
            <select
              aria-label="Status"
              value={draft.status}
              onChange={(e) =>
                set("status", e.target.value as LogFilters["status"])
              }
            >
              <option value="all">Any status</option>
              <option value="success">Success</option>
              <option value="error">Errors</option>
            </select>
          </label>
          <label>
            Team
            {["team_viewer", "team_admin", "user"].includes(
              config.admin_role,
            ) ? (
              <select
                aria-label="Team"
                value={draft.team}
                onChange={(e) => set("team", e.target.value)}
              >
                {config.viewer_team_ids.map((id) => (
                  <option key={id} value={id}>
                    {id}
                  </option>
                ))}
                <FormerTeamOptions config={config} />
                {!!draft.team && !listedTeam(draft.team) && (
                  <option value={draft.team}>{draft.team}</option>
                )}
              </select>
            ) : (
              <>
                <input
                  aria-label="Team"
                  list="log-teams"
                  placeholder="Any team"
                  value={draft.team}
                  onChange={(e) => set("team", e.target.value)}
                />
                <datalist id="log-teams">
                  {options(config.keys.map((k) => k.team)).map((v) => (
                    <option key={v}>{v}</option>
                  ))}
                </datalist>
              </>
            )}
          </label>
          <label>
            Model
            <input
              aria-label="Model"
              list="log-models"
              placeholder="Any model"
              value={draft.model}
              onChange={(e) => set("model", e.target.value)}
            />
            <datalist id="log-models">
              {config.models.map((m) => (
                <option key={m.id}>{m.id}</option>
              ))}
            </datalist>
          </label>
          <label>
            Provider
            <input
              aria-label="Provider"
              list="log-providers"
              placeholder="Any provider"
              value={draft.provider}
              onChange={(e) => set("provider", e.target.value)}
            />
            <datalist id="log-providers">
              {config.providers.map((p) => (
                <option key={p.id}>{p.id}</option>
              ))}
            </datalist>
          </label>
          <label>
            Request ID
            <input
              aria-label="Request ID"
              placeholder="Exact X-Request-Id"
              value={draft.request_id}
              onChange={(e) => set("request_id", e.target.value)}
            />
          </label>
        </div>
        {/* The six most used filters stay in view; the rest sit behind
            "More filters". The fields stay mounted, so a draft
            survives folding them. */}
        <div
          id={moreFiltersId}
          className="log-filter-grid log-filter-more"
          hidden={!moreFilters}
        >
          {organizationFilter && (
            <label>
              Organization
              <input
                placeholder="Exact organization ID"
                maxLength={64}
                value={draft.organization || ""}
                onChange={(e) => set("organization", e.target.value)}
              />
            </label>
          )}
          <label>
            Project
            <input
              placeholder="Exact project ID"
              maxLength={64}
              value={draft.project_id || ""}
              onChange={(e) => set("project_id", e.target.value)}
            />
          </label>
          {config.features.end_user_tracking && (
            <label>
              End user
              <input
                aria-label="End user"
                placeholder="Exact end user"
                maxLength={128}
                value={draft.end_user || ""}
                onChange={(e) => set("end_user", e.target.value)}
              />
            </label>
          )}
          {config.features.session_tracking && (
            <label>
              Session
              <input
                aria-label="Session"
                placeholder="Exact session ID"
                maxLength={128}
                value={draft.session_id || ""}
                onChange={(e) => set("session_id", e.target.value)}
              />
            </label>
          )}
          {featureAvailable(config, "evaluation_tracing") && (
            <label>
              Origin
              <select
                aria-label="Origin"
                value={draft.origin || ""}
                onChange={(e) => set("origin", e.target.value)}
              >
                <option value="">All origins</option>
                {originOptions(requestOrigins).map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
            </label>
          )}
          {clientSourceFilter && (
            <label>
              Client address
              <input
                aria-label="Client address"
                placeholder="IP address or CIDR"
                maxLength={64}
                value={draft.client_ip || ""}
                onChange={(e) => set("client_ip", e.target.value)}
              />
            </label>
          )}
          {config.features.identity_ownership && (
            <label>
              Owner
              <input
                aria-label="Owner"
                placeholder="user:usr_… or workload:wl_…"
                maxLength={80}
                value={draft.owner || ""}
                onChange={(e) => set("owner", e.target.value)}
              />
            </label>
          )}
          {featureAvailable(config, "request_log_status_code") && (
            <label>
              HTTP status code
              <input
                aria-label="HTTP status code"
                type="number"
                min="100"
                max="599"
                placeholder="Any code"
                value={draft.status_code}
                onChange={(e) => set("status_code", e.target.value)}
              />
            </label>
          )}
          <label>
            Principal
            <input
              aria-label="Principal"
              list="log-principals"
              placeholder="Any principal"
              value={draft.principal}
              onChange={(e) => set("principal", e.target.value)}
            />
            <datalist id="log-principals">
              {options(config.keys.map((k) => k.principal)).map((v) => (
                <option key={v}>{v}</option>
              ))}
            </datalist>
          </label>
          <label>
            Key
            <input
              aria-label="Key"
              list="log-keys"
              placeholder="Any key ID"
              value={draft.key_id}
              onChange={(e) => set("key_id", e.target.value)}
            />
            <datalist id="log-keys">
              {config.keys.map((k) => (
                <option key={k.id}>{k.id}</option>
              ))}
            </datalist>
          </label>
          <label>
            Operation
            <select
              aria-label="Operation"
              value={draft.operation}
              onChange={(e) => set("operation", e.target.value)}
            >
              <option value="">All operations</option>
              {[
                "chat",
                "responses",
                "messages",
                "generate_content",
                "embeddings",
                "images",
                "image_edits",
                "audio_speech",
                "audio_transcriptions",
                "video",
                "rerank",
                "decisions",
                "systemone",
                "gemini_decisions",
                "interactions",
                "moderations",
                "files",
                "batches",
                "prompts",
                "evals",
                "scores",
                "traces",
                "skills",
                "agents",
              ].map((v) => (
                <option key={v}>{v}</option>
              ))}
            </select>
          </label>
          <label>
            Trace ID
            <input
              aria-label="Trace ID"
              placeholder="32-character trace ID"
              value={draft.trace_id}
              onChange={(e) => set("trace_id", e.target.value)}
            />
          </label>
          {columnsEnabled && (
            <>
              <label>
                Sort by
                <select
                  aria-label="Log sort by"
                  value={draft.sort || "at"}
                  onChange={(event) =>
                    set("sort", event.target.value as LogFilters["sort"])
                  }
                >
                  <option value="at">Time</option>
                  <option value="duration_ms">Latency</option>
                  <option value="status">HTTP status</option>
                </select>
              </label>
              <label>
                Order
                <select
                  aria-label="Log order"
                  value={draft.order || "desc"}
                  onChange={(event) =>
                    set("order", event.target.value as LogFilters["order"])
                  }
                >
                  <option value="desc">Descending</option>
                  <option value="asc">Ascending</option>
                </select>
              </label>
            </>
          )}
          <UsageTagFields
            enabled={!!config?.features.usage_tags}
            tags={draft.tags}
            onTags={(value) => set("tags", value)}
          />
        </div>
        <div className="log-filter-actions">
          <button
            type="button"
            className="secondary log-filter-more-toggle"
            aria-expanded={moreFilters}
            aria-controls={moreFiltersId}
            onClick={toggleMoreFilters}
          >
            {moreFilters
              ? "Fewer filters"
              : hiddenActive > 0
                ? `More filters · ${hiddenActive} active`
                : "More filters"}
          </button>
          <button
            type="button"
            className="secondary"
            onClick={() => {
              const reset = {
                ...defaultLogFilters,
                team: ["team_viewer", "team_admin", "user"].includes(
                  config.admin_role,
                )
                  ? config.viewer_team_ids[0] || ""
                  : "",
              };
              setDraft(reset);
              setActive(reset);
              setOffset(0);
              setAnchor(new Date());
            }}
          >
            Clear filters
          </button>
          <button className="primary" type="submit">
            <Search size={15} /> Apply filters
          </button>
        </div>
      </FilterPanel>
      {error && (
        <div className="error-banner" role="alert">
          {error}
        </div>
      )}
      {exportNotice && (
        <div className="info-strip" role="status">
          {exportNotice}
        </div>
      )}
      <div className="panel activity-panel" data-records>
        <div className="panel-head">
          <div>
            <div className="eyebrow">RESULTS</div>
            <h3 aria-label="Matching requests">
              Matching requests
              {columnsEnabled && (
                <Help>
                  Request ID remains visible for correlation. Column selection
                  affects this table only; CSV exports the full authorized
                  metadata. Preferences stay in memory for this authenticated
                  scope.
                </Help>
              )}
            </h3>
          </div>
          <span className="subtle">
            {loading ? "Loading…" : `${page?.items.length || 0} on this page`}
          </span>
        </div>
        {columnsEnabled && (
          <details className="request-log-columns">
            <summary>Columns · {columns.length} selected</summary>

            <div className="request-log-column-options">
              {logColumnCatalog
                .filter(
                  (column) =>
                    column.id !== "tags" || config.features.usage_tags,
                )
                .map((column) => (
                  <label key={column.id}>
                    <input
                      type="checkbox"
                      aria-label={`Show ${column.label} column`}
                      checked={columns.includes(column.id)}
                      disabled={column.id === "request_id"}
                      onChange={(event) =>
                        setColumnSelection({
                          accessKey,
                          columns: selectedLogColumns(
                            event.target.checked
                              ? [...columns, column.id]
                              : columns.filter((id) => id !== column.id),
                            !!config.features.usage_tags,
                          ),
                        })
                      }
                    />
                    {column.label}
                    {column.id === "request_id" ? " · required" : ""}
                  </label>
                ))}
            </div>
            <button
              className="identity-button"
              type="button"
              onClick={() =>
                setColumnSelection({ accessKey, columns: defaultLogColumns })
              }
            >
              Reset columns
            </button>
          </details>
        )}
        {config.features.session_tracking && active.session_id?.trim() && (
          <SessionSummaryCard
            sessionID={active.session_id.trim()}
            logQuery={safeQuery()}
          />
        )}
        {config.features.session_tracking &&
          featureAvailable(config, "agent_sessions") &&
          active.session_id?.trim() && (
            <AgentSessionGraph
              key={active.session_id.trim()}
              sessionID={active.session_id.trim()}
              logQuery={safeQuery()}
              onOpenSession={(id) => filterBy("session_id", id)}
              onOpenRequest={onOpenRequest}
            />
          )}
        {page ? (
          columnsEnabled ? (
            <RequestLogTable
              events={page.items}
              testCallIDs={recentTestIDs}
              onSelect={onSelect}
              onOpenTrace={onOpenTrace}
              evaluations={evaluations}
              judgedBy={judgedBy}
              columns={columns}
              tagsEnabled={!!config.features.usage_tags}
              onFilter={(key, value) =>
                (key === "session_id"
                  ? config.features.session_tracking
                  : config.features.end_user_tracking) && filterBy(key, value)
              }
            />
          ) : (
            <EventTable
              showOrganization
              events={page.items}
              onSelect={onSelect}
              testCallIDs={recentTestIDs}
            />
          )
        ) : (
          <Empty label="Apply filters to explore request history" />
        )}
      </div>
      <div className="log-pagination">
        <span>
          <Clock3 size={14} /> Metadata only · no prompts or responses stored
          <ReadSourceNote source={page?.read_store} />
        </span>
        <div>
          <button
            className="secondary"
            disabled={offset === 0 || loading}
            onClick={() => setOffset(Math.max(0, offset - 50))}
          >
            Previous
          </button>
          <span>Page {Math.floor(offset / 50) + 1}</span>
          <button
            className="secondary"
            disabled={!page?.has_more || loading}
            onClick={() => setOffset(page?.next_offset || 0)}
          >
            Next
          </button>
        </div>
      </div>
      {spanSettings && (
        // The span store and OTLP ingest settings are the page's settings,
        // not results: their own panels after the list, never between the
        // Results heading and its table.
        <div className="log-settings">
          <SpanStorePanel config={config} csrf={csrf} />
          {featureAvailable(config, "otlp_ingest") && (
            <OTLPIngestPanel config={config} csrf={csrf} />
          )}
        </div>
      )}
    </>
  );
}
