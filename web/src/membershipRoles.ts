export type MemberRoles = Record<string, "admin" | "member">;

// Per-team roles are sent only under membership_roles and only for team
// administrators; "member" narrows a team to read-only for that user.
export function membershipPayload(
  enabled: boolean,
  role: string,
  teamIDs: string[],
  roles: MemberRoles,
) {
  if (!enabled || role !== "team_admin") return {};
  return {
    memberships: teamIDs.map((id) => ({
      team_id: id,
      role: roles[id] || "admin",
    })),
  };
}
