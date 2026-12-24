import { PageTitle } from "./PageTitle";
import { useEffect, useRef, useState } from "react";
import { Plus } from "lucide-react";
import { api, can, type Config, type Team } from "./api";
import { Help } from "./Help";
import { RowMenu } from "./RowMenu";
import { Modal } from "./Modal";
import "./accessControl.css";
import { QuotaPolicyEditor } from "./QuotaEditor";
import { quotaCalendarWritable } from "./QuotaCalendar";
import { organizationRPMEditable } from "./keyLimitPolicies";
import type { QuotaDraft, QuotaPolicy } from "./QuotaTypes";
import { quotaSubjectText } from "./QuotaTypes";
import { OrganizationAliasesPanel } from "./OrganizationAliasesPanel";
import { manualReleaseAllowed, QuotaManualRelease } from "./QuotaManualRelease";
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
  max_concurrent?: number;
  requests_per_window?: number;
  mode?: "enforce" | "observe";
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
  policyID,
}: {
  config: Config;
  csrf: string;
  policyID?: string;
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
  const teamName = (id: string) =>
    view?.teams.find((t) => t.id === id)?.name || id;
  const subjectName = (subject: string, id: string) =>
    `${subject} ${subject === "team" ? teamName(id) : id}`;
  const openedPolicy = useRef("");
  useEffect(() => {
    if (
      !policyID ||
      !budgets ||
      openedPolicy.current === policyID ||
      view?.organization.id !== config.admin_organization_id
    )
      return;
    openedPolicy.current = policyID;
    if (
      policyID.startsWith("quota:") &&
      budgets.quota_management &&
      can(config, "quotas:manage")
    ) {
      const linked = budgets.quota_policies.find(
        (p) => p.id === policyID.slice(6),
      );
      if (
        linked &&
        linked.source !== "yaml" &&
        quotaCalendarWritable(config, linked)
      ) {
        setBudget({
          value: linked,
          version: budgets.quota_version,
          fingerprint: budgets.base_fingerprint,
          existing: true,
        });
        return;
      }
    }
    if (
      policyID.startsWith("rate:") &&
      budgets.rate_policy_management &&
      can(config, "rates:manage")
    ) {
      const linked = budgets.rate_policies.find(
        (p) => p.id === policyID.slice(5),
      );
      if (linked && organizationRPMEditable(linked, budgets.rate_read_only)) {
        setRate({ ...linked, existing: true });
        return;
      }
    }
    setMessage("This organization policy is unavailable for editing.");
  }, [budgets, policyID, config, view?.organization.id]);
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
  function newRate() {
    setRate({
      id: "",
      subject: "team",
      subject_id: view?.teams[0]?.id || "",
      rpm: 60,
      existing: false,
    });
  }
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
    <div className="organizations-page access-control-page">
      <div className="page-heading">
        <PageTitle title={view ? view.organization.name : "My organization"}>
          You administer this organization: its teams, users, keys, invitations,
          budgets and model aliases. Its ceilings are set by a global
          administrator and bound every key of its teams on every request; the
          budgets you set apply within them.
        </PageTitle>
        {budgets?.quota_management ? (
          <button
            className="identity-button primary"
            disabled={busy || !!budget}
            onClick={() => {
              setBudget(newBudget());
            }}
          >
            <Plus size={16} /> Add budget
          </button>
        ) : budgets?.rate_policy_management ? (
          <button
            className="identity-button primary"
            disabled={busy || !!rate}
            onClick={newRate}
          >
            <Plus size={16} /> Add rate limit
          </button>
        ) : null}
      </div>
      {message && <div className="identity-message">{message}</div>}
      {view && (
        <>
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
          {rate && (
            <Modal
              title={rate.existing ? `Edit ${rate.id}` : "New rate limit"}
              onClose={() => setRate(null)}
              busy={busy}
            >
              <div className="identity-form">
                <div className="identity-grid">
                  <label>
                    Policy ID
                    <input
                      aria-label="Rate policy ID"
                      value={rate.id}
                      disabled={rate.existing}
                      onChange={(e) => setRate({ ...rate, id: e.target.value })}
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
                  <button
                    className="identity-button primary"
                    disabled={busy || !rate.id.trim() || !rate.subject_id}
                    onClick={saveRate}
                  >
                    Save rate limit
                  </button>
                </div>
              </div>
            </Modal>
          )}
          {view.teams.length ? (
            <div
              className="panel identity-list organization-team-list"
              aria-label="Organization teams"
              data-records
            >
              <div className="identity-list-head">
                <span>TEAM</span>
                <span>SOURCE</span>
                <span>STATUS</span>
              </div>
              {view.teams.map((t) => (
                <div className="identity-row" key={t.id}>
                  <strong title={t.id}>{t.name}</strong>
                  <span>
                    {t.source === "yaml"
                      ? "YAML"
                      : t.source === "console"
                        ? "Console"
                        : "—"}
                  </span>
                  <span className={t.disabled_at ? "status-off" : "status-on"}>
                    {t.disabled_at ? "Disabled" : "Active"}
                  </span>
                </div>
              ))}
            </div>
          ) : (
            <p className="access-empty">No teams yet.</p>
          )}
          {budgets && (
            <div
              className="panel identity-list access-list"
              aria-label="Organization budgets"
            >
              <div className="panel-head">
                <h3 aria-label="Budgets">
                  Budgets
                  <Help>
                    Budgets, TPM and TPD stay within the organization ceilings.
                  </Help>
                </h3>
              </div>
              {budgets.quota_policies.length ? (
                <>
                  <div className="identity-list-head">
                    <span>BUDGET</span>
                    <span>SUBJECT</span>
                    <span>LIMIT</span>
                    <span>STATUS</span>
                    <span />
                  </div>
                  {budgets.quota_policies.map((p) => (
                    <div className="identity-row" key={`b-${p.id}`}>
                      <div>
                        <strong>{p.id}</strong>
                        <small>
                          {p.source === "yaml" ? "YAML · read only" : "Console"}
                        </small>
                      </div>
                      <span title={quotaSubjectText(p)}>
                        {p.subject === "subjects"
                          ? (p.subjects || [])
                              .map((r) => subjectName(r.subject, r.id))
                              .join(", ")
                          : subjectName(p.subject, p.subject_id)}
                      </span>
                      <span>{limitText(p)}</span>
                      <span className={p.disabled ? "status-off" : "status-on"}>
                        {p.disabled ? "Disabled" : "Active"}
                      </span>
                      <div className="access-row-actions">
                        {p.source !== "yaml" && budgets.quota_management && (
                          <RowMenu label={`Manage budget ${p.id}`}>
                            <button
                              className="identity-link"
                              disabled={busy}
                              aria-label={`Edit budget ${p.id}`}
                              onClick={() => {
                                setBudget({
                                  value: p,
                                  version: budgets.quota_version,
                                  fingerprint: budgets.base_fingerprint,
                                  existing: true,
                                });
                              }}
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
                          </RowMenu>
                        )}
                      </div>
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
            <details className="feature-group">
              <summary>Rate limits</summary>
              <div
                className="panel identity-list access-list"
                aria-label="Organization rate limits"
              >
                <div className="panel-head">
                  <h3 aria-label="Rate limits">
                    Rate limits
                    <Help>Rates stay within the organization ceiling.</Help>
                  </h3>
                  {budgets.quota_management &&
                    budgets.rate_policy_management &&
                    !rate && (
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={newRate}
                      >
                        <Plus size={16} /> Add rate limit
                      </button>
                    )}
                </div>
                {budgets.rate_policies.length ? (
                  <>
                    <div className="identity-list-head">
                      <span>RATE LIMIT</span>
                      <span>SUBJECT</span>
                      <span>LIMIT</span>
                      <span>STATUS</span>
                      <span />
                    </div>
                    {budgets.rate_policies.map((p) => (
                      <div className="identity-row" key={p.id}>
                        <div>
                          <strong>{p.id}</strong>
                          <small>
                            {budgets.rate_read_only.includes(p.id)
                              ? "YAML · read only"
                              : "Console"}
                          </small>
                        </div>
                        <span title={p.subject_id}>
                          {subjectName(p.subject, p.subject_id)}
                        </span>
                        <span>
                          {p.rpm ? `${p.rpm} requests per minute` : "—"}
                        </span>
                        <span
                          className={p.disabled ? "status-off" : "status-on"}
                        >
                          {p.disabled ? "Disabled" : "Active"}
                        </span>
                        <div className="access-row-actions">
                          {!budgets.rate_read_only.includes(p.id) &&
                            budgets.rate_policy_management && (
                              <RowMenu label={`Manage rate limit ${p.id}`}>
                                <button
                                  className="identity-link"
                                  disabled={busy}
                                  aria-label={`Edit rate limit ${p.id}`}
                                  onClick={() =>
                                    setRate({ ...p, existing: true })
                                  }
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
                                              version:
                                                budgets.configuration_version,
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
                              </RowMenu>
                            )}
                        </div>
                      </div>
                    ))}
                  </>
                ) : (
                  <div className="identity-row">
                    <span>No rate limits on your teams or keys</span>
                  </div>
                )}
              </div>
            </details>
          )}
          <details className="feature-group">
            <summary>Organization ceilings</summary>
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
          </details>
          {config.features.organization_model_aliases && (
            <details className="feature-group">
              <summary>Model aliases</summary>
              <OrganizationAliasesPanel
                config={config}
                csrf={csrf}
                organization={view.organization.id}
                canManage
              />
            </details>
          )}
          {manualReleaseAllowed(config) && (
            <details className="feature-group">
              <summary>Unknown reservations and manual releases</summary>
              <QuotaManualRelease config={config} csrf={csrf} />
            </details>
          )}
        </>
      )}
    </div>
  );
}
