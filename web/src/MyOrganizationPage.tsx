import { useEffect, useState } from "react";
import { Plus, X } from "lucide-react";
import { api, type Config, type Team } from "./api";
import { Empty } from "./components";
import { QuotaPolicyEditor } from "./QuotaEditor";
import type { QuotaDraft, QuotaPolicy } from "./QuotaTypes";
import { quotaSubjectText } from "./QuotaTypes";
import { OrganizationAliasesPanel } from "./OrganizationAliasesPanel";
import { QuotaManualRelease } from "./QuotaManualRelease";
import "./organizations.css";

type TenantQuota = {
  id: string;
  budget_usd?: string;
  budget_period?: string;
  tpm?: number;
  tpd?: number;
  disabled?: boolean;
};
type TenantRate = { id: string; rpm?: number; disabled?: boolean };
type RatePolicy = {
  id: string;
  subject: string;
  subject_id: string;
  rpm?: number;
  disabled?: boolean;
};
type OwnOrganization = {
  organization: { id: string; name: string; teams: number };
  ceilings: {
    restricted: boolean;
    allowed_models: string[];
    quota_policies: TenantQuota[];
    rate_policies: TenantRate[];
    read_only: boolean;
  };
  teams: Team[];
  budgets?: {
    quota_policies: QuotaPolicy[];
    quota_version: number;
    base_fingerprint: string;
    rate_policies: RatePolicy[];
    rate_read_only: string[];
    configuration_version: number;
    quota_management: boolean;
    rate_policy_management: boolean;
  };
};
type RateDraft = RatePolicy & { existing: boolean };

// The subjects an organization admin may budget (the server checks each
// one's organization as stored).
const budgetSubjects = [
  "team",
  "key",
  "user",
  "membership",
  "subjects",
] as const;

const limitText = (p: TenantQuota) =>
  [
    p.budget_usd && `US$ ${p.budget_usd} per ${p.budget_period || "month"}`,
    p.tpm && `${p.tpm} TPM`,
    p.tpd && `${p.tpd} TPD`,
  ]
    .filter(Boolean)
    .join(" · ") || "—";

// An organization admin's view of its own organization. Its ceilings
// (models, tenant budgets and rate limits) belong to the global
// administrator and are shown read-only; next to them it manages the
// budgets and rate limits of its teams, keys and users, and its model
// aliases. Teams and users are managed in their own pages, already confined
// to this organization.
export function MyOrganizationPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [view, setView] = useState<OwnOrganization | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [budget, setBudget] = useState<QuotaDraft<QuotaPolicy> | null>(null);
  const [rate, setRate] = useState<RateDraft | null>(null);
  async function load() {
    try {
      setView(await api<OwnOrganization>("/organization"));
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  async function run(action: () => Promise<unknown>, done: string) {
    setBusy(true);
    setMessage("");
    try {
      await action();
      setMessage(done);
      setBudget(null);
      setRate(null);
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const models = view
    ? !view.ceilings.restricted
      ? "No model ceiling"
      : view.ceilings.allowed_models.join(", ") || "No models"
    : "";
  const budgets = view?.budgets;
  const newBudget = (): QuotaDraft<QuotaPolicy> => ({
    value: {
      id: "",
      subject: "team",
      subject_id: view?.teams[0]?.id || "",
      budget_period: "month",
    },
    version: budgets?.quota_version || 0,
    fingerprint: budgets?.base_fingerprint || "",
    existing: false,
  });
  function saveRate() {
    if (!rate || !budgets) return;
    void run(
      () =>
        api(
          `/rate-policies/${encodeURIComponent(rate.id)}`,
          {
            method: "PUT",
            body: JSON.stringify({
              version: budgets.configuration_version,
              policy: {
                id: rate.id.trim(),
                subject: rate.subject,
                subject_id: rate.subject_id.trim(),
                rpm: Number(rate.rpm) || 0,
                disabled: !!rate.disabled,
              },
            }),
          },
          csrf,
        ),
      `Rate limit ${rate.id} saved`,
    );
  }
  return (
    <div className="organizations-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / TENANCY</div>
          <h1>{view ? view.organization.name : "My organization"}</h1>
          <p>
            You administer this organization: its teams, users, keys,
            invitations, budgets and model aliases. Its ceilings are set by a
            global administrator and bound every key of its teams on every
            request; the budgets you set apply within them.
          </p>
        </div>
        {view && (
          <span className="count-pill">{view.organization.teams} teams</span>
        )}
      </div>
      {message && <div className="identity-message">{message}</div>}
      {view && (
        <>
          <div
            className="panel identity-list"
            aria-label="Organization ceilings"
          >
            <div className="identity-list-head">
              <span>CEILING</span>
              <span>LIMIT</span>
              <span>OWNER</span>
            </div>
            <div className="identity-row">
              <strong>Models</strong>
              <span className="identity-scopes">{models}</span>
              <span>Global admin · read only</span>
            </div>
            {view.ceilings.quota_policies.map((p) => (
              <div className="identity-row" key={`q-${p.id}`}>
                <strong>Budget {p.id}</strong>
                <span>
                  {limitText(p)}
                  {p.disabled ? " (disabled)" : ""}
                </span>
                <span>Global admin · read only</span>
              </div>
            ))}
            {view.ceilings.rate_policies.map((p) => (
              <div className="identity-row" key={`r-${p.id}`}>
                <strong>Rate limit {p.id}</strong>
                <span>
                  {p.rpm ? `${p.rpm} requests per minute` : "—"}
                  {p.disabled ? " (disabled)" : ""}
                </span>
                <span>Global admin · read only</span>
              </div>
            ))}
            {!view.ceilings.quota_policies.length &&
              !view.ceilings.rate_policies.length && (
                <div className="identity-row">
                  <strong>Budget and rate limit</strong>
                  <span>No tenant budget or rate limit</span>
                  <span>Global admin · read only</span>
                </div>
              )}
          </div>
          {budgets && (
            <div
              className="panel identity-list"
              aria-label="Organization budgets"
            >
              <div className="panel-head">
                <h3>Budgets</h3>
                {budgets.quota_management && !budget && (
                  <button
                    className="identity-button primary"
                    disabled={busy}
                    onClick={() => setBudget(newBudget())}
                  >
                    <Plus size={16} /> Add budget
                  </button>
                )}
              </div>
              <p className="identity-hint">
                Budgets, TPM and TPD of your teams, keys and users. Each one
                stays within the tenant ceilings above.
              </p>
              {budget && (
                <QuotaPolicyEditor
                  key={`budget-${budget.value.id}-${budget.version}`}
                  draft={budget}
                  subjects={budgetSubjects}
                  listAllowed={!!config.features.quota_subject_lists}
                  clientsAllowed={!!config.features.ai_tool_budgets}
                  membershipAllowed={!!config.features.membership_budgets}
                  calendarDefinition={null}
                  calendarWrite={false}
                  lifetimeDefinition={null}
                  lifetimeWrite={false}
                  temporaryDefinition={null}
                  temporaryWrite={false}
                  moneyDefinition={null}
                  moneyAccess={{ global_write: false, provider_write: false }}
                  providers={[]}
                  busy={busy}
                  onCancel={() => setBudget(null)}
                  onSave={(value) =>
                    void run(
                      () =>
                        api(
                          `/quota-policies/${encodeURIComponent(value.id)}`,
                          {
                            method: "PUT",
                            body: JSON.stringify({
                              version: budget.version,
                              base_fingerprint: budget.fingerprint,
                              policy: value,
                            }),
                          },
                          csrf,
                        ),
                      `Budget ${value.id} saved`,
                    )
                  }
                />
              )}
              {budgets.quota_policies.length ? (
                <>
                  <div className="identity-list-head">
                    <span>BUDGET</span>
                    <span>SUBJECT</span>
                    <span>LIMIT</span>
                    <span></span>
                  </div>
                  {budgets.quota_policies.map((p) => (
                    <div className="identity-row" key={`b-${p.id}`}>
                      <strong>{p.id}</strong>
                      <span>
                        {p.subject} {quotaSubjectText(p)}
                      </span>
                      <span>
                        {limitText(p)}
                        {p.disabled ? " (disabled)" : ""}
                      </span>
                      <span>
                        {p.source === "yaml" ? (
                          "YAML · read only"
                        ) : budgets.quota_management ? (
                          <>
                            <button
                              className="identity-link"
                              disabled={busy}
                              aria-label={`Edit budget ${p.id}`}
                              onClick={() =>
                                setBudget({
                                  value: p,
                                  version: budgets.quota_version,
                                  fingerprint: budgets.base_fingerprint,
                                  existing: true,
                                })
                              }
                            >
                              Edit
                            </button>
                            <button
                              className="identity-link danger"
                              disabled={busy}
                              aria-label={`Delete budget ${p.id}`}
                              onClick={() =>
                                window.confirm(`Delete the budget ${p.id}?`) &&
                                void run(
                                  () =>
                                    api(
                                      `/quota-policies/${encodeURIComponent(p.id)}`,
                                      {
                                        method: "DELETE",
                                        body: JSON.stringify({
                                          version: budgets.quota_version,
                                          base_fingerprint:
                                            budgets.base_fingerprint,
                                        }),
                                      },
                                      csrf,
                                    ),
                                  `Budget ${p.id} deleted`,
                                )
                              }
                            >
                              Delete
                            </button>
                          </>
                        ) : null}
                      </span>
                    </div>
                  ))}
                </>
              ) : (
                <div className="identity-row">
                  <span>No budgets on your teams, keys or users</span>
                </div>
              )}
            </div>
          )}
          {budgets && (
            <div
              className="panel identity-list"
              aria-label="Organization rate limits"
            >
              <div className="panel-head">
                <h3>Rate limits</h3>
                {budgets.rate_policy_management && !rate && (
                  <button
                    className="identity-button primary"
                    disabled={busy}
                    onClick={() =>
                      setRate({
                        id: "",
                        subject: "team",
                        subject_id: view.teams[0]?.id || "",
                        rpm: 60,
                        existing: false,
                      })
                    }
                  >
                    <Plus size={16} /> Add rate limit
                  </button>
                )}
              </div>
              {rate && (
                <div className="identity-form" aria-label="Rate limit form">
                  <div className="panel-head">
                    <h3>
                      {rate.existing ? `Edit ${rate.id}` : "New rate limit"}
                    </h3>
                    <button
                      className="icon-button"
                      aria-label="Close rate limit form"
                      onClick={() => setRate(null)}
                    >
                      <X size={16} />
                    </button>
                  </div>
                  <div className="identity-grid">
                    <label>
                      Policy ID
                      <input
                        aria-label="Rate policy ID"
                        value={rate.id}
                        disabled={rate.existing}
                        onChange={(e) =>
                          setRate({ ...rate, id: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      Subject
                      <select
                        aria-label="Rate subject"
                        value={rate.subject}
                        onChange={(e) =>
                          setRate({ ...rate, subject: e.target.value })
                        }
                      >
                        <option value="team">Team</option>
                        <option value="key">API key</option>
                      </select>
                    </label>
                    <label>
                      Subject ID
                      <input
                        aria-label="Rate subject ID"
                        value={rate.subject_id}
                        onChange={(e) =>
                          setRate({ ...rate, subject_id: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      Requests per minute
                      <input
                        aria-label="Requests per minute"
                        type="number"
                        min={1}
                        value={rate.rpm ?? ""}
                        onChange={(e) =>
                          setRate({ ...rate, rpm: Number(e.target.value) })
                        }
                      />
                    </label>
                  </div>
                  <div className="identity-form-foot">
                    <span>Within the tenant rate limit above</span>
                    <button
                      className="identity-button primary"
                      disabled={busy || !rate.id.trim() || !rate.subject_id}
                      onClick={saveRate}
                    >
                      Save rate limit
                    </button>
                  </div>
                </div>
              )}
              {budgets.rate_policies.length ? (
                budgets.rate_policies.map((p) => (
                  <div className="identity-row" key={`rp-${p.id}`}>
                    <strong>{p.id}</strong>
                    <span>
                      {p.subject} {p.subject_id}
                    </span>
                    <span>
                      {p.rpm ? `${p.rpm} requests per minute` : "—"}
                      {p.disabled ? " (disabled)" : ""}
                    </span>
                    <span>
                      {budgets.rate_read_only.includes(p.id) ? (
                        "YAML · read only"
                      ) : budgets.rate_policy_management ? (
                        <>
                          <button
                            className="identity-link"
                            disabled={busy}
                            aria-label={`Edit rate limit ${p.id}`}
                            onClick={() => setRate({ ...p, existing: true })}
                          >
                            Edit
                          </button>
                          <button
                            className="identity-link danger"
                            disabled={busy}
                            aria-label={`Delete rate limit ${p.id}`}
                            onClick={() =>
                              window.confirm(
                                `Delete the rate limit ${p.id}?`,
                              ) &&
                              void run(
                                () =>
                                  api(
                                    `/rate-policies/${encodeURIComponent(p.id)}`,
                                    {
                                      method: "DELETE",
                                      body: JSON.stringify({
                                        version: budgets.configuration_version,
                                      }),
                                    },
                                    csrf,
                                  ),
                                `Rate limit ${p.id} deleted`,
                              )
                            }
                          >
                            Delete
                          </button>
                        </>
                      ) : null}
                    </span>
                  </div>
                ))
              ) : (
                <div className="identity-row">
                  <span>No rate limits on your teams or keys</span>
                </div>
              )}
            </div>
          )}
          {config.features.organization_model_aliases && (
            <OrganizationAliasesPanel
              config={config}
              csrf={csrf}
              organization={view.organization.id}
              canManage
            />
          )}
          <QuotaManualRelease config={config} csrf={csrf} />
          {view.teams.length ? (
            <div
              className="panel identity-list"
              aria-label="Organization teams"
            >
              <div className="identity-list-head">
                <span>TEAM</span>
                <span>ID</span>
              </div>
              {view.teams.map((t) => (
                <div className="identity-row" key={t.id}>
                  <strong>{t.name}</strong>
                  <small>{t.id}</small>
                </div>
              ))}
            </div>
          ) : (
            <Empty label="No teams yet" />
          )}
        </>
      )}
    </div>
  );
}
