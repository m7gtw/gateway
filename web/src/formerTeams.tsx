import type { Config } from "./api";

// A team that moved out of an organization administrator's organization.
// The administrator still reads what the team recorded there, so the screens
// that take a team offer it, marked with the day it left.
export type FormerTeam = { id: string; name: string; left_at: string };

export function formerTeamLabel(team: FormerTeam): string {
  const day = new Date(team.left_at);
  const left = Number.isNaN(day.getTime())
    ? ""
    : day.toLocaleDateString(undefined, {
        year: "numeric",
        month: "short",
        day: "numeric",
      });
  const name = team.name && team.name !== team.id ? team.name : team.id;
  return left ? `${name} (left on ${left})` : `${name} (left)`;
}

// The options of the teams that left, for a team <select>; nothing when the
// session has none.
export function FormerTeamOptions({
  config,
}: {
  config: Pick<Config, "former_teams">;
}) {
  const teams = config.former_teams || [];
  if (teams.length === 0) return null;
  return (
    <optgroup label="Left the organization">
      {teams.map((team) => (
        <option key={team.id} value={team.id}>
          {formerTeamLabel(team)}
        </option>
      ))}
    </optgroup>
  );
}
