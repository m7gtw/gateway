import React, { useEffect, useState } from "react";
import { ArrowLeft, Check, Copy, KeyRound } from "lucide-react";
import {
  api,
  can,
  type Config,
  type ConsoleUser,
  type ManagedKey,
  type Team,
  type Workload,
} from "./api";
import { Help } from "./Help";
import { KeyLimits } from "./KeyLimits";
import { ownerLabel } from "./WorkloadsPage";
import { credentialStatus } from "./listFilters";
import { requirementEmpty, requirementLabel } from "./AttributionRequire";
import { useKeyLookup } from "./keyOwnership";
import "./keyDetail.css";

// One virtual key on its own page (web/AGENTS.md, "Every record opens"):
// what it is and may do (Overview), what it did (Usage) and its per-key
// editors (Settings). It reads the key the list already holds; usage comes
// from the same analytics query the Usage page uses, filtered by key_id.
export type KeyDetailTab = "overview" | "usage" | "settings";

export function KeyDetail({
  record,
  config,
  team,
  limitsRevision,
  teamName,
  tab,
  onTab,
  onBack,
  actions,
  settings,
}: {
  record: ManagedKey;
  config: Config;
  team?: Team;
  limitsRevision: number;
  teamName: (id: string) => string;
  tab: KeyDetailTab;
  onTab: (tab: KeyDetailTab) => void;
  onBack: () => void;
  actions: React.ReactNode;
  settings: React.ReactNode;
}) {
  const status = record.disabled_at
    ? "Disabled"
    : record.revoked_at
      ? "Revoked"
      : credentialStatus(record);
  const [copied, setCopied] = useState(false);
  const usageOn = !!config.features.usage_analytics;
  return (
    <div className="key-detail">
      <button type="button" className="key-detail-back" onClick={onBack}>
        <ArrowLeft size={15} aria-hidden="true" /> Virtual keys
      </button>
      <header className="key-detail-head">
        <div className="key-detail-title">
          <KeyRound size={20} aria-hidden="true" />
          <h1>{record.alias || record.id}</h1>
          <span
            className={
              "key-detail-status " +
              (status === "Active" ? "is-active" : "is-inactive")
            }
          >
            {status}
          </span>
        </div>
        <div className="key-detail-actions">{actions}</div>
        <div className="key-detail-meta">
          <code>{record.id}</code>
          <button
            type="button"
            className="key-detail-copy"
            aria-label="Copy key ID"
            onClick={() => {
              void navigator.clipboard.writeText(record.id).then(() => {
                setCopied(true);
                setTimeout(() => setCopied(false), 1500);
              });
            }}
          >
            {copied ? <Check size={13} /> : <Copy size={13} />}
          </button>
          <span>
            {record.kind === "virtual" ? "Virtual key" : "Service account"}
          </span>
          <span>Team {record.team ? teamName(record.team) : "unassigned"}</span>
          {record.source === "yaml" && <span>Declared in YAML</span>}
        </div>
      </header>
      <div className="page-tabs" role="tablist" aria-label="Key detail">
        {(
          [
            ["overview", "Overview"],
            ...(usageOn ? [["usage", "Usage"]] : []),
            ["settings", "Settings"],
          ] as [KeyDetailTab, string][]
        ).map(([value, label]) => (
          <button
            key={value}
            type="button"
            role="tab"
            aria-selected={tab === value}
            className={tab === value ? "active" : ""}
            onClick={() => onTab(value)}
          >
            {label}
          </button>
        ))}
      </div>
      {tab === "overview" && (
        <KeyOverview
          record={record}
          config={config}
          team={team}
          limitsRevision={limitsRevision}
          teamName={teamName}
        />
      )}
      {tab === "usage" && usageOn && <KeyUsage keyID={record.id} />}
      {tab === "settings" && (
        <div className="key-detail-settings">{settings}</div>
      )}
    </div>
  );
}

function Field({
  label,
  children,
  help,
}: {
  label: string;
  children: React.ReactNode;
  help?: React.ReactNode;
}) {
  return (
    <div className="key-field">
      <dt>
        {label}
        {help && <Help>{help}</Help>}
      </dt>
      <dd>{children}</dd>
    </div>
  );
}

function day(value?: string | null) {
  if (!value) return "";
  const d = new Date(value);
  // A YAML key has no creation time: its zero time is unknown, not year 1.
  if (!Number.isNaN(d.getTime()) && d.getUTCFullYear() < 1971) return "";
  return Number.isNaN(d.getTime())
    ? value
    : d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

function KeyOverview({
  record,
  config,
  team,
  limitsRevision,
  teamName,
}: {
  record: ManagedKey;
  config: Config;
  team?: Team;
  limitsRevision: number;
  teamName: (id: string) => string;
}) {
  const tags = Object.entries(record.tags || {});
  const scope = JSON.stringify([
    config.version,
    config.admin_role,
    config.admin_user_id,
    config.admin_organization_id,
    config.custom_role_id,
    config.permissions,
    config.viewer_team_ids,
    config.admin_team_ids,
    config.features,
    record.id,
    limitsRevision,
  ]);
  const owner = config.features.identity_ownership ? record.owner : undefined;
  const mine = owner?.kind === "user" && owner.id === config.admin_user_id;
  const users = useKeyLookup<{ data: ConsoleUser[] }>(
    owner?.kind === "user" &&
      !mine &&
      config.features.console_users &&
      can(config, "users:manage")
      ? "/users"
      : "",
    scope,
  );
  const workload = useKeyLookup<{ workload: Workload }>(
    owner?.kind === "workload" && can(config, "workloads:read")
      ? `/workloads/${encodeURIComponent(owner.id)}`
      : "",
    scope,
  );
  const ownerName =
    (mine && "Me") ||
    record.owner_name ||
    users?.data?.data?.find((u) => u.id === owner?.id)?.name ||
    workload?.data?.workload?.name ||
    (owner
      ? ownerLabel(owner)
      : record.kind === "service_account"
        ? "Service account"
        : "No owner");
  return (
    <div className="key-cards">
      <section className="panel key-card">
        <h2>Access</h2>
        <dl>
          <Field label="Models">
            {record.allowed_models?.length ? (
              <span className="key-chips">
                {record.allowed_models.map((m) => (
                  <span key={m} className="key-chip">
                    {m}
                  </span>
                ))}
              </span>
            ) : (
              "None"
            )}
          </Field>
          <Field
            label="Routes"
            help="The API routes this key may call. route:models lists models; route:chat calls chat; route:* allows every current and future inference route."
          >
            <span className="key-chips">
              {(record.scopes || []).map((s) => (
                <span key={s} className="key-chip mono">
                  {s}
                </span>
              ))}
              {!record.scopes?.length && "None"}
            </span>
          </Field>
          <Field
            label="Source networks"
            help={
              config.features.source_ip_controls
                ? "Requests must come from one of these CIDRs."
                : "Source enforcement is off: a stored list is kept but not applied."
            }
          >
            {record.allowed_source_cidrs?.length
              ? record.allowed_source_cidrs.join(", ")
              : "Any"}
          </Field>
        </dl>
      </section>
      <section className="panel key-card">
        <h2>Lifecycle</h2>
        <dl>
          <Field label="Created">{day(record.created_at) || "—"}</Field>
          <Field
            label="Updated"
            help="Older untouched and YAML keys have no recorded update time."
          >
            {day(record.updated_at) || "—"}
          </Field>
          <Field label="Expires">
            {record.expires_at ? day(record.expires_at) : "Never"}
          </Field>
          {record.disabled_at && (
            <Field label="Disabled">{day(record.disabled_at)}</Field>
          )}
          {record.revoked_at && (
            <Field label="Revoked">{day(record.revoked_at)}</Field>
          )}
        </dl>
      </section>
      <section className="panel key-card">
        <h2>Ownership</h2>
        <dl>
          <Field label="Team">
            {record.team ? teamName(record.team) : "Unassigned"}
          </Field>
          <Field
            label="Principal"
            help="The name recorded with every request of this key, in logs and usage."
          >
            {record.principal || "—"}
          </Field>
          <Field label="Owned by">{ownerName}</Field>
          <Field label="Organization">
            <span title={record.organization_id}>
              {record.organization_name || "—"}
            </span>
          </Field>
          <Field label="Project">
            <span title={record.project_id}>{record.project_name || "—"}</span>
          </Field>
          <Field label="Created by">
            <span title={record.created_by}>
              {record.created_by_name || "—"}
            </span>
          </Field>
          {record.reason && <Field label="Reason">{record.reason}</Field>}
          {config.features.attribution_requirements && (
            <Field
              label="Attribution"
              help="What every request of this key must declare, on top of its team's requirement."
            >
              {requirementEmpty(record.require)
                ? "None"
                : requirementLabel(record.require)}
            </Field>
          )}
          {tags.length > 0 && (
            <Field label="Metadata tags">
              <span className="key-chips">
                {tags.map(([k, v]) => (
                  <span key={k} className="key-chip mono">
                    {k}={v}
                  </span>
                ))}
              </span>
            </Field>
          )}
        </dl>
      </section>
      <KeyLimits record={record} config={config} team={team} scope={scope} />
    </div>
  );
}

type QueryResult = { columns: string[]; rows: (string | number | null)[][] };

const periods = [
  ["24h", 1],
  ["7d", 7],
  ["30d", 30],
] as const;

function KeyUsage({ keyID }: { keyID: string }) {
  const [days, setDays] = useState<number>(7);
  const [totals, setTotals] = useState<Record<string, number | null> | null>(
    null,
  );
  const [byModel, setByModel] = useState<QueryResult | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true;
    const to = new Date();
    const from = new Date(to.getTime() - days * 86400000);
    const base = `from=${encodeURIComponent(from.toISOString())}&to=${encodeURIComponent(to.toISOString())}&key_id=${encodeURIComponent(keyID)}`;
    const ask = async (metrics: string, extra = "") => {
      try {
        return await api<QueryResult>(
          `/analytics/query?${base}&metrics=${metrics}${extra}`,
        );
      } catch (e) {
        // Cost needs usage valuation; without it the same query runs
        // without cost, and cost shows as not measured.
        if (metrics.includes("cost_usd"))
          return await api<QueryResult>(
            `/analytics/query?${base}&metrics=${metrics.replace(",cost_usd", "")}${extra}`,
          );
        throw e;
      }
    };
    setError("");
    setTotals(null);
    setByModel(null);
    void Promise.all([
      ask("requests,errors,total_tokens,avg_latency_ms,cost_usd"),
      ask(
        "requests,total_tokens,cost_usd",
        "&group_by=model&order_by=requests&limit=10",
      ),
    ])
      .then(([total, models]) => {
        if (!live) return;
        const row = total.rows[0] || [];
        const out: Record<string, number | null> = {};
        total.columns.forEach((c, i) => {
          const v = row[i];
          out[c] = v === null || v === undefined ? null : Number(v);
        });
        setTotals(out);
        setByModel(models);
      })
      .catch((e) => live && setError((e as Error).message));
    return () => {
      live = false;
    };
  }, [keyID, days]);
  const n = (v: number | null | undefined) =>
    v === null || v === undefined ? "—" : v.toLocaleString();
  const usd = (v: number | null | undefined) =>
    v === null || v === undefined
      ? "—"
      : "$" + v.toLocaleString(undefined, { maximumFractionDigits: 6 });
  const col = (r: QueryResult, name: string) => r.columns.indexOf(name);
  return (
    <div className="key-usage">
      <div className="key-usage-period" role="group" aria-label="Period">
        {periods.map(([label, d]) => (
          <button
            key={label}
            type="button"
            className={days === d ? "active" : ""}
            onClick={() => setDays(d)}
          >
            {label}
          </button>
        ))}
      </div>
      {error ? (
        <p className="identity-message" role="status">
          Usage unavailable: {error}
        </p>
      ) : (
        <>
          <div className="key-kpis">
            <div className="panel key-kpi">
              <span>Requests</span>
              <strong>{n(totals?.requests)}</strong>
              <small>
                {totals ? `${n(totals.errors)} failed` : "Loading…"}
              </small>
            </div>
            <div className="panel key-kpi">
              <span>Tokens</span>
              <strong>{n(totals?.total_tokens)}</strong>
            </div>
            <div className="panel key-kpi">
              <span>
                Spend
                <Help>
                  Known cost only: requests without a price are not counted as
                  zero. Shows — when usage valuation is off.
                </Help>
              </span>
              <strong>
                {totals && "cost_usd" in totals ? usd(totals.cost_usd) : "—"}
              </strong>
            </div>
            <div className="panel key-kpi">
              <span>Avg latency</span>
              <strong>
                {totals?.avg_latency_ms === null ||
                totals?.avg_latency_ms === undefined ||
                !totals?.requests
                  ? "—"
                  : `${Math.round(totals.avg_latency_ms)} ms`}
              </strong>
            </div>
          </div>
          <section className="panel key-card">
            <h2>By model</h2>
            {!byModel ? (
              <p className="muted">Loading…</p>
            ) : !byModel.rows.length ? (
              <p className="muted">No requests in this period.</p>
            ) : (
              <table className="key-usage-table">
                <thead>
                  <tr>
                    <th>Model</th>
                    <th>Requests</th>
                    <th>Tokens</th>
                    {col(byModel, "cost_usd") >= 0 && <th>Spend</th>}
                  </tr>
                </thead>
                <tbody>
                  {byModel.rows.map((r, i) => (
                    <tr key={i}>
                      <td>{String(r[col(byModel, "model")] ?? "")}</td>
                      <td>{n(r[col(byModel, "requests")] as number)}</td>
                      <td>{n(r[col(byModel, "total_tokens")] as number)}</td>
                      {col(byModel, "cost_usd") >= 0 && (
                        <td>
                          {usd(
                            r[col(byModel, "cost_usd")] === null
                              ? null
                              : Number(r[col(byModel, "cost_usd")]),
                          )}
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>
        </>
      )}
    </div>
  );
}

// A row of the Settings tab: what the setting is now and the button that
// opens its editor in place.
export function KeySettingRow({
  title,
  value,
  help,
  onEdit,
  editLabel = "Edit",
  disabled,
}: {
  title: string;
  value: React.ReactNode;
  help?: React.ReactNode;
  onEdit?: () => void;
  editLabel?: string;
  disabled?: boolean;
}) {
  return (
    <div className="key-setting-row">
      <div>
        <strong>
          {title}
          {help && <Help>{help}</Help>}
        </strong>
        <span>{value}</span>
      </div>
      {onEdit && (
        <button
          type="button"
          className="identity-button"
          disabled={disabled}
          onClick={onEdit}
        >
          {editLabel}
        </button>
      )}
    </div>
  );
}
