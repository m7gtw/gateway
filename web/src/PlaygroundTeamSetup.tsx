import { can, type Config } from "./api";
import type { PlaygroundCatalog } from "./playgroundCatalog";

export function canCreateTeam(config: Config | null) {
  return (
    !!config?.features.team_management &&
    can(config, "teams:read") &&
    can(config, "teams:manage")
  );
}

export function canEditTeamPolicy(config: Config | null) {
  return (
    !!config?.can_manage &&
    !!config.features.team_policy_management &&
    canCreateTeam(config)
  );
}

export function PlaygroundTeamSetup({
  catalog,
  config,
}: {
  catalog: PlaygroundCatalog | undefined;
  config: Config;
}) {
  if (!catalog) return null;
  if (catalog.policyRequired) {
    const name = catalog.teams.find(({ id }) => id === catalog.team)?.name;
    return (
      <p role="status" className="muted playground-status">
        {name || catalog.team} has no access policy yet.{" "}
        {canEditTeamPolicy(config) && (
          <a href={`#/teams?policy=${encodeURIComponent(catalog.team)}`}>
            Edit access policy
          </a>
        )}
      </p>
    );
  }
  if (catalog.team || catalog.teams.length) return null;
  return (
    <p role="status" className="muted playground-status">
      {canCreateTeam(config) ? (
        <>
          Create a team to run Playground requests.{" "}
          <a href="#/teams?new=1">Create team</a>
        </>
      ) : (
        "Join an active team to run Playground requests."
      )}
    </p>
  );
}
