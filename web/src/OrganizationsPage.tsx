import { useEffect, useRef, useState } from "react";
import { Building2, Plus, X } from "lucide-react";
import { api, can, type Config, type Team } from "./api";
import { Empty } from "./components";
import { OrganizationAliasesPanel } from "./OrganizationAliasesPanel";
import { RequestCeilingPanel } from "./RequestCeilingPanel";
import "./organizations.css";

export type Organization = {
  id: string;
  name: string;
  source: "default" | "yaml" | "console";
  restricted: boolean;
  allowed_models: string[];
  version: number;
  teams: number;
  // New JIT users with these verified domains join the organization.
  jit_email_domains?: string[];
};
type Draft = {
  id: string;
  version: number;
  name: string;
  restricted: boolean;
  models: string[];
  domains: string;
};

// Organizations sit above teams. The model ceiling is reserved to
// global administrators and applies on the next request of every key of the
// organization's teams.
export function OrganizationsPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const canManage =
    !!config.features.organization_management &&
    can(config, "organizations:manage");
  const [organizations, setOrganizations] = useState<Organization[]>([]);
  const [teams, setTeams] = useState<Team[]>([]);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [aliasOrg, setAliasOrg] = useState("");
  // The organization whose request ceilings are open.
  const [ceilingOrg, setCeilingOrg] = useState<Organization | null>(null);
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const [o, t] = await Promise.all([
        api<{ data: Organization[] }>("/organizations"),
        api<{ data: Team[] }>("/teams"),
      ]);
      if (id !== request.current) return;
      setOrganizations(o.data);
      setTeams(t.data);
    } catch (e) {
      if (id !== request.current) return;
      setOrganizations([]);
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  const models = config.models.filter((m) => !m.disabled).map((m) => m.id);
  const orgAdmins = !!config.features.organization_admins;
  async function run(action: () => Promise<unknown>, done: string) {
    setBusy(true);
    setMessage("");
    try {
      await action();
      setMessage(done);
      setDraft(null);
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  function save() {
    if (!draft) return;
    const body = {
      name: draft.name.trim(),
      ...(draft.restricted ? { allowed_models: draft.models } : {}),
      ...(draft.id ? { version: draft.version } : {}),
      ...(orgAdmins
        ? {
            jit_email_domains: draft.domains
              .split(/[\s,]+/)
              .map((d) => d.trim())
              .filter(Boolean),
          }
        : {}),
    };
    void run(
      () =>
        api(
          draft.id
            ? `/organizations/${encodeURIComponent(draft.id)}`
            : "/organizations",
          { method: draft.id ? "PUT" : "POST", body: JSON.stringify(body) },
          csrf,
        ),
      `Organization ${body.name} saved`,
    );
  }
  function remove(o: Organization) {
    if (!window.confirm(`Delete ${o.name}? It must have no teams.`)) return;
    void run(
      () =>
        api(
          `/organizations/${encodeURIComponent(o.id)}`,
          { method: "DELETE", body: JSON.stringify({ version: o.version }) },
          csrf,
        ),
      `Organization ${o.name} deleted`,
    );
  }
  function move(team: Team, organization: string) {
    void run(
      () =>
        api(
          `/teams/${encodeURIComponent(team.id)}/organization`,
          {
            method: "PUT",
            body: JSON.stringify({
              organization_id: organization,
              version: team.version,
            }),
          },
          csrf,
        ),
      `${team.name} moved`,
    );
  }
  const name = (id: string) =>
    organizations.find((o) => o.id === id)?.name || id;
  const ceilingOf = (id: string) => {
    const o = organizations.find((x) => x.id === id);
    if (!o) return "";
    return !o.restricted
      ? "No ceiling"
      : o.allowed_models.join(", ") || "No models";
  };
  return (
    <div className="organizations-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GOVERNANCE / TENANCY</div>
          <h1>Organizations</h1>
          <p>
            Every team belongs to one organization. An organization model
            ceiling bounds every key of its teams on the next request, on top of
            key, group and team policy. Only global administrators change
            ceilings; Default holds teams nobody moved.
          </p>
        </div>
        <span className="count-pill">{organizations.length} organizations</span>
      </div>
      {message && <div className="identity-message">{message}</div>}
      {canManage && !draft && (
        <div className="identity-actions">
          <button
            className="identity-button primary"
            onClick={() =>
              setDraft({
                id: "",
                version: 0,
                name: "",
                restricted: false,
                models: [],
                domains: "",
              })
            }
          >
            <Plus size={16} /> Create organization
          </button>
        </div>
      )}
      {draft && (
        <div className="panel identity-form" aria-label="Organization form">
          <div className="panel-head">
            <h3>{draft.id ? `Edit ${draft.name}` : "New organization"}</h3>
            <button
              className="icon-button"
              aria-label="Close organization form"
              onClick={() => setDraft(null)}
            >
              <X size={16} />
            </button>
          </div>
          <div className="identity-grid">
            <label>
              Name
              <input
                value={draft.name}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
            </label>
            <label className="identity-check-inline">
              <input
                type="checkbox"
                checked={draft.restricted}
                onChange={(e) =>
                  setDraft({ ...draft, restricted: e.target.checked })
                }
              />
              Restrict models (unchecked: no ceiling)
            </label>
            {orgAdmins && (
              <label>
                JIT e-mail domains
                <input
                  aria-label="JIT e-mail domains"
                  placeholder="acme.example, acme.test"
                  value={draft.domains}
                  onChange={(e) =>
                    setDraft({ ...draft, domains: e.target.value })
                  }
                />
                <small>
                  A new JIT user whose verified e-mail has one of these domains
                  joins this organization; its organization admin approves it.
                </small>
              </label>
            )}
          </div>
          {draft.restricted && (
            <>
              <div className="identity-field-title">
                Allowed models (none checked: the organization uses no model)
              </div>
              <div className="identity-checks">
                {models.map((m) => (
                  <label key={m}>
                    <input
                      type="checkbox"
                      checked={draft.models.includes(m)}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          models: e.target.checked
                            ? [...draft.models, m]
                            : draft.models.filter((x) => x !== m),
                        })
                      }
                    />
                    {m}
                  </label>
                ))}
              </div>
            </>
          )}
          <div className="identity-form-foot">
            <span>Applies on the next request of every key of its teams</span>
            <button
              className="identity-button primary"
              disabled={busy || draft.name.trim().length < 1}
              onClick={save}
            >
              <Building2 size={15} /> Save organization
            </button>
          </div>
        </div>
      )}
      {!organizations.length ? (
        <Empty label="No organizations" />
      ) : (
        <div className="panel identity-list" aria-label="Organization results">
          <div className="identity-list-head">
            <span>ORGANIZATION</span>
            <span>MODEL CEILING</span>
            <span>TEAMS</span>
            <span>SOURCE</span>
            <span></span>
          </div>
          {organizations.map((o) => (
            <div className="identity-row" key={o.id}>
              <div>
                <strong>{o.name}</strong>
                <small>{o.id}</small>
              </div>
              <span className="identity-scopes">
                {!o.restricted
                  ? "No ceiling"
                  : o.allowed_models.join(", ") || "No models"}
              </span>
              <span>{o.teams}</span>
              <span>
                {o.source === "yaml"
                  ? "YAML"
                  : o.source === "default"
                    ? "Default"
                    : "Console"}
              </span>
              <span>
                {canManage && o.source !== "yaml" && (
                  <button
                    className="identity-link"
                    disabled={busy}
                    aria-label={`Edit ${o.name}`}
                    onClick={() =>
                      setDraft({
                        id: o.id,
                        version: o.version,
                        name: o.name,
                        restricted: o.restricted,
                        models: [...o.allowed_models],
                        domains: (o.jit_email_domains || []).join(", "),
                      })
                    }
                  >
                    Edit
                  </button>
                )}
                {config.features.request_ceilings && (
                  <button
                    className="identity-link"
                    aria-label={`Request ceilings of ${o.name}`}
                    onClick={() => setCeilingOrg(o)}
                  >
                    Request ceilings
                  </button>
                )}
                {canManage && o.source === "console" && (
                  <button
                    className="identity-link danger"
                    disabled={busy || o.teams > 0}
                    aria-label={`Delete ${o.name}`}
                    onClick={() => remove(o)}
                  >
                    Delete
                  </button>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
      {config.features.organization_model_aliases &&
        organizations.length > 0 && (
          <>
            <div className="identity-actions">
              <label>
                Model aliases of{" "}
                <select
                  aria-label="Model aliases of organization"
                  value={aliasOrg || organizations[0].id}
                  onChange={(e) => setAliasOrg(e.target.value)}
                >
                  {organizations.map((o) => (
                    <option key={o.id} value={o.id}>
                      {o.name}
                    </option>
                  ))}
                </select>
              </label>
            </div>
            <OrganizationAliasesPanel
              config={config}
              csrf={csrf}
              organization={aliasOrg || organizations[0].id}
              canManage={can(config, "organizations:manage")}
            />
          </>
        )}
      {ceilingOrg && config.features.request_ceilings && (
        <RequestCeilingPanel
          key={ceilingOrg.id}
          path={`/organizations/${encodeURIComponent(ceilingOrg.id)}/request-ceiling`}
          title={ceilingOrg.name}
          csrf={csrf}
          canEdit={can(config, "organizations:manage")}
          models={(config.models || []).map((m) => m.id)}
          onClose={() => setCeilingOrg(null)}
        />
      )}
      {teams.length > 0 && (
        <div className="panel identity-list" aria-label="Team organizations">
          <div className="identity-list-head">
            <span>TEAM</span>
            <span>ORGANIZATION</span>
            <span>EFFECTIVE CEILING</span>
            <span>SOURCE</span>
            <span></span>
          </div>
          {teams.map((t) => (
            <div className="identity-row" key={t.id}>
              <div>
                <strong>{t.name}</strong>
                <small>{t.id}</small>
              </div>
              <span>
                {canManage ? (
                  <select
                    aria-label={`Organization of ${t.name}`}
                    value={t.organization_id || "org_default"}
                    disabled={
                      busy ||
                      organizations.find((o) => o.id === t.organization_id)
                        ?.source === "yaml"
                    }
                    title={
                      organizations.find((o) => o.id === t.organization_id)
                        ?.source === "yaml"
                        ? "Assigned in YAML; change it there"
                        : undefined
                    }
                    onChange={(e) => move(t, e.target.value)}
                  >
                    {organizations.map((o) => (
                      <option key={o.id} value={o.id}>
                        {o.name}
                      </option>
                    ))}
                  </select>
                ) : (
                  name(t.organization_id || "org_default")
                )}
              </span>
              <span className="identity-scopes">
                {ceilingOf(t.organization_id || "org_default")}
              </span>
              <span>{t.source === "yaml" ? "YAML" : "Console"}</span>
              <span></span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
