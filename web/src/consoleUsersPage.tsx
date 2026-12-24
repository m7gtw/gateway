import { Modal } from "./Modal";
import { useAccessColumns, useAccessSelection } from "./AccessListTools";
import "./accessControl.css";
import { RowMenu } from "./RowMenu";
import { useTeamNames } from "./teamNames";
import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
import { OIDCProvidersPanel } from "./OIDCProvidersPanel";
import { CustomRolesPanel } from "./CustomRolesPanel";
import { InvitationsPanel } from "./InvitationsPanel";
import { InvitationEmailSettings } from "./InvitationEmailSettings";
import { IdPTeamSyncPanel } from "./IdPTeamSyncPanel";
import { ScimGroupsPanel } from "./ScimGroupsPanel";
import { membershipPayload, type MemberRoles } from "./membershipRoles.ts";
import { IdentityDetailView } from "./IdentityDetail";
import {
  InventoryNotice,
  TeamInventoryPicker,
  inventoryAccessKey,
  useIdentityInventory,
} from "./identityInventory";
import { useEffect, useState } from "react";
import { Copy, Plus, ShieldCheck, X } from "lucide-react";
import {
  api,
  can,
  time,
  type Config,
  type ConsoleUser,
  type Team,
} from "./api";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";
import { UserMFAPanel, canManageUserMFA } from "./UserMFAPanel";

export function ConsoleUsersPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [detailID, setDetailID] = useState("");
  const [query, setQuery] = useState("");
  const [roleFilter, setRoleFilter] = useState("");
  const [statusFilter, setStatusFilter] = useState("");
  const [membershipFilter, setMembershipFilter] = useState("");
  const paginated =
    !!config.features.identity_inventory &&
    !!config.features.console_users &&
    config.can_manage;
  const inventory = useIdentityInventory<ConsoleUser>({
    resource: "users",
    enabled: paginated,
    accessKey: inventoryAccessKey(config),
  });
  const [users, setUsers] = useState<ConsoleUser[]>([]);
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [role, setRole] = useState<ConsoleUser["role"]>("viewer");
  const [teams, setTeams] = useState<Team[]>([]);
  const teamNames = useTeamNames();
  const teamName = (id: string) =>
    teams.find((t) => t.id === id)?.name || teamNames[id] || id;
  const [teamIDs, setTeamIDs] = useState<string[]>([]);
  // An organization admin administers one organization.
  const orgAdmins =
    !!config.features.organization_admins && !!config.features.organizations;
  const [organizationID, setOrganizationID] = useState("");
  const [organizations, setOrganizations] = useState<
    { id: string; name: string }[]
  >([]);
  useEffect(() => {
    if (!orgAdmins || !config.can_manage) return;
    void api<{ data: { id: string; name: string }[] }>("/organizations")
      .then((r) => setOrganizations(r.data))
      .catch(() => setOrganizations([]));
  }, [orgAdmins, config.can_manage]);
  const organizationName = (id: string) =>
    organizations.find((o) => o.id === id)?.name || id;
  const [editing, setEditing] = useState<ConsoleUser | null>(null);
  const [editName, setEditName] = useState("");
  const [editRole, setEditRole] = useState<ConsoleUser["role"]>("viewer");
  const [editTeamIDs, setEditTeamIDs] = useState<string[]>([]);
  // Teams synced from IdP groups are not part of the editable
  // selection; they are resent only while the sync keeps managing them.
  // A global administrator removes a user from its organization.
  const [editClearOrg, setEditClearOrg] = useState(false);
  const [editSynced, setEditSynced] = useState<
    { team_id: string; source?: string }[]
  >([]);
  const [memberRoles, setMemberRoles] = useState<MemberRoles>({});
  const [editMemberRoles, setEditMemberRoles] = useState<MemberRoles>({});
  const membershipRoles = !!config.features.membership_roles;
  const [secret, setSecret] = useState("");
  // Native console MFA status/reset of one user.
  const [mfaUser, setMFAUser] = useState<ConsoleUser | null>(null);
  const mfaAdmin = canManageUserMFA(config);
  useEffect(() => {
    if (inventory.error) {
      setEditing(null);
      setSecret("");
      setMFAUser(null);
    }
  }, [inventory.error]);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  async function refresh() {
    if (paginated) {
      inventory.refresh();
      return;
    }
    const result = await api<{ data: ConsoleUser[] }>("/users");
    setUsers(result.data);
  }
  useEffect(() => {
    if (config.can_manage && config.features.console_users)
      void refresh().catch((e) => setMessage(e.message));
    if (!paginated && config.can_manage && config.features.team_management)
      void api<{ data: Team[] }>("/teams")
        .then((result) => setTeams(result.data))
        .catch((e) => setMessage(e.message));
  }, [config.can_manage, config.features.console_users, paginated]);
  async function create() {
    if (
      role === "admin" &&
      !window.confirm(
        "Create a global administrator with full control-plane access?",
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      const result = await api<{ user: ConsoleUser; secret: string }>(
        "/users",
        {
          method: "POST",
          body: JSON.stringify({
            name,
            role,
            ...(["team_viewer", "team_admin", "user"].includes(role)
              ? { team_ids: teamIDs }
              : {}),
            ...membershipPayload(membershipRoles, role, teamIDs, memberRoles),
            ...(role === "org_admin"
              ? { organization_id: organizationID }
              : {}),
          }),
        },
        csrf,
      );
      setCreating(false);
      setSecret(result.secret);
      setName("");
      setTeamIDs([]);
      setMemberRoles({});
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const writeAvailability = (
    user: ConsoleUser,
    disable: boolean,
    signal?: AbortSignal,
  ) =>
    api(
      `/users/${encodeURIComponent(user.id)}${disable ? "" : "/enable"}`,
      { method: disable ? "DELETE" : "POST", signal },
      csrf,
    );
  // Reversible_disable: enabling keeps earlier sessions invalid.
  async function enable(user: ConsoleUser) {
    setBusy(true);
    setMessage("");
    try {
      await writeAvailability(user, false);
      batch.record(user, "Enabled");
      await refresh();
    } catch (e) {
      batch.record(user, (e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function disable(user: ConsoleUser) {
    if (
      !window.confirm(
        `Disable ${user.name}? Their token and active console sessions will stop working immediately.`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await writeAvailability(user, true);
      batch.record(user, "Disabled");
      if (user.id === config.admin_user_id) {
        window.location.reload();
        return;
      }
      await refresh();
    } catch (e) {
      batch.record(user, (e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  // A first federated login left this user pending: approving
  // enables it with the user role and no teams; rejecting keeps it out.
  async function decide(user: ConsoleUser, approve: boolean) {
    if (
      !approve &&
      !window.confirm(
        `Reject ${user.name}? The account stays disabled and the same identity cannot sign in again.`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/users/${encodeURIComponent(user.id)}/${approve ? "approve" : "reject"}`,
        { method: "POST" },
        csrf,
      );
      if (approve)
        setMessage(
          `${user.name} is approved. Add a team to give them console access.`,
        );
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  function beginEdit(user: ConsoleUser) {
    setCreating(false);
    setEditing(user);
    setEditName(user.name);
    setEditRole(user.role);
    const synced = (user.memberships || []).filter((m) =>
      m.source?.startsWith("idp:"),
    );
    setEditSynced(synced);
    setEditClearOrg(false);
    setEditTeamIDs(
      (user.team_ids || []).filter(
        (id) => !synced.some((m) => m.team_id === id),
      ),
    );
    setEditMemberRoles(
      Object.fromEntries(
        (user.memberships || []).map((m) => [m.team_id, m.role]),
      ),
    );
    setMessage("");
  }
  // Synced teams stay synced only for user and team_viewer while
  // idp_team_sync is on; otherwise the edit drops them instead of freezing
  // them as manual (administrator) memberships.
  const keepSynced =
    !!config.features.idp_team_sync &&
    ["user", "team_viewer"].includes(editRole);
  const submittedTeamIDs = keepSynced
    ? [...editTeamIDs, ...editSynced.map((m) => m.team_id)]
    : editTeamIDs;
  async function saveEdit() {
    if (!editing) return;
    if (
      ["team_viewer", "team_admin", "user"].includes(editing.role) &&
      !["team_viewer", "team_admin", "user"].includes(editRole) &&
      !window.confirm("Grant this user access across all teams?")
    )
      return;
    if (
      editRole === "admin" &&
      editing.role !== "admin" &&
      !window.confirm("Grant this user global administrator access?")
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api<ConsoleUser>(
        `/users/${encodeURIComponent(editing.id)}`,
        {
          method: "PUT",
          body: JSON.stringify({
            version: editing.version,
            name: editName,
            role: editRole,
            ...(["team_viewer", "team_admin", "user"].includes(editRole)
              ? { team_ids: submittedTeamIDs }
              : {}),
            ...membershipPayload(
              membershipRoles,
              editRole,
              submittedTeamIDs,
              editMemberRoles,
            ),
            ...(editClearOrg ? { organization_id: "" } : {}),
          }),
        },
        csrf,
      );
      if (editing.id === config.admin_user_id) {
        window.location.reload();
        return;
      }
      setEditing(null);
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const filteredUsers = paginated
    ? inventory.items
    : users.filter(
        (u) =>
          matchesSearch(
            query,
            u.id,
            u.name,
            u.team_ids,
            (u.team_ids || []).map(teamName),
            u.role,
          ) &&
          (!roleFilter || u.role === roleFilter) &&
          (!statusFilter ||
            (u.disabled_at ? "disabled" : "active") === statusFilter),
      );
  const columns = useAccessColumns(config.admin_user_id || "", "users", [
    "Role",
    "Scope",
  ]);
  const bulkEnabled = !!config.features.reversible_disable;
  const batch = useAccessSelection({
    rows: filteredUsers,
    authority: JSON.stringify([
      inventoryAccessKey(config),
      config.admin_organization_id,
      config.features.console_users,
      config.can_manage,
      bulkEnabled,
      csrf,
    ]),
    disabling:
      "Their tokens and active console sessions will stop working immediately.",
    eligible: (user) =>
      bulkEnabled &&
      user.id !== config.admin_user_id &&
      user.approval !== "pending" &&
      user.approval !== "rejected",
    busy,
    isDisabled: (user) => !!user.disabled_at,
    run: writeAvailability,
    refresh,
  });
  const locked = busy || batch.running;
  if (!config.features.console_users || !config.can_manage)
    return (
      <p className="identity-message">
        Console user management is unavailable for this session.
      </p>
    );
  if (
    detailID &&
    config.features.identity_details &&
    config.features.identity_inventory
  )
    return (
      <IdentityDetailView
        resource="users"
        onInvalidated={() => {
          inventory.refresh();
          setEditing(null);
          setSecret("");
        }}
        id={detailID}
        config={config}
        onBack={() => setDetailID("")}
      />
    );
  return (
    <div className="access-control-page access-users">
      <div className="page-heading">
        <PageTitle title="Console users">
          Named, revocable access with global or team-scoped roles. Role and
          membership changes affect existing sessions on their next request.
          {!paginated && " Filters cover up to 500 loaded users."}
        </PageTitle>
        <button
          className="identity-button primary"
          disabled={locked || creating}
          onClick={() => {
            setEditing(null);
            setCreating(true);
          }}
        >
          <Plus size={15} /> Create user
        </button>
      </div>
      {message && (
        <div className="identity-message" role="alert">
          {message}
        </div>
      )}
      {secret && (!paginated || (!inventory.error && !inventory.loading)) && (
        <div className="panel secret-once" role="alert">
          <div>
            <ShieldCheck size={20} />
            <strong>Copy the console token now</strong>
            <Help>This token is shown once. Store it in a secret manager.</Help>
            <button
              className="icon-button"
              aria-label="Dismiss token"
              onClick={() => setSecret("")}
            >
              <X size={16} />
            </button>
          </div>
          <code>{secret}</code>
          <button
            className="identity-button"
            onClick={() => void navigator.clipboard.writeText(secret)}
          >
            <Copy size={15} /> Copy token
          </button>
        </div>
      )}
      {creating && (
        <Modal
          title="Create console user"
          onClose={() => setCreating(false)}
          busy={locked}
          help={
            <Help>
              Global viewer sees all teams. Scoped roles see only assigned
              teams; team administrators can manage their keys.
            </Help>
          }
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <div className="identity-form">
            <div className="panel-head">
              <button
                className="identity-button primary"
                disabled={
                  locked ||
                  name.trim().length < 2 ||
                  (["team_viewer", "team_admin", "user"].includes(role) &&
                    teamIDs.length === 0) ||
                  (role === "org_admin" && !organizationID)
                }
                onClick={() => void create()}
              >
                Save user
              </button>
            </div>
            <div className="identity-grid">
              <label>
                Display name
                <input
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  maxLength={128}
                  placeholder="Alice Example"
                />
              </label>
              <label>
                Access role
                <select
                  value={role}
                  onChange={(e) =>
                    setRole(e.target.value as ConsoleUser["role"])
                  }
                >
                  <option value="viewer">
                    Viewer · all global data, read only
                  </option>
                  <option value="admin">Admin · full control plane</option>
                  {config.features.granular_rbac && (
                    <option value="operator">
                      Operator · operational configuration
                    </option>
                  )}
                  {config.features.granular_rbac &&
                    config.features.team_scoped_console && (
                      <option value="user">
                        User · team member, read-only
                      </option>
                    )}
                  {config.features.team_scoped_console && (
                    <option value="team_viewer">
                      Team viewer · selected teams, read only
                    </option>
                  )}
                  {config.features.team_admin_console && (
                    <option value="team_admin">
                      Team administrator · manage keys in selected teams
                    </option>
                  )}
                  {orgAdmins && config.features.team_admin_console && (
                    <option value="org_admin">
                      Organization admin · everything inside one organization
                    </option>
                  )}
                </select>
              </label>
              {role === "org_admin" && (
                <label>
                  Organization
                  <select
                    value={organizationID}
                    onChange={(e) => setOrganizationID(e.target.value)}
                  >
                    <option value="">Select an organization</option>
                    {organizations.map((o) => (
                      <option key={o.id} value={o.id} title={o.id}>
                        {o.name}
                      </option>
                    ))}
                  </select>
                </label>
              )}
              {["team_viewer", "team_admin", "user"].includes(role) && (
                <fieldset className="team-membership">
                  <legend>Team membership · select at least one</legend>
                  {paginated ? (
                    <TeamInventoryPicker
                      accessKey={inventoryAccessKey(config)}
                      selected={teamIDs}
                      multiple
                      onChange={setTeamIDs}
                      label="New user teams"
                    />
                  ) : (
                    teams.map((team) => (
                      <label key={team.id}>
                        <input
                          type="checkbox"
                          checked={teamIDs.includes(team.id)}
                          onChange={(e) =>
                            setTeamIDs((ids) =>
                              e.target.checked
                                ? [...ids, team.id]
                                : ids.filter((id) => id !== team.id),
                            )
                          }
                        />
                        <span title={team.id}>{team.name}</span>
                      </label>
                    ))
                  )}
                  {!paginated && teams.length === 0 && (
                    <span>Create a team before adding a scoped user.</span>
                  )}
                </fieldset>
              )}
              {membershipRoles &&
                role === "team_admin" &&
                teamIDs.length > 0 && (
                  <More summary="Role in each team">
                    <MembershipRoleFields
                      teamIDs={teamIDs}
                      roles={memberRoles}
                      onChange={setMemberRoles}
                      teamName={teamName}
                    />
                  </More>
                )}
            </div>
          </div>
        </Modal>
      )}
      {editing && (!paginated || (!inventory.error && !inventory.loading)) && (
        <Modal
          title={`Edit ${editing.name}`}
          onClose={() => setEditing(null)}
          busy={locked}
        >
          {message && (
            <p role="alert" className="identity-message">
              {message}
            </p>
          )}
          <div className="identity-form">
            <div className="panel-head">
              <div className="heading-with-help">
                <Help>
                  Version {editing.version} · stale changes are rejected.
                  Changes take effect on the next request. The token remains
                  valid; disable the user to revoke it.
                </Help>
              </div>
              <div className="panel-head-actions">
                <button
                  className="identity-button primary"
                  disabled={
                    locked ||
                    editName.trim().length < 2 ||
                    (["team_viewer", "team_admin", "user"].includes(editRole) &&
                      submittedTeamIDs.length === 0)
                  }
                  onClick={() => void saveEdit()}
                >
                  Save changes
                </button>
                <button
                  className="icon-button"
                  aria-label="Cancel editing"
                  onClick={() => setEditing(null)}
                >
                  <X size={16} />
                </button>
              </div>
            </div>

            <div className="identity-grid">
              <label>
                Display name
                <input
                  value={editName}
                  maxLength={128}
                  onChange={(e) => setEditName(e.target.value)}
                />
              </label>
              <label>
                Access role
                <select
                  value={editRole}
                  onChange={(e) =>
                    setEditRole(e.target.value as ConsoleUser["role"])
                  }
                >
                  <option value="viewer">
                    Viewer · all global data, read only
                  </option>
                  <option value="admin">Admin · full control plane</option>
                  {(config.features.granular_rbac ||
                    editRole === "operator") && (
                    <option value="operator">
                      Operator · operational configuration
                    </option>
                  )}
                  {((config.features.granular_rbac &&
                    config.features.team_scoped_console) ||
                    editRole === "user") && (
                    <option value="user">User · team member, read-only</option>
                  )}
                  {(config.features.team_scoped_console ||
                    editRole === "team_viewer") && (
                    <option value="team_viewer">
                      Team viewer · selected teams, read only
                    </option>
                  )}
                  {(config.features.team_admin_console ||
                    editRole === "team_admin") && (
                    <option value="team_admin">
                      Team administrator · manage keys in selected teams
                    </option>
                  )}
                  {editing.role === "org_admin" && (
                    <option value="org_admin">
                      Organization admin ·{" "}
                      {organizationName(editing.organization_id || "")}
                    </option>
                  )}
                </select>
              </label>
              {editing.organization_id &&
                editRole !== "org_admin" &&
                !config.admin_organization_id && (
                  <More summary="Organization membership">
                    <label className="identity-check-inline">
                      <input
                        type="checkbox"
                        checked={editClearOrg}
                        onChange={(e) => setEditClearOrg(e.target.checked)}
                      />
                      Remove from organization{" "}
                      <span title={editing.organization_id}>
                        {organizationName(editing.organization_id)}
                      </span>
                    </label>
                  </More>
                )}
              {["team_viewer", "team_admin", "user"].includes(editRole) && (
                <fieldset className="team-membership">
                  <legend>Team membership · select at least one</legend>
                  {editSynced.length > 0 && (
                    <p
                      className="identity-note"
                      data-testid="synced-teams"
                      title={editSynced.map((m) => m.team_id).join(", ")}
                    >
                      {keepSynced
                        ? "Managed by IdP groups, kept as they are: "
                        : "Synced from IdP groups, removed by this edit: "}
                      {editSynced
                        .map(
                          (m) =>
                            `${teamName(m.team_id)} (IdP group ${(m.source || "").slice(4)})`,
                        )
                        .join(", ")}
                    </p>
                  )}
                  {paginated ? (
                    <TeamInventoryPicker
                      accessKey={inventoryAccessKey(config)}
                      selected={editTeamIDs}
                      multiple
                      onChange={setEditTeamIDs}
                      label="Edited user teams"
                    />
                  ) : (
                    teams.map((team) => (
                      <label key={team.id}>
                        <input
                          type="checkbox"
                          checked={editTeamIDs.includes(team.id)}
                          onChange={(e) =>
                            setEditTeamIDs((ids) =>
                              e.target.checked
                                ? [...ids, team.id]
                                : ids.filter((id) => id !== team.id),
                            )
                          }
                        />
                        <span title={team.id}>{team.name}</span>
                      </label>
                    ))
                  )}
                </fieldset>
              )}
              {membershipRoles &&
                editRole === "team_admin" &&
                editTeamIDs.length > 0 && (
                  <More summary="Role in each team">
                    <MembershipRoleFields
                      teamIDs={editTeamIDs}
                      roles={editMemberRoles}
                      onChange={setEditMemberRoles}
                      teamName={teamName}
                    />
                  </More>
                )}
            </div>
          </div>
        </Modal>
      )}
      <ListToolbar
        label="Console users"
        query={query}
        onQuery={setQuery}
        count={filteredUsers.length}
        total={paginated ? inventory.total : users.length}
        maxLength={paginated ? 128 : undefined}
        onApply={
          paginated
            ? () =>
                inventory.apply({
                  search: query,
                  role: roleFilter,
                  status: statusFilter,
                  team_id: membershipFilter,
                })
            : undefined
        }
        onReset={() => {
          setQuery("");
          setRoleFilter("");
          setStatusFilter("");
          setMembershipFilter("");
          if (paginated) inventory.apply({});
        }}
      >
        <select
          aria-label="User role"
          value={roleFilter}
          onChange={(e) => setRoleFilter(e.target.value)}
        >
          <option value="">All roles</option>
          {[
            "admin",
            "viewer",
            "operator",
            "user",
            "team_admin",
            "team_viewer",
          ].map((value) => (
            <option key={value}>{value}</option>
          ))}
        </select>
        <select
          aria-label="User status"
          value={statusFilter}
          onChange={(e) => setStatusFilter(e.target.value)}
        >
          <option value="">Any status</option>
          <option value="active">Active</option>
          <option value="disabled">Disabled</option>
        </select>
        {paginated && (
          <details className="access-tools">
            <summary className="identity-button">
              Filters{membershipFilter ? " (1)" : ""}
            </summary>
            <div className="panel access-tools-options">
              <label>
                Membership team
                <input
                  aria-label="User team ID"
                  placeholder="Exact team ID"
                  maxLength={128}
                  value={membershipFilter}
                  onChange={(event) => setMembershipFilter(event.target.value)}
                />
              </label>
            </div>
          </details>
        )}
        {columns.menu}
        {bulkEnabled && batch.tools}
      </ListToolbar>
      {batch.progress && <p role="status">{batch.progress}</p>}
      {paginated && (
        <InventoryNotice inventory={inventory} label="Console users" />
      )}
      <div
        className="panel identity-list access-list"
        aria-label="Console user results"
        data-records
      >
        <div className="identity-list-head">
          <span>User</span>
          <span hidden={columns.hide(0)}>Role</span>
          <span hidden={columns.hide(1)}>Scope</span>
          <span>Status</span>
          <span />
        </div>
        {filteredUsers.map((u) => (
          <div className="identity-row" key={u.id}>
            <div title={u.id}>
              {batch.checkbox(u)}
              {config.features.identity_details &&
              config.features.identity_inventory ? (
                <button
                  className="identity-link"
                  aria-label={`View user ${u.name}`}
                  onClick={() => setDetailID(u.id)}
                >
                  {u.name}
                </button>
              ) : (
                <strong>{u.name}</strong>
              )}
              <small>
                Created {time(u.created_at)}
                {u.provisioning === "scim" && " · Provisioned by SCIM"}
                {u.provisioning === "jit" &&
                  ` · Created on first ${u.federation === "saml" ? "SAML" : u.federation === "oidc" ? "OIDC" : "federated"} login`}
              </small>
              {batch.result(u) && (
                <small role="status">{batch.result(u)}</small>
              )}
            </div>
            <span hidden={columns.hide(0)}>
              {u.role}
              {u.custom_role_id && <small>Ceiling: {u.custom_role_id}</small>}
            </span>
            <span
              hidden={columns.hide(1)}
              title={
                u.role === "org_admin"
                  ? u.organization_id
                  : (u.team_ids || []).join(", ")
              }
            >
              {u.role === "org_admin"
                ? organizationName(u.organization_id || "")
                : ["team_viewer", "team_admin", "user"].includes(u.role)
                  ? membershipLabel(u, membershipRoles, teamName)
                  : "Global"}
            </span>
            <span
              className={
                u.disabled_at ||
                u.approval === "pending" ||
                u.approval === "rejected"
                  ? "status-off"
                  : "status-on"
              }
            >
              {u.approval === "pending"
                ? "Pending approval"
                : u.approval === "rejected"
                  ? "Rejected"
                  : u.disabled_at
                    ? "Disabled"
                    : "Active"}
            </span>
            <div className="access-row-actions">
              <RowMenu label={`Manage ${u.name}`}>
                {u.approval === "pending" && config.features.federated_jit && (
                  <>
                    <button
                      className="identity-link"
                      disabled={locked}
                      onClick={() => void decide(u, true)}
                    >
                      Approve
                    </button>
                    <button
                      className="identity-link danger"
                      disabled={locked}
                      onClick={() => void decide(u, false)}
                    >
                      Reject
                    </button>
                  </>
                )}
                {u.disabled_at && config.features.reversible_disable && (
                  <button
                    className="identity-link"
                    disabled={locked}
                    aria-label={`Enable ${u.name}`}
                    onClick={() => void enable(u)}
                  >
                    Enable
                  </button>
                )}
                {!u.disabled_at && (
                  <>
                    <button
                      className="identity-link"
                      disabled={locked}
                      onClick={() => beginEdit(u)}
                    >
                      Edit
                    </button>
                    {mfaAdmin && (
                      <button
                        className="identity-link"
                        disabled={locked}
                        aria-label={`MFA for ${u.name}`}
                        onClick={() => setMFAUser(u)}
                      >
                        MFA
                      </button>
                    )}
                    <button
                      className="identity-link danger"
                      disabled={locked}
                      onClick={() => void disable(u)}
                    >
                      Disable
                    </button>
                  </>
                )}
              </RowMenu>
            </div>
          </div>
        ))}
        {filteredUsers.length === 0 &&
          !inventory.loading &&
          !inventory.error && (
            <p className="access-empty">
              No console users match these filters.
            </p>
          )}
      </div>
      {mfaAdmin &&
        mfaUser &&
        (!paginated || (!inventory.error && !inventory.loading)) && (
          <UserMFAPanel
            key={mfaUser.id}
            csrf={csrf}
            user={mfaUser}
            onClose={() => setMFAUser(null)}
          />
        )}
      {config.admin_role === "admin" && can(config, "roles:manage") && (
        <details className="feature-group">
          <summary>Custom role ceilings and user assignments</summary>
          <CustomRolesPanel
            config={config}
            csrf={csrf}
            users={paginated ? inventory.items : users}
            onChanged={() => void refresh().catch((e) => setMessage(e.message))}
          />
        </details>
      )}
      {config.features.user_invitations && (
        <details className="feature-group">
          <summary>Invitations</summary>
          <InvitationsPanel config={config} csrf={csrf} teams={teams} />
        </details>
      )}
      {config.features.user_invitations && config.features.invitation_email && (
        <details className="feature-group">
          <summary>Invitation e-mail settings</summary>
          <InvitationEmailSettings config={config} csrf={csrf} />
        </details>
      )}
      {(config.features.oidc_providers ||
        config.features.oidc_provider_management) &&
        config.admin_role === "admin" &&
        can(config, "oidc_providers:manage") && (
          <details className="feature-group">
            <summary>Named OIDC providers</summary>
            <OIDCProvidersPanel config={config} csrf={csrf} />
          </details>
        )}
      {config.features.idp_team_sync && (
        <details className="feature-group">
          <summary>IdP team sync</summary>
          <IdPTeamSyncPanel config={config} csrf={csrf} teams={teams} />
        </details>
      )}
      {config.features.scim_groups && (
        <details className="feature-group">
          <summary>SCIM groups</summary>
          <ScimGroupsPanel config={config} csrf={csrf} teams={teams} />
        </details>
      )}
    </div>
  );
}

function MembershipRoleFields({
  teamIDs,
  roles,
  onChange,
  teamName,
}: {
  teamIDs: string[];
  roles: MemberRoles;
  onChange: (roles: MemberRoles) => void;
  teamName: (id: string) => string;
}) {
  if (!teamIDs.length) return null;
  return (
    <fieldset className="team-membership membership-roles">
      <legend>Role in each team</legend>
      {teamIDs.map((id) => (
        <label key={id}>
          <span title={id}>{teamName(id)}</span>
          <select
            aria-label={`Role in ${teamName(id)}`}
            value={roles[id] || "admin"}
            onChange={(e) =>
              onChange({
                ...roles,
                [id]: e.target.value as "admin" | "member",
              })
            }
          >
            <option value="admin">Admin · manage keys</option>
            <option value="member">Member · read only</option>
          </select>
        </label>
      ))}
    </fieldset>
  );
}

// The teams of a scoped user, each with where it comes from when that is
// not a manual grant: a synced IdP group or a bound SCIM group.
function membershipLabel(
  u: ConsoleUser,
  membershipRoles: boolean,
  teamName: (id: string) => string,
) {
  if (!u.memberships?.length)
    return (u.team_ids || []).map(teamName).join(", ");
  return u.memberships
    .map((m) => {
      const parts: string[] = [];
      if (membershipRoles && u.role === "team_admin") parts.push(m.role);
      if (m.source?.startsWith("idp:"))
        parts.push(`IdP group ${m.source.slice(4)}`);
      else if (m.source === "scim_group") parts.push("SCIM group");
      return parts.length
        ? `${teamName(m.team_id)} (${parts.join(", ")})`
        : teamName(m.team_id);
    })
    .join(", ");
}
