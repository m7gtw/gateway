import { api, type Config } from "./api";

export type PlaygroundModelOption = {
  alias: string;
  provider: string;
  model: string;
  protocol: string;
  capabilities: string[];
  drop?: string[];
  modalities?: string[];
  parameters?: string[];
  voices?: string[];
  image_edit_bytes?: number;
  image_edit_mask?: boolean;
  interaction_background?: boolean;
  target?: PlaygroundTarget;
};

export type PlaygroundTarget = {
  id: string;
  name: string;
  description?: string;
};

export type PlaygroundCatalog = {
  team: string;
  teams: { id: string; name: string }[];
  models: PlaygroundModelOption[];
  agents?: PlaygroundTarget[];
  mcp_servers?: PlaygroundTarget[];
  policyRequired?: true;
};

export async function readPlaygroundCatalog(
  query: URLSearchParams,
  signal: AbortSignal,
  csrf = "",
): Promise<PlaygroundCatalog> {
  try {
    return await api<PlaygroundCatalog>(
      "/playground/catalog" + (query.size ? `?${query}` : ""),
      { signal },
      csrf,
    );
  } catch (error) {
    const { status, body } = error as {
      status?: number;
      body?: Pick<PlaygroundCatalog, "team" | "teams"> & {
        error?: { code?: string };
      };
    };
    if (
      status === 403 &&
      body?.error?.code === "team_policy_required" &&
      typeof body.team === "string" &&
      Array.isArray(body.teams)
    ) {
      return {
        team: body.team,
        teams: body.teams,
        models: [],
        policyRequired: true,
      };
    }
    throw error;
  }
}

export function playgroundDecisionTypes(config: Config) {
  const types = [
    { id: "decisions", label: "Decisions", flag: "playground_decisions" },
    {
      id: "gemini_decisions",
      label: "Gemini Decisions",
      flag: "playground_decisions",
    },
    { id: "systemone", label: "System One", flag: "playground_decisions" },
  ] as const;
  return types.filter(
    ({ id, flag }) =>
      (!flag || config.features[flag]) &&
      config.features[config.inference_capability_flags[id]],
  );
}

export function supportsPlaygroundParameter(
  option: PlaygroundModelOption | undefined,
  ...names: string[]
): boolean {
  return Boolean(
    option &&
    !names.some((name) => option.drop?.includes(name)) &&
    (!option.parameters?.length ||
      names.some((name) => option.parameters?.includes(name))),
  );
}
