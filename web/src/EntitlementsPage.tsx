import {
  validEntitlementCatalog,
  validEntitlementTeams,
  validEntitlementOrganizations,
} from "./entitlementGuards";
import { useEffect, useRef, useState } from "react";
import { RefreshCw, ShieldCheck } from "lucide-react";
import { api, can, type Config } from "./api";
import { Empty } from "./components";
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
        "Revert this team assignment? Its YAML assignment is restored, or the team loses these rights.",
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
        "Revert this organization assignment? Its YAML ceiling is restored, or the additional organization ceiling is removed. Team rights remain required.",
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
  if (!enabled)
    return (
      <Empty label="Plan entitlement management is disabled or unavailable for this role" />
    );
  return (
    <div className="entitlements-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / PLAN RIGHTS</div>
          <h1>Plan entitlements</h1>
          <p>
            Assign an additional feature ceiling to teams
            {organizationsEnabled ? " and organizations" : ""}. Plans never
            grant roles, route scopes or model access.
          </p>
        </div>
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
      </div>
      <div className="entitlements-explanation">
        <ShieldCheck size={18} />
        <p>
          {featuresEnabled
            ? "Additional tenant feature enforcement is enabled. "
            : "Additional tenant feature enforcement is disabled; extra rights remain dormant. "}
          Legacy rights: MCP execution, explicitly requested exact cache, team
          prompt reads when prompt entitlements are enabled, and team skill
          reads when skill entitlements are enabled. Operational flags,
          authenticated keys, team policies and tool allowlists must also permit
          the request. Unassigned or disabled plans deny these operations. This
          catalog does not configure subscriptions or billing.
          {organizationsEnabled &&
            " An organization plan can only narrow team rights. An organization without an assignment adds no extra ceiling."}
        </p>
      </div>
      {message && (
        <p className="entitlements-error" role="alert">
          {message}
        </p>
      )}
      {!catalog ? (
        message ? (
          <Empty label="No entitlement data available" />
        ) : (
          <p role="status">Loading entitlement catalog…</p>
        )
      ) : (
        <>
          {catalog.feature_catalog && (
            <EntitlementFeatureCatalog features={catalog.feature_catalog} />
          )}
          <section
            className="panel entitlement-section"
            aria-label="Plan catalog"
          >
            <div className="entitlement-section-header">
              <div>
                <h2>Plans</h2>
                <p>
                  YAML provides the base; versioned PostgreSQL overrides take
                  precedence.
                </p>
              </div>
              <button
                className="identity-button primary"
                disabled={busy}
                onClick={() =>
                  setPlan({
                    value: { id: "", name: "", rights: [], disabled: false },
                    version: 0,
                    fingerprint: catalog.base_fingerprint,
                    existing: false,
                  })
                }
              >
                Create plan
              </button>
            </div>
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Name / ID</th>
                    <th>Rights</th>
                    <th>State</th>
                    <th>Source / version</th>
                    <th>Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {catalog.plans.map((item) => (
                    <tr key={item.id}>
                      <td>
                        <strong>{item.name || "No active definition"}</strong>
                        <code>{item.id}</code>
                      </td>
                      <td>
                        {item.rights?.length
                          ? item.rights.join(", ")
                          : "No rights"}
                      </td>
                      <td>{item.disabled ? "Disabled" : "Enabled"}</td>
                      <td>
                        {item.source} · v{item.version}
                      </td>
                      <td>
                        <div className="entitlement-actions">
                          <button
                            className="identity-button"
                            disabled={busy}
                            aria-label={"Edit plan " + item.id}
                            onClick={() =>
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
                              })
                            }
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
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {!catalog.plans.length && (
              <p>
                No plans configured. These features remain denied until a team
                is assigned.
              </p>
            )}
          </section>
          <section
            className="panel entitlement-section"
            aria-label="Team plan assignments"
          >
            <div className="entitlement-section-header">
              <div>
                <h2>Team assignments</h2>
                <p>
                  One plan per active team. Every feature request rechecks the
                  database.
                </p>
              </div>
              <button
                className="identity-button primary"
                disabled={
                  busy ||
                  !catalog.plans.some((p) => p.source !== "none" && !p.disabled)
                }
                onClick={() =>
                  setBinding({
                    value: { team_id: "", plan_id: "", disabled: false },
                    version: 0,
                    fingerprint: catalog.base_fingerprint,
                    existing: false,
                  })
                }
              >
                Assign team plan
              </button>
            </div>
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Team name / ID</th>
                    <th>Plan</th>
                    <th>State</th>
                    <th>Source / version</th>
                    <th>Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {catalog.team_bindings.map((item) => (
                    <tr key={item.team_id}>
                      <td>
                        <strong>
                          {teams.find((t) => t.id === item.team_id)?.name ||
                            "Team ID"}
                        </strong>
                        <code>{item.team_id}</code>
                      </td>
                      <td>{item.plan_id || "Unassigned"}</td>
                      <td>{item.disabled ? "Disabled" : "Enabled"}</td>
                      <td>
                        {item.source} · v{item.version}
                      </td>
                      <td>
                        <div className="entitlement-actions">
                          <button
                            className="identity-button"
                            disabled={busy}
                            aria-label={"Edit team plan " + item.team_id}
                            onClick={() =>
                              setBinding({
                                value: {
                                  team_id: item.team_id,
                                  plan_id: item.plan_id,
                                  disabled: item.disabled,
                                },
                                version: item.version,
                                fingerprint: catalog.base_fingerprint,
                                existing: true,
                              })
                            }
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
                        </div>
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
          {organizationsEnabled && (
            <OrganizationEntitlementSection
              catalog={catalog}
              organizations={organizations}
              busy={busy}
              onEdit={setOrganizationBinding}
              onRevert={revertOrganizationBinding}
            />
          )}
          {plan && (
            <EntitlementPlanEditor
              draft={plan}
              rights={catalog.rights}
              features={catalog.feature_catalog}
              busy={busy}
              onChange={setPlan}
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
              draft={binding}
              plans={catalog.plans}
              teams={teams}
              busy={busy}
              onChange={setBinding}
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
        </>
      )}
    </div>
  );
}
