import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { originRows } from "./requestOrigin";
import { featureAvailable } from "./featureAccess";
import { UsageTagBreakdown } from "./UsageTagBreakdown";
import "./usageTags.css";
import { useEffect, useMemo, useState } from "react";
import {
  Activity,
  ArrowRight,
  Clock3,
  RefreshCw,
  Sparkles,
  Waypoints,
} from "lucide-react";
import { api, can, compact, number, time, type Config } from "./api";
import { Empty, Metric } from "./components";
import { UsageValuationPanel } from "./UsageValuationPanel";
import { SavingsPanel } from "./SavingsPanel";
import { PromptCachingPanel } from "./PromptCachingPanel";
import { AnalyticsExport } from "./AnalyticsExport";
import { AnalyticsChart } from "./AnalyticsChart";
import { AnalyticsFilterForm } from "./AnalyticsFilterForm";
import { AnalyticsBreakdown } from "./AnalyticsBreakdown";
import { AnalyticsOwners } from "./AnalyticsOwners";
import { CacheSavings } from "./CacheSavings";
import {
  allTeams,
  analyticsQuery,
  ratio,
  readerOrganization,
  usageFilters,
  tokenCoverage,
  type AnalyticsFilters,
} from "./analyticsQuery";
import { OrganizationTeams } from "./OrganizationTeams";
import { useUsageReport } from "./useUsageReport";
import { periodChange } from "./comparison";
import { type LogFilters } from "./logQuery";
import "./analytics.css";
import { DailyRollups } from "./DailyRollups";
import { StageCoverage } from "./StageCoverage";
import { AnalyticsStoreStatus, ReadSourceNote } from "./AnalyticsStoreStatus";
import { SavedViews, ViewDashboard } from "./AnalyticsSavedViews";
import { usageTraceQuery } from "./traceModel";
import { filtersFromDefinition, type SavedView } from "./analyticsViews";
import { QualityPanel } from "./QualityPanel";
import { ToolCallsPanel } from "./ToolCallsPanel";
import { InsightsPanel } from "./InsightsPanel";
import "./routeExperiments.css";
import { MonitorsStrip } from "./MonitorsStrip";

type Tab =
  | "Usage"
  | "Performance"
  | "Consumers"
  | "Quality"
  | "Tools"
  | "Insights"
  | "Cost estimates"
  | "Savings"
  | "Prompt caching";
const tabNames: Tab[] = [
  "Usage",
  "Performance",
  "Consumers",
  "Quality",
  "Tools",
  "Insights",
  "Cost estimates",
  "Savings",
  "Prompt caching",
];

// The tab and the range live in the address (#/analytics?tab=Quality&
// range=7d, or from= and to= for a custom range), so a view is shared by
// its link and reproduces the same numbers.
function readAnalyticsAddress(): {
  tab?: Tab;
  range?: string;
  from?: string;
  to?: string;
} {
  const hash = window.location.hash;
  if (!hash.startsWith("#/analytics?")) return {};
  const p = new URLSearchParams(hash.slice("#/analytics?".length));
  const tab = tabNames.find((t) => t === p.get("tab"));
  const from = p.get("from") ?? "";
  const to = p.get("to") ?? "";
  if (
    from &&
    to &&
    Number.isFinite(Date.parse(from)) &&
    Number.isFinite(Date.parse(to))
  )
    return { tab, range: "custom", from, to };
  const range = p.get("range") ?? "";
  return {
    tab,
    range: ["15m", "1h", "24h", "7d", "30d", "90d"].includes(range)
      ? range
      : undefined,
  };
}

function writeAnalyticsAddress(tab: Tab, f: AnalyticsFilters) {
  const p = new URLSearchParams();
  if (tab !== "Usage") p.set("tab", tab);
  if (f.range === "custom" && f.from && f.to) {
    p.set("from", f.from);
    p.set("to", f.to);
  } else if (f.range !== "24h") p.set("range", f.range);
  const q = p.toString();
  const next = `#/analytics${q ? `?${q}` : ""}`;
  if (
    window.location.hash.startsWith("#/analytics") &&
    window.location.hash !== next
  )
    window.history.replaceState(null, "", next);
}
export function AnalyticsPage({
  config,
  csrf = "",
  onInspectLogs,
  onInspectTraces,
}: {
  config: Config;
  csrf?: string;
  onInspectLogs: (filters: Partial<LogFilters>) => void;
  // Opens the trace explorer on the same slice and time window;
  // absent when the explorer is off or not the reader's.
  onInspectTraces?: (address: {
    scope: "traces" | "spans";
    q: string;
    from: string;
    to: string;
  }) => void;
}) {
  const [activeView, setActiveView] = useState<SavedView | null>(null);
  const qualityOn =
    featureAvailable(config, "evaluation_metrics") &&
    !!config.features.evaluation_results;
  // Usage → Tools (tool_call_analytics): the tool spans of the
  // range, for a reader of the trace explorer.
  const toolsOn =
    featureAvailable(config, "tool_call_analytics") &&
    featureAvailable(config, "trace_explorer") &&
    can(config, "logs:read");
  // Usage → Insights (failure_insights): wasted spend and failure
  // groups of the range, for a reader of costs and request logs.
  const insightsOn =
    featureAvailable(config, "failure_insights") &&
    featureAvailable(config, "usage_valuation") &&
    can(config, "analytics:read") &&
    can(config, "logs:read");
  // An organization administrator opens on all the teams of its
  // organization. Feature plans can close that read (the
  // organization's plan, or a team's, leaves usage analytics out): the
  // server then refuses it, and the screen goes back to one team at a time.
  // refusal: "" while the organization is read, "team" once the screen fell
  // back to fallbackTeam, "none" when no team's plan includes the read.
  const [refusal, setRefusal] = useState<"" | "team" | "none">("");
  const [fallbackTeam, setFallbackTeam] = useState("");
  const wholeOrganization = !!readerOrganization(config) && refusal !== "team";
  const initial = useMemo(() => {
    const base = usageFilters(config);
    return refusal === "team" ? { ...base, team: fallbackTeam } : base;
  }, [config, refusal, fallbackTeam]);
  const [draft, setDraft] = useState(() => {
    const linked = readAnalyticsAddress();
    const base = initial;
    return linked.range
      ? {
          ...base,
          range: linked.range,
          from: linked.from ?? "",
          to: linked.to ?? "",
        }
      : base;
  });
  const [applied, setApplied] = useState(draft),
    [validation, setValidation] = useState("");
  const [tab, setTab] = useState<Tab>(() => {
    const linked = readAnalyticsAddress().tab;
    return linked &&
      (linked !== "Quality" || qualityOn) &&
      (linked !== "Tools" || toolsOn) &&
      (linked !== "Insights" || insightsOn)
      ? linked
      : "Usage";
  });
  useEffect(() => {
    writeAnalyticsAddress(tab, applied);
  }, [tab, applied]);
  const { report, loading, error, errorCode, reload } = useUsageReport(
    config,
    applied,
  );
  // whole: the selection reads the organization, not one team.
  const whole = allTeams(applied);
  // The organization read on every usage route that takes it.
  const organization = whole ? applied.organization || "" : "";
  useEffect(() => {
    if (!whole || errorCode !== "entitlement_forbidden" || refusal) return;
    // The first team whose plan includes the read, asked of the server one
    // team at a time: the session's first team may be the one its plan
    // left out. A team that is refused costs no query.
    let live = true;
    void (async () => {
      for (const team of config.viewer_team_ids) {
        const status = await api(
          "/analytics?" + analyticsQuery({ ...applied, team }),
        )
          .then(() => 200)
          .catch((cause: { status?: number }) => cause.status ?? 0);
        if (!live) return;
        if (status === 403) continue;
        setFallbackTeam(team);
        setRefusal("team");
        setDraft((d) => ({ ...d, team: d.team || team }));
        setApplied((a) => ({ ...a, team }));
        return;
      }
      setRefusal("none");
    })();
    return () => {
      live = false;
    };
  }, [whole, errorCode, refusal]);
  // The request log reads one team: a drill-down from the whole
  // organization would open on the first team, not on this selection.
  const logsOpen =
    featureAvailable(config, "request_logs") && can(config, "logs:read");
  function apply(next = draft) {
    try {
      analyticsQuery(next);
      setValidation("");
      setApplied({ ...next });
    } catch (cause) {
      setValidation((cause as Error).message);
    }
  }
  function inspect(field?: keyof AnalyticsFilters, value?: string) {
    if (!report) return;
    const {
      tag_dimension: _dimension,
      organization: _organization,
      ...slice
    } = applied;
    onInspectLogs({
      ...slice,
      ...(field ? { [field]: value } : {}),
      range: "custom",
      from: report.from,
      to: report.to,
    });
  }
  function traces(
    field?: keyof AnalyticsFilters,
    value?: string,
    failed = false,
  ) {
    if (!report || !onInspectTraces) return;
    const slice: Record<string, string | undefined> = {
      ...applied,
      ...(field ? { [field]: value } : {}),
      ...(failed ? { status: "error" } : {}),
    };
    onInspectTraces({
      ...usageTraceQuery(slice),
      from: report.from,
      to: report.to,
    });
  }
  const keyNames = useMemo(
    () => new Map(config.keys.map((key) => [key.id, key.principal])),
    [config.keys],
  );
  const showDiagnostics =
    featureAvailable(config, "analytics_rollups") ||
    (featureAvailable(config, "stage_denominators") &&
      !["team_viewer", "team_admin", "user"].includes(
        config.admin_role || "",
      )) ||
    featureAvailable(config, "analytics_store_usage") ||
    featureAvailable(config, "analytics_store_request_logs");
  const s = report?.summary,
    previous = featureAvailable(config, "analytics_comparison")
      ? report?.previous_summary
      : undefined,
    coverage = s ? tokenCoverage(s.token_reports, s.calls) : null;
  return (
    <div className="analytics-experience">
      <div className="page-heading" id="usage-view-heading">
        <div>
          <PageTitle title="Usage">
            Demand, performance and cost across your gateway. Start with the
            summary, then compare models, providers and consumers.
          </PageTitle>
        </div>
        <div className="analysis-heading-actions">
          <button
            className="identity-button primary"
            aria-label="Refresh analytics"
            disabled={loading}
            onClick={reload}
          >
            <RefreshCw size={14} className={loading ? "spinning" : ""} />
            Refresh
          </button>
        </div>
      </div>
      {!featureAvailable(config, "usage_analytics") ||
      !can(config, "analytics:read") ? (
        <Empty
          label="Usage analytics is disabled or unavailable for this role"
          compact
        />
      ) : (
        <>
          <AnalyticsFilterForm
            config={config}
            report={report}
            draft={draft}
            applied={applied}
            setDraft={setDraft}
            apply={apply}
            validation={validation}
            initial={initial}
            wholeOrganization={wholeOrganization}
          />
          {refusal === "team" && (
            <div className="analysis-empty-note" role="status">
              <strong>The organization total is not available.</strong>
              <span>
                The feature plan of your organization, or of one of its teams,
                does not include usage analytics. Showing team {fallbackTeam},
                the first one whose plan includes it; choose one team at a time.
              </span>
            </div>
          )}
          {refusal === "none" && (
            <div className="analysis-empty-note" role="status">
              <strong>No team's plan includes usage analytics.</strong>
              <span>
                Neither the organization total nor a team's usage can be shown.
                Ask the gateway administrator to add usage analytics to a
                feature plan.
              </span>
            </div>
          )}
          <div
            className="analysis-tabs"
            role="tablist"
            aria-label="Analytics views"
          >
            {(
              [
                "Usage",
                "Performance",
                "Consumers",
                ...(qualityOn ? ["Quality"] : []),
                ...(toolsOn ? ["Tools"] : []),
                ...(insightsOn ? ["Insights"] : []),
                ...(featureAvailable(config, "usage_valuation")
                  ? ["Cost estimates"]
                  : []),
                ...(featureAvailable(config, "cost_optimization")
                  ? ["Savings", "Prompt caching"]
                  : []),
              ] as Tab[]
            ).map((name) => (
              <button
                key={name}
                id={"analytics-tab-" + name.replaceAll(" ", "-")}
                role="tab"
                aria-selected={tab === name}
                aria-controls="analytics-content"
                className={tab === name ? "selected" : ""}
                onClick={() => setTab(name)}
              >
                {name}
              </button>
            ))}
          </div>
          <section
            role="tabpanel"
            id="analytics-content"
            data-records
            aria-labelledby={"analytics-tab-" + tab.replaceAll(" ", "-")}
          >
            {activeView && report && !loading && !error && (
              <ViewDashboard
                view={activeView}
                report={report}
                onFocus={(field, value) => {
                  const next = { ...applied, [field]: value };
                  setDraft(next);
                  apply(next);
                }}
                onInspect={logsOpen && !whole ? inspect : undefined}
              />
            )}

            {tab === "Quality" && qualityOn ? (
              <QualityPanel
                config={config}
                filters={applied}
                onOpenCost={() => setTab("Cost estimates")}
              />
            ) : tab === "Tools" && toolsOn ? (
              <ToolCallsPanel
                filters={applied}
                version={config.version}
                onInspectTraces={onInspectTraces}
              />
            ) : tab === "Insights" && insightsOn ? (
              <InsightsPanel
                filters={applied}
                version={config.version}
                csrf={csrf}
                canManage={can(config, "insights:manage")}
              />
            ) : error ? (
              <div className="analysis-error-state" role="alert">
                <strong>Analytics unavailable</strong>
                <p>{error}</p>
                <button className="identity-button" onClick={reload}>
                  Retry analytics
                </button>
              </div>
            ) : !report ? (
              <div className="analysis-loading" role="status">
                Loading analytics…
              </div>
            ) : (
              <>
                <div className="analysis-window">
                  <span>
                    {time(report.from)} — {time(report.to)} ·{" "}
                    {Intl.DateTimeFormat().resolvedOptions().timeZone}
                    {whole ? " · all teams of your organization" : ""}
                    {whole && !!config.feature_access && (
                      <Help>
                        Totals cover the entire organization. Each tab includes
                        the teams whose feature plans grant access to that tab.
                      </Help>
                    )}
                  </span>
                  <span>
                    {loading
                      ? "Refreshing…"
                      : report.rollup_coverage
                        ? `${report.rollup_coverage.days} complete days from rollups (built ${time(report.rollup_coverage.built_at)}) · edges from persisted events`
                        : "Persisted events · on-demand refresh"}
                    {featureAvailable(config, "analytics_comparison") &&
                    previous
                      ? " · compared with preceding equal interval"
                      : ""}
                  </span>
                  <ReadSourceNote source={report.read_store} />
                </div>
                {s!.requests === 0 && (
                  <div className="analysis-empty-note" role="status">
                    <span>
                      No persisted requests. Try a wider range or clear a
                      filter.
                    </span>
                  </div>
                )}
                {tab === "Usage" && (
                  <>
                    <div className="metric-grid">
                      <Metric
                        label="Requests"
                        value={compact(s!.requests)}
                        icon={<Waypoints />}
                        detail={
                          previous
                            ? periodChange(s!.requests, previous.requests)
                            : "Persisted requests"
                        }
                        color="violet"
                      />
                      <Metric
                        label="Reported tokens"
                        value={
                          s!.token_reports
                            ? compact(s!.input_tokens + s!.output_tokens)
                            : "Not reported"
                        }
                        icon={<Sparkles />}
                        detail={
                          s!.token_reports
                            ? number(s!.input_tokens) +
                              " input · " +
                              number(s!.output_tokens) +
                              " output"
                            : "No token counters reported"
                        }
                        color="mint"
                      />
                      <Metric
                        label="Average tokens / report"
                        value={
                          s!.token_reports
                            ? number(
                                Math.round(
                                  (s!.input_tokens + s!.output_tokens) /
                                    s!.token_reports,
                                ),
                              )
                            : "—"
                        }
                        icon={<Activity />}
                        detail={
                          number(s!.token_reports) +
                          " events with reported counters"
                        }
                        color="blue"
                      />
                      <Metric
                        label="Token coverage"
                        value={
                          coverage === null ? "—" : coverage.toFixed(1) + "%"
                        }
                        icon={<Clock3 />}
                        detail={
                          s!.calls === undefined
                            ? "Missing counters are not zero usage"
                            : number(s!.token_reports) +
                              " of " +
                              number(s!.calls) +
                              " calls · missing counters are not zero usage"
                        }
                        color="amber"
                      />
                    </div>
                    <div className="analysis-charts-grid">
                      <AnalyticsChart
                        report={report}
                        kind="requests"
                        title="Demand over time"
                      />
                      <AnalyticsChart
                        report={report}
                        kind="tokens"
                        title="Input & output tokens"
                      />
                    </div>
                    {whole && (
                      <OrganizationTeams
                        config={config}
                        report={report}
                        onTeam={(team) => {
                          const next = { ...applied, team };
                          setDraft(next);
                          apply(next);
                        }}
                        onLogs={
                          logsOpen ? (team) => inspect("team", team) : undefined
                        }
                      />
                    )}
                    <AnalyticsBreakdown
                      keyNames={keyNames}
                      report={report}
                      onFilter={(field, value) => {
                        const next = { ...applied, [field]: value };
                        setDraft(next);
                        apply(next);
                      }}
                      onLogs={logsOpen && !whole ? inspect : undefined}
                      onTraces={onInspectTraces ? traces : undefined}
                    />
                    {!!report.by_origin?.length && (
                      <section
                        className="panel analysis-status"
                        aria-label="Requests by origin"
                      >
                        <div className="analysis-section-head">
                          <h2 aria-label="By origin">
                            By origin
                            <Help>
                              Every call by how it entered: the application, the
                              Playground, the gateway's own judges, experiments
                              and helper calls. Helper calls and fallback
                              attempts are not requests of their own.
                            </Help>
                          </h2>
                        </div>
                        <div className="analysis-status-grid">
                          {originRows(report).map((item) => (
                            <div
                              key={item.key}
                              className={item.sub ? "origin-sub" : undefined}
                            >
                              <strong>{item.label}</strong>
                              <span>
                                {number(item.calls)}{" "}
                                {item.calls === 1 ? "call" : "calls"}
                              </span>
                              <b>{item.share.toFixed(1)}%</b>
                            </div>
                          ))}
                        </div>
                      </section>
                    )}
                    {featureAvailable(config, "cache_hit_savings") && (
                      <CacheSavings
                        filters={applied}
                        from={report.from}
                        to={report.to}
                      />
                    )}
                  </>
                )}
                {tab === "Performance" && (
                  <>
                    <div className="metric-grid">
                      <Metric
                        label="Average latency"
                        value={
                          s!.requests
                            ? number(Math.round(s!.average_latency_ms)) + " ms"
                            : "—"
                        }
                        icon={<Clock3 />}
                        detail="End-to-end, all stored requests"
                        color="violet"
                      />
                      <Metric
                        label="P95 latency"
                        value={
                          s!.requests && !s!.p95_unavailable
                            ? number(Math.round(s!.p95_latency_ms)) + " ms"
                            : "—"
                        }
                        icon={<Clock3 />}
                        detail={
                          s!.p95_unavailable
                            ? "Unavailable: complete days read from rollups"
                            : "95th percentile · not TTFT"
                        }
                        color="blue"
                      />
                      <Metric
                        label="Error rate"
                        value={
                          s!.requests
                            ? ratio(s!.errors, s!.requests)!.toFixed(1) + "%"
                            : "—"
                        }
                        icon={<Activity />}
                        detail={
                          number(s!.errors) + " requests with HTTP errors"
                        }
                        color="amber"
                      />
                      <Metric
                        label="Successful requests"
                        value={number(s!.success)}
                        icon={<Waypoints />}
                        detail={
                          s!.requests
                            ? ratio(s!.success, s!.requests)!.toFixed(1) +
                              "% success"
                            : "No stored requests"
                        }
                        color="mint"
                      />
                    </div>
                    <div className="analysis-charts-grid">
                      <AnalyticsChart
                        report={report}
                        kind="latency"
                        title="Latency over time"
                      />
                      <AnalyticsChart
                        report={report}
                        kind="errors"
                        title="Error rate over time"
                      />
                    </div>
                    {featureAvailable(config, "analytics_status_breakdown") && (
                      <section
                        className="panel analysis-status"
                        aria-label="HTTP response distribution"
                      >
                        <div className="analysis-section-head">
                          <h2 aria-label="HTTP response distribution">
                            HTTP response distribution
                            <Help>Codes alone do not establish root cause</Help>
                          </h2>
                        </div>
                        <div className="analysis-status-grid">
                          {(report.by_status || []).map((item) => (
                            <div key={item.name}>
                              <strong
                                className={
                                  item.errors
                                    ? "analysis-error"
                                    : "analysis-success"
                                }
                              >
                                {item.name}
                              </strong>
                              <span>{number(item.requests)} requests</span>
                              <b>
                                {(
                                  ratio(item.requests, s!.requests) ?? 0
                                ).toFixed(1)}
                                %
                              </b>
                            </div>
                          ))}
                        </div>
                      </section>
                    )}
                    <AnalyticsBreakdown
                      keyNames={keyNames}
                      report={report}
                      onFilter={(field, value) => {
                        const next = { ...applied, [field]: value };
                        setDraft(next);
                        apply(next);
                      }}
                      onLogs={logsOpen && !whole ? inspect : undefined}
                      onTraces={onInspectTraces ? traces : undefined}
                    />
                  </>
                )}
                {tab === "Consumers" && (
                  <>
                    <div className="analysis-story-heading">
                      <div className="eyebrow">USAGE OWNERSHIP</div>
                      <h2 aria-label="Follow usage back to the workload.">
                        Follow usage back to the workload.
                        <Help>
                          Compare teams, principals and keys within your
                          authorized scope. A principal identifies the calling
                          workload; it is not a console user.
                        </Help>
                      </h2>
                    </div>
                    <AnalyticsBreakdown
                      keyNames={keyNames}
                      report={report}
                      consumers
                      onFilter={(field, value) => {
                        const next = { ...applied, [field]: value };
                        setDraft(next);
                        apply(next);
                      }}
                      onLogs={logsOpen && !whole ? inspect : undefined}
                      onTraces={onInspectTraces ? traces : undefined}
                    />
                    {featureAvailable(config, "identity_ownership") && (
                      <AnalyticsOwners
                        filters={applied}
                        from={report.from}
                        to={report.to}
                        onLogs={
                          logsOpen && !whole
                            ? (owner: string) => {
                                const {
                                  tag_dimension: _d,
                                  organization: _o,
                                  ...slice
                                } = applied;
                                onInspectLogs({
                                  ...slice,
                                  owner,
                                  range: "custom",
                                  from: report.from,
                                  to: report.to,
                                });
                              }
                            : undefined
                        }
                      />
                    )}
                  </>
                )}
                {tab === "Savings" &&
                  featureAvailable(config, "cost_optimization") &&
                  (whole ? (
                    // Savings are computed for one team: without a team the
                    // server would answer for the first one, not for the
                    // organization.
                    <div className="analysis-empty-note" role="status">
                      <strong>Savings are shown one team at a time.</strong>
                      <span>
                        Choose a team in the filters to see what its cache and
                        routing saved.
                      </span>
                    </div>
                  ) : (
                    <SavingsPanel
                      from={report.from}
                      to={report.to}
                      team={applied.team}
                    />
                  ))}
                {tab === "Prompt caching" &&
                  featureAvailable(config, "cost_optimization") && (
                    <PromptCachingPanel
                      from={report.from}
                      to={report.to}
                      team={applied.team}
                    />
                  )}
                {tab === "Cost estimates" &&
                  featureAvailable(config, "usage_valuation") && (
                    <UsageValuationPanel
                      report={report}
                      revalue={
                        featureAvailable(config, "usage_revaluation") &&
                        can(config, "valuation:revalue")
                      }
                      csrf={csrf}
                      principal={applied.principal}
                      model={applied.model}
                      team={applied.team}
                      organization={organization}
                      provider={applied.provider}
                      keyID={applied.key_id}
                      operation={applied.operation}
                      tags={applied.tags}
                      tagDimension={applied.tag_dimension}
                      origin={
                        featureAvailable(config, "evaluation_tracing")
                          ? applied.origin
                          : ""
                      }
                      traces={featureAvailable(config, "trace_explorer")}
                      customers={featureAvailable(config, "customer_portal")}
                      pricingCoverage={featureAvailable(
                        config,
                        "pricing_coverage",
                      )}
                    />
                  )}
                <UsageTagBreakdown report={report} />
                <div className="analysis-footer">
                  <span>
                    Measurement details
                    <Help>
                      Only persisted metadata is analyzed. Estimates and
                      reported counters may be incomplete.
                      {featureAvailable(config, "metadata_retention") &&
                        " Retention can remove earlier metadata."}
                      {logsOpen &&
                        whole &&
                        " To inspect requests in logs, open a team’s requests from its row in the Usage tab."}
                    </Help>
                  </span>
                  {logsOpen && !whole && (
                    <button
                      className="identity-button"
                      onClick={() => inspect()}
                    >
                      Inspect this selection in logs <ArrowRight size={14} />
                    </button>
                  )}
                  {onInspectTraces && (
                    <button
                      className="identity-button"
                      onClick={() => traces()}
                    >
                      Open this selection in Traces <ArrowRight size={14} />
                    </button>
                  )}
                </div>
              </>
            )}
          </section>
          {!!config.features.evaluation_monitors &&
            can(config, "monitors:read") && (
              <MonitorsStrip version={config.version} />
            )}
          {featureAvailable(config, "analytics_export") && (
            <AnalyticsExport
              report={report}
              principal={applied.principal}
              model={applied.model}
              team={applied.team}
              organization={organization}
              provider={applied.provider}
              keyID={applied.key_id}
              operation={applied.operation}
              tags={applied.tags}
              tagDimension={applied.tag_dimension}
              disabled={loading}
            />
          )}
          {showDiagnostics && (
            <details className="feature-group panel analysis-fold">
              <summary>Analytics storage and coverage</summary>
              {featureAvailable(config, "analytics_rollups") && (
                <DailyRollups
                  config={config}
                  team={applied.team}
                  organization={organization}
                />
              )}
              {featureAvailable(config, "stage_denominators") &&
                !["team_viewer", "team_admin", "user"].includes(
                  config.admin_role || "",
                ) && <StageCoverage config={config} />}
              <AnalyticsStoreStatus config={config} />
            </details>
          )}
          {featureAvailable(config, "analytics_saved_views") && (
            <details className="feature-group panel analysis-fold">
              <summary>Saved views</summary>
              <SavedViews
                config={config}
                csrf={csrf}
                applied={applied}
                active={activeView}
                onOpen={(view) => {
                  const next = filtersFromDefinition(view.definition, initial);
                  setActiveView(view);
                  setDraft(next);
                  apply(next);
                  document
                    .getElementById("usage-view-heading")
                    ?.scrollIntoView({ block: "start" });
                }}
                onClose={() => setActiveView(null)}
              />
            </details>
          )}
        </>
      )}
    </div>
  );
}
