import { PageTitle } from "./PageTitle";
import { useState } from "react";
import { can, type Config } from "./api";
import { QuotaVideoJobs } from "./QuotaVideoJobs";
import { QuotaPage } from "./QuotaPage";
import { QuotaGovernancePage } from "./QuotaGovernancePage";
import { QuotaNativeBillingImport } from "./QuotaNativeBillingImport";
import { QuotaFinancePage } from "./QuotaFinancePage";
import { QuotaBillingConnectors } from "./QuotaBillingConnectors";
import { OptimizationInsights } from "./OptimizationInsights";
import { ExternalUsagePanel } from "./ExternalUsagePanel";
import { QuotaManualRelease } from "./QuotaManualRelease";
import "./BudgetWorkspace.css";

type Tab = "limits" | "governance" | "finance" | "video";

export function BudgetWorkspace({
  config,
  csrf,
  policyID,
}: {
  config: Config;
  csrf: string;
  policyID?: string;
}) {
  const context = JSON.stringify([
    config.admin_role,
    config.admin_user_id,
    config.viewer_team_ids,
    config.permissions,
    config.features,
  ]);
  return (
    <BudgetWorkspaceSession
      key={context}
      config={config}
      csrf={csrf}
      policyID={policyID}
    />
  );
}

function BudgetWorkspaceSession({
  config,
  csrf,
  policyID,
}: {
  config: Config;
  csrf: string;
  policyID?: string;
}) {
  const [tab, setTab] = useState<Tab>("limits");
  const [financeEpoch, setFinanceEpoch] = useState(0);
  const global = ["admin", "viewer", "operator"].includes(config.admin_role);
  if (!global || !can(config, "quotas:read"))
    return <p role="status">Budget workspace is unavailable for this role.</p>;
  const tabs: { id: Tab; label: string }[] = [
    ...(config.features.quota_video
      ? [{ id: "video" as Tab, label: "Video jobs" }]
      : []),
    { id: "limits", label: "Limits & reservations" },
    { id: "governance", label: "Projects & alerts" },
    ...(config.features.quota_finance
      ? [{ id: "finance" as Tab, label: "Finance & reconciliation" }]
      : []),
  ];
  const navigation = (
    <div role="tablist" aria-label="Budget workspace" className="page-tabs">
      {tabs.map((item) => (
        <button
          key={item.id}
          type="button"
          role="tab"
          aria-selected={tab === item.id}
          className={tab === item.id ? "active" : ""}
          onClick={() => setTab(item.id)}
        >
          {item.label}
        </button>
      ))}
    </div>
  );
  if (tab === "limits")
    return (
      <QuotaPage
        config={config}
        csrf={csrf}
        policyID={policyID}
        tabs={navigation}
      />
    );
  return (
    <div className="budget-workspace">
      <div className="page-heading">
        <PageTitle title="Budget &amp; TPM">
          Review quota limits, projects, alerts and billing.
        </PageTitle>
      </div>
      {navigation}
      <div
        role="tabpanel"
        aria-label={tabs.find((item) => item.id === tab)?.label}
      >
        {tab === "video" && config.features.quota_video && (
          <QuotaVideoJobs config={config} />
        )}
        {tab === "governance" && (
          <QuotaGovernancePage config={config} csrf={csrf} />
        )}
        {tab === "finance" && config.features.quota_finance && (
          <>
            <QuotaFinancePage key={financeEpoch} config={config} csrf={csrf} />
            <QuotaNativeBillingImport
              config={config}
              csrf={csrf}
              onImported={() => setFinanceEpoch((v) => v + 1)}
            />
            <QuotaBillingConnectors
              config={config}
              csrf={csrf}
              onSynced={() => setFinanceEpoch((v) => v + 1)}
            />
            <OptimizationInsights config={config} csrf={csrf} />
            <ExternalUsagePanel config={config} csrf={csrf} />
            <QuotaManualRelease config={config} csrf={csrf} />
          </>
        )}
      </div>
    </div>
  );
}
