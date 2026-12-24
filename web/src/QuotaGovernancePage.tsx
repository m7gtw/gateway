import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config, type Team } from "./api";
import { Modal } from "./Modal";
import { RowMenu } from "./RowMenu";
import { useKeyLookup, type Project } from "./keyOwnership";
import { quotaTime, quotaAmount } from "./QuotaHelpers";
import "./QuotaGovernancePage.css";

type Alert = {
  dimension?: string;
  id: string;
  policy_id: string;
  subject: string;
  subject_id: string;
  threshold: number;
  committed_usd: string;
  budget_usd: string;
  basis: string;
  request_id: string;
  trace_id: string;
  created_at: string;
  acknowledged_at?: string;
};
export function QuotaGovernancePage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const scoped = ["user", "team_viewer", "team_admin"].includes(
    config.admin_role,
  );
  const enabled =
    !scoped &&
    can(config, "quotas:read") &&
    !!(
      config.features.quota_management ||
      config.features.budget_limits ||
      config.features.tpm_limits
    );
  const manage =
    enabled &&
    config.admin_role === "admin" &&
    can(config, "quotas:manage") &&
    !!config.features.quota_management;
  const context = JSON.stringify([
    enabled,
    manage,
    config.admin_role,
    config.admin_user_id,
    config.viewer_team_ids,
    config.permissions,
  ]);
  const showProjects =
    !!config.features.identity_management && can(config, "keys:read");
  const manageProjects =
    showProjects &&
    config.admin_role === "admin" &&
    !config.admin_organization_id &&
    can(config, "teams:manage");
  const teams =
    useKeyLookup<{ data: Team[] }>(
      showProjects && can(config, "teams:read") ? "/teams" : "",
      context,
    )?.data?.data || [];
  const [projects, setProjects] = useState<Project[]>([]);
  const [alerts, setAlerts] = useState<Alert[]>([]);
  const [draft, setDraft] = useState<Project | null>(null);
  const [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [loading, setLoading] = useState(false),
    [offset, setOffset] = useState(0);
  const generation = useRef(0),
    active = useRef(false),
    controller = useRef<AbortController | null>(null);
  async function load() {
    if (!active.current) return;
    controller.current?.abort();
    const abort = new AbortController();
    controller.current = abort;
    const epoch = ++generation.current;
    setLoading(true);
    setError("");
    try {
      const [a, c] = await Promise.all([
        showProjects
          ? api<{ items: Project[] }>("/projects", { signal: abort.signal })
          : { items: [] },
        api<{ items: Alert[] }>(`/quota-alerts?limit=50&offset=${offset}`, {
          signal: abort.signal,
        }),
      ]);
      if (
        !active.current ||
        epoch !== generation.current ||
        abort.signal.aborted
      )
        return;
      if (!Array.isArray(a.items) || !Array.isArray(c.items))
        throw new Error("Invalid governance response");
      setProjects(a.items);
      setAlerts(c.items);
    } catch (e) {
      if (
        active.current &&
        epoch === generation.current &&
        !abort.signal.aborted
      ) {
        setProjects([]);
        setAlerts([]);
        setError((e as Error).message);
      }
    } finally {
      if (active.current && epoch === generation.current) setLoading(false);
    }
  }
  useEffect(() => {
    active.current = enabled;
    setProjects([]);
    setAlerts([]);
    setDraft(null);
    setBusy(false);
    if (enabled) void load();
    return () => {
      active.current = false;
      generation.current++;
      controller.current?.abort();
    };
  }, [context, offset, showProjects, manageProjects]);
  async function mutate(
    path: string,
    method: string,
    body: unknown,
    done: () => void,
  ) {
    if (!(path.startsWith("/projects") ? manageProjects : manage) || busy)
      return;
    const epoch = generation.current;
    setBusy(true);
    setError("");
    try {
      await api(path, {
        method,
        headers: { "X-CSRF-Token": csrf },
        body: JSON.stringify(body),
      });
      if (!active.current || epoch !== generation.current) return;
      done();
      await load();
    } catch (e) {
      if (active.current && epoch === generation.current)
        setError((e as Error).message);
    } finally {
      if (active.current) setBusy(false);
    }
  }
  if (!enabled)
    return (
      <section className="panel quota-governance">
        <h2>Budget governance unavailable</h2>
        <p>
          A global quota read permission and an enabled quota feature are
          required.
        </p>
      </section>
    );
  return (
    <div className="quota-governance">
      {!(draft && manageProjects) && error && <p role="alert">{error}</p>}
      {showProjects && (
        <section className="panel quota-section" data-records>
          <header className="quota-section-head">
            <h3>Projects</h3>
            {manageProjects && (
              <button
                className="identity-button primary"
                type="button"
                onClick={() =>
                  setDraft({
                    id: "",
                    name: "",
                    team_id: teams.length === 1 ? teams[0].id : "",
                    organization_id: "",
                    disabled: false,
                    source: "console",
                    version: 0,
                  })
                }
              >
                New project
              </button>
            )}
          </header>
          {!projects.length && (
            <p>{loading ? "Loading projects…" : "No projects."}</p>
          )}
          {!!projects.length && (
            <div className="quota-table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>Project</th>
                    <th>Team</th>
                    <th>Status</th>
                    {manageProjects && <th>Actions</th>}
                  </tr>
                </thead>
                <tbody>
                  {projects.map((project) => (
                    <tr key={`${project.team_id}/${project.id}`}>
                      <td title={project.id}>{project.name}</td>
                      <td title={project.team_id}>
                        {teams.find((t) => t.id === project.team_id)?.name ||
                          project.team_id}
                      </td>
                      <td>
                        {project.disabled ? "Disabled" : "Active"}
                        {project.source === "yaml" && " · YAML"}
                      </td>
                      {manageProjects && (
                        <td>
                          {project.source === "console" && (
                            <RowMenu label={`Manage ${project.name}`}>
                              <button
                                type="button"
                                onClick={() => setDraft(project)}
                              >
                                Edit
                              </button>
                            </RowMenu>
                          )}
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {draft && manageProjects && (
            <Modal
              title={draft.version ? "Edit project" : "New project"}
              onClose={() => setDraft(null)}
              busy={busy}
            >
              <form
                className="identity-form"
                onSubmit={(event) => {
                  event.preventDefault();
                  const { id, team_id, name, disabled, version } = draft;
                  const path = version
                    ? `/projects/${encodeURIComponent(team_id)}/${encodeURIComponent(id)}`
                    : "/projects";
                  void mutate(
                    path,
                    version ? "PUT" : "POST",
                    { id, team_id, name, disabled, version },
                    () => setDraft(null),
                  );
                }}
              >
                {error && <p role="alert">{error}</p>}
                <label>
                  Team
                  <select
                    name="team_id"
                    required
                    value={draft.team_id}
                    disabled={!!draft.version || busy}
                    onChange={(event) =>
                      setDraft({ ...draft, team_id: event.target.value })
                    }
                  >
                    <option value="">Select a team</option>
                    {teams.map((team) => (
                      <option value={team.id} key={team.id}>
                        {team.name}
                      </option>
                    ))}
                  </select>
                </label>
                <label>
                  Project ID
                  <input
                    required
                    value={draft.id}
                    disabled={!!draft.version || busy}
                    pattern="[a-z][a-z0-9_\-]{1,63}"
                    onChange={(event) =>
                      setDraft({ ...draft, id: event.target.value })
                    }
                  />
                </label>
                <label>
                  Name
                  <input
                    name="name"
                    required
                    value={draft.name}
                    disabled={busy}
                    maxLength={100}
                    onChange={(event) =>
                      setDraft({ ...draft, name: event.target.value })
                    }
                  />
                </label>
                <label>
                  <input
                    type="checkbox"
                    checked={draft.disabled}
                    disabled={busy}
                    onChange={(event) =>
                      setDraft({ ...draft, disabled: event.target.checked })
                    }
                  />{" "}
                  Disabled
                </label>
                <button className="identity-button primary" disabled={busy}>
                  Save project
                </button>
              </form>
            </Modal>
          )}
        </section>
      )}
      <section
        className="panel quota-section"
        data-records={!showProjects || undefined}
      >
        <h3 aria-label="Budget alerts">
          Budget alerts
          <Help>
            Durable in-app notifications from explicitly configured thresholds.
            Committed amounts include reservations, not invoices. Acknowledging
            does not alter consumption or limits. No email or messaging
            integration is implied.
          </Help>
        </h3>
        <div className="quota-table-wrap">
          <table>
            <thead>
              <tr>
                <th>Policy / subject</th>
                <th>Threshold / committed</th>
                <th>Evidence</th>
                <th>State</th>
              </tr>
            </thead>
            <tbody>
              {alerts.map((a) => (
                <tr key={a.id}>
                  <td>
                    {a.policy_id}
                    <code>
                      {a.subject}: {a.subject_id}
                    </code>
                  </td>
                  <td>
                    {a.threshold}% · {quotaAmount(a.committed_usd)} /{" "}
                    {quotaAmount(a.budget_usd)}
                    {a.dimension === "lifetime" && (
                      <code>Lifetime budget · never resets</code>
                    )}
                    <code>{a.basis}</code>
                  </td>
                  <td>
                    {quotaTime(a.created_at)}
                    <code>Request: {a.request_id}</code>
                    <code>Trace: {a.trace_id || "Unavailable"}</code>
                  </td>
                  <td>
                    {a.acknowledged_at ? (
                      `Acknowledged ${quotaTime(a.acknowledged_at)}`
                    ) : manage ? (
                      <button
                        className="identity-button"
                        disabled={busy}
                        onClick={() =>
                          void mutate(
                            `/quota-alerts/${encodeURIComponent(a.id)}/ack`,
                            "POST",
                            {},
                            () => {},
                          )
                        }
                      >
                        Acknowledge alert {a.policy_id}
                      </button>
                    ) : (
                      "Unacknowledged"
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {!alerts.length && <p>No threshold alerts on this page.</p>}
        <div className="quota-pagination">
          <button
            className="identity-button"
            disabled={offset === 0 || busy || loading}
            onClick={() => setOffset(Math.max(0, offset - 50))}
          >
            Previous alerts
          </button>
          <span>Page {offset / 50 + 1}</span>
          <button
            className="identity-button"
            disabled={alerts.length < 50 || busy || loading || offset >= 10000}
            onClick={() => setOffset(offset + 50)}
          >
            Next alerts
          </button>
        </div>
      </section>
    </div>
  );
}
