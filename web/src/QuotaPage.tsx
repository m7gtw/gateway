import { Help } from "./Help";
import { PageTitle } from "./PageTitle";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { moneySubjectDefinition } from "./QuotaScopes";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { Plus, RefreshCw } from "lucide-react";
import { api, can, type Config } from "./api";
import { QuotaPolicyEditor, QuotaRateEditor } from "./QuotaEditor";
import { QuotaSettingsPanel } from "./QuotaSettingsPanel";
import { QuotaChildrenPanel } from "./QuotaChildrenPanel";
import { temporaryDefinition } from "./QuotaTemporary.ts";
import { QuotaTemporaryHistoryPanel } from "./QuotaTemporaryHistoryPanel";
import { validQuotaCatalog } from "./QuotaHelpers";
import {
  calendarDefinition,
  lifetimeDefinition,
  quotaLifetimeAccess,
  quotaTemporaryAccess,
  quotaMoneyAccess,
  quotaAuthority,
  quotaBaseWritable,
  quotaCalendarAccess,
  quotaCalendarWritable,
  readQuotaStatus,
} from "./QuotaCalendar.ts";
import {
  QuotaLedgerTable,
  QuotaPoliciesTable,
  QuotaRatesTable,
  QuotaStatusTable,
} from "./QuotaTables";
import type {
  QuotaCatalog,
  QuotaDraft,
  QuotaLedger,
  QuotaPolicy,
  QuotaRate,
  QuotaStatus,
} from "./QuotaTypes";
import "./QuotaPage.css";

const deniedQuotaConfigs = new WeakSet<Config>();

export function QuotaPage({
  config,
  csrf,
  policyID,
  tabs,
}: {
  config: Config;
  csrf: string;
  policyID?: string;
  tabs: ReactNode;
}) {
  const scoped = ["user", "team_viewer", "team_admin"].includes(
    config.admin_role,
  );
  const enabled =
    !scoped &&
    can(config, "quotas:read") &&
    !!(
      config.features.budget_limits ||
      config.features.tpm_limits ||
      config.features.quota_management
    );
  const manage =
    enabled &&
    config.admin_role === "admin" &&
    can(config, "quotas:manage") &&
    !!config.features.quota_management &&
    !deniedQuotaConfigs.has(config);
  const context = quotaAuthority(config, csrf);
  const latest = useRef(context);
  latest.current = context;
  const definition = calendarDefinition(configParameterCatalog(config));
  const money = moneySubjectDefinition(configParameterCatalog(config));
  const moneyAccess = quotaMoneyAccess(
    config.quota_policy_access,
    configParameterCatalog(config)?.version,
  );
  const temporary = temporaryDefinition(configParameterCatalog(config));
  const temporaryWrite = quotaTemporaryAccess(
    config.quota_policy_access,
    configParameterCatalog(config)?.version,
  );
  const lifetime = lifetimeDefinition(configParameterCatalog(config));
  const calendarWrite = quotaCalendarAccess(
    config.quota_policy_access,
    configParameterCatalog(config)?.version,
  );
  const lifetimeWrite = quotaLifetimeAccess(
    config.quota_policy_access,
    configParameterCatalog(config)?.version,
  );
  const [catalogData, setCatalog] = useState<QuotaCatalog | null>(null);
  const [statusData, setStatus] = useState<QuotaStatus | null>(null);
  const [ledgerData, setLedger] = useState<QuotaLedger | null>(null);
  const [policy, setPolicy] = useState<QuotaDraft<QuotaPolicy> | null>(null);
  const [rates, setRates] = useState<QuotaDraft<QuotaRate[]> | null>(null);
  const [query, setQuery] = useState("");
  const openedPolicy = useRef("");
  const [offset, setOffset] = useState(0);
  const [busy, setBusy] = useState(false),
    [loading, setLoading] = useState(false);
  const [error, setError] = useState(""),
    [statusError, setStatusError] = useState("");
  const active = useRef(false),
    epoch = useRef(0),
    generation = useRef(0);
  const controller = useRef<AbortController | null>(null);
  const mutationController = useRef<AbortController | null>(null),
    operation = useRef(0);
  const [dataContext, setDataContext] = useState("");
  const catalog = dataContext === context ? catalogData : null,
    status = dataContext === context ? statusData : null,
    ledger = dataContext === context ? ledgerData : null;

  async function load(preserveError = false) {
    if (!active.current) return;
    controller.current?.abort();
    const abort = new AbortController();
    controller.current = abort;
    const current = ++generation.current,
      owner = context;
    const publish = () =>
      active.current &&
      latest.current === owner &&
      generation.current === current &&
      !abort.signal.aborted;
    setLoading(true);
    if (!preserveError) setError("");
    try {
      const [next, observed, history] = await Promise.all([
        api<QuotaCatalog>("/quota-policies", { signal: abort.signal }),
        api<unknown>(
          money
            ? "/quota-policies/status?status_version=5"
            : temporary
              ? "/quota-policies/status?status_version=4"
              : lifetime
                ? "/quota-policies/status?status_version=3"
                : definition
                  ? "/quota-policies/status?status_version=2"
                  : "/quota-policies/status",
          {
            signal: abort.signal,
          },
        )
          .then((value) => ({ value, error: "" }))
          .catch((cause: Error) => ({ value: null, error: cause.message })),
        api<QuotaLedger>(`/quota-policies/ledger?limit=100&offset=${offset}`, {
          signal: abort.signal,
        })
          .then((value) => ({ value, error: "" }))
          .catch((cause: Error) => ({ value: null, error: cause.message })),
      ]);
      if (!publish()) return;
      if (!validQuotaCatalog(next))
        throw new Error("Invalid quota catalog response");
      setDataContext(owner);
      setCatalog(next);
      const checked = observed.value
        ? readQuotaStatus(observed.value, next, config)
        : null;
      setStatus(checked);
      setLedger(
        history.value && Array.isArray(history.value.items)
          ? history.value
          : null,
      );
      setStatusError(
        [
          observed.error
            ? `Current usage: ${observed.error}`
            : observed.value && !checked
              ? "Current usage does not match the reviewed quota snapshot."
              : "",
          history.error && `Reservations: ${history.error}`,
        ]
          .filter(Boolean)
          .join(" · "),
      );
    } catch (cause) {
      if (publish()) {
        setCatalog(null);
        setStatus(null);
        setLedger(null);
        setError((cause as Error).message);
      }
    } finally {
      if (publish()) setLoading(false);
    }
  }
  useEffect(() => {
    active.current = enabled;
    operation.current++;
    mutationController.current?.abort();
    epoch.current++;
    setCatalog(null);
    setStatus(null);
    setLedger(null);
    setPolicy(null);
    setRates(null);
    setError("");
    setStatusError("");
    setBusy(false);
    return () => {
      active.current = false;
      epoch.current++;
      generation.current++;
      controller.current?.abort();
      operation.current++;
      mutationController.current?.abort();
    };
  }, [context]);
  useEffect(() => {
    if (enabled) void load();
  }, [context, offset, config.version]);
  async function mutate(
    path: string,
    body: object,
    method: "PUT" | "DELETE" | "POST" = "PUT",
  ): Promise<boolean> {
    if (!manage || busy) return false;
    if (
      path === "/quota-policies/adopt-base" &&
      (!catalog || !quotaBaseWritable(catalog, config))
    )
      return false;
    if (path.startsWith("/quota-policies/") && !path.endsWith("/adopt-base")) {
      const id = decodeURIComponent(path.slice("/quota-policies/".length));
      const before = catalog?.policies.find((p) => p.id === id),
        after = (body as { policy?: QuotaPolicy }).policy;
      if (
        !quotaCalendarWritable(config, before) ||
        !quotaCalendarWritable(config, after)
      )
        return false;
    }
    const current = epoch.current,
      owner = context,
      turn = ++operation.current,
      abort = new AbortController();
    mutationController.current?.abort();
    mutationController.current = abort;
    const publish = () =>
      active.current &&
      latest.current === owner &&
      epoch.current === current &&
      operation.current === turn &&
      !abort.signal.aborted;
    generation.current++;
    controller.current?.abort();
    setBusy(true);
    setLoading(false);
    setError("");
    try {
      await api(
        path,
        { method, body: JSON.stringify(body), signal: abort.signal },
        csrf,
      );
      if (!publish()) return false;
      setPolicy(null);
      setRates(null);
      await load();
      return true;
    } catch (cause) {
      if (!publish()) return false;
      if (
        [401, 403, 404].includes((cause as { status?: number }).status || 0)
      ) {
        deniedQuotaConfigs.add(config);
        setPolicy(null);
        setRates(null);
        setCatalog(null);
        setStatus(null);
        setLedger(null);
        setError(
          "Quota editing was denied; drafts were discarded. Reload the console to review current access.",
        );
        return false;
      }
      setError((cause as Error).message);
      // Refresh the list, but keep the reviewed draft/version for an explicit retry.
      await load(true);
      return false;
    } finally {
      if (publish()) setBusy(false);
    }
  }
  function editPolicy(value?: QuotaPolicy) {
    if (!catalog || !manage) return;
    setRates(null);
    setPolicy({
      value: value
        ? { ...value }
        : { id: "", subject: "team", subject_id: "", disabled: false },
      version: catalog.version,
      fingerprint: catalog.base_fingerprint,
      existing: !!value,
    });
  }
  useEffect(() => {
    if (!catalog || !policyID || openedPolicy.current === policyID) return;
    openedPolicy.current = policyID;
    const linked = catalog.policies.find((p) => p.id === policyID);
    if (!linked || !manage || !quotaCalendarWritable(config, linked)) {
      setError("This quota policy is unavailable for editing.");
      return;
    }
    editPolicy(linked);
  }, [catalog, policyID, context, manage]);
  function remove(value: QuotaPolicy) {
    if (
      !catalog ||
      !manage ||
      !quotaCalendarWritable(config, value) ||
      !window.confirm(
        `Revert/delete quota ${value.id}? Its YAML policy is restored if declared; otherwise it is removed. Existing reservation history is preserved. Review the resulting admission ceiling.`,
      )
    )
      return;
    void mutate(
      `/quota-policies/${encodeURIComponent(value.id)}`,
      { version: catalog.version, base_fingerprint: catalog.base_fingerprint },
      "DELETE",
    );
  }
  const refreshQuotas = manage && (
    <button
      type="button"
      className="identity-button"
      disabled={busy || loading}
      onClick={() => void load()}
    >
      <RefreshCw size={16} /> Refresh quotas
    </button>
  );
  return (
    <div className="quota-page">
      <div className="page-heading">
        <PageTitle title="Budget &amp; TPM">
          Cumulative key, team, model, user, project and organization ceilings,
          with durable reservations and observed usage settlement.
          {money && (
            <p>
              Installation-global USD ceilings:{" "}
              {config.features.global_budget_limits ? "Enabled" : "Disabled"}.
              Selected-provider USD ceilings:{" "}
              {config.features.provider_budget_limits ? "Enabled" : "Disabled"}.
              Applicable USD policies fail closed while their scope is disabled.
              These views compose and cover only part of the provider invoice.
            </p>
          )}
        </PageTitle>
        {enabled &&
          (manage ? (
            <button
              className="identity-button primary"
              disabled={busy || !catalog}
              onClick={() => editPolicy()}
            >
              <Plus size={16} /> Add quota policy
            </button>
          ) : (
            <button
              className="identity-button primary"
              disabled={busy || loading}
              onClick={() => void load()}
            >
              <RefreshCw size={16} /> Refresh quotas
            </button>
          ))}
      </div>
      {tabs}
      <div
        role="tabpanel"
        aria-label="Limits & reservations"
        className="quota-page"
      >
        {!enabled ? (
          <div className="panel list-empty">
            Budget and TPM controls are unavailable for this role or
            configuration.
          </div>
        ) : (
          <>
            {error && !policy && !rates && (
              <div role="alert" className="error-banner">
                {error}
              </div>
            )}
            {statusError && (
              <div role="alert" className="error-banner">
                {statusError}
              </div>
            )}
            {loading && <p role="status">Loading quota observations…</p>}
            {catalog && (
              <>
                {catalog.base_mismatch && (
                  <section
                    className="quota-base-warning"
                    role="alert"
                    aria-label="Quota base mismatch"
                  >
                    <h2>YAML base requires review</h2>
                    <p>
                      This process has a different YAML base from the persisted
                      quota state. Applicable requests fail closed until an
                      administrator explicitly approves the new base. Existing
                      consumption is preserved.
                    </p>
                    <code>Local: {catalog.base_fingerprint}</code>
                    <code>
                      Stored: {catalog.stored_base_fingerprint || "Unavailable"}
                    </code>
                    {manage && (
                      <button
                        className="identity-button"
                        disabled={busy || !quotaBaseWritable(catalog, config)}
                        onClick={() => {
                          if (
                            window.confirm(
                              "Approve this process's reviewed YAML quota base? Current reservations and consumption are preserved; stale replicas remain denied.",
                            )
                          )
                            void mutate(
                              "/quota-policies/adopt-base",
                              {
                                version: catalog.version,
                                base_fingerprint: catalog.base_fingerprint,
                              },
                              "POST",
                            );
                        }}
                      >
                        Approve reviewed YAML base
                      </button>
                    )}
                  </section>
                )}
                {manage && policy && (
                  <QuotaPolicyEditor
                    refresh={refreshQuotas}
                    writeError={error}
                    key={`policy-${policy.value.id}-${policy.version}`}
                    draft={policy}
                    calendarDefinition={definition}
                    calendarWrite={calendarWrite}
                    lifetimeDefinition={lifetime}
                    lifetimeWrite={lifetimeWrite}
                    temporaryDefinition={temporary}
                    temporaryWrite={temporaryWrite}
                    moneyDefinition={money}
                    moneyAccess={moneyAccess}
                    providers={config.providers.map((p) => p.id)}
                    childAllowed={!!config.features.hierarchical_quotas}
                    fallbacksAllowed={!!config.features.budget_fallbacks}
                    listAllowed={!!config.features.quota_subject_lists}
                    clientsAllowed={!!config.features.ai_tool_budgets}
                    membershipAllowed={!!config.features.membership_budgets}
                    busy={busy}
                    onCancel={() => setPolicy(null)}
                    onSave={(value) =>
                      void mutate(
                        `/quota-policies/${encodeURIComponent(value.id)}`,
                        {
                          version: policy.version,
                          base_fingerprint: policy.fingerprint,
                          policy: value,
                        },
                      )
                    }
                  />
                )}
                {manage && rates && (
                  <QuotaRateEditor
                    refresh={refreshQuotas}
                    writeError={error}
                    key={`rates-${rates.version}`}
                    draft={rates}
                    busy={busy}
                    onCancel={() => setRates(null)}
                    onSave={(value) =>
                      void mutate("/quota-rates", {
                        version: rates.version,
                        base_fingerprint: rates.fingerprint,
                        rates: value,
                      })
                    }
                  />
                )}
                <QuotaPoliciesTable
                  catalog={catalog}
                  query={query}
                  onQuery={setQuery}
                  viewer={config.admin_user_id || config.admin_role}
                  tools={policy || rates ? undefined : refreshQuotas}
                  keyNames={Object.fromEntries(
                    config.keys.map((key) => [key.id, key.principal]),
                  )}
                  canManage={manage}
                  busy={busy}
                  onEdit={editPolicy}
                  onRemove={remove}
                  writable={(p) => quotaCalendarWritable(config, p)}
                />
                <QuotaStatusTable status={status} />
                {config.features.hierarchical_quotas && catalog && (
                  <QuotaChildrenPanel
                    policies={catalog.policies}
                    context={`${context}:${catalog.version}`}
                  />
                )}
                <QuotaLedgerTable
                  ledger={ledger}
                  offset={offset}
                  loading={loading || busy}
                  onPage={setOffset}
                />
                <details className="feature-group">
                  <summary>Approved rates</summary>
                  {manage && (
                    <div className="quota-actions">
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() => {
                          setPolicy(null);
                          setRates({
                            value: catalog.rates.map((rate) => ({ ...rate })),
                            version: catalog.version,
                            fingerprint: catalog.base_fingerprint,
                            existing: true,
                          });
                        }}
                      >
                        Edit approved rates
                      </button>
                      {catalog.rates_source === "console" && (
                        <button
                          className="identity-button"
                          disabled={busy}
                          onClick={() => {
                            if (
                              window.confirm(
                                "Revert approved rates to YAML? Existing reservations, consumption and immutable rate approvals are preserved. Review every affected provider connection and upstream model.",
                              )
                            )
                              void mutate(
                                "/quota-rates",
                                {
                                  version: catalog.version,
                                  base_fingerprint: catalog.base_fingerprint,
                                },
                                "DELETE",
                              );
                          }}
                        >
                          Revert rates to YAML
                        </button>
                      )}
                    </div>
                  )}
                  <QuotaRatesTable catalog={catalog} />
                </details>
                <details className="feature-group">
                  <summary>Quota configuration</summary>
                  <QuotaSettingsPanel
                    refresh={refreshQuotas}
                    writeError={error}
                    catalog={catalog}
                    manage={manage}
                    busy={busy}
                    schema={configParameterCatalog(config)}
                    onSave={(settings, version, fingerprint) =>
                      mutate("/quota-settings", {
                        version,
                        base_fingerprint: fingerprint,
                        settings,
                      })
                    }
                    onRevert={() =>
                      void mutate(
                        "/quota-settings",
                        {
                          version: catalog.version,
                          base_fingerprint: catalog.base_fingerprint,
                        },
                        "DELETE",
                      )
                    }
                  />
                </details>
              </>
            )}
            {temporary && (
              <QuotaTemporaryHistoryPanel config={config} csrf={csrf} />
            )}
            <details className="feature-group">
              <summary>Enforcement status</summary>
              <div
                className="quota-enforcement"
                aria-label="Quota enforcement state"
              >
                <span
                  className={`feature-status${config.features.budget_limits ? " enabled" : ""}`}
                >
                  Budgets{" "}
                  {config.features.budget_limits ? "Enabled" : "Disabled"}
                </span>
                <span
                  className={`feature-status${config.features.tpm_limits ? " enabled" : ""}`}
                >
                  TPM {config.features.tpm_limits ? "Enabled" : "Disabled"}
                </span>
                <span
                  className={`feature-status${config.features.quota_management ? " enabled" : ""}`}
                >
                  Management{" "}
                  {config.features.quota_management ? "Enabled" : "Disabled"}
                </span>
                <span
                  className={`feature-status${config.features.calendar_budget_periods ? " enabled" : ""}`}
                >
                  Calendar periods{" "}
                  {config.features.calendar_budget_periods
                    ? "Enabled"
                    : "Disabled"}
                </span>
                <span
                  className={`feature-status${config.features.lifetime_budget_limits ? " enabled" : ""}`}
                >
                  Lifetime{" "}
                  {config.features.lifetime_budget_limits
                    ? "Enabled"
                    : "Disabled"}
                </span>
                <Help label="How budgets and TPM are enforced">
                  <p>
                    Reservations require a supported profile, an exact approved
                    billing unit and a single destination. Text, native
                    protocols, SSE and physical media units have separate opt-in
                    flags; an available route alone does not establish coverage.
                    Unsupported payloads, cache and retries are rejected before
                    sending. Unknown usage and interrupted responses keep their
                    hold.
                  </p>
                  <p>
                    Hard limits deny admission; soft USD budgets generate
                    configured alerts. Neither is a guaranteed provider invoice
                    ceiling. Turning enforcement off preserves history.
                  </p>
                  <p>
                    Calendar week/quarter/year and lifetime budgets each have a
                    flag: with USD budgets on, an applicable budget of that kind
                    fails closed while its flag is off. Lifetime budgets never
                    reset; configured limits, historical reservations and
                    unknown holds stay visible.
                  </p>
                </Help>
              </div>
            </details>
          </>
        )}
      </div>
    </div>
  );
}
