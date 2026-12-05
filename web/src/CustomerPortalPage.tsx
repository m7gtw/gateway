import type { BudgetChargeSummary } from "./BudgetChargeConsistency";
import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import "./usageTags.css";

// Customer portal: an operator's own end customers (organizations,
// customer teams, members and budget profiles), the keys trusted to name
// them, and usage per customer. The server checks every right again.

// The customer_portal.* boot settings, as the portal endpoint echoes them.
type PortalSettings = {
  require_override_approval: boolean;
  override_request_ttl_hours: number;
  auto_register_members: boolean;
  view_token_max_minutes: number;
  // Organization auto-registration.
  auto_register_organizations?: boolean;
  max_auto_organizations?: number;
  auto_organization_profile?: {
    id: string;
    budget_usd: string;
    budget_period: string;
    organization_budget_usd?: string;
    organization_budget_period?: string;
  };
};

// One budget window of a level: a ceiling in one period.
export type CustomerBudgetWindow = {
  budget_usd: string;
  budget_period: string;
};

export type CustomerEffectiveWindow = CustomerBudgetWindow & {
  committed_usd: string;
  window_start: string;
  source: string;
};

const budgetPeriods = ["day", "week", "month", "quarter", "year", "lifetime"];

// parseBudgetWindows reads "1/day, 5/month" into budget windows; null when
// the text is not such a list.
export function parseBudgetWindows(
  text: string,
): CustomerBudgetWindow[] | null {
  const out: CustomerBudgetWindow[] = [];
  for (const part of text.split(",")) {
    const m = /^\s*\$?(\d+(?:\.\d{1,6})?)\s*\/\s*([a-z]+)\s*$/.exec(part);
    if (!m || !budgetPeriods.includes(m[2])) return null;
    out.push({ budget_usd: m[1], budget_period: m[2] });
  }
  return out;
}

export type CustomerEffective = {
  budget_usd?: string;
  budget_period: string;
  source: "override" | "own" | "profile" | "none";
  soft_budget: boolean;
  committed_usd: string;
  window_start: string;
  // Every effective budget window with its own committed spend.
  windows?: CustomerEffectiveWindow[];
};

export type CustomerRecord = {
  team_id: string;
  org_id: string;
  kind: "org" | "team" | "member" | "profile";
  id: string;
  name: string;
  version: number;
  customer_team?: string;
  profile_id?: string;
  budget_usd?: string;
  budget_period: string;
  soft_budget: boolean;
  alert_thresholds: number[];
  override?: {
    budget_usd: string;
    expires_at: string;
    reason?: string;
    budget_period?: string;
  };
  budgets?: CustomerBudgetWindow[];
  auto_registered?: boolean;
  disabled: boolean;
  tpm?: number;
  tpd?: number;
  model_allowances?: CustomerModelAllowance[];
  effective?: CustomerEffective;
};

export type CustomerModelAllowance = {
  model: string;
  budget_usd: string;
  budget_period: string;
  fallback_model?: string;
};

// limitsLabel summarizes a level's token ceilings and per-model allowances.
export function limitsLabel(v: CustomerRecord): string {
  const parts: string[] = [];
  if (v.tpm) parts.push(`TPM ${v.tpm}`);
  if (v.tpd) parts.push(`TPD ${v.tpd}`);
  for (const a of v.model_allowances ?? []) {
    parts.push(
      `${a.model} $${a.budget_usd}/${a.budget_period}${a.fallback_model ? ` → ${a.fallback_model}` : ""}`,
    );
  }
  return parts.length ? parts.join(" · ") : "—";
}

type TrustedKey = {
  key_id: string;
  team_id: string;
  require_identity: boolean;
  source: "yaml" | "console";
};

export type CustomerCredential = {
  id: string;
  team_id: string;
  name: string;
  access: "read" | "manage";
  expires_at?: string;
  revoked_at?: string;
  created_by: string;
  created_at: string;
  last_used_at?: string;
  state: "active" | "expired" | "revoked";
};

export type OverrideRequest = {
  id: string;
  team_id: string;
  org_id: string;
  member: string;
  budget_usd: string;
  expires_at: string;
  reason?: string;
  state: "pending" | "approved" | "denied" | "expired";
  requested_by: string;
  decided_by?: string;
  decision_note?: string;
  created_at: string;
  decide_by: string;
};

type Detail = {
  organization: CustomerRecord;
  teams: CustomerRecord[];
  members: CustomerRecord[];
  profiles: CustomerRecord[];
  truncated: boolean;
};

type UsageRow = {
  org: string;
  customer_team?: string;
  member?: string;
  day?: string;
  model?: string;
  requests: number;
  input_tokens: number;
  output_tokens: number;
  estimated_usd: string;
  // What the customer budgets took (budget_charge_reports).
  budget_charge?: BudgetChargeSummary;
  not_valued: number;
  tokens_unknown: number;
};

// spendLabel shows committed spend against the effective ceiling.
export function spendLabel(e?: CustomerEffective): string {
  if (!e) return "—";
  if ((e.windows?.length ?? 0) > 1)
    return (
      e
        .windows!.map(
          (w) => `$${w.committed_usd} of $${w.budget_usd} / ${w.budget_period}`,
        )
        .join(" · ") + (e.soft_budget ? " (soft)" : "")
    );
  const ceiling = e.budget_usd
    ? `$${e.budget_usd} / ${e.budget_period}${e.soft_budget ? " (soft)" : ""}`
    : "no ceiling";
  return `$${e.committed_usd} of ${ceiling}`;
}

// budgetsLabel lists a record's own budget windows.
export function budgetsLabel(v: CustomerRecord): string {
  const list = v.budgets?.length
    ? v.budgets
    : v.budget_usd
      ? [{ budget_usd: v.budget_usd, budget_period: v.budget_period }]
      : [];
  return list.length
    ? list.map((w) => `$${w.budget_usd} / ${w.budget_period}`).join(" · ")
    : "—";
}

const enc = encodeURIComponent;

export function CustomerPortalPage({
  config,
  csrf,
}: {
  config: Config | null;
  csrf: string;
}) {
  const enabled =
    !!config?.features.customer_portal && can(config, "customers:read");
  // Global administrators manage every team; team administrators only the
  // teams they administer. The server checks the team again.
  const writable = enabled && can(config, "customers:manage");
  const credentialsEnabled =
    enabled &&
    !!config?.features.customer_portal_credentials &&
    can(config, "customer_credentials:manage");
  const ownTeams =
    config?.admin_role === "team_admin"
      ? (config?.admin_team_ids ?? config?.viewer_team_ids ?? [])
      : [];
  const [credentials, setCredentials] = useState<CustomerCredential[]>([]);
  const [secret, setSecret] = useState("");
  const [keys, setKeys] = useState<TrustedKey[]>([]);
  const [orgs, setOrgs] = useState<CustomerRecord[]>([]);
  const [selected, setSelected] = useState<{ team: string; org: string }>();
  const [detail, setDetail] = useState<Detail | null>(null);
  const [usage, setUsage] = useState<UsageRow[] | null>(null);
  const [usageBy, setUsageBy] = useState("org");
  const [usageTeam, setUsageTeam] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  // Override approval requests and whether direct overrides
  // are reserved to global administrators.
  const [requests, setRequests] = useState<OverrideRequest[]>([]);
  // Import, export and member erasure.
  const [importText, setImportText] = useState("");
  const [importMode, setImportMode] = useState("merge");
  const [eraseMember, setEraseMember] = useState("");
  const [eraseCounts, setEraseCounts] = useState<Record<string, number> | null>(
    null,
  );
  const [eraseConfirmed, setEraseConfirmed] = useState(false);
  // Read-only view links for the operator's own customers.
  const viewLinks = writable && !!config?.features.customer_self_service;
  // Several budget windows per level, member search and sort, and
  // the opened organization's daily usage per model.
  const windowsEnabled = !!config?.features.customer_budget_windows;
  const [memberQuery, setMemberQuery] = useState("");
  const [memberSort, setMemberSort] = useState("id");
  const [memberOrder, setMemberOrder] = useState("asc");
  const [memberView, setMemberView] = useState<CustomerRecord[] | null>(null);
  const [modelUsage, setModelUsage] = useState<UsageRow[] | null>(null);
  const [modelUsageTruncated, setModelUsageTruncated] = useState(false);
  const [viewMember, setViewMember] = useState("");
  const [viewMinutes, setViewMinutes] = useState("60");
  const [viewLink, setViewLink] = useState("");
  const canErase =
    enabled &&
    config?.admin_role === "admin" &&
    !!config?.features.end_user_deletion &&
    can(config, "retention:manage");
  const [approvalRequired, setApprovalRequired] = useState(false);
  const [portalSettings, setPortalSettings] = useState<PortalSettings | null>(
    null,
  );
  const canDecide = enabled && can(config, "customer_overrides:approve");
  const directOverride =
    writable && (!approvalRequired || config?.admin_role === "admin");
  const [reload, setReload] = useState(0);
  const [form, setForm] = useState({
    trustKey: "",
    requireIdentity: false,
    team: "",
    org: "",
    orgName: "",
    orgBudget: "",
    orgWindows: "",
    childWindows: "",
    overridePeriod: "",
    period: "month",
    soft: false,
    childKind: "members",
    childID: "",
    childTeam: "",
    childBudget: "",
    childTPM: "",
    childTPD: "",
    allowModel: "",
    allowBudget: "",
    allowFallback: "",
    overrideMember: "",
    overrideBudget: "",
    overrideHours: "24",
    credTeam: "",
    credName: "",
    credAccess: "manage",
    credDays: "",
  });
  const set = (patch: Partial<typeof form>) =>
    setForm((f) => ({ ...f, ...patch }));

  useEffect(() => {
    if (!enabled) return;
    const controller = new AbortController();
    const signal = controller.signal;
    setError("");
    void Promise.all([
      api<{
        trusted_keys: TrustedKey[];
        customer_portal?: PortalSettings;
      }>("/customer-portal", { signal }),
      api<{ items: CustomerRecord[] }>("/customer-portal/organizations", {
        signal,
      }),
      api<{ items: OverrideRequest[] }>("/customer-portal/override-requests", {
        signal,
      }),
    ])
      .then(([portal, list, pending]) => {
        if (signal.aborted) return;
        setKeys(portal.trusted_keys ?? []);
        setApprovalRequired(
          !!portal.customer_portal?.require_override_approval,
        );
        setPortalSettings(portal.customer_portal ?? null);
        setOrgs(list.items ?? []);
        setRequests(pending.items ?? []);
      })
      .catch((cause) => {
        if (!signal.aborted) setError((cause as Error).message);
      });
    return () => controller.abort();
  }, [enabled, reload]);

  useEffect(() => {
    if (!credentialsEnabled) return;
    const controller = new AbortController();
    api<{ items: CustomerCredential[] }>("/customer-portal/credentials", {
      signal: controller.signal,
    })
      .then((v) => !controller.signal.aborted && setCredentials(v.items ?? []))
      .catch((cause) => {
        if (!controller.signal.aborted) setError((cause as Error).message);
      });
    return () => controller.abort();
  }, [credentialsEnabled, reload]);

  async function exportOrganization(team: string, org: string) {
    setError("");
    try {
      const doc = await api<unknown>(
        `/customer-portal/organizations/${enc(team)}/${enc(org)}/export`,
      );
      const url = URL.createObjectURL(
        new Blob([JSON.stringify(doc, null, 2)], { type: "application/json" }),
      );
      const link = document.createElement("a");
      link.href = url;
      link.download = `customer-${team}-${org}.json`;
      link.click();
      URL.revokeObjectURL(url);
      setNotice(`Organization ${org} exported`);
    } catch (cause) {
      setError((cause as Error).message);
    }
  }

  async function importOrganization() {
    const team = form.team || ownTeams[0] || "";
    setError("");
    setNotice("");
    let body: string;
    try {
      body = JSON.stringify(JSON.parse(importText));
    } catch {
      setError("The import must be a customer-portal/v1 JSON document.");
      return;
    }
    setBusy(true);
    try {
      const out = await api<{ org: string; created: number; replaced: number }>(
        `/customer-portal/organizations/${enc(team)}/import?mode=${importMode}`,
        { method: "POST", body },
        csrf,
      );
      setNotice(
        `Imported ${out.org}: ${out.created} created, ${out.replaced} replaced`,
      );
      setImportText("");
      setReload((v) => v + 1);
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function erase(dryRun: boolean) {
    if (!selected || !eraseMember) return;
    setError("");
    setNotice("");
    setBusy(true);
    try {
      const out = await api<{
        counts?: Record<string, number>;
        id?: string;
        state?: string;
      }>(
        "/end-user-deletions",
        {
          method: "POST",
          body: JSON.stringify({
            team: selected.team,
            customer_org: selected.org,
            customer_member: eraseMember,
            ...(dryRun ? { dry_run: true } : { confirm: true }),
          }),
        },
        csrf,
      );
      if (dryRun) {
        setEraseCounts(out.counts ?? {});
      } else {
        setNotice(`Erasure ${out.id}: ${out.state}`);
        setEraseCounts(null);
        setEraseConfirmed(false);
        setEraseMember("");
        setReload((v) => v + 1);
      }
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function createViewLink() {
    if (!selected) return;
    setError("");
    setNotice("");
    setViewLink("");
    setBusy(true);
    try {
      const out = await api<{ path: string; view_token: { id: string } }>(
        `/customer-portal/organizations/${enc(selected.team)}/${enc(selected.org)}/view-tokens`,
        {
          method: "POST",
          body: JSON.stringify({
            ...(viewMember ? { member: viewMember } : {}),
            ttl_minutes: Number(viewMinutes) || 60,
          }),
        },
        csrf,
      );
      setViewLink(window.location.origin + out.path);
      setNotice(`View link ${out.view_token.id} created`);
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function issueCredential() {
    setError("");
    setNotice("");
    setSecret("");
    setBusy(true);
    try {
      const days = Number(form.credDays);
      const out = await api<{ credential: CustomerCredential; secret: string }>(
        "/customer-portal/credentials",
        {
          method: "POST",
          body: JSON.stringify({
            team: form.credTeam || ownTeams[0] || "",
            name: form.credName,
            access: form.credAccess,
            ...(days > 0
              ? {
                  expires_at: new Date(
                    Date.now() + days * 86_400_000,
                  ).toISOString(),
                }
              : {}),
          }),
        },
        csrf,
      );
      setSecret(out.secret);
      setNotice(`Credential ${out.credential.id} issued`);
      setReload((v) => v + 1);
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  useEffect(() => {
    if (!enabled || !selected) {
      setDetail(null);
      return;
    }
    const controller = new AbortController();
    api<Detail>(
      `/customer-portal/organizations/${enc(selected.team)}/${enc(selected.org)}`,
      { signal: controller.signal },
    )
      .then((v) => !controller.signal.aborted && setDetail(v))
      .catch((cause) => {
        if (!controller.signal.aborted) setError((cause as Error).message);
      });
    return () => controller.abort();
  }, [enabled, selected, reload]);

  async function run(label: string, path: string, init: RequestInit) {
    setError("");
    setNotice("");
    setBusy(true);
    try {
      await api(path, init, csrf);
      setNotice(label);
      setReload((v) => v + 1);
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  // budgetBody builds a record's budget: the windows list when one is
  // typed, else the single budget. It throws on an unreadable list.
  const budgetBody = (
    budget: string,
    windows: string,
    extra: Record<string, unknown> = {},
  ) => {
    let budgets: CustomerBudgetWindow[] | null = null;
    if (windowsEnabled && windows.trim()) {
      budgets = parseBudgetWindows(windows);
      if (!budgets || budgets.length > 4)
        throw new Error(
          "Budget windows are up to four entries like 1/day, 5/month.",
        );
    }
    return JSON.stringify({
      ...(budgets
        ? { budgets }
        : {
            ...(budget ? { budget_usd: budget } : {}),
            budget_period: form.period,
          }),
      soft_budget: form.soft,
      ...extra,
    });
  };

  // save sends a record built on demand, so an invalid form is reported
  // instead of sent.
  function save(label: string, path: string, build: () => string) {
    let body: string;
    try {
      body = build();
    } catch (cause) {
      setNotice("");
      setError((cause as Error).message);
      return;
    }
    void run(label, path, { method: "PUT", body });
  }

  // Another organization never shows the previous one's search result.
  useEffect(() => {
    setMemberView(null);
  }, [selected]);

  // Members of the opened organization as searched and sorted by the
  // server; the default view is the detail's own list.
  useEffect(() => {
    if (
      !enabled ||
      !selected ||
      (!memberQuery.trim() && memberSort === "id" && memberOrder === "asc")
    ) {
      setMemberView(null);
      return;
    }
    const controller = new AbortController();
    const timer = window.setTimeout(() => {
      api<Detail>(
        `/customer-portal/organizations/${enc(selected.team)}/${enc(selected.org)}?member_q=${enc(memberQuery.trim())}&member_sort=${memberSort}&member_order=${memberOrder}`,
        { signal: controller.signal },
      )
        .then((v) => !controller.signal.aborted && setMemberView(v.members))
        .catch((cause) => {
          if (!controller.signal.aborted) setError((cause as Error).message);
        });
    }, 250);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [enabled, selected, memberQuery, memberSort, memberOrder, reload]);

  // Daily usage per model of the opened organization, last 30 days, as
  // the server lists it: newest day first.
  useEffect(() => {
    setModelUsage(null);
    setModelUsageTruncated(false);
    if (!enabled || !selected) return;
    const controller = new AbortController();
    api<{ rows: UsageRow[]; truncated?: boolean }>(
      `/customer-portal/usage?team=${enc(selected.team)}&org=${enc(selected.org)}&by=${enc("day,model")}`,
      { signal: controller.signal },
    )
      .then((v) => {
        if (controller.signal.aborted) return;
        setModelUsage(v.rows ?? []);
        setModelUsageTruncated(!!v.truncated);
      })
      .catch((cause) => {
        if (!controller.signal.aborted) setError((cause as Error).message);
      });
    return () => controller.abort();
  }, [enabled, selected, reload]);

  async function loadUsage() {
    setError("");
    const team = usageTeam || selected?.team || "";
    if (!team) {
      setError("Usage needs the operator team.");
      return;
    }
    const org =
      selected && selected.team === team ? `&org=${enc(selected.org)}` : "";
    try {
      const report = await api<{ rows: UsageRow[] }>(
        `/customer-portal/usage?team=${enc(team)}&by=${enc(usageBy)}${org}`,
      );
      setUsage(report.rows ?? []);
    } catch (cause) {
      setError((cause as Error).message);
    }
  }

  return (
    <div className="usage-tags-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / END CUSTOMERS</div>
          <h1>Customer portal</h1>
          <p>
            Budgets and usage for the organizations, teams and members your
            backend serves. Only trusted keys may name a customer.
          </p>
        </div>
      </div>
      {!enabled ? (
        <section className="panel">
          <h2>
            {config?.features.customer_portal
              ? "Customer read access required"
              : "The customer portal is disabled"}
          </h2>
          <p>
            Enable customer_portal (with budget_limits and usage_analytics) to
            register customers and charge their budgets.
          </p>
        </section>
      ) : (
        <>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          {notice && <p role="status">{notice}</p>}
          {portalSettings && (
            <section className="panel" aria-label="Portal settings">
              <h2>Portal settings</h2>
              <p>
                Read at startup from customer_portal; restart required to
                change.
              </p>
              <div className="usage-tag-table">
                <table>
                  <tbody>
                    <tr>
                      <th scope="row">Override approval required</th>
                      <td>
                        {portalSettings.require_override_approval
                          ? "Yes"
                          : "No"}
                      </td>
                    </tr>
                    <tr>
                      <th scope="row">Override request lifetime</th>
                      <td>{portalSettings.override_request_ttl_hours} hours</td>
                    </tr>
                    <tr>
                      <th scope="row">
                        Register unknown members automatically
                      </th>
                      <td>
                        {portalSettings.auto_register_members ? "Yes" : "No"}
                      </td>
                    </tr>
                    <tr>
                      <th scope="row">Longest customer view link</th>
                      <td>{portalSettings.view_token_max_minutes} minutes</td>
                    </tr>
                    <tr>
                      <th scope="row">
                        Register unknown organizations automatically
                      </th>
                      <td>
                        {portalSettings.auto_register_organizations
                          ? `Yes, up to ${portalSettings.max_auto_organizations ?? 100} per team, each capped at $${portalSettings.auto_organization_profile?.organization_budget_usd ?? ""} / ${portalSettings.auto_organization_profile?.organization_budget_period ?? "month"}, with profile ${portalSettings.auto_organization_profile?.id ?? "default"} ($${portalSettings.auto_organization_profile?.budget_usd ?? ""} / ${portalSettings.auto_organization_profile?.budget_period ?? "month"})`
                          : "No"}
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </section>
          )}
          <section className="panel" aria-label="Trusted keys">
            <h2>Trusted keys</h2>
            <p>
              A trusted key may send X-Gateway-Customer-Org, -Team and -Member
              for customers of its own team. Any other key naming a customer is
              refused before the provider is called.
            </p>
            <div className="usage-tag-table">
              <table>
                <thead>
                  <tr>
                    <th>Key</th>
                    <th>Team</th>
                    <th>Requires identity</th>
                    <th>Source</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {keys.map((k) => (
                    <tr key={k.key_id}>
                      <td>{k.key_id}</td>
                      <td>{k.team_id || "—"}</td>
                      <td>{k.require_identity ? "Yes" : "No"}</td>
                      <td>{k.source}</td>
                      <td>
                        {writable && k.source === "console" && (
                          <button
                            className="identity-button"
                            disabled={busy}
                            onClick={() =>
                              run(
                                `Trust revoked for ${k.key_id}`,
                                `/customer-portal/trusted-keys/${enc(k.key_id)}`,
                                { method: "DELETE" },
                              )
                            }
                          >
                            Revoke
                          </button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {writable && (
              <div className="usage-tag-facts">
                <label>
                  Key ID
                  <input
                    value={form.trustKey}
                    onChange={(e) => set({ trustKey: e.target.value })}
                  />
                </label>
                <label>
                  <input
                    type="checkbox"
                    checked={form.requireIdentity}
                    onChange={(e) => set({ requireIdentity: e.target.checked })}
                  />
                  Require a customer on every request
                </label>
                <button
                  className="identity-button"
                  disabled={busy || !form.trustKey}
                  onClick={() =>
                    run(
                      `Key ${form.trustKey} trusted`,
                      `/customer-portal/trusted-keys/${enc(form.trustKey)}`,
                      {
                        method: "PUT",
                        body: JSON.stringify({
                          require_identity: form.requireIdentity,
                        }),
                      },
                    )
                  }
                >
                  Trust key
                </button>
              </div>
            )}
          </section>
          {credentialsEnabled && (
            <section className="panel" aria-label="Backend credentials">
              <h2>Backend credentials</h2>
              <p>
                A server-side secret for your backend: one operator team,
                customer management only (read or manage), sent as
                Authorization: Bearer. It never opens the console.
              </p>
              {secret && (
                <p role="status" className="customer-secret">
                  Copy it now, it is shown once: <code>{secret}</code>
                </p>
              )}
              <div className="usage-tag-table">
                <table>
                  <thead>
                    <tr>
                      <th>Credential</th>
                      <th>Team</th>
                      <th>Access</th>
                      <th>State</th>
                      <th>Expires</th>
                      <th>Last used</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {credentials.length === 0 && (
                      <tr>
                        <td colSpan={7}>No credentials.</td>
                      </tr>
                    )}
                    {credentials.map((c) => (
                      <tr key={c.id}>
                        <td>
                          {c.name} <small>{c.id}</small>
                        </td>
                        <td>{c.team_id}</td>
                        <td>{c.access}</td>
                        <td>{c.state}</td>
                        <td>
                          {c.expires_at
                            ? new Date(c.expires_at).toLocaleString()
                            : "never"}
                        </td>
                        <td>
                          {c.last_used_at
                            ? new Date(c.last_used_at).toLocaleString()
                            : "—"}
                        </td>
                        <td>
                          {c.state === "active" && (
                            <button
                              className="identity-button"
                              disabled={busy}
                              onClick={() =>
                                run(
                                  `Credential ${c.id} revoked`,
                                  `/customer-portal/credentials/${enc(c.id)}/revoke`,
                                  { method: "POST" },
                                )
                              }
                            >
                              Revoke {c.name}
                            </button>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <div className="usage-tag-facts">
                <label>
                  Credential team
                  <input
                    value={form.credTeam}
                    placeholder={ownTeams[0] ?? ""}
                    onChange={(e) => set({ credTeam: e.target.value })}
                  />
                </label>
                <label>
                  Credential name
                  <input
                    value={form.credName}
                    onChange={(e) => set({ credName: e.target.value })}
                  />
                </label>
                <label>
                  Access
                  <select
                    value={form.credAccess}
                    onChange={(e) => set({ credAccess: e.target.value })}
                  >
                    <option value="manage">manage</option>
                    <option value="read">read</option>
                  </select>
                </label>
                <label>
                  Expires in days
                  <input
                    type="number"
                    min={1}
                    max={1095}
                    placeholder="never"
                    value={form.credDays}
                    onChange={(e) => set({ credDays: e.target.value })}
                  />
                </label>
                <button
                  className="identity-button"
                  disabled={
                    busy || !form.credName || !(form.credTeam || ownTeams[0])
                  }
                  onClick={() => void issueCredential()}
                >
                  Issue credential
                </button>
              </div>
            </section>
          )}
          <section className="panel" aria-label="Customer organizations">
            <h2>Organizations</h2>
            <div className="usage-tag-table">
              <table>
                <thead>
                  <tr>
                    <th>Team</th>
                    <th>Organization</th>
                    <th>Spend this period</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {orgs.map((o) => (
                    <tr key={o.team_id + "/" + o.id}>
                      <td>{o.team_id}</td>
                      <td>
                        {o.name || o.id}
                        {o.disabled ? " (disabled)" : ""}
                        {o.auto_registered ? " (auto-registered)" : ""}
                      </td>
                      <td>{spendLabel(o.effective)}</td>
                      <td>
                        <button
                          className="identity-button"
                          onClick={() =>
                            setSelected({ team: o.team_id, org: o.id })
                          }
                        >
                          Open {o.id}
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {writable && (
              <div className="usage-tag-facts">
                <label>
                  Team
                  <input
                    value={form.team}
                    onChange={(e) => set({ team: e.target.value })}
                  />
                </label>
                <label>
                  Organization ID
                  <input
                    value={form.org}
                    onChange={(e) => set({ org: e.target.value })}
                  />
                </label>
                <label>
                  Name
                  <input
                    value={form.orgName}
                    onChange={(e) => set({ orgName: e.target.value })}
                  />
                </label>
                <label>
                  Budget USD
                  <input
                    value={form.orgBudget}
                    onChange={(e) => set({ orgBudget: e.target.value })}
                  />
                </label>
                <label>
                  Period
                  <select
                    value={form.period}
                    onChange={(e) => set({ period: e.target.value })}
                  >
                    {[
                      "day",
                      "week",
                      "month",
                      "quarter",
                      "year",
                      "lifetime",
                    ].map((p) => (
                      <option key={p}>{p}</option>
                    ))}
                  </select>
                </label>
                {windowsEnabled && (
                  <label>
                    Budget windows
                    <input
                      aria-label="Organization budget windows"
                      value={form.orgWindows}
                      placeholder="1/day, 5/month"
                      onChange={(e) => set({ orgWindows: e.target.value })}
                    />
                  </label>
                )}
                <label>
                  <input
                    type="checkbox"
                    checked={form.soft}
                    onChange={(e) => set({ soft: e.target.checked })}
                  />
                  Soft (alert only)
                </label>
                <button
                  className="identity-button"
                  disabled={busy || !form.team || !form.org}
                  onClick={() =>
                    save(
                      `Organization ${form.org} created`,
                      `/customer-portal/organizations/${enc(form.team)}/${enc(form.org)}`,
                      () =>
                        budgetBody(form.orgBudget, form.orgWindows, {
                          name: form.orgName,
                        }),
                    )
                  }
                >
                  Create organization
                </button>
              </div>
            )}
            {writable && (
              <div className="usage-tag-facts customer-import">
                <label>
                  Import document
                  <textarea
                    rows={3}
                    value={importText}
                    placeholder='{"format":"customer-portal/v1",...}'
                    onChange={(e) => setImportText(e.target.value)}
                  />
                </label>
                <label>
                  Import file
                  <input
                    type="file"
                    accept="application/json,.json"
                    onChange={(e) => {
                      const file = e.target.files?.[0];
                      if (file) void file.text().then(setImportText);
                    }}
                  />
                </label>
                <label>
                  Mode
                  <select
                    value={importMode}
                    onChange={(e) => setImportMode(e.target.value)}
                  >
                    <option value="merge">merge</option>
                    <option value="create">create only</option>
                  </select>
                </label>
                <button
                  className="identity-button"
                  disabled={busy || !importText || !(form.team || ownTeams[0])}
                  onClick={() => void importOrganization()}
                >
                  Import organization
                </button>
              </div>
            )}
          </section>
          {detail && selected && (
            <section className="panel" aria-label="Organization detail">
              <h2>
                {detail.organization.name || detail.organization.id} —{" "}
                {spendLabel(detail.organization.effective)}
              </h2>
              <button
                className="identity-button"
                onClick={() =>
                  void exportOrganization(selected.team, selected.org)
                }
              >
                Export {selected.org}
              </button>
              <div
                className="usage-tag-facts"
                role="group"
                aria-label="Member search"
              >
                <label>
                  Search members
                  <input
                    type="search"
                    value={memberQuery}
                    maxLength={120}
                    placeholder="ID or name"
                    onChange={(e) => setMemberQuery(e.target.value)}
                  />
                </label>
                <label>
                  Sort members by
                  <select
                    value={memberSort}
                    onChange={(e) => setMemberSort(e.target.value)}
                  >
                    <option value="id">ID</option>
                    <option value="name">name</option>
                    <option value="budget">budget</option>
                    <option value="committed">committed spend</option>
                    <option value="utilization">utilization</option>
                  </select>
                </label>
                <label>
                  Order
                  <select
                    aria-label="Member order"
                    value={memberOrder}
                    onChange={(e) => setMemberOrder(e.target.value)}
                  >
                    <option value="asc">ascending</option>
                    <option value="desc">descending</option>
                  </select>
                </label>
                <p role="status">
                  {(memberView ?? detail.members).length} of{" "}
                  {detail.members.length} members
                </p>
              </div>
              <div className="usage-tag-table">
                <table>
                  <thead>
                    <tr>
                      <th>Kind</th>
                      <th>ID</th>
                      <th>Customer team</th>
                      <th>Profile</th>
                      <th>Ceiling source</th>
                      <th>Spend this period</th>
                      <th>Override</th>
                      <th>Limits</th>
                    </tr>
                  </thead>
                  <tbody>
                    {[
                      ...detail.teams,
                      ...(memberView ?? detail.members),
                      ...detail.profiles,
                    ].map((v) => (
                      <tr key={v.kind + "/" + v.id}>
                        <td>{v.kind}</td>
                        <td>
                          {v.id}
                          {v.name ? <small> {v.name}</small> : null}
                          {v.disabled ? " (disabled)" : ""}
                        </td>
                        <td>{v.customer_team || "—"}</td>
                        <td>{v.profile_id || "—"}</td>
                        <td>
                          {v.kind === "profile"
                            ? budgetsLabel(v)
                            : (v.effective?.source ?? "—")}
                        </td>
                        <td>
                          {v.kind === "profile" ? "—" : spendLabel(v.effective)}
                        </td>
                        <td>
                          {v.override
                            ? `$${v.override.budget_usd}${v.override.budget_period ? ` / ${v.override.budget_period}` : ""} until ${new Date(v.override.expires_at).toLocaleString()}`
                            : "—"}
                        </td>
                        <td>{limitsLabel(v)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              {writable && (
                <>
                  <div className="usage-tag-facts">
                    <label>
                      Add
                      <select
                        value={form.childKind}
                        onChange={(e) => set({ childKind: e.target.value })}
                      >
                        <option value="members">member</option>
                        <option value="teams">customer team</option>
                        <option value="profiles">budget profile</option>
                      </select>
                    </label>
                    <label>
                      ID
                      <input
                        value={form.childID}
                        onChange={(e) => set({ childID: e.target.value })}
                      />
                    </label>
                    {form.childKind === "members" && (
                      <label>
                        Customer team
                        <input
                          value={form.childTeam}
                          onChange={(e) => set({ childTeam: e.target.value })}
                        />
                      </label>
                    )}
                    <label>
                      Budget USD
                      <input
                        value={form.childBudget}
                        onChange={(e) => set({ childBudget: e.target.value })}
                      />
                    </label>
                    {windowsEnabled && (
                      <label>
                        Budget windows
                        <input
                          aria-label="Record budget windows"
                          value={form.childWindows}
                          placeholder="1/day, 5/month"
                          onChange={(e) =>
                            set({ childWindows: e.target.value })
                          }
                        />
                      </label>
                    )}
                    <label>
                      TPM
                      <input
                        type="number"
                        min={0}
                        value={form.childTPM}
                        onChange={(e) => set({ childTPM: e.target.value })}
                      />
                    </label>
                    <label>
                      TPD
                      <input
                        type="number"
                        min={0}
                        value={form.childTPD}
                        onChange={(e) => set({ childTPD: e.target.value })}
                      />
                    </label>
                    <label>
                      Allowance model
                      <select
                        value={form.allowModel}
                        onChange={(e) => set({ allowModel: e.target.value })}
                      >
                        <option value="">—</option>
                        {(config?.models ?? []).map((m) => (
                          <option key={m.id}>{m.id}</option>
                        ))}
                      </select>
                    </label>
                    {form.allowModel && (
                      <>
                        <label>
                          Allowance USD
                          <input
                            value={form.allowBudget}
                            onChange={(e) =>
                              set({ allowBudget: e.target.value })
                            }
                          />
                        </label>
                        <label>
                          Fallback model
                          <select
                            value={form.allowFallback}
                            onChange={(e) =>
                              set({ allowFallback: e.target.value })
                            }
                          >
                            <option value="">none (refuse)</option>
                            {(config?.models ?? [])
                              .filter((m) => m.id !== form.allowModel)
                              .map((m) => (
                                <option key={m.id}>{m.id}</option>
                              ))}
                          </select>
                        </label>
                      </>
                    )}
                    <button
                      className="identity-button"
                      disabled={busy || !form.childID}
                      onClick={() =>
                        save(
                          `${form.childID} saved`,
                          `/customer-portal/organizations/${enc(selected.team)}/${enc(selected.org)}/${form.childKind}/${enc(form.childID)}`,
                          () =>
                            budgetBody(form.childBudget, form.childWindows, {
                              ...(form.childKind === "members" && form.childTeam
                                ? { customer_team: form.childTeam }
                                : {}),
                              ...(Number(form.childTPM) > 0
                                ? { tpm: Number(form.childTPM) }
                                : {}),
                              ...(Number(form.childTPD) > 0
                                ? { tpd: Number(form.childTPD) }
                                : {}),
                              ...(form.allowModel && form.allowBudget
                                ? {
                                    model_allowances: [
                                      {
                                        model: form.allowModel,
                                        budget_usd: form.allowBudget,
                                        budget_period: form.period,
                                        ...(form.allowFallback
                                          ? {
                                              fallback_model:
                                                form.allowFallback,
                                            }
                                          : {}),
                                      },
                                    ],
                                  }
                                : {}),
                            }),
                        )
                      }
                    >
                      Save record
                    </button>
                  </div>
                  <div className="usage-tag-facts">
                    <label>
                      Member
                      <select
                        aria-label="Override member"
                        value={form.overrideMember}
                        onChange={(e) =>
                          set({
                            overrideMember: e.target.value,
                            overridePeriod: "",
                          })
                        }
                      >
                        <option value="">—</option>
                        {detail.members.map((m) => (
                          <option key={m.id}>{m.id}</option>
                        ))}
                      </select>
                    </label>
                    {(detail.members.find((m) => m.id === form.overrideMember)
                      ?.effective?.windows?.length ?? 0) > 1 && (
                      <label>
                        Window
                        <select
                          aria-label="Override window"
                          value={form.overridePeriod}
                          onChange={(e) =>
                            set({ overridePeriod: e.target.value })
                          }
                        >
                          <option value="">first window</option>
                          {detail.members
                            .find((m) => m.id === form.overrideMember)
                            ?.effective?.windows?.map((w) => (
                              <option key={w.budget_period}>
                                {w.budget_period}
                              </option>
                            ))}
                        </select>
                      </label>
                    )}
                    <label>
                      Override USD
                      <input
                        value={form.overrideBudget}
                        onChange={(e) =>
                          set({ overrideBudget: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      For hours
                      <input
                        type="number"
                        min={1}
                        max={8784}
                        value={form.overrideHours}
                        onChange={(e) => set({ overrideHours: e.target.value })}
                      />
                    </label>
                    <button
                      className="identity-button"
                      disabled={
                        busy || !form.overrideMember || !form.overrideBudget
                      }
                      onClick={() => {
                        const expires = new Date(
                          Date.now() + Number(form.overrideHours) * 3600_000,
                        ).toISOString();
                        void run(
                          `Override requested for ${form.overrideMember}`,
                          `/customer-portal/organizations/${enc(selected.team)}/${enc(selected.org)}/members/${enc(form.overrideMember)}/override-requests`,
                          {
                            method: "POST",
                            body: JSON.stringify({
                              budget_usd: form.overrideBudget,
                              expires_at: expires,
                              ...(form.overridePeriod
                                ? { budget_period: form.overridePeriod }
                                : {}),
                            }),
                          },
                        );
                      }}
                    >
                      Request override
                    </button>
                    {directOverride && (
                      <button
                        className="identity-button"
                        disabled={
                          busy || !form.overrideMember || !form.overrideBudget
                        }
                        onClick={() => {
                          const member = detail.members.find(
                            (m) => m.id === form.overrideMember,
                          );
                          if (!member) return;
                          const expires = new Date(
                            Date.now() + Number(form.overrideHours) * 3600_000,
                          ).toISOString();
                          void run(
                            `Override set for ${member.id}`,
                            `/customer-portal/organizations/${enc(selected.team)}/${enc(selected.org)}/members/${enc(member.id)}/override`,
                            {
                              method: "PUT",
                              body: JSON.stringify({
                                version: member.version,
                                budget_usd: form.overrideBudget,
                                expires_at: expires,
                                ...(form.overridePeriod
                                  ? { budget_period: form.overridePeriod }
                                  : {}),
                              }),
                            },
                          );
                        }}
                      >
                        Set override
                      </button>
                    )}
                  </div>
                  {viewLinks && (
                    <div
                      className="usage-tag-facts"
                      role="group"
                      aria-label="Customer view link"
                    >
                      <label>
                        View link for
                        <select
                          aria-label="View link for"
                          value={viewMember}
                          onChange={(e) => {
                            setViewMember(e.target.value);
                            setViewLink("");
                          }}
                        >
                          <option value="">the whole organization</option>
                          {detail.members.map((m) => (
                            <option key={m.id} value={m.id}>
                              member {m.id}
                            </option>
                          ))}
                        </select>
                      </label>
                      <label>
                        Valid minutes
                        <input
                          type="number"
                          min={1}
                          max={10080}
                          value={viewMinutes}
                          onChange={(e) => setViewMinutes(e.target.value)}
                        />
                      </label>
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() => void createViewLink()}
                      >
                        Create view link
                      </button>
                      {viewLink && (
                        <p role="status" className="customer-secret">
                          Shown once: <code>{viewLink}</code>
                        </p>
                      )}
                    </div>
                  )}
                  {canErase && (
                    <div
                      className="usage-tag-facts"
                      aria-label="Member erasure"
                      role="group"
                    >
                      <label>
                        Erase member
                        <select
                          aria-label="Erase member"
                          value={eraseMember}
                          onChange={(e) => {
                            setEraseMember(e.target.value);
                            setEraseCounts(null);
                            setEraseConfirmed(false);
                          }}
                        >
                          <option value="">—</option>
                          {detail.members.map((m) => (
                            <option key={m.id}>{m.id}</option>
                          ))}
                        </select>
                      </label>
                      <button
                        className="identity-button"
                        disabled={busy || !eraseMember}
                        onClick={() => void erase(true)}
                      >
                        Dry run erasure
                      </button>
                      {eraseCounts && (
                        <>
                          <p role="status">
                            {eraseCounts.usage_events ?? 0} request-log rows,{" "}
                            {eraseCounts.durable_receipts ?? 0} receipts and{" "}
                            {eraseCounts.customer_records ?? 0} records;
                            counters and budget alerts are kept.
                          </p>
                          <label>
                            <input
                              type="checkbox"
                              checked={eraseConfirmed}
                              onChange={(e) =>
                                setEraseConfirmed(e.target.checked)
                              }
                            />
                            I understand this cannot be undone
                          </label>
                          <button
                            className="identity-button"
                            disabled={busy || !eraseConfirmed}
                            onClick={() => void erase(false)}
                          >
                            Erase {eraseMember}
                          </button>
                        </>
                      )}
                    </div>
                  )}
                </>
              )}
              <div role="group" aria-label="Daily usage by model">
                <h3>Daily usage by model (last 30 days)</h3>
                {modelUsage === null ? (
                  <p>Loading usage…</p>
                ) : modelUsage.length === 0 ? (
                  <p>No usage of this organization in the last 30 days.</p>
                ) : (
                  <>
                    <div className="usage-tag-table">
                      <table>
                        <thead>
                          <tr>
                            <th>Day (UTC)</th>
                            <th>Model</th>
                            <th>Requests</th>
                            <th>Tokens in/out</th>
                            <th>Estimated USD</th>
                          </tr>
                        </thead>
                        <tbody>
                          {modelUsage.slice(0, 100).map((r, i) => (
                            <tr key={i}>
                              <td>{r.day ? r.day.slice(0, 10) : "—"}</td>
                              <td>{r.model || "—"}</td>
                              <td>{r.requests}</td>
                              <td>
                                {r.input_tokens}/{r.output_tokens}
                              </td>
                              <td>${r.estimated_usd}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                    {(modelUsage.length > 100 || modelUsageTruncated) && (
                      <p role="note">
                        Showing the newest {Math.min(modelUsage.length, 100)}{" "}
                        rows
                        {modelUsageTruncated
                          ? "; the report itself stops at 1,000 rows, so the oldest days are left out. Use the usage export with a shorter range for the rest."
                          : ` of ${modelUsage.length}; the usage export has all of them.`}
                      </p>
                    )}
                  </>
                )}
              </div>
            </section>
          )}
          <section className="panel" aria-label="Override requests">
            <h2>Override requests</h2>
            <p>
              {approvalRequired
                ? "Team administrators and backend credentials request member overrides; another administrator of the team decides."
                : "Anyone who manages a team's customers may request a member override; another administrator of the team decides."}
            </p>
            <div className="usage-tag-table">
              <table>
                <thead>
                  <tr>
                    <th>Member</th>
                    <th>Override</th>
                    <th>Requested by</th>
                    <th>State</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {requests.length === 0 && (
                    <tr>
                      <td colSpan={5}>No override requests.</td>
                    </tr>
                  )}
                  {requests.map((q) => (
                    <tr key={q.id}>
                      <td>
                        {q.member}{" "}
                        <small>
                          {q.team_id}/{q.org_id}
                        </small>
                      </td>
                      <td>
                        ${q.budget_usd} until{" "}
                        {new Date(q.expires_at).toLocaleString()}
                        {q.reason ? ` (${q.reason})` : ""}
                      </td>
                      <td>{q.requested_by}</td>
                      <td>
                        {q.state}
                        {q.decided_by ? ` by ${q.decided_by}` : ""}
                      </td>
                      <td>
                        {canDecide && q.state === "pending" && (
                          <>
                            <button
                              className="identity-button"
                              disabled={busy}
                              onClick={() =>
                                run(
                                  `Request ${q.id} approved`,
                                  `/customer-portal/override-requests/${enc(q.id)}/approve`,
                                  { method: "POST", body: "{}" },
                                )
                              }
                            >
                              Approve {q.member}
                            </button>{" "}
                            <button
                              className="identity-button"
                              disabled={busy}
                              onClick={() =>
                                run(
                                  `Request ${q.id} denied`,
                                  `/customer-portal/override-requests/${enc(q.id)}/deny`,
                                  { method: "POST", body: "{}" },
                                )
                              }
                            >
                              Deny {q.member}
                            </button>
                          </>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
          <section className="panel" aria-label="Customer usage">
            <h2>Usage (last 30 days)</h2>
            <p>
              Estimated USD sums known valuations, priced from the price book
              with discounts and margins; it is not a provider charge. Charged
              against budget, when shown, is what the customer budgets took at
              the approved rates (or the reconciled invoice): the number the
              budget state above counts. Requests without a valuation are
              counted, never as zero.
            </p>
            <div className="usage-tag-facts">
              <label>
                Team
                <input
                  value={usageTeam}
                  placeholder={selected?.team ?? ""}
                  onChange={(e) => setUsageTeam(e.target.value)}
                />
              </label>
              <label>
                Group by
                <select
                  value={usageBy}
                  onChange={(e) => setUsageBy(e.target.value)}
                >
                  {["org", "team", "member", "day", "model", "day,model"].map(
                    (b) => (
                      <option key={b}>{b}</option>
                    ),
                  )}
                </select>
              </label>
              <button className="identity-button" onClick={loadUsage}>
                Show usage
              </button>
            </div>
            {usage && (
              <div className="usage-tag-table">
                <table>
                  <thead>
                    <tr>
                      <th>Organization</th>
                      <th>Team</th>
                      <th>Member</th>
                      <th>Day</th>
                      {usage.some((r) => r.model) && <th>Model</th>}
                      <th>Requests</th>
                      <th>Tokens in/out</th>
                      <th>Estimated USD</th>
                      {usage.some((r) => r.budget_charge) && (
                        <th>Charged against budget</th>
                      )}
                      <th>Not valued</th>
                    </tr>
                  </thead>
                  <tbody>
                    {usage.length === 0 && (
                      <tr>
                        <td colSpan={10}>No customer usage in this range.</td>
                      </tr>
                    )}
                    {usage.map((r, i) => (
                      <tr key={i}>
                        <td>{r.org}</td>
                        <td>{r.customer_team || "—"}</td>
                        <td>{r.member || "—"}</td>
                        <td>{r.day ? r.day.slice(0, 10) : "—"}</td>
                        {usage.some((x) => x.model) && (
                          <td>{r.model || "—"}</td>
                        )}
                        <td>{r.requests}</td>
                        <td>
                          {r.input_tokens}/{r.output_tokens}
                        </td>
                        <td>${r.estimated_usd}</td>
                        {usage.some((x) => x.budget_charge) && (
                          <td>
                            {r.budget_charge
                              ? `$${r.budget_charge.charged_usd}${r.budget_charge.held ? ` (+${r.budget_charge.held} held)` : ""}`
                              : "—"}
                          </td>
                        )}
                        <td>{r.not_valued}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </>
      )}
    </div>
  );
}
