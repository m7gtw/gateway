// Request ceilings (request_ceilings): the console side of
// GET/PUT/DELETE /api/v1/admin/{organizations,teams,keys}/{id}/request-ceiling
// and /teams/{id}/end-users/{user}/request-ceiling.

export const reasoningEfforts = [
  "none",
  "minimal",
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
];

export type EffectiveCeiling = {
  max_output_tokens?: number;
  reasoning_effort?: string;
  default_model?: string;
  levels: string[];
};

export type RequestCeilingView = {
  scope: "organization" | "team" | "key" | "end_user";
  id: string;
  organization?: string;
  team?: string;
  key?: string;
  end_user?: string;
  max_output_tokens?: number;
  reasoning_effort?: string;
  default_model?: string;
  source: "stored" | "yaml" | "none";
  version: number;
  enabled: boolean;
  effective?: EffectiveCeiling;
};

// The body of a save, or null when the draft is invalid or sets nothing.
export function ceilingPayload(
  maxOutput: string,
  effort: string,
  model: string,
): {
  max_output_tokens?: number;
  reasoning_effort?: string;
  default_model?: string;
} | null {
  const out: {
    max_output_tokens?: number;
    reasoning_effort?: string;
    default_model?: string;
  } = {};
  const trimmed = maxOutput.trim();
  if (trimmed) {
    if (!/^[1-9][0-9]{0,7}$/.test(trimmed) || Number(trimmed) > 10_000_000)
      return null;
    out.max_output_tokens = Number(trimmed);
  }
  if (effort) {
    if (!reasoningEfforts.includes(effort)) return null;
    out.reasoning_effort = effort;
  }
  if (model) out.default_model = model;
  return Object.keys(out).length ? out : null;
}

// The effective ceiling in one line.
export function ceilingSummary(effective?: EffectiveCeiling): string {
  if (!effective) return "none.";
  const parts: string[] = [];
  if (effective.max_output_tokens)
    parts.push(`${effective.max_output_tokens} output tokens`);
  if (effective.reasoning_effort)
    parts.push(`reasoning up to ${effective.reasoning_effort}`);
  if (effective.default_model)
    parts.push(`default model ${effective.default_model}`);
  if (!parts.length) return "none.";
  const levels = effective.levels.map((l) => l.split(":")[0]).join(", ");
  return `${parts.join(", ")} (from ${levels}).`;
}

// Whether the request_ceilings flag is on for this console.
export function ceilingsEnabled(features?: Record<string, boolean>): boolean {
  return Boolean(features?.request_ceilings);
}

// The subject a ceiling view names, in words.
export function ceilingSubject(view: RequestCeilingView): string {
  if (view.end_user) return `${view.end_user} of ${view.team}`;
  return view.key || view.team || view.organization || view.id;
}
