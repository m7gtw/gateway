export type QuotaBudgetPeriod =
  "day" | "week" | "month" | "quarter" | "year" | "lifetime";
export type QuotaTemporaryBudgetIncrease = {
  amount_usd: string;
  expires_at: string;
};
export type QuotaPolicy = {
  temporary_budget_increase?: QuotaTemporaryBudgetIncrease | null;
  id: string;
  subject:
    | "key"
    | "team"
    | "model"
    | "user"
    | "project"
    | "organization"
    | "tenant"
    | "end_user"
    | "global"
    | "provider"
    | "membership"
    | "subjects";
  subject_id: string;
  /** Subject list (quota_subject_lists): each one its own counter. */
  subjects?: QuotaSubjectRef[];
  /** Clients the policy counts (ai_tool_budgets): each its own counter. */
  clients?: string[];
  tpm?: number;
  tpd?: number;
  budget_usd?: string;
  budget_period?: QuotaBudgetPeriod;
  soft_budget?: boolean;
  alert_thresholds?: number[];
  /** Budget tiers (budget_fallbacks): a cheaper alias from a share of the budget. */
  budget_fallbacks?: QuotaBudgetFallback[];
  disabled?: boolean;
  /** Per-child template: each child gets its own counters. */
  child?: QuotaChildTemplate;
  source?: "yaml" | "console";
};

export type QuotaSubjectRef = {
  subject: "key" | "team" | "user" | "project" | "membership";
  id: string;
};

/** Subjects a clients list may narrow; mirrors the server. */
export const quotaClientSubjects: readonly QuotaPolicy["subject"][] = [
  "key",
  "team",
  "user",
  "membership",
  "project",
  "organization",
  "subjects",
];

/** Parses client names separated by commas, spaces or lines. */
export function parseQuotaClients(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((name) => name.trim())
    .filter(Boolean);
}

/** A recognition rule name, or user-agent:<product>. */
export function validQuotaClient(name: string): boolean {
  return /^(user-agent:)?[a-z0-9._-]{1,64}$/.test(name);
}

/** Parses one listed subject per line, "kind:id". */
export function parseQuotaSubjectList(text: string): QuotaSubjectRef[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean)
    .map((line) => {
      const at = line.indexOf(":");
      return {
        subject: (at < 0
          ? ""
          : line.slice(0, at).trim()) as QuotaSubjectRef["subject"],
        id: at < 0 ? line : line.slice(at + 1).trim(),
      };
    });
}

/** A policy's subject as text: its one subject or its list. */
export function quotaSubjectText(p: {
  subject: string;
  subject_id: string;
  subjects?: QuotaSubjectRef[];
}): string {
  if (p.subject === "subjects")
    return (p.subjects || []).map((r) => `${r.subject}:${r.id}`).join(", ");
  return p.subject_id;
}

export type QuotaChildSelector = "key" | "user" | "team";
export type QuotaChildTemplate = {
  selector: QuotaChildSelector;
  tpm?: number;
  tpd?: number;
  budget_usd?: string;
  budget_period?: QuotaBudgetPeriod;
};

/** Child kinds each parent subject admits; mirrors the server. */
export const quotaChildSelectors: Partial<
  Record<QuotaPolicy["subject"], QuotaChildSelector[]>
> = {
  team: ["key", "user"],
  project: ["team", "key", "user"],
  organization: ["team", "key", "user"],
};

export type QuotaChildUsage = {
  child_id: string;
  tokens_used?: number;
  tokens_remaining?: number;
  tokens_day_used?: number;
  tokens_day_remaining?: number;
  committed_usd?: string;
  remaining_usd?: string;
};
export type QuotaChildStatus = {
  policy_id: string;
  subject: string;
  subject_id: string;
  child: QuotaChildTemplate;
  budget_period?: QuotaBudgetPeriod;
  observed_at: string;
  children: QuotaChildUsage[];
  truncated: boolean;
};
export type QuotaRate = {
  response_models?: string[];
  /** The model's own maximum output; a request above it is refused. */
  max_output_tokens?: number;
  unit?:
    | "image"
    | "audio_second"
    | "video_second"
    | "rerank_search"
    | "agent_call"
    | "tool_call"
    | "fine_tuning_job"
    | "container";
  variant?: string;
  unit_usd?: string;
  provider_id: string;
  connection: string;
  model: string;
  input_usd_per_million: string;
  output_usd_per_million: string;
  /** Realtime audio prices; both or neither. */
  audio_input_usd_per_million?: string;
  audio_output_usd_per_million?: string;
  /** Prompt-cache prices; without one, cached tokens keep the reservation. */
  cache_read_usd_per_million?: string;
  cache_write_usd_per_million?: string;
  cache_write_1h_usd_per_million?: string;
  /** Higher prices for a whole request whose input crosses the threshold. */
  long_context?: QuotaLongContext;
  /** Prices of the service tiers a request may ask for. */
  service_tiers?: Record<string, QuotaTierRate>;
  /** Operator ceiling of input tokens per image; without it images are refused. */
  image_input_tokens?: number;
  max_images?: number;
  /** Accept image URLs where the provider does not vouch for them. */
  image_urls?: boolean;
  /** "ceiling": reserve images at the ceiling alone, not the provider's rule. */
  image_floor?: "ceiling";
  /** GPT Image token prices, both or neither. */
  image_input_usd_per_million?: string;
  image_output_usd_per_million?: string;
  /** Operator ceiling of output tokens per generated image. */
  image_output_tokens?: number;
  /** The model reasons by default: max_completion_tokens is required. */
  reasoning?: boolean;
  revision: string;
};
export type QuotaTierRate = {
  input_usd_per_million: string;
  output_usd_per_million: string;
  cache_read_usd_per_million?: string;
  cache_write_usd_per_million?: string;
  cache_write_1h_usd_per_million?: string;
};
export type QuotaLongContext = {
  threshold_tokens: number;
  input_usd_per_million: string;
  output_usd_per_million: string;
  cache_read_usd_per_million?: string;
  cache_write_usd_per_million?: string;
  cache_write_1h_usd_per_million?: string;
};
export type QuotaCatalog = {
  configuration_version?: number;
  organization_id?: string;
  quota_base_access?: { adopt_write: boolean };
  version: number;
  base_fingerprint: string;
  stored_base_fingerprint?: string;
  base_mismatch?: boolean;
  connections?: {
    provider_id: string;
    connection: string;
    protocol: string;
    base_url: string;
    api_version?: string;
    /** agent_call or tool_call for an agent or MCP server; absent for a provider. */
    unit?: string;
  }[];
  policies: QuotaPolicy[];
  rates: QuotaRate[];
  rates_source?: "yaml" | "console";
  settings?: QuotaSettings;
  settings_source?: "yaml" | "console";
};
/** Effective quota settings: limits on protected requests, overrun alert. */
export type QuotaSettings = {
  max_input_tokens: number;
  max_items: number;
  max_tools: number;
  max_content_parts: number;
  /** The output limit one reservation may hold; 0 takes the default. */
  max_output_tokens?: number;
  overrun_alert_tolerance_percent?: number;
  overrun_alert_dedupe_seconds?: number;
};
type QuotaStatusItem = {
  temporary_budget_increase?: QuotaTemporaryBudgetIncrease | null;
  effective_budget_usd?: string | null;
  temporary_increase_applied?: boolean;
  temporary_increase_state?:
    "not_configured" | "budget_disabled" | "expired" | "staged" | "active";
  id: string;
  subject:
    | "key"
    | "team"
    | "model"
    | "user"
    | "project"
    | "organization"
    | "tenant"
    | "membership"
    | "end_user"
    | "global"
    | "provider";
  subject_id: string;
  /** The client of a clients policy's row: one row per client. */
  client?: string;
  tpm?: number;
  tokens_used?: number;
  tokens_remaining?: number;
  minute_resets_at?: string;
  tpd?: number;
  tokens_day_used?: number;
  tokens_day_remaining?: number;
  day_resets_at?: string;
  budget_usd?: string;
  budget_period?: QuotaBudgetPeriod;
  soft_budget?: boolean;
  alert_thresholds?: number[];
  budget_fallbacks?: QuotaBudgetFallback[];
  committed_usd?: string;
  remaining_usd?: string;
  budget_resets_at?: string | null;
  budget_window_start?: string | null;
};
export type QuotaStatus = {
  schema_version?: 2 | 3 | 4 | 5;
  version?: number;
  base_fingerprint?: string;
  calendar_budget_periods_enabled?: boolean;
  lifetime_budget_limits_enabled?: boolean;
  temporary_budget_increases_enabled?: boolean;
  global_budget_limits_enabled?: boolean;
  provider_budget_limits_enabled?: boolean;
  observed_at: string;
  tpm_enabled: boolean;
  budget_enabled: boolean;
  items: QuotaStatusItem[];
};
export type QuotaDraft<T> = {
  value: T;
  version: number;
  fingerprint: string;
  existing: boolean;
};

type QuotaLedgerItem = {
  unit?: string;
  variant?: string;
  reserved_measurement?: number;
  actual_measurement?: number;
  attribution?: {
    user_id?: string;
    project_id?: string;
    organization_id?: string;
  };
  id: string;
  request_id: string;
  trace_id: string;
  key_id: string;
  team_id: string;
  model: string;
  provider_id: string;
  upstream_model: string;
  state: "reserved" | "settled" | "released" | "unknown";
  budget_applied: boolean;
  reserved_tokens: number;
  reserved_usd: string;
  input_tokens?: number;
  output_tokens?: number;
  /** Settled tokens above the reservation, debited in full. */
  overrun_tokens?: number;
  /** Settled USD above the reservation, debited in full. */
  overrun_usd?: string;
  actual_usd?: string;
  created_at: string;
  settled_at?: string;
};
export type QuotaLedger = {
  items: QuotaLedgerItem[];
  limit: number;
  offset: number;
};

/** One budget tier: from at_percent of the budget on, requests of
 * the from aliases (every alias when empty) are served by model. */
export type QuotaBudgetFallback = {
  at_percent: number;
  model: string;
  from?: string[];
};
