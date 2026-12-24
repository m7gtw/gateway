import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api, type Config, type Team } from "./api";

type ScimGroup = {
  id: string;
  displayName: string;
  externalId?: string;
  team_id?: string;
  members: string[];
};

// SCIM groups pushed by the identity provider. A group grants
// member access to a team only after an administrator binds it here; an
// unbound group grants nothing and admin access is never granted by a group.
export function ScimGroupsPanel({
  config,
  csrf,
  teams,
}: {
  config: Config;
  csrf: string;
  teams: Team[];
}) {
  const enabled = !!config.features.scim_groups && config.can_manage;
  const [groups, setGroups] = useState<ScimGroup[]>([]);
  const [message, setMessage] = useState("");
  async function load() {
    try {
      const r = await api<{ data: ScimGroup[] }>("/scim-groups");
      setGroups(Array.isArray(r?.data) ? r.data : []);
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    if (enabled) void load();
  }, [enabled, config.version]);
  if (!enabled) return null;
  async function bind(group: ScimGroup, teamID: string) {
    setMessage("");
    try {
      await api(
        `/scim-groups/${encodeURIComponent(group.id)}/team`,
        { method: "PUT", body: JSON.stringify({ team_id: teamID }) },
        csrf,
      );
      setMessage(
        teamID
          ? `${group.displayName} now grants member access to ${teams.find((t) => t.id === teamID)?.name || teamID}.`
          : `${group.displayName} no longer grants a team.`,
      );
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  return (
    <section className="panel identity-form" aria-label="SCIM groups">
      <div className="panel-head">
        <h3 aria-label="SCIM groups">
          SCIM groups
          <Help>
            The identity provider manages groups and their members. A group
            gives its members access to a team only after you bind it here, and
            never administrator access. Removing someone from the group in the
            IdP removes that access.
          </Help>
        </h3>
        <span>{groups.length} from the identity provider</span>
      </div>

      {message && (
        <div className="identity-message" role="status">
          {message}
        </div>
      )}
      {groups.length === 0 && (
        <p className="table-note">No groups provisioned yet.</p>
      )}
      {groups.map((g) => (
        <div className="identity-row" key={g.id}>
          <span>
            <strong>{g.displayName}</strong>
            <small>
              {g.members.length} member{g.members.length === 1 ? "" : "s"}
              {g.externalId ? ` · IdP ${g.externalId}` : ""}
            </small>
          </span>
          <label>
            Team for {g.displayName}
            <select
              value={g.team_id || ""}
              onChange={(e) => void bind(g, e.target.value)}
            >
              <option value="">Not bound (grants nothing)</option>
              {teams.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </label>
        </div>
      ))}
    </section>
  );
}
