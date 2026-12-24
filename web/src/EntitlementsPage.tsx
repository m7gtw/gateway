import { useAccessColumns } from "./AccessListTools";
import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import {
  validEntitlementCatalog,
  validEntitlementTeams,
  validEntitlementOrganizations,
} from "./entitlementGuards";
import { useEffect, useRef, useState } from "react";
import { RefreshCw } from "lucide-react";
import { api, can, type Config } from "./api";
import { RowMenu } from "./RowMenu";
import "./accessControl.css";
import "./entitlements.css";
import { EntitlementFeatureCatalog } from "./EntitlementFeatureCatalog";

import type {
  Plan,
  Binding,
  Versioned,
  Catalog,
  Draft,
  Team,
  Organization,
  OrganizationBinding,
} from "./entitlementTypes";
import {
  EntitlementPlanEditor,
  TeamEntitlementEditor,
} from "./EntitlementEditors";
import {
  OrganizationEntitlementEditor,
  OrganizationEntitlementSection,
} from "./OrganizationEntitlementEditor";

// Drafts retain the reviewed version and YAML base even if the list refreshes.
export function EntitlementsPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const enabled =
    config.admin_role === "admin" &&
    can(config, "entitlements:manage") &&
    config.features.plan_entitlements &&
    config.features.entitlement_management;
  const featuresEnabled = !!config.features.feature_plan_entitlements;
  const organizationsEnabled = !!config.features.organization_plan_entitlements;
  const [catalog, setCatalog] = useState<Catalog | null>(null);
  const [teams, setTeams] = useState<Team[]>([]);
  const [organizations, setOrganizations] = useState<Organization[]>([]);
  const [plan, setPlan] = useState<Draft<Plan> | null>(null);
  const [binding, setBinding] = useState<Draft<Binding> | null>(null);
  const [organizationBinding, setOrganizationBinding] =
    useState<Draft<OrganizationBinding> | null>(null);
  const [busy, setBusy] = useState(false),
    [message, setMessage] = useState("");
  const [loading, setLoading] = useState(false);
  const active = useRef(false),
    epoch = useRef(0),
    generation = useRef(0);
  const loadController = useRef<AbortController | null>(null);
  async function load(preserveMessage = false) {
    if (!active.current) return;
    const current = ++generation.current;
    loadController.current?.abort();
    const controller = new AbortController();
    loadController.current = controller;
    setLoading(true);
    if (!preserveMessage) setMessage("");
    const mayPublish = () =>
      active.current &&
      current === generation.current &&
      !controller.signal.aborted;
    try {
      const [next, directory, organizationDirectory] = await Promise.all([
        api<Catalog>("/entitlements", { signal: controller.signal }),
        api<{ data: Team[] }>("/teams", { signal: controller.signal }),
        organizationsEnabled
          ? api<{ data: Organization[] }>("/organizations", {
              signal: controller.signal,
            })
          : Promise.resolve({ data: [] }),
      ]);
      if (!mayPublish()) return;
      if (
        !validEntitlementCatalog(next) ||
        !validEntitlementTeams(directory) ||
        !validEntitlementOrganizations(organizationDirectory)
      )
        throw new Error("Invalid entitlement catalog");
      setCatalog(next);
      setTeams(directory.data);
      setOrganizations(organizationDirectory.data);
    } catch (error) {
      if (mayPublish()) {
        setCatalog(null);
        setTeams([]);
        setOrganizations([]);
        setPlan(null);
        setBinding(null);
        setOrganizationBinding(null);
        if (!preserveMessage) setMessage((error as Error).message);
      }
    } finally {
      if (mayPublish()) setLoading(false);
    }
  }
  useEffect(() => {
    active.current = enabled;
    epoch.current++;
    setCatalog(null);
    setTeams([]);
    setOrganizations([]);
    setPlan(null);
    setBinding(null);
    setOrganizationBinding(null);
    setBusy(false);
    if (enabled) void load();
    else {
      setCatalog(null);
      setTeams([]);
      setPlan(null);
      setBinding(null);
      setLoading(false);
    }
    return () => {
      active.current = false;
      epoch.current++;
      generation.current++;
      loadController.current?.abort();
    };
  }, [
    enabled,
    organizationsEnabled,
    featuresEnabled,
    config.admin_user_id,
    csrf,
    config.license?.enterprise_available,
  ]);
  async function mutate(path: string, body: object, revert = false) {
    const currentEpoch = epoch.current;
    const mayPublish = () => active.current && epoch.current === currentEpoch;
    generation.current++;
    loadController.current?.abort();
    setLoading(false);
    setBusy(true);
    setMessage("");
    try {
      await api(
        path,
        { method: revert ? "DELETE" : "PUT", body: JSON.stringify(body) },
        csrf,
      );
      if (!mayPublish()) return;
      setPlan(null);
      setBinding(null);
      setOrganizationBinding(null);
      await load();
    } catch (error) {
      if (!mayPublish()) return;
      setMessage((error as Error).message);
      await load(true);
    } finally {
      if (mayPublish()) setBusy(false);
    }
  }
  function revertPlan(item: Plan & Versioned) {
    if (
      !catalog ||
      !window.confirm(
        "Revert this plan override? YAML rights may be restored. A console-only plan must have no team or organization bindings.",
      )
    )
      return;
    void mutate(
      "/entitlements/plans",
      {
        id: item.id,
        version: item.version,
        base_fingerprint: catalog.base_fingerprint,
      },
      true,
    );
  }
  function revertBinding(item: Binding & Versioned) {
    if (
      !catalog ||
      !window.confirm(
        "Revert this team assignment? Its YAML assignment takes precedence if present. Removing the last effective assignment pauses plan enforcement for every team.",
      )
    )
      return;
    void mutate(
      "/entitlements/teams",
      {
        team_id: item.team_id,
        version: item.version,
        base_fingerprint: catalog.base_fingerprint,
      },
      true,
    );
  }
  function revertOrganizationBinding(item: OrganizationBinding & Versioned) {
    if (
      !catalog ||
      !window.confirm(
        "Revert this organization assignment? Its YAML assignment takes precedence if present. Removing the last effective assignment pauses plan enforcement for every team.",
      )
    )
      return;
    void mutate(
      "/entitlements/organizations",
      {
        organization_id: item.organization_id,
        version: item.version,
        base_fingerprint: catalog.base_fingerprint,
      },
      true,
    );
  }
  const columns = useAccessColumns(config.admin_user_id || "", "plans", [
    "Rights",
  ]);
  if (!enabled)
    return (
      <p className="identity-message">
        Plan entitlement management is unavailable for this session.
      </p>
    );
  return (
    <div className="entitlements-page access-control-page">
      <div className="page-heading">
        <PageTitle title="Plans & entitlements">
          Plans define feature ceilings for teams
          {organizationsEnabled ? " and organizations" : ""}. They leave roles,
          route scopes and model access to their existing policies.{" "}
          {featuresEnabled
            ? "Additional tenant feature enforcement is enabled."
            : "Enable tenant feature enforcement to activate additional rights."}{" "}
          Legacy rights cover MCP execution, explicitly requested exact cache,
          and team prompt and skill reads when their entitlement flags are
          enabled. Operational flags, authentication, team policies and tool
          allowlists still apply. Unassigned or disabled plans deny these
          operations.
          {organizationsEnabled &&
            " An organization plan can narrow team rights. An organization without an assignment adds no ceiling."}
        </PageTitle>
        {catalog && (
          <button
            className="identity-button primary"
            disabled={busy || !!plan}
            onClick={() => {
              setPlan({
                value: { id: "", name: "", rights: [], disabled: false },
                version: 0,
                fingerprint: catalog.base_fingerprint,
                existing: false,
              });
            }}
          >
            Create plan
          </button>
        )}
      </div>
      {!(
        catalog &&
        (plan || binding || (organizationsEnabled && organizationBinding))
      ) &&
        message && (
          <p className="error-banner" role="alert">
            {message}
          </p>
        )}
      {!catalog ? (
        message ? (
          <p className="access-empty">No entitlement data available.</p>
        ) : (
          <p role="status">Loading entitlement catalog…</p>
        )
      ) : (
        <>
          {plan && (
            <EntitlementPlanEditor
              error={message}
              draft={plan}
              rights={catalog.rights}
              features={catalog.feature_catalog}
              busy={busy}
              onChange={setPlan}
              onRefresh={() => void load()}
              onCancel={() => setPlan(null)}
              onSave={() => {
                void mutate("/entitlements/plans", {
                  plan: plan.value,
                  version: plan.version,
                  base_fingerprint: plan.fingerprint,
                });
              }}
            />
          )}
          {binding && (
            <TeamEntitlementEditor
              error={message}
              draft={binding}
              plans={catalog.plans}
              teams={teams}
              busy={busy}
              onChange={setBinding}
              onRefresh={() => void load()}
              onCancel={() => setBinding(null)}
              onSave={() => {
                void mutate("/entitlements/teams", {
                  binding: binding.value,
                  version: binding.version,
                  base_fingerprint: binding.fingerprint,
                });
              }}
            />
          )}
          {organizationsEnabled && organizationBinding && (
            <OrganizationEntitlementEditor
              error={message}
              draft={organizationBinding}
              plans={catalog.plans}
              organizations={
                organizationBinding.existing
                  ? organizations
                  : organizations.filter(
                      (organization) =>
                        !catalog.organization_bindings?.some(
                          (binding) =>
                            binding.organization_id === organization.id,
                        ),
                    )
              }
              busy={busy}
              onChange={setOrganizationBinding}
              onRefresh={() => void load()}
              onCancel={() => setOrganizationBinding(null)}
              onSave={() => {
                void mutate("/entitlements/organizations", {
                  binding: organizationBinding.value,
                  version: organizationBinding.version,
                  base_fingerprint: organizationBinding.fingerprint,
                });
              }}
            />
          )}
          <section
            className="panel entitlement-section"
            aria-label="Plan catalog"
            data-records
          >
            <div className="entitlement-section-header">
              <div>
                <h2 aria-label="Plans">
                  Plans
                  <Help>
                    YAML provides the base; versioned PostgreSQL overrides take
                    precedence.
                  </Help>
                </h2>
              </div>
              {columns.menu}
            </div>
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Plan</th>
                    <th hidden={columns.hide(0)}>Rights</th>
                    <th>State</th>
                    <th aria-label="Actions" />
                  </tr>
                </thead>
                <tbody>
                  {catalog.plans.map((item) => (
                    <tr key={item.id}>
                      <td>
                        <strong title={item.id}>{item.name || item.id}</strong>
                        <small>
                          {item.source} · v{item.version}
                        </small>
                      </td>
                      <td hidden={columns.hide(0)}>
                        {item.rights?.length
                          ? item.rights.join(", ")
                          : "No rights"}
                      </td>
                      <td>
                        <span
                          className={
                            item.disabled || item.source === "none"
                              ? "status-off"
                              : "status-on"
                          }
                        >
                          {item.source === "none"
                            ? "Unavailable"
                            : item.disabled
                              ? "Disabled"
                              : "Enabled"}
                        </span>
                      </td>
                      <td>
                        <RowMenu label={`Manage ${item.name || item.id}`}>
                          <button
                            className="identity-button"
                            disabled={busy}
                            aria-label={"Edit plan " + item.id}
                            onClick={() => {
                              setPlan({
                                value: {
                                  id: item.id,
                                  name: item.name,
                                  rights: item.rights || [],
                                  disabled: item.disabled,
                                },
                                version: item.version,
                                fingerprint: catalog.base_fingerprint,
                                existing: true,
                              });
                            }}
                          >
                            Edit
                          </button>
                          {item.source === "console" && (
                            <button
                              className="identity-button"
                              disabled={busy}
                              aria-label={"Revert plan " + item.id}
                              onClick={() => revertPlan(item)}
                            >
                              Revert override
                            </button>
                          )}
                        </RowMenu>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {!catalog.plans.length && (
              <p className="access-empty">No plans configured.</p>
            )}
          </section>
          <details className="feature-group">
            <summary>Team assignments</summary>
            <section
              className="panel entitlement-section"
              aria-label="Team plan assignments"
            >
              <div className="entitlement-section-header">
                <div>
                  <h2 aria-label="Team assignments">
                    Team assignments
                    <Help>
                      One plan per active team. Every feature request rechecks
                      the database.
                    </Help>
                  </h2>
                </div>
                <button
                  className="identity-button primary"
                  disabled={
                    busy ||
                    !catalog.plans.some(
                      (p) => p.source !== "none" && !p.disabled,
                    )
                  }
                  onClick={() => {
                    setBinding({
                      value: { team_id: "", plan_id: "", disabled: false },
                      version: 0,
                      fingerprint: catalog.base_fingerprint,
                      existing: false,
                    });
                  }}
                >
                  Assign team plan
                </button>
              </div>
              <div className="table-scroll">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>Team</th>
                      <th>Plan</th>
                      <th>State</th>
                      <th aria-label="Actions" />
                    </tr>
                  </thead>
                  <tbody>
                    {catalog.team_bindings.map((item) => (
                      <tr key={item.team_id}>
                        <td>
                          <strong title={item.team_id}>
                            {teams.find((t) => t.id === item.team_id)?.name ||
                              item.team_id}
                          </strong>
                          <small>
                            {item.source} · v{item.version}
                          </small>
                        </td>
                        <td title={item.plan_id}>
                          {catalog.plans.find((p) => p.id === item.plan_id)
                            ?.name ||
                            item.plan_id ||
                            "Unassigned"}
                        </td>
                        <td>
                          <span
                            className={
                              item.disabled || item.source === "none"
                                ? "status-off"
                                : "status-on"
                            }
                          >
                            {item.source === "none"
                              ? "Unavailable"
                              : item.disabled
                                ? "Disabled"
                                : "Enabled"}
                          </span>
                        </td>
                        <td>
                          <RowMenu
                            label={`Manage ${teams.find((t) => t.id === item.team_id)?.name || item.team_id}`}
                          >
                            <button
                              className="identity-button"
                              disabled={busy}
                              aria-label={"Edit team plan " + item.team_id}
                              onClick={() => {
                                setBinding({
                                  value: {
                                    team_id: item.team_id,
                                    plan_id: item.plan_id,
                                    disabled: item.disabled,
                                  },
                                  version: item.version,
                                  fingerprint: catalog.base_fingerprint,
                                  existing: true,
                                });
                              }}
                            >
                              Edit
                            </button>
                            {item.source === "console" && (
                              <button
                                className="identity-button"
                                disabled={busy}
                                aria-label={"Revert team plan " + item.team_id}
                                onClick={() => revertBinding(item)}
                              >
                                Revert override
                              </button>
                            )}
                          </RowMenu>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              {!catalog.team_bindings.length && (
                <p>No team assignments configured.</p>
              )}
            </section>
          </details>
          {organizationsEnabled && (
            <details className="feature-group">
              <summary>Organization assignments</summary>
              <OrganizationEntitlementSection
                catalog={catalog}
                organizations={organizations}
                busy={busy}
                onEdit={setOrganizationBinding}
                onRevert={revertOrganizationBinding}
              />
            </details>
          )}
        </>
      )}
      <details className="feature-group">
        <summary>Feature catalog and refresh</summary>
        <button
          className="identity-button"
          aria-label="Refresh entitlements"
          disabled={busy}
          onClick={() => {
            void load();
          }}
        >
          <RefreshCw size={14} />
          {loading ? "Refreshing…" : "Refresh"}
        </button>
        {catalog?.feature_catalog && (
          <EntitlementFeatureCatalog features={catalog.feature_catalog} />
        )}
      </details>
    </div>
  );
}
