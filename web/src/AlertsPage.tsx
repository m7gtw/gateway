import { Modal } from "./Modal";
import { RowMenu } from "./RowMenu";
import { useTeamNames } from "./teamNames";
import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
import { featureAvailable } from "./featureAccess";
import { type ReactNode, useEffect, useRef, useState } from "react";
import {
  BellOff,
  BellRing,
  Check,
  CheckCheck,
  FlaskConical,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
  X,
} from "lucide-react";
import { api, can, type Config } from "./api";
import { Empty } from "./components";
import { TabStrip } from "./TabStrip";
import type { LogFilters } from "./logQuery";
import {
  alertChannelsFor,
  alertFilterText,
  alertLogFilters,
  alertMuteChoices,
  alertOwner,
  alertRuleDraftOf,
  alertRulePayload,
  alertRuleProblem,
  alertRuleSummary,
  alertRuleTiming,
  alertValueText,
  newAlertRuleDraft,
  type Alert,
  type AlertBuiltin,
  type AlertFilterOp,
  type AlertPage,
  type AlertPreview,
  type AlertRuleDraft,
  type AlertRuleList,
  type AlertRuleView,
  type AlertSample,
  type AlertScope,
  promptSignalFallback,
} from "./alertRules";
import "./alerts.css";

type Props = {
  config: Config;
  csrf: string;
  // Each link is offered only when its page is on and the role may open it.
  onOpenRequest?: (requestID: string) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
  onInspectLogs?: (filters: Partial<LogFilters>) => void;
  // A query another screen asks a new rule for (trace_query): the editor
  // opens on a scheduled rule of that signal with the query, to review,
  // preview and save.
  seedRule?: { signal: "requests" | "spans"; query: string };
  onSeedTaken?: () => void;
};

type StateFilter = "active" | "open" | "acknowledged" | "resolved" | "all";

const stateQuery: Record<StateFilter, string> = {
  active: "open,acknowledged",
  open: "open",
  acknowledged: "acknowledged",
  resolved: "resolved",
  all: "",
};

function when(v?: string): string {
  return v ? new Date(v).toLocaleString() : "";
}

export function AlertsPage(props: Props) {
  const { config, csrf } = props;
  // A change of identity, role or flag remounts the page, so nothing read
  // under one authority is shown or sent under another.
  const authority = JSON.stringify([
    config.admin_user_id,
    config.admin_role,
    [...config.permissions].sort(),
    !!config.features.alert_rules,
    csrf,
  ]);
  return <AlertsContent key={authority} {...props} />;
}

function AlertsContent({
  config,
  csrf,
  onOpenRequest,
  onOpenTrace,
  onInspectLogs,
  seedRule,
  onSeedTaken,
}: Props) {
  const [tab, setTab] = useState<"alerts" | "rules">("alerts");
  const [denied, setDenied] = useState(false);
  const canManage = can(config, "alert_rules:manage") && !denied;
  const [page, setPage] = useState<AlertPage | null>(null);
  const [rules, setRules] = useState<AlertRuleList | null>(null);
  const [state, setState] = useState<StateFilter>("active");
  const [severity, setSeverity] = useState("");
  const [query, setQuery] = useState("");
  const [applied, setApplied] = useState("");
  const [expanded, setExpanded] = useState("");
  const [message, setMessage] = useState<{
    text: string;
    ok: boolean;
    row?: string;
  }>({ text: "", ok: true });
  const [busy, setBusy] = useState(false);
  const [draft, setDraft] = useState<AlertRuleDraft | null>(null);
  const [preview, setPreview] = useState<AlertPreview | null>(null);
  const alive = useRef(true);
  const request = useRef(0);
  const filters = useRef({ state, severity, applied });
  filters.current = { state, severity, applied };
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      request.current++;
    };
  }, []);

  function alertsPath(cursor?: string) {
    const f = filters.current;
    const q = new URLSearchParams({ limit: "50" });
    if (stateQuery[f.state]) q.set("state", stateQuery[f.state]);
    if (f.severity) q.set("severity", f.severity);
    if (f.applied) q.set("q", f.applied);
    if (cursor) q.set("cursor", cursor);
    return "/alerts?" + q.toString();
  }
  async function load() {
    const id = ++request.current;
    try {
      const [alerts, list] = await Promise.all([
        api<AlertPage>(alertsPath()),
        api<AlertRuleList>("/alert-rules"),
      ]);
      if (!alive.current || id !== request.current) return;
      setPage(alerts);
      setRules(list);
    } catch (e) {
      if (!alive.current || id !== request.current) return;
      setMessage({ text: (e as Error).message, ok: false });
    }
  }
  useEffect(() => {
    void load();
  }, [state, severity, applied]);

  async function more() {
    if (!page?.next_cursor) return;
    const id = request.current;
    try {
      const next = await api<AlertPage>(alertsPath(page.next_cursor));
      if (!alive.current || id !== request.current) return;
      setPage({
        ...next,
        data: [...page.data, ...next.data],
        can_manage: [...page.can_manage, ...next.can_manage],
      });
    } catch (e) {
      if (alive.current) setMessage({ text: (e as Error).message, ok: false });
    }
  }

  async function run(
    action: () => Promise<unknown>,
    done: string,
    row?: string,
  ) {
    setBusy(true);
    setMessage({ text: "", ok: true });
    try {
      await action();
      if (!alive.current) return false;
      setMessage({ text: done, ok: true, row });
      await load();
      return true;
    } catch (e) {
      if (!alive.current) return false;
      const status = (e as { status?: number }).status;
      if (status === 401 || status === 403) {
        // The server is the authority: stop offering writes it refuses.
        setDenied(true);
        setDraft(null);
        setPreview(null);
      }
      setMessage({ text: (e as Error).message, ok: false, row });
      return false;
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  const post = (path: string, body: unknown = {}) =>
    api(path, { method: "POST", body: JSON.stringify(body) }, csrf);

  function act(alert: Alert, action: string, duration?: string) {
    void run(
      () =>
        post(
          `/alerts/${encodeURIComponent(alert.id)}/${action}`,
          duration ? { duration } : {},
        ),
      action === "acknowledge"
        ? "Alert acknowledged"
        : action === "resolve"
          ? "Alert resolved"
          : action === "mute"
            ? "Alert muted"
            : "Alert unmuted",
      alert.id,
    );
  }

  function openEditor(next: AlertRuleDraft) {
    setPreview(null);
    setDraft(next);
    setTab("rules");
  }
  function newRule(builtin?: AlertBuiltin) {
    if (!rules) return;
    const scope: AlertScope = rules.write.all
      ? "global"
      : rules.write.scopes.includes("team")
        ? "team"
        : (rules.write.scopes[0] ?? "team");
    openEditor(
      newAlertRuleDraft(
        scope,
        rules.write.teams[0] ?? "",
        rules.write.organization,
        builtin,
      ),
    );
  }
  useEffect(() => {
    if (!seedRule || !rules || !canManage) return;
    const scope: AlertScope = rules.write.all
      ? "global"
      : rules.write.scopes.includes("team")
        ? "team"
        : (rules.write.scopes[0] ?? "team");
    openEditor({
      ...newAlertRuleDraft(
        scope,
        rules.write.teams[0] ?? "",
        rules.write.organization,
      ),
      name: "Matches of a query",
      mode: "scheduled",
      signal: seedRule.signal,
      filters: [],
      query: seedRule.query,
      threshold: "1",
    });
    onSeedTaken?.();
    // Opened once per seed, when the rules have loaded.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [seedRule, rules, canManage]);
  function save() {
    if (!draft || alertRuleProblem(draft)) return;
    const rule = alertRulePayload(draft);
    void run(
      () =>
        draft.id
          ? api(
              `/alert-rules/${encodeURIComponent(draft.id)}`,
              {
                method: "PUT",
                body: JSON.stringify({ version: draft.version, rule }),
              },
              csrf,
            )
          : post("/alert-rules", rule),
      draft.id ? "Rule saved" : "Rule created",
    ).then((ok) => {
      if (ok && alive.current) {
        setDraft(null);
        setPreview(null);
      }
    });
  }
  async function backtest() {
    if (!draft || alertRuleProblem(draft)) return;
    setBusy(true);
    setMessage({ text: "", ok: true });
    setPreview(null);
    try {
      const out = (await post(
        "/alert-rules/preview",
        alertRulePayload(draft),
      )) as AlertPreview;
      if (alive.current) setPreview(out);
    } catch (e) {
      if (alive.current) setMessage({ text: (e as Error).message, ok: false });
    } finally {
      if (alive.current) setBusy(false);
    }
  }

  const teamNames = useTeamNames();
  const counts = page?.counts ?? { open: 0, acknowledged: 0, resolved: 0 };
  const notice = message.text && (
    <div
      className={message.ok ? "success-banner" : "identity-message"}
      role="status"
    >
      {message.text}
    </div>
  );
  const noticeOnRow =
    message.row &&
    (tab === "alerts"
      ? page?.data.some((alert) => alert.id === message.row)
      : rules?.alert_rules.items.some((rule) => rule.id === message.row));
  const docs = config.docs_site_url
    ? config.docs_site_url.replace(/\/$/, "") + "/features/alert-rules/"
    : "";
  return (
    <div className="alerts-page">
      <div className="page-heading">
        <PageTitle title="Alerts">
          Acknowledge alerts you’re working on, resolve them when you finish, or
          mute notifications.
          {docs && (
            <>
              {" "}
              <a href={docs} target="_blank" rel="noreferrer">
                How alert rules work
              </a>
            </>
          )}
        </PageTitle>
        {canManage && !!rules?.write.scopes.length ? (
          !draft && (
            <button
              className="identity-button primary"
              onClick={() => newRule()}
            >
              <Plus size={16} /> New rule
            </button>
          )
        ) : (
          <button
            className="identity-button primary"
            onClick={() => void load()}
            disabled={busy}
          >
            <RefreshCw size={15} /> Refresh
          </button>
        )}
      </div>
      <TabStrip
        label="Alerts sections"
        tabs={[
          { id: "alerts", label: "Alerts", count: counts.open },
          {
            id: "rules",
            label: "Rules",
            count: rules?.alert_rules.items.length ?? -1,
          },
        ]}
        value={tab}
        onChange={setTab}
      />
      {!noticeOnRow && notice}
      {tab === "alerts" && (
        <>
          <form
            className="alerts-filters"
            data-records-filter
            aria-label="Alert filters"
            onSubmit={(e) => {
              e.preventDefault();
              setApplied(query.trim());
            }}
          >
            <input
              type="search"
              aria-label="Search alerts"
              value={query}
              maxLength={100}
              placeholder="Title, rule or group"
              onChange={(e) => setQuery(e.target.value)}
            />
            <select
              aria-label="State"
              value={state}
              onChange={(e) => setState(e.target.value as StateFilter)}
            >
              <option value="active">
                Active ({counts.open + counts.acknowledged})
              </option>
              <option value="open">Open ({counts.open})</option>
              <option value="acknowledged">
                Acknowledged ({counts.acknowledged})
              </option>
              <option value="resolved">Resolved ({counts.resolved})</option>
              <option value="all">All states</option>
            </select>
            <select
              aria-label="Severity"
              value={severity}
              onChange={(e) => setSeverity(e.target.value)}
            >
              <option value="">Any severity</option>
              <option value="critical">Critical</option>
              <option value="warning">Warning</option>
              <option value="info">Info</option>
            </select>
            <button className="identity-button" type="submit">
              Apply
            </button>
            {canManage && !!rules?.write.scopes.length && (
              <button
                className="identity-button"
                type="button"
                onClick={() => void load()}
                disabled={busy}
              >
                <RefreshCw size={15} /> Refresh
              </button>
            )}
          </form>
          {!page || !page.data.length ? (
            <p
              className="alerts-empty"
              role={page ? undefined : "status"}
              data-records
            >
              {!page
                ? "Loading alerts…"
                : state === "active"
                  ? "No active alerts"
                  : "No alerts match these filters"}
            </p>
          ) : (
            <div
              className="panel alerts-list"
              aria-label="Alert results"
              data-records
            >
              {page.data.map((alert, i) => (
                <AlertCard
                  key={alert.id}
                  alert={alert}
                  notice={message.row === alert.id ? notice : undefined}
                  teamName={
                    alert.team_id ? teamNames[alert.team_id] : undefined
                  }
                  manage={canManage && page.can_manage[i]}
                  busy={busy}
                  open={expanded === alert.id}
                  onToggle={() =>
                    setExpanded(expanded === alert.id ? "" : alert.id)
                  }
                  onAct={act}
                  onOpenRequest={onOpenRequest}
                  onOpenTrace={onOpenTrace}
                  onInspectLogs={onInspectLogs}
                />
              ))}
              {page.next_cursor && (
                <button className="identity-button" onClick={() => void more()}>
                  Load older alerts
                </button>
              )}
            </div>
          )}
        </>
      )}
      {tab === "rules" && rules && (
        <RulesTab
          formError={!message.ok ? message.text : ""}
          queryLanguage={featureAvailable(config, "trace_query")}
          rules={rules}
          rowNotice={(id) => (message.row === id ? notice : undefined)}
          canManage={canManage}
          busy={busy}
          draft={draft}
          preview={preview}
          setDraft={(d) => {
            setDraft(d);
            setPreview(null);
          }}
          onNew={newRule}
          onRefresh={() => void load()}
          onEdit={(r) => openEditor(alertRuleDraftOf(r))}
          onSave={save}
          onPreview={() => void backtest()}
          onMute={(r, duration) =>
            void run(
              () =>
                post(`/alert-rules/${encodeURIComponent(r.id)}/mute`, {
                  duration,
                }),
              duration ? "Rule muted" : "Rule unmuted",
              r.id,
            )
          }
          onDelete={(r) =>
            void run(
              () =>
                api(
                  `/alert-rules/${encodeURIComponent(r.id)}?version=${r.version}`,
                  { method: "DELETE" },
                  csrf,
                ),
              "Rule deleted; its active alerts were resolved",
              r.id,
            )
          }
          onOpenRequest={onOpenRequest}
          onOpenTrace={onOpenTrace}
        />
      )}
      {tab === "rules" && !rules && <Empty label="Loading rules" compact />}
    </div>
  );
}

function Samples({
  samples,
  onOpenRequest,
  onOpenTrace,
}: {
  samples: AlertSample[];
  onOpenRequest?: (id: string) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  if (!samples.length) return null;
  return (
    <div className="alerts-samples" aria-label="Matched samples">
      {samples.map((s, i) => (
        <div key={(s.span_id || s.request_id || "") + i}>
          <span>
            <strong>{s.name || s.model || "request"}</strong>
            <small>
              {when(s.at)}
              {s.model ? ` · ${s.model}` : ""}
              {s.provider ? ` · ${s.provider}` : ""}
              {s.status ? ` · ${s.status}` : ""}
              {s.error_code ? ` · ${s.error_code}` : ""} · {s.duration_ms} ms
            </small>
          </span>
          <span className="alerts-sample-links">
            {s.request_id && onOpenRequest && (
              <button
                className="identity-button"
                onClick={() => onOpenRequest(s.request_id!)}
              >
                Request
              </button>
            )}
            {s.trace_id && onOpenTrace && (
              <button
                className="identity-button"
                onClick={() => onOpenTrace(s.trace_id!, s.span_id)}
              >
                Trace
              </button>
            )}
            {!onOpenRequest && !onOpenTrace && (
              <code>{s.request_id || s.trace_id}</code>
            )}
          </span>
        </div>
      ))}
    </div>
  );
}

function Series({ alert }: { alert: Alert }) {
  const d = alert.detail;
  if (!d.series?.length) return null;
  const points = d.series.map((p) => ({
    label: p.day ?? (p.from ? new Date(p.from).toLocaleDateString() : ""),
    value: p.requests ?? p.value,
  }));
  const top = Math.max(1, ...points.map((p) => p.value ?? 0));
  return (
    <div
      className="alerts-series"
      role="img"
      aria-label={`Daily ${d.metric ?? "requests"}: ${points.map((p) => `${p.label} ${p.value ?? "unknown"}`).join(", ")}`}
    >
      {points.map((p, i) => (
        <span
          key={p.label + i}
          title={`${p.label}: ${p.value === undefined ? "unknown" : alertValueText(d.metric, p.value)}`}
        >
          <i
            className={p.value === undefined ? "unknown" : ""}
            style={{
              height: `${p.value === undefined ? 100 : Math.max(2, (100 * p.value) / top)}%`,
            }}
          />
        </span>
      ))}
    </div>
  );
}

function AlertCard({
  alert,
  notice,
  teamName,
  manage,
  busy,
  open,
  onToggle,
  onAct,
  onOpenRequest,
  onOpenTrace,
  onInspectLogs,
}: {
  alert: Alert;
  notice?: ReactNode;
  teamName?: string;
  manage: boolean;
  busy: boolean;
  open: boolean;
  onToggle: () => void;
  onAct: (alert: Alert, action: string, duration?: string) => void;
  onOpenRequest?: (id: string) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
  onInspectLogs?: (filters: Partial<LogFilters>) => void;
}) {
  const d = alert.detail;
  const [mute, setMute] = useState("1h");
  const [choosingMute, setChoosingMute] = useState(false);
  const canMute = manage && alert.state !== "resolved" && !alert.muted_until;
  return (
    <article
      className={`alerts-card ${alert.state}`}
      data-testid="alert-card"
      aria-label={alert.title}
    >
      <div className="alerts-row">
        <div>
          <h3>
            <button
              className="identity-link"
              onClick={onToggle}
              aria-expanded={open}
              title={alert.id}
            >
              {alert.title}
            </button>
          </h3>
          <p className="alerts-meta">
            {alert.source === "rule"
              ? "Rule"
              : alert.source.replaceAll("_", " ")}{" "}
            <strong>{alert.rule_name}</strong>
            {alert.group
              ? ` · ${d.group_by ?? "group"} ${alert.group}`
              : ""} ·{" "}
            {alert.occurrences === 1
              ? "seen once"
              : `seen ${alert.occurrences} times`}{" "}
            · first {when(alert.first_seen_at)} · last{" "}
            {when(alert.last_seen_at)}
            {alert.acknowledged_by
              ? ` · acknowledged by ${alert.acknowledged_by}`
              : ""}
            {alert.resolved_by ? ` · resolved by ${alert.resolved_by}` : ""}
          </p>
        </div>
        <header>
          <span className={`alerts-severity ${alert.severity}`}>
            {alert.severity}
          </span>
          <span className={`alerts-state ${alert.state}`}>{alert.state}</span>
          {alert.muted_until && (
            <span className="alerts-muted">
              <BellOff size={12} /> muted until {when(alert.muted_until)}
            </span>
          )}
          <span className="alerts-owner" title={alert.team_id}>
            {teamName || alertOwner(alert)}
          </span>
        </header>
        <RowMenu label={`Manage ${alert.title}`}>
          <button className="identity-button" onClick={onToggle}>
            {open ? "Hide details" : "Details"}
          </button>
          {onInspectLogs && d.signal !== "spans" && d.signal !== "prompts" && (
            <button
              className="identity-button"
              onClick={() =>
                onInspectLogs(alertLogFilters(alert) as Partial<LogFilters>)
              }
            >
              Matching logs
            </button>
          )}
          {manage && alert.state === "open" && (
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => onAct(alert, "acknowledge")}
            >
              <Check size={14} /> Acknowledge
            </button>
          )}
          {manage && alert.state !== "resolved" && (
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => onAct(alert, "resolve")}
            >
              <CheckCheck size={14} /> Resolve
            </button>
          )}
          {canMute && (
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => setChoosingMute(true)}
            >
              <BellOff size={14} /> Mute…
            </button>
          )}
          {manage && alert.muted_until && (
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => onAct(alert, "unmute")}
            >
              <BellRing size={14} /> Unmute
            </button>
          )}
        </RowMenu>
      </div>
      {notice}
      {canMute && choosingMute && (
        <div className="alerts-mute-editor">
          <span className="alerts-mute">
            <select
              aria-label={`Mute duration for ${alert.title}`}
              value={mute}
              onChange={(e) => setMute(e.target.value)}
            >
              {alertMuteChoices.map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
            </select>
            <button
              className="identity-button"
              disabled={busy}
              onClick={() => {
                setChoosingMute(false);
                onAct(alert, "mute", mute);
              }}
            >
              <BellOff size={14} /> Mute
            </button>
          </span>
          <button
            className="identity-button"
            onClick={() => setChoosingMute(false)}
          >
            Cancel
          </button>
        </div>
      )}
      {open && (
        <div className="alerts-detail" data-testid="alert-detail">
          <dl>
            {d.value !== undefined && (
              <>
                <dt>{d.metric ?? "value"}</dt>
                <dd>{alertValueText(d.metric, d.value)}</dd>
              </>
            )}
            {d.threshold !== undefined && (
              <>
                <dt>Threshold</dt>
                <dd>
                  {d.operator} {alertValueText(d.metric, d.threshold)}
                </dd>
              </>
            )}
            {d.baseline !== undefined && (
              <>
                <dt>Daily baseline</dt>
                <dd>
                  {alertValueText(d.metric, d.baseline)} over {d.baseline_days}{" "}
                  days (fires at {d.multiplier}× and {d.minimum_increase} above)
                </dd>
              </>
            )}
            {d.deprecation_date && (
              <>
                <dt>Deprecation date</dt>
                <dd>{d.deprecation_date}</dd>
              </>
            )}
            {d.upstream_model && (
              <>
                <dt>Upstream model</dt>
                <dd>{d.upstream_model}</dd>
              </>
            )}
            {d.last_request_at && (
              <>
                <dt>Last request</dt>
                <dd>{when(d.last_request_at)}</dd>
              </>
            )}
            {d.window_from && (
              <>
                <dt>Window</dt>
                <dd>
                  {when(d.window_from)} to {when(d.window_to)}
                </dd>
              </>
            )}
            {d.filters && (
              <>
                <dt>Matched</dt>
                <dd>
                  {d.signal} where {alertFilterText(d.filters)}
                </dd>
              </>
            )}
            <dt>Notifications</dt>
            <dd>
              {alert.notifications}
              {alert.notified_at ? `, last ${when(alert.notified_at)}` : ""}
            </dd>
            <dt>Alert ID</dt>
            <dd>
              <code>{alert.id}</code>
            </dd>
          </dl>
          <Series alert={alert} />
          {d.detail_dropped && (
            <p className="muted">
              The detail of this alert was too large to keep.
            </p>
          )}
          <Samples
            samples={d.samples ?? []}
            onOpenRequest={onOpenRequest}
            onOpenTrace={onOpenTrace}
          />
        </div>
      )}
    </article>
  );
}

function RulesTab({
  formError,
  queryLanguage,
  rules,
  rowNotice,
  canManage,
  busy,
  draft,
  preview,
  setDraft,
  onNew,
  onRefresh,
  onEdit,
  onSave,
  onPreview,
  onMute,
  onDelete,
  onOpenRequest,
  onOpenTrace,
}: {
  formError: string;
  queryLanguage: boolean;
  rules: AlertRuleList;
  rowNotice: (id: string) => ReactNode;
  canManage: boolean;
  busy: boolean;
  draft: AlertRuleDraft | null;
  preview: AlertPreview | null;
  setDraft: (d: AlertRuleDraft | null) => void;
  onNew: (builtin?: AlertBuiltin) => void;
  onRefresh: () => void;
  onEdit: (rule: AlertRuleView) => void;
  onSave: () => void;
  onPreview: () => void;
  onMute: (rule: AlertRuleView, duration: string) => void;
  onDelete: (rule: AlertRuleView) => void;
  onOpenRequest?: (id: string) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const writable = canManage && rules.write.scopes.length > 0;
  const enabled = new Set(
    rules.alert_rules.items.map((r) => r.builtin).filter(Boolean),
  );
  const teamNames = useTeamNames();
  return (
    <>
      {draft && (
        <RuleEditor
          formError={formError}
          queryLanguage={queryLanguage}
          rules={rules}
          draft={draft}
          setDraft={setDraft}
          busy={busy}
          preview={preview}
          onSave={onSave}
          onPreview={onPreview}
          onOpenRequest={onOpenRequest}
          onOpenTrace={onOpenTrace}
        />
      )}
      {!rules.alert_rules.items.length ? (
        <p className="alerts-empty" data-records>
          No alert rules yet
        </p>
      ) : (
        <div
          className="panel alerts-list"
          aria-label="Alert rule results"
          data-records
        >
          {rules.alert_rules.items.map((rule) => (
            <article
              className={`alerts-card rule ${rule.disabled ? "disabled" : ""}`}
              key={rule.id}
              data-testid="alert-rule"
              aria-label={rule.name}
            >
              <div className="alerts-row">
                <div>
                  <h3 title={rule.id}>{rule.name}</h3>
                  <p className="alerts-meta">{alertRuleSummary(rule)}</p>
                  <p className="alerts-meta">
                    {alertRuleTiming(rule)} · cooldown {rule.applied.cooldown} ·{" "}
                    {rule.channels?.length
                      ? `channels ${rule.channels.join(", ")}`
                      : "no channel"}
                    {rule.state.evaluated_at
                      ? ` · last scan ${when(rule.state.evaluated_at)}${rule.state.read_store ? ` (${rule.state.read_store.replace("_", " ")})` : ""}`
                      : ""}
                    {rule.state.error_class
                      ? ` · ${rule.state.error_class}`
                      : ""}
                    {rule.state.next_due_at
                      ? ` · next ${when(rule.state.next_due_at)}`
                      : ""}
                  </p>
                </div>
                <header>
                  <span className={`alerts-severity ${rule.applied.severity}`}>
                    {rule.applied.severity}
                  </span>
                  <span
                    className={`alerts-state ${rule.disabled ? "resolved" : "open"}`}
                  >
                    {rule.disabled ? "Disabled" : "Enabled"}
                  </span>
                  {rule.state.outcome && (
                    <span className={`alerts-outcome ${rule.state.outcome}`}>
                      {rule.state.outcome === "no_data"
                        ? "no data"
                        : rule.state.outcome}
                    </span>
                  )}
                  {rule.state.muted_until && (
                    <span className="alerts-muted">
                      <BellOff size={12} /> muted until{" "}
                      {when(rule.state.muted_until)}
                    </span>
                  )}
                  <span className="alerts-owner">
                    <span title={rule.team_id}>
                      {rule.team_id && teamNames[rule.team_id]
                        ? teamNames[rule.team_id]
                        : alertOwner(rule)}
                    </span>{" "}
                    · {rule.source === "yaml" ? "YAML" : "console"}
                  </span>
                </header>
                {canManage && (rule.can_manage || rule.can_mute) && (
                  <RowMenu label={`Manage ${rule.name}`}>
                    {rule.can_manage && (
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() => onEdit(rule)}
                      >
                        <Pencil size={14} /> Edit
                      </button>
                    )}
                    {rule.can_mute && (
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() =>
                          onMute(rule, rule.state.muted_until ? "" : "24h")
                        }
                      >
                        {rule.state.muted_until ? (
                          <>
                            <BellRing size={14} /> Unmute
                          </>
                        ) : (
                          <>
                            <BellOff size={14} /> Mute 1 day
                          </>
                        )}
                      </button>
                    )}
                    {rule.can_manage && (
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() => {
                          if (
                            window.confirm(
                              `Delete the rule "${rule.name}"? Its active alerts are resolved.`,
                            )
                          )
                            onDelete(rule);
                        }}
                      >
                        <Trash2 size={14} /> Delete
                      </button>
                    )}
                  </RowMenu>
                )}
              </div>
              {rowNotice(rule.id)}
            </article>
          ))}
        </div>
      )}
      <details
        className="feature-group panel alerts-builtin"
        aria-label="Built-in rules"
      >
        <summary>Built-in rules</summary>
        {rules.catalog.builtin.map((b) => (
          <div className="alerts-builtin-row" key={b.id}>
            <span>
              <strong>{b.name}</strong>
              <small>
                {b.description}
                {b.multiplier
                  ? ` Fires at ${b.multiplier}× the baseline and ${b.minimum_increase} above it.`
                  : ""}{" "}
                Cron {b.schedule} (UTC).
              </small>
            </span>
            <span className="alerts-builtin-state">
              {enabled.has(b.id) ? "on" : "off"}
            </span>
            {writable && (
              <button
                className="identity-button"
                disabled={busy || !!draft}
                onClick={() => onNew(b)}
              >
                <Plus size={14} /> Turn on
              </button>
            )}
          </div>
        ))}
      </details>
      <details className="feature-group panel alerts-builtin">
        <summary>Rule diagnostics</summary>
        {writable && (
          <button
            className="identity-button"
            onClick={onRefresh}
            disabled={busy}
          >
            <RefreshCw size={15} /> Refresh
          </button>
        )}
        <p>Scan interval: {rules.alert_rules.tick}</p>
        <p>
          {rules.delivery
            ? "Alert delivery enabled."
            : "Enable alert_channels to deliver notifications."}
        </p>
      </details>
    </>
  );
}

function RuleEditor({
  formError,
  queryLanguage,
  rules,
  draft,
  setDraft,
  busy,
  preview,
  onSave,
  onPreview,
  onOpenRequest,
  onOpenTrace,
}: {
  formError: string;
  // trace_query is on: a scheduled rule may carry a query.
  queryLanguage: boolean;
  rules: AlertRuleList;
  draft: AlertRuleDraft;
  setDraft: (d: AlertRuleDraft | null) => void;
  busy: boolean;
  preview: AlertPreview | null;
  onSave: () => void;
  onPreview: () => void;
  onOpenRequest?: (id: string) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const set = (patch: Partial<AlertRuleDraft>) =>
    setDraft({ ...draft, ...patch });
  const builtin = rules.catalog.builtin.find((b) => b.id === draft.builtin);
  const deprecated = draft.builtin === "deprecated_model_traffic";
  const signal =
    rules.catalog.signals[draft.builtin ? "requests" : draft.signal] ??
    promptSignalFallback;
  const problem = alertRuleProblem(draft);
  const channels = alertChannelsFor(
    rules.channels,
    draft.scope,
    draft.team_id,
    draft.organization_id,
  );
  const isNew = !draft.id;
  const scheduled = !!draft.builtin || draft.mode === "scheduled";
  return (
    <Modal
      title={
        isNew
          ? builtin
            ? `Turn on: ${builtin.name}`
            : "New alert rule"
          : `Edit ${draft.name}`
      }
      onClose={() => setDraft(null)}
      busy={busy}
      wide
    >
      {formError && (
        <p role="alert" className="identity-message">
          {formError}
        </p>
      )}
      <div className="identity-form alerts-editor">
        {builtin && <p className="alerts-meta">{builtin.description}</p>}
        <div className="identity-grid">
          <label>
            Name
            <input
              value={draft.name}
              maxLength={120}
              placeholder="5xx burst on checkout"
              onChange={(e) => set({ name: e.target.value })}
            />
          </label>
          <label>
            Scope
            <select
              value={draft.scope}
              disabled={!isNew}
              onChange={(e) => {
                const scope = e.target.value as AlertScope;
                set({
                  scope,
                  channels: [],
                  team_id: scope === "team" ? (rules.write.teams[0] ?? "") : "",
                  organization_id:
                    scope === "organization" ? rules.write.organization : "",
                });
              }}
            >
              {(isNew ? rules.write.scopes : [draft.scope]).map((s) => (
                <option key={s} value={s}>
                  {s === "global"
                    ? "Global (every team)"
                    : s === "organization"
                      ? "Organization"
                      : "Team"}
                </option>
              ))}
            </select>
          </label>
          {draft.scope === "team" && (
            <label>
              Team
              {rules.write.all || !isNew ? (
                <input
                  aria-label="Team"
                  value={draft.team_id}
                  disabled={!isNew}
                  placeholder="team ID"
                  onChange={(e) => set({ team_id: e.target.value.trim() })}
                />
              ) : (
                <select
                  aria-label="Team"
                  value={draft.team_id}
                  onChange={(e) =>
                    set({ team_id: e.target.value, channels: [] })
                  }
                >
                  {rules.write.teams.map((t) => (
                    <option key={t} value={t}>
                      {t}
                    </option>
                  ))}
                </select>
              )}
            </label>
          )}
          {draft.scope === "organization" && (
            <label>
              Organization
              <input
                value={draft.organization_id}
                disabled={!isNew || !rules.write.all}
                placeholder="organization ID"
                onChange={(e) =>
                  set({ organization_id: e.target.value.trim() })
                }
              />
            </label>
          )}
          {!draft.builtin && (
            <>
              <label>
                Evaluation
                <select
                  value={draft.mode}
                  onChange={(e) =>
                    set({ mode: e.target.value as AlertRuleDraft["mode"] })
                  }
                >
                  <option value="scheduled">
                    Scheduled scan over a window
                  </option>
                  <option value="realtime">
                    Realtime: each request or span as it arrives
                  </option>
                </select>
              </label>
              <label>
                Signal
                <select
                  value={draft.signal}
                  onChange={(e) => {
                    const next = e.target.value as AlertRuleDraft["signal"];
                    // A prompts rule is realtime, over the prompt events:
                    // published revisions by default.
                    set(
                      next === "prompts"
                        ? {
                            signal: next,
                            mode: "realtime",
                            filters: [
                              {
                                field: "event",
                                op: "eq",
                                values: "prompt_version_published",
                              },
                            ],
                            group_by: "",
                            metric: "count",
                          }
                        : {
                            signal: next,
                            filters: [],
                            group_by: "",
                            metric: "count",
                          },
                    );
                  }}
                >
                  <option value="requests">Request log</option>
                  <option value="spans">
                    Stored spans{rules.span_store ? "" : " (span store is off)"}
                  </option>
                  {(rules.catalog.signals.prompts ||
                    draft.signal === "prompts") && (
                    <option value="prompts">Prompt events</option>
                  )}
                </select>
              </label>
            </>
          )}
        </div>
        {!deprecated && (
          <>
            <div className="identity-field-title">
              Filters (every one must match)
            </div>
            <div className="alerts-filter-rows">
              {draft.filters.map((f, i) => {
                const field = signal.fields.find((x) => x.name === f.field);
                const patch = (p: Partial<typeof f>) =>
                  set({
                    filters: draft.filters.map((x, j) =>
                      j === i ? { ...x, ...p } : x,
                    ),
                  });
                return (
                  <div key={i} className="alerts-filter-row">
                    <select
                      aria-label={`Filter ${i + 1} field`}
                      value={f.field}
                      onChange={(e) =>
                        patch({ field: e.target.value, op: "eq" })
                      }
                    >
                      {signal.fields.map((x) => (
                        <option key={x.name} value={x.name}>
                          {x.name}
                        </option>
                      ))}
                    </select>
                    <select
                      aria-label={`Filter ${i + 1} comparison`}
                      value={f.op}
                      onChange={(e) =>
                        patch({ op: e.target.value as AlertFilterOp })
                      }
                    >
                      {rules.catalog.filter_ops
                        .filter(
                          (op) => field?.numeric || op === "eq" || op === "neq",
                        )
                        .map((op) => (
                          <option key={op} value={op}>
                            {op}
                          </option>
                        ))}
                    </select>
                    <input
                      aria-label={`Filter ${i + 1} values`}
                      value={f.values}
                      placeholder={
                        field?.numeric
                          ? "500"
                          : "one value, or several by comma"
                      }
                      onChange={(e) => patch({ values: e.target.value })}
                    />
                    <button
                      className="icon-button"
                      aria-label={`Remove filter ${i + 1}`}
                      onClick={() =>
                        set({
                          filters: draft.filters.filter((_, j) => j !== i),
                        })
                      }
                    >
                      <X size={14} />
                    </button>
                  </div>
                );
              })}
              {draft.filters.length < rules.catalog.limits.filters && (
                <button
                  className="identity-button"
                  onClick={() =>
                    set({
                      filters: [
                        ...draft.filters,
                        { field: signal.fields[0].name, op: "eq", values: "" },
                      ],
                    })
                  }
                >
                  <Plus size={14} /> Add filter
                </button>
              )}
            </div>
          </>
        )}
        <div className="identity-grid alerts-condition">
          {!draft.builtin && draft.mode === "scheduled" && (
            <>
              <label>
                Metric
                <select
                  value={draft.metric}
                  onChange={(e) => set({ metric: e.target.value })}
                >
                  {signal.metrics.map((m) => (
                    <option key={m} value={m}>
                      {m}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Fires when the metric is
                <span className="alerts-inline">
                  <select
                    aria-label="Operator"
                    value={draft.operator}
                    onChange={(e) => set({ operator: e.target.value })}
                  >
                    {rules.catalog.operators.map((op) => (
                      <option key={op} value={op}>
                        {op}
                      </option>
                    ))}
                  </select>
                  <input
                    aria-label="Threshold"
                    inputMode="decimal"
                    value={draft.threshold}
                    onChange={(e) => set({ threshold: e.target.value })}
                  />
                </span>
              </label>
              <label>
                Window
                <input
                  aria-label="Window"
                  value={draft.window}
                  placeholder="5m (1m to 744h)"
                  onChange={(e) => set({ window: e.target.value })}
                />
              </label>
              <label>
                Minimum samples
                <input
                  inputMode="numeric"
                  value={draft.min_samples}
                  placeholder="0: judge rates and latency from any row"
                  onChange={(e) => set({ min_samples: e.target.value })}
                />
              </label>
              {queryLanguage && (
                <div className="field-with-help">
                  <label className="alerts-wide">
                    Query
                    <input
                      aria-label="Query"
                      spellCheck={false}
                      value={draft.query}
                      placeholder={
                        draft.signal === "spans"
                          ? "span.kind:provider_attempt (status:error OR duration>10s)"
                          : "(http_status:429 OR timeout:*) -origin:evaluation"
                      }
                      onChange={(e) => set({ query: e.target.value })}
                    />
                  </label>
                  <Help>
                    The query language of the{" "}
                    {draft.signal === "spans" ? "Traces" : "Request logs"}{" "}
                    screen, beside the filters above. A rule reads no captured
                    content, so a text search is refused; Preview says what it
                    matches.
                  </Help>
                </div>
              )}
            </>
          )}
          {builtin && !deprecated && (
            <>
              <label>
                Multiplier
                <input
                  inputMode="decimal"
                  value={draft.multiplier}
                  placeholder={`Default ${builtin.multiplier}`}
                  onChange={(e) => set({ multiplier: e.target.value })}
                />
              </label>
              <label>
                Minimum increase
                <input
                  inputMode="decimal"
                  value={draft.minimum_increase}
                  placeholder={`Default ${builtin.minimum_increase}`}
                  onChange={(e) => set({ minimum_increase: e.target.value })}
                />
              </label>
              <label>
                Baseline days
                <input
                  inputMode="numeric"
                  value={draft.baseline_days}
                  placeholder={`Default ${builtin.baseline_days} (2 to 28)`}
                  onChange={(e) => set({ baseline_days: e.target.value })}
                />
              </label>
            </>
          )}
          {!deprecated && (
            <label>
              One alert per
              <select
                value={draft.group_by}
                onChange={(e) => set({ group_by: e.target.value })}
              >
                <option value="">Rule (no grouping)</option>
                {signal.fields
                  .filter((f) => f.group)
                  .map((f) => (
                    <option key={f.name} value={f.name}>
                      {f.name}
                    </option>
                  ))}
              </select>
            </label>
          )}
          {scheduled && (
            <label>
              Runs
              <span className="alerts-inline">
                <select
                  aria-label="Timing"
                  value={draft.timing}
                  onChange={(e) =>
                    set({ timing: e.target.value as AlertRuleDraft["timing"] })
                  }
                >
                  <option value="every">Every</option>
                  <option value="schedule">Cron (UTC)</option>
                </select>
                {draft.timing === "every" ? (
                  <input
                    aria-label="Interval"
                    value={draft.every}
                    placeholder={
                      builtin ? `Default: cron ${builtin.schedule}` : "1m"
                    }
                    onChange={(e) => set({ every: e.target.value })}
                  />
                ) : (
                  <input
                    aria-label="Cron schedule"
                    value={draft.schedule}
                    placeholder={builtin?.schedule ?? "*/15 * * * *"}
                    onChange={(e) => set({ schedule: e.target.value })}
                  />
                )}
              </span>
            </label>
          )}
          {deprecated && (
            <label className="identity-wide">
              Deprecated models (one per line: model, optional date YYYY-MM-DD)
              <textarea
                rows={4}
                value={draft.deprecated_models}
                placeholder={"gpt-4-0613, 2026-12-01\nvendor/old-model"}
                onChange={(e) => set({ deprecated_models: e.target.value })}
              />
            </label>
          )}
        </div>
        <More summary="Description, severity and notifications">
          <div className="identity-grid">
            <label className="identity-wide">
              Description
              <input
                value={draft.description}
                maxLength={500}
                placeholder="What to do when this fires"
                onChange={(e) => set({ description: e.target.value })}
              />
            </label>
            <label>
              Severity
              <select
                value={draft.severity}
                onChange={(e) => set({ severity: e.target.value })}
              >
                <option value="">
                  Default ({builtin?.severity ?? "warning"})
                </option>
                {rules.catalog.severities.map((s) => (
                  <option key={s} value={s}>
                    {s}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Cooldown between notifications
              <input
                value={draft.cooldown}
                placeholder={`Default ${builtin?.cooldown ?? "15m"}`}
                onChange={(e) => set({ cooldown: e.target.value })}
              />
            </label>
            <label className="identity-check-inline">
              <input
                type="checkbox"
                checked={draft.disabled}
                onChange={(e) => set({ disabled: e.target.checked })}
              />
              Disabled
            </label>
          </div>
          <div className="identity-field-title">Channels</div>
          {channels.length ? (
            <div className="identity-checks">
              {channels.map((ch) => (
                <label key={ch.id}>
                  <input
                    type="checkbox"
                    checked={draft.channels.includes(ch.id)}
                    onChange={(e) =>
                      set({
                        channels: e.target.checked
                          ? [...draft.channels, ch.id]
                          : draft.channels.filter((x) => x !== ch.id),
                      })
                    }
                  />
                  {ch.name} ({ch.kind})
                </label>
              ))}
            </div>
          ) : (
            <p className="alerts-meta">
              No alert channel is open to this scope. A gateway administrator
              adds the alert_rule event to a channel and lists the organizations
              or teams that may use it.
            </p>
          )}
        </More>
        <div className="identity-form-foot">
          {problem ? (
            <span role="alert">{problem}</span>
          ) : (
            <Help label="About backtesting">
              Backtests use the last 24 hours and send no notifications.
            </Help>
          )}
          <span className="alerts-editor-buttons">
            {draft.signal !== "prompts" && (
              <button
                className="identity-button"
                disabled={busy || !!problem}
                onClick={onPreview}
              >
                <FlaskConical size={15} /> Backtest 24 h
              </button>
            )}
            <button
              className="identity-button primary"
              disabled={busy || !!problem}
              onClick={onSave}
            >
              <BellRing size={15} /> {isNew ? "Create rule" : "Save rule"}
            </button>
          </span>
        </div>
        {preview && (
          <div
            className="alerts-preview"
            data-testid="alert-preview"
            role="status"
          >
            <strong>
              {preview.findings !== undefined || preview.note
                ? preview.fired
                  ? `Would raise ${preview.fired} alert${preview.fired === 1 ? "" : "s"} now`
                  : "Would raise nothing now"
                : preview.mode === "realtime"
                  ? `Would have matched ${preview.matches} ${preview.matches === 1 ? "row" : "rows"} in the last 24 hours`
                  : `Would have fired in ${preview.fired} of ${preview.windows.length} evaluated windows (${preview.matches} matching rows)`}
            </strong>
            <small>
              Read from the {preview.read_store.replace("_", " ")}
              {preview.note ? `. ${preview.note}` : ""}
              {preview.mode === "scheduled" && !preview.note
                ? `. Evaluated on windows of ${Math.round(preview.bucket_seconds / 60)} minutes.`
                : ""}
              {preview.truncated ? " The result was truncated." : ""}
            </small>
            {(preview.findings ?? []).map((f) => (
              <p key={f.group ?? f.title}>{f.title}</p>
            ))}
            {preview.windows.filter((w) => w.fired).length > 0 && (
              <ul>
                {preview.windows
                  .filter((w) => w.fired)
                  .slice(0, 12)
                  .map((w, i) => (
                    <li key={w.from + (w.group ?? "") + i}>
                      {when(w.from)}
                      {w.group ? ` · ${w.group}` : ""} ·{" "}
                      {w.value === null
                        ? "unknown"
                        : alertValueText(
                            preview.mode === "realtime"
                              ? "count"
                              : draft.metric,
                            w.value,
                          )}{" "}
                      ({w.rows} rows)
                    </li>
                  ))}
              </ul>
            )}
            <Samples
              samples={preview.samples.slice(0, 8)}
              onOpenRequest={onOpenRequest}
              onOpenTrace={onOpenTrace}
            />
          </div>
        )}
      </div>
    </Modal>
  );
}
