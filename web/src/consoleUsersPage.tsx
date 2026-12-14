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
import { Copy, Plus, ShieldCheck, Users, X } from "lucide-react";
import { api, time, type Config, type ConsoleUser, type Team } from "./api";
import { Empty } from "./components";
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
  const [name, setName] = useState("");
  const [role, setRole] = useState<ConsoleUser["role"]>("viewer");
  const [teams, setTeams] = useState<Team[]>([]);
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
  // Reversible_disable: enabling keeps earlier sessions invalid.
  async function enable(user: ConsoleUser) {
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/users/${encodeURIComponent(user.id)}/enable`,
        { method: "POST" },
        csrf,
      );
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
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
      await api(
        `/users/${encodeURIComponent(user.id)}`,
        { method: "DELETE" },
        csrf,
      );
      if (user.id === config.admin_user_id) {
        window.location.reload();
        return;
      }
      await refresh();
    } catch (e) {
      setMessage((e as Error).message);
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
    setEditing(user);
    setEditName(user.name);
    setEditRole(user.role);
    const synced = (user.memberships || []).filter((m) =>
      m.source?.startsWith("idp:"),
    );
    setEditSynced(synced);
    setEditClearOrg(false);
    setEditTeamIDs(
      user.team_ids.filter((id) => !synced.some((m) => m.team_id === id)),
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
          matchesSearch(query, u.id, u.name, u.team_ids, u.role) &&
          (!roleFilter || u.role === roleFilter) &&
          (!statusFilter ||
            (u.disabled_at ? "disabled" : "active") === statusFilter),
      );
  if (!config.features.console_users || !config.can_manage)
    return (
      <Empty label="Console user management is unavailable for this session." />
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
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">SECURITY / CONSOLE</div>
          <h1>Console users</h1>
          <p>
            Named, revocable access with global or team-scoped roles. Role and
            membership changes affect existing sessions on their next request.
          </p>
        </div>
        <span className="count-pill">
          {paginated ? inventory.total : users.length}{" "}
          {paginated ? "matching users" : "loaded users"}
        </span>
      </div>
      {(config.features.oidc_providers ||
        config.features.oidc_provider_management) && (
        <OIDCProvidersPanel config={config} csrf={csrf} />
      )}
      <CustomRolesPanel
        config={config}
        csrf={csrf}
        users={paginated ? inventory.items : users}
        onChanged={() => void refresh().catch((e) => setMessage(e.message))}
      />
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
            <button
              className="icon-button"
              aria-label="Dismiss token"
              onClick={() => setSecret("")}
            >
              <X size={16} />
            </button>
          </div>
          <p>
            This token is shown once. Store it in a secret manager; only its
            SHA-256 is persisted.
          </p>
          <code>{secret}</code>
          <button
            className="identity-button"
            onClick={() => void navigator.clipboard.writeText(secret)}
          >
            <Copy size={15} /> Copy token
          </button>
        </div>
      )}
      <div className="panel identity-form">
        <div className="panel-head">
          <h3>Create console user</h3>
          <Users size={19} />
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
              onChange={(e) => setRole(e.target.value as ConsoleUser["role"])}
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
                  <option value="user">User · team member, read-only</option>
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
                  <option key={o.id} value={o.id}>
                    {o.name} ({o.id})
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
                    {team.name} <small>({team.id})</small>
                  </label>
                ))
              )}
              {!paginated && teams.length === 0 && (
                <span>Create a team before adding a scoped user.</span>
              )}
            </fieldset>
          )}
          {membershipRoles && role === "team_admin" && (
            <MembershipRoleFields
              teamIDs={teamIDs}
              roles={memberRoles}
              onChange={setMemberRoles}
              teams={teams}
            />
          )}
        </div>
        <div className="identity-form-foot">
          <span>
            Global viewer sees all teams. Scoped roles see only assigned teams;
            team administrators can manage their keys.
          </span>
          <button
            className="identity-button primary"
            disabled={
              busy ||
              name.trim().length < 2 ||
              (["team_viewer", "team_admin", "user"].includes(role) &&
                teamIDs.length === 0) ||
              (role === "org_admin" && !organizationID)
            }
            onClick={() => void create()}
          >
            <Plus size={15} /> Create user
          </button>
        </div>
      </div>
      {editing && (!paginated || (!inventory.error && !inventory.loading)) && (
        <div className="panel identity-form">
          <div className="panel-head">
            <h3>Edit {editing.name}</h3>
            <button
              className="icon-button"
              aria-label="Cancel editing"
              onClick={() => setEditing(null)}
            >
              <X size={16} />
            </button>
          </div>
          <p>
            Changes take effect on the next request. The token remains valid;
            disable the user to revoke it.
          </p>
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
                {(config.features.granular_rbac || editRole === "operator") && (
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
                    Organization admin · {editing.organization_id}
                  </option>
                )}
              </select>
            </label>
            {editing.organization_id &&
              editRole !== "org_admin" &&
              !config.admin_organization_id && (
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={editClearOrg}
                    onChange={(e) => setEditClearOrg(e.target.checked)}
                  />
                  Remove from organization {editing.organization_id}
                </label>
              )}
            {["team_viewer", "team_admin", "user"].includes(editRole) && (
              <fieldset className="team-membership">
                <legend>Team membership · select at least one</legend>
                {editSynced.length > 0 && (
                  <p className="identity-note" data-testid="synced-teams">
                    {keepSynced
                      ? "Managed by IdP groups, kept as they are: "
                      : "Synced from IdP groups, removed by this edit: "}
                    {editSynced
                      .map(
                        (m) =>
                          `${m.team_id} (IdP group ${(m.source || "").slice(4)})`,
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
                      {team.name} <small>({team.id})</small>
                    </label>
                  ))
                )}
              </fieldset>
            )}
            {membershipRoles && editRole === "team_admin" && (
              <MembershipRoleFields
                teamIDs={editTeamIDs}
                roles={editMemberRoles}
                onChange={setEditMemberRoles}
                teams={teams}
              />
            )}
          </div>
          <div className="identity-form-foot">
            <span>Version {editing.version} · stale changes are rejected</span>
            <button
              className="identity-button primary"
              disabled={
                busy ||
                editName.trim().length < 2 ||
                (["team_viewer", "team_admin", "user"].includes(editRole) &&
                  submittedTeamIDs.length === 0)
              }
              onClick={() => void saveEdit()}
            >
              Save changes
            </button>
          </div>
        </div>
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
        {paginated && (
          <input
            aria-label="User team ID"
            placeholder="Exact membership team ID"
            maxLength={128}
            value={membershipFilter}
            onChange={(event) => setMembershipFilter(event.target.value)}
          />
        )}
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
          <option value="">All statuses</option>
          <option value="active">Active</option>
          <option value="disabled">Disabled</option>
        </select>
      </ListToolbar>
      {paginated ? (
        <InventoryNotice inventory={inventory} label="Console users" />
      ) : (
        <p className="muted">
          Filters cover only loaded users; the legacy API is capped at 500
          records.
        </p>
      )}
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
      <div className="panel console-users-list">
        <div className="panel-head">
          <h3>Users</h3>
          <span>
            {paginated ? inventory.total : users.length}{" "}
            {paginated ? "matching" : "loaded"}
          </span>
        </div>
        <div className="identity-list">
          <div className="identity-list-head">
            <span>User</span>
            <span>Role</span>
            <span>Scope</span>
            <span>Status</span>
            <span>Action</span>
          </div>
          {filteredUsers.map((u) => (
            <div className="identity-row" key={u.id}>
              <div>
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
                  {u.id} · Created {time(u.created_at)}
                  {u.provisioning === "scim" && " · Provisioned by SCIM"}
                  {u.provisioning === "jit" &&
                    ` · Created on first ${u.federation === "saml" ? "SAML" : u.federation === "oidc" ? "OIDC" : "federated"} login`}
                </small>
              </div>
              <span>
                {u.role}
                {u.custom_role_id && <small>Ceiling: {u.custom_role_id}</small>}
              </span>
              <span>
                {u.role === "org_admin"
                  ? `Organization ${u.organization_id ?? ""}`
                  : ["team_viewer", "team_admin", "user"].includes(u.role)
                    ? membershipLabel(u, membershipRoles)
                    : "Global"}
              </span>
              <span className={u.disabled_at ? "status-off" : "status-on"}>
                {u.approval === "pending"
                  ? "Pending approval"
                  : u.approval === "rejected"
                    ? "Rejected"
                    : u.disabled_at
                      ? "Disabled"
                      : "Active"}
              </span>
              <span>
                {u.approval === "pending" && config.features.federated_jit && (
                  <span className="user-actions">
                    <button
                      className="identity-link"
                      disabled={busy}
                      onClick={() => void decide(u, true)}
                    >
                      Approve
                    </button>
                    <button
                      className="identity-link danger"
                      disabled={busy}
                      onClick={() => void decide(u, false)}
                    >
                      Reject
                    </button>
                  </span>
                )}
                {u.disabled_at && config.features.reversible_disable && (
                  <span className="user-actions">
                    <button
                      className="identity-link"
                      disabled={busy}
                      aria-label={`Enable ${u.name}`}
                      onClick={() => void enable(u)}
                    >
                      Enable
                    </button>
                  </span>
                )}
                {!u.disabled_at && (
                  <span className="user-actions">
                    <button
                      className="identity-link"
                      disabled={busy}
                      onClick={() => beginEdit(u)}
                    >
                      Edit
                    </button>
                    {mfaAdmin && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        aria-label={`MFA for ${u.name}`}
                        onClick={() => setMFAUser(u)}
                      >
                        MFA
                      </button>
                    )}
                    <button
                      className="identity-link danger"
                      disabled={busy}
                      onClick={() => void disable(u)}
                    >
                      Disable
                    </button>
                  </span>
                )}
              </span>
            </div>
          ))}
        </div>
        {filteredUsers.length === 0 &&
          !inventory.loading &&
          !inventory.error && (
            <Empty label="No console users match these filters." />
          )}
      </div>
      <InvitationsPanel config={config} csrf={csrf} teams={teams} />
      <InvitationEmailSettings config={config} csrf={csrf} />
      <IdPTeamSyncPanel config={config} csrf={csrf} teams={teams} />
      <ScimGroupsPanel config={config} csrf={csrf} teams={teams} />
    </>
  );
}

function MembershipRoleFields({
  teamIDs,
  roles,
  onChange,
  teams,
}: {
  teamIDs: string[];
  roles: MemberRoles;
  onChange: (roles: MemberRoles) => void;
  teams: Team[];
}) {
  if (!teamIDs.length) return null;
  return (
    <fieldset className="team-membership membership-roles">
      <legend>Role in each team</legend>
      {teamIDs.map((id) => (
        <label key={id}>
          <span>{teams.find((t) => t.id === id)?.name || id}</span>
          <select
            aria-label={`Role in ${id}`}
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
function membershipLabel(u: ConsoleUser, membershipRoles: boolean) {
  if (!u.memberships?.length) return u.team_ids.join(", ");
  return u.memberships
    .map((m) => {
      const parts: string[] = [];
      if (membershipRoles && u.role === "team_admin") parts.push(m.role);
      if (m.source?.startsWith("idp:"))
        parts.push(`IdP group ${m.source.slice(4)}`);
      else if (m.source === "scim_group") parts.push("SCIM group");
      return parts.length ? `${m.team_id} (${parts.join(", ")})` : m.team_id;
    })
    .join(", ");
}
