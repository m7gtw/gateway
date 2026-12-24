import { createContext, useContext, useEffect, useState } from "react";
import { api, can, type Config } from "./api";

type TeamNames = Record<string, string>;
const empty: TeamNames = Object.create(null);
export const TeamNamesConfig = createContext<Config | null>(null);
const byConfig = new WeakMap<Config, Promise<TeamNames>>();

export function useTeamNames(): TeamNames {
  const config = useContext(TeamNamesConfig);
  const [result, setResult] = useState<{ config: Config; names: TeamNames }>();
  useEffect(() => {
    if (!config || !can(config, "teams:read")) return;
    let pending = byConfig.get(config);
    if (!pending) {
      pending = api<{ data: { id: string; name: string }[] }>("/teams")
        .then(({ data }) => {
          const names: TeamNames = Object.create(null);
          for (const team of data) names[team.id] = team.name;
          return names;
        })
        .catch(() => empty);
      byConfig.set(config, pending);
    }
    let live = true;
    void pending.then((names) => {
      if (live) setResult({ config, names });
    });
    return () => {
      live = false;
    };
  }, [config]);
  return result && result.config === config ? result.names : empty;
}
