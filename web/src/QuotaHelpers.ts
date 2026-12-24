import { moneySubjectError } from "./QuotaScopes.ts";
import { formatUSD } from "./format.ts";
import type { MoneyBudgetSubjectDefinition } from "./parameterCatalog";
import { temporaryIncreaseError } from "./QuotaTemporary.ts";
import type { TemporaryBudgetDefinition } from "./parameterCatalog";
import { quotaConstraint } from "./policyConstraints.ts";
import type {
  QuotaCatalog,
  QuotaBudgetFallback,
  QuotaPolicy,
  QuotaRate,
  QuotaSettings,
} from "./QuotaTypes";
import { quotaChildSelectors } from "./QuotaTypes.ts";

// Monetary values stay decimal strings; binary floating point never edits them.
export function quotaDecimal(value: unknown): value is string {
  return (
    typeof value === "string" && /^(?:0|[1-9]\d*)(?:\.\d{1,12})?$/.test(value)
  );
}
export function approvedQuotaDecimal(
  value: unknown,
  maximum: bigint,
): value is string {
  if (
    typeof value !== "string" ||
    !/^(?:0|[1-9]\d{0,6})(?:\.\d{1,6})?$/.test(value)
  )
    return false;
  const [whole, fraction = ""] = value.split(".");
  return (
    BigInt(whole) * 1_000_000n + BigInt(fraction.padEnd(6, "0")) <=
    maximum * 1_000_000n
  );
}
// Money on the budget pages uses the console's one formatter
// ("US$0.000008", exact digits, never a bare "$").
export function quotaAmount(value: string | undefined): string {
  return value !== undefined && quotaDecimal(value)
    ? formatUSD(value)
    : "Unavailable";
}
export function quotaLedgerAmount(
  applied: boolean | undefined,
  value: string | undefined,
): string {
  if (applied === false) return "Not applied";
  return applied === true ? quotaAmount(value) : "Unavailable";
}
export function quotaCount(value: number | undefined): string {
  return Number.isSafeInteger(value) && value! >= 0
    ? new Intl.NumberFormat("en").format(value!)
    : "Unavailable";
}
export function quotaTime(value: string | undefined): string {
  if (!value) return "Unavailable";
  const date = new Date(value);
  return Number.isFinite(date.getTime())
    ? date.toLocaleString()
    : "Unavailable";
}
export function quotaPolicyError(
  policy: QuotaPolicy,
  temporary: TemporaryBudgetDefinition | null = null,
  money: MoneyBudgetSubjectDefinition | null = null,
  providers?: readonly string[],
): string {
  if (!/^[a-z][a-z0-9_-]{1,63}$/.test(policy.id))
    return "Policy ID must use 2–64 lowercase letters, numbers, underscores or hyphens and start with a letter.";
  const canonical = /^[a-z][a-z0-9_-]{1,63}$/;
  const qualified = (id: string) => {
    const [parent, child, extra] = id.split("/");
    return (
      extra === undefined &&
      canonical.test(parent || "") &&
      canonical.test(child || "")
    );
  };
  if (policy.subject === "subjects") {
    const refs = policy.subjects || [];
    const seen = new Set<string>();
    if (!refs.length || refs.length > 256)
      return "List 1–256 subjects, one per line, as kind:id.";
    for (const r of refs) {
      const valid =
        ["key", "team", "user", "project", "membership"].includes(r.subject) &&
        (r.subject === "membership" || r.subject === "project"
          ? qualified(r.id)
          : canonical.test(r.id));
      if (!valid || seen.has(`${r.subject}:${r.id}`))
        return "Each listed subject is a unique key:, team:, user:, project:<team>/<project> or membership:<user>/<team> with an exact ID.";
      seen.add(`${r.subject}:${r.id}`);
    }
    if (policy.child) return "A subject list has no per-child template.";
  } else if (policy.subject === "membership") {
    if (!qualified(policy.subject_id))
      return "A membership is <user ID>/<team ID>.";
  } else if (policy.subject === "project") {
    if (!qualified(policy.subject_id))
      return "A project is <team ID>/<project ID>.";
  } else if (
    ![
      "key",
      "team",
      "model",
      "user",
      "project",
      "organization",
      "end_user",
      "global",
      "provider",
    ].includes(policy.subject) ||
    (policy.subject === "model"
      ? !policy.subject_id ||
        policy.subject_id.length > 128 ||
        policy.subject_id.trim() !== policy.subject_id
      : !/^[a-z][a-z0-9_-]{1,63}$/.test(policy.subject_id))
  )
    return "Select a subject and provide its exact configured identity ID (public alias for model).";
  const scopeError = moneySubjectError(policy, money, providers);
  if (scopeError) return scopeError;
  if (
    policy.tpm === undefined &&
    policy.tpd === undefined &&
    policy.budget_usd === undefined &&
    !policy.child
  )
    return "Set a TPM ceiling, a TPD ceiling, a USD budget, or a combination.";
  const childError = quotaChildError(policy);
  if (childError) return childError;
  if (
    policy.tpd !== undefined &&
    (!Number.isSafeInteger(policy.tpd) ||
      policy.tpd < 1 ||
      policy.tpd > 100_000_000_000)
  )
    return "TPD must be an integer from 1 to 100000000000.";
  if (
    policy.tpm !== undefined &&
    (!Number.isSafeInteger(policy.tpm) ||
      policy.tpm < 1 ||
      policy.tpm > 100_000_000)
  )
    return "TPM must be an integer from 1 to 100000000.";
  if (
    policy.budget_usd !== undefined &&
    (!approvedQuotaDecimal(policy.budget_usd, 1_000_000n) ||
      !/[1-9]/.test(policy.budget_usd))
  )
    return "Budget must be a positive decimal USD string, at most 1000000 with up to six fractional digits.";
  if (
    policy.budget_usd !== undefined &&
    !["day", "week", "month", "quarter", "year", "lifetime"].includes(
      policy.budget_period || "",
    )
  )
    return "Choose a fixed UTC calendar period or a nonresetting lifetime budget.";
  const temporaryError = temporaryIncreaseError(policy, temporary);
  if (temporaryError) return temporaryError;
  const thresholds = policy.alert_thresholds || [];
  if (
    thresholds.length > 5 ||
    thresholds.some(
      (n, i) =>
        !Number.isInteger(n) ||
        n < 1 ||
        n > 100 ||
        (i > 0 && n <= thresholds[i - 1]),
    )
  )
    return "Provide up to five sorted unique alert percentages from 1 to 100.";
  if ((policy.soft_budget || thresholds.length) && !policy.budget_usd)
    return "Soft budgets and alerts require a budget.";
  return budgetFallbackError(policy);
}

const modelName = /^[^\s\x00]{1,128}$/;

/** Mirrors the server's budget tier rules. */
export function budgetFallbackError(policy: QuotaPolicy): string {
  const tiers = policy.budget_fallbacks || [];
  if (!tiers.length) return "";
  if (!policy.budget_usd) return "Budget fallbacks require a budget.";
  if (policy.subject === "model" || policy.subject === "provider")
    return "Budget fallbacks are not available on a model or provider subject.";
  if (tiers.length > 5) return "Provide at most five budget fallbacks.";
  for (let i = 0; i < tiers.length; i++) {
    const t = tiers[i];
    if (
      !Number.isInteger(t.at_percent) ||
      t.at_percent < 1 ||
      t.at_percent > 99 ||
      (i > 0 && t.at_percent <= tiers[i - 1].at_percent)
    )
      return "Budget fallback percentages must be ascending unique numbers from 1 to 99.";
    if (!modelName.test(t.model))
      return "Each budget fallback names the alias that serves the request.";
    const from = t.from || [];
    if (
      from.length > 32 ||
      new Set(from).size !== from.length ||
      from.some((name) => !modelName.test(name) || name === t.model)
    )
      return "A budget fallback lists distinct aliases other than its own model.";
  }
  return "";
}

/** Reads one tier per line: "<percent> = <alias>" or
 * "<percent> = <alias> from <alias>, <alias>". Null when a line is not one. */
export function parseBudgetFallbacks(
  text: string,
): QuotaBudgetFallback[] | null {
  const out: QuotaBudgetFallback[] = [];
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line) continue;
    const match = /^(\d{1,3})\s*%?\s*=\s*(\S+)(?:\s+from\s+(.+))?$/.exec(line);
    if (!match) return null;
    const from = match[3]
      ? match[3]
          .split(",")
          .map((name) => name.trim())
          .filter(Boolean)
      : [];
    out.push({
      at_percent: Number(match[1]),
      model: match[2],
      ...(from.length ? { from } : {}),
    });
  }
  return out;
}

/** The editor's text for a policy's tiers. */
export function formatBudgetFallbacks(
  tiers: readonly QuotaBudgetFallback[] | undefined,
): string {
  return (tiers || [])
    .map(
      (t) =>
        `${t.at_percent} = ${t.model}${t.from?.length ? ` from ${t.from.join(", ")}` : ""}`,
    )
    .join("\n");
}
/** Mirrors the server's per-child template rules. */
export function quotaChildError(policy: QuotaPolicy): string {
  const child = policy.child;
  if (!child) return "";
  if (!(quotaChildSelectors[policy.subject] || []).includes(child.selector))
    return "A per-child template needs a team, project or organization subject: each key or user of a team, or each team, key or user of a project or organization.";
  if (
    child.tpm === undefined &&
    child.tpd === undefined &&
    child.budget_usd === undefined
  )
    return "Set a per-child TPM, TPD or USD ceiling.";
  if (
    child.tpm !== undefined &&
    (!Number.isSafeInteger(child.tpm) ||
      child.tpm < 1 ||
      child.tpm > 100_000_000)
  )
    return "Per-child TPM must be an integer from 1 to 100000000.";
  if (
    child.tpd !== undefined &&
    (!Number.isSafeInteger(child.tpd) ||
      child.tpd < 1 ||
      child.tpd > 100_000_000_000)
  )
    return "Per-child TPD must be an integer from 1 to 100000000000.";
  if (
    child.budget_usd !== undefined &&
    (!approvedQuotaDecimal(child.budget_usd, 1_000_000n) ||
      !/[1-9]/.test(child.budget_usd))
  )
    return "Per-child budget must be a positive decimal USD string with up to six fractional digits.";
  if (
    child.budget_usd !== undefined &&
    !["day", "week", "month", "quarter", "year", "lifetime"].includes(
      child.budget_period || policy.budget_period || "",
    )
  )
    return "Choose a per-child budget period, or set the parent's.";
  if (
    (policy.tpm !== undefined &&
      child.tpm !== undefined &&
      child.tpm > policy.tpm) ||
    (policy.tpd !== undefined &&
      child.tpd !== undefined &&
      child.tpd > policy.tpd)
  )
    return "A per-child token ceiling cannot exceed the parent's.";
  return "";
}
export function parseQuotaRates(text: string): QuotaRate[] {
  const parsed: unknown = JSON.parse(text);
  if (!Array.isArray(parsed)) throw new Error("Rates must be a JSON array.");
  const seen = new Set<string>();
  for (const rate of parsed) {
    if (
      !rate ||
      typeof rate !== "object" ||
      Array.isArray(rate) ||
      Object.keys(rate).some(
        (k) =>
          ![
            "provider_id",
            "connection",
            "model",
            "input_usd_per_million",
            "output_usd_per_million",
            "revision",
            "unit",
            "unit_usd",
            "variant",
            "response_models",
            "audio_input_usd_per_million",
            "audio_output_usd_per_million",
            "cache_read_usd_per_million",
            "cache_write_usd_per_million",
            "cache_write_1h_usd_per_million",
            "long_context",
            "service_tiers",
            "image_input_tokens",
            "max_images",
            "image_urls",
            "image_floor",
            "image_input_usd_per_million",
            "image_output_usd_per_million",
            "image_output_tokens",
            "reasoning",
            "max_output_tokens",
          ].includes(k),
      ) ||
      !/^[a-f0-9]{64}$/.test(rate.connection || "") ||
      ![rate.provider_id, rate.model, rate.revision].every(
        (v) => typeof v === "string" && v.length > 0,
      ) ||
      !validQuotaRatePricing(rate) ||
      !validQuotaResponseModels(rate)
    )
      throw new Error(
        "Every rate needs provider_id, connection fingerprint, exact upstream model, revision and decimal-string input/output USD per million tokens. Unknown fields are rejected.",
      );
    if (
      !/^[a-z][a-z0-9_-]{1,63}$/.test(rate.provider_id) ||
      !/^[a-z][a-z0-9_-]{1,63}$/.test(rate.revision) ||
      rate.model.length > 256
    )
      throw new Error(
        "Use canonical provider/revision IDs and an upstream model of at most 256 characters.",
      );
    const key = JSON.stringify([
      rate.provider_id,
      rate.model,
      rate.unit || "",
      rate.variant || "",
    ]);
    if (seen.has(key))
      throw new Error(
        "Duplicate provider, upstream model and billing unit/variant rate.",
      );
    seen.add(key);
  }
  return parsed;
}
export function validQuotaCatalog(value: QuotaCatalog): boolean {
  return (
    Number.isSafeInteger(value?.version) &&
    value.version >= 0 &&
    typeof value.base_fingerprint === "string" &&
    /^[a-f0-9]{64}$/.test(value.base_fingerprint) &&
    Array.isArray(value.policies) &&
    Array.isArray(value.rates)
  );
}

// Optional token prices: absent, or an approved decimal like the text
// prices. Audio prices go together.
const optionalQuotaPrices = [
  "audio_input_usd_per_million",
  "audio_output_usd_per_million",
  "cache_read_usd_per_million",
  "cache_write_usd_per_million",
  "cache_write_1h_usd_per_million",
];
// Fields only a text rate may carry: the optional prices above, the
// long-context tier and the image ceiling.
const textRateFields = [
  ...optionalQuotaPrices,
  "max_output_tokens",
  "long_context",
  "service_tiers",
  "image_input_tokens",
  "max_images",
  "image_urls",
  "image_floor",
  "image_input_usd_per_million",
  "image_output_usd_per_million",
  "image_output_tokens",
  "reasoning",
];
// GPT Image token prices: both or neither, and the per-image
// output ceiling only beside them; neither long_context nor service_tiers
// can price image tokens.
function validImageTokenPrices(rate: Record<string, unknown>): boolean {
  const input = rate.image_input_usd_per_million;
  const output = rate.image_output_usd_per_million;
  if (input === undefined && output === undefined)
    return rate.image_output_tokens === undefined;
  return (
    approvedQuotaDecimal(input, 10000n) &&
    approvedQuotaDecimal(output, 10000n) &&
    boundedInteger(rate.image_output_tokens, 1000000) &&
    rate.long_context === undefined &&
    rate.service_tiers === undefined
  );
}
function validOptionalQuotaPrice(value: unknown): boolean {
  return value === undefined || approvedQuotaDecimal(value, 10000n);
}
function boundedInteger(value: unknown, maximum: number): boolean {
  return (
    value === undefined ||
    (Number.isSafeInteger(value) &&
      (value as number) >= 1 &&
      (value as number) <= maximum)
  );
}
// A long-context tier: a threshold, input and output prices, and optional
// cache prices, with no other field.
function validLongContext(value: unknown): boolean {
  if (value === undefined) return true;
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const tier = value as Record<string, unknown>;
  const cache = [
    "cache_read_usd_per_million",
    "cache_write_usd_per_million",
    "cache_write_1h_usd_per_million",
  ];
  return (
    Object.keys(tier).every((k) =>
      [
        "threshold_tokens",
        "input_usd_per_million",
        "output_usd_per_million",
        ...cache,
      ].includes(k),
    ) &&
    tier.threshold_tokens !== undefined &&
    boundedInteger(tier.threshold_tokens, 100000000) &&
    approvedQuotaDecimal(tier.input_usd_per_million, 10000n) &&
    approvedQuotaDecimal(tier.output_usd_per_million, 10000n) &&
    cache.every((field) => validOptionalQuotaPrice(tier[field]))
  );
}
// Service-tier prices: priority, flex or batch, each with input and
// output prices and optional cache prices, text rates only.
function validServiceTiers(value: unknown, rate: Record<string, unknown>) {
  if (value === undefined) return true;
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  if (rate.audio_input_usd_per_million !== undefined) return false;
  const cache = [
    "cache_read_usd_per_million",
    "cache_write_usd_per_million",
    "cache_write_1h_usd_per_million",
  ];
  return Object.entries(value as Record<string, unknown>).every(
    ([name, tier]) => {
      if (!["priority", "flex", "batch", "provisioned"].includes(name))
        return false;
      if (!tier || typeof tier !== "object" || Array.isArray(tier))
        return false;
      const t = tier as Record<string, unknown>;
      return (
        Object.keys(t).every((k) =>
          [
            "input_usd_per_million",
            "output_usd_per_million",
            ...cache,
          ].includes(k),
        ) &&
        approvedQuotaDecimal(t.input_usd_per_million, 10000n) &&
        approvedQuotaDecimal(t.output_usd_per_million, 10000n) &&
        cache.every((field) => validOptionalQuotaPrice(t[field]))
      );
    },
  );
}
// Per-call units: the model their rate names ("" for any) and the
// variants they accept, as the gateway validates them.
const quotaCallUnits: Record<string, [string, string[]]> = {
  agent_call: ["agent", ["a2a", "ag_ui"]],
  tool_call: ["", ["mcp"]],
  fine_tuning_job: ["", ["supervised", "dpo", "reinforcement"]],
  container: ["container", ["1g", "4g", "16g", "64g"]],
};
function validQuotaCallRate(
  unit: string,
  model: unknown,
  variant: string,
): boolean {
  const call = quotaCallUnits[unit];
  return (
    !call || ((!call[0] || model === call[0]) && call[1].includes(variant))
  );
}
function validQuotaRatePricing(rate: Record<string, unknown>): boolean {
  if (rate.unit === undefined || rate.unit === "") {
    return (
      (rate.unit_usd === undefined || rate.unit_usd === "") &&
      (rate.variant === undefined || rate.variant === "") &&
      approvedQuotaDecimal(rate.input_usd_per_million, 10000n) &&
      approvedQuotaDecimal(rate.output_usd_per_million, 10000n) &&
      optionalQuotaPrices.every((field) =>
        validOptionalQuotaPrice(rate[field]),
      ) &&
      (rate.audio_input_usd_per_million === undefined) ===
        (rate.audio_output_usd_per_million === undefined) &&
      validLongContext(rate.long_context) &&
      validServiceTiers(rate.service_tiers, rate) &&
      boundedInteger(rate.image_input_tokens, 1000000) &&
      boundedInteger(rate.max_images, 1000) &&
      (rate.max_images === undefined ||
        rate.image_input_tokens !== undefined) &&
      (rate.image_urls === undefined ||
        (typeof rate.image_urls === "boolean" &&
          (!rate.image_urls || rate.image_input_tokens !== undefined))) &&
      (rate.image_floor === undefined ||
        (rate.image_floor === "ceiling" &&
          rate.image_input_tokens !== undefined)) &&
      (rate.reasoning === undefined || typeof rate.reasoning === "boolean") &&
      boundedInteger(rate.max_output_tokens, quotaMaxOutputTokensBound) &&
      validImageTokenPrices(rate)
    );
  }
  if (textRateFields.some((field) => rate[field] !== undefined)) return false;
  return (
    typeof rate.unit === "string" &&
    ["image", "audio_second", "video_second", "rerank_search"]
      .concat(Object.keys(quotaCallUnits))
      .includes(rate.unit) &&
    typeof rate.variant === "string" &&
    /^[a-z0-9][a-z0-9_-]{0,127}$/.test(rate.variant) &&
    validQuotaCallRate(rate.unit, rate.model, rate.variant) &&
    (rate.input_usd_per_million === undefined ||
      rate.input_usd_per_million === "" ||
      rate.input_usd_per_million === "0") &&
    (rate.output_usd_per_million === undefined ||
      rate.output_usd_per_million === "" ||
      rate.output_usd_per_million === "0") &&
    approvedQuotaDecimal(rate.unit_usd, 10000n)
  );
}
export function quotaPhysicalCount(micros: number | undefined): string {
  if (micros === undefined || !Number.isSafeInteger(micros) || micros < 0)
    return "Unavailable";
  const value = BigInt(micros),
    whole = value / 1000000n,
    fraction = (value % 1000000n)
      .toString()
      .padStart(6, "0")
      .replace(/0+$/, "");
  return fraction ? `${whole}.${fraction}` : whole.toString();
}

function validQuotaResponseModels(rate: Record<string, unknown>): boolean {
  if (rate.response_models === undefined) return true;
  const models = rate.response_models;
  return (
    Array.isArray(models) &&
    models.length <= 8 &&
    (!models.length || !rate.unit) &&
    models.every(
      (model) =>
        typeof model === "string" &&
        /^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,255}$/.test(model),
    ) &&
    new Set(models).size === models.length
  );
}

// The most input tokens one image can bill on a model family: documented
// by the provider, or measured where no formula is published. Kept in step
// with the gateway's image rules (quota_image_tokens.go); a model is
// matched by its name or a dated snapshot of it, after any Bedrock
// inference profile prefix.
const quotaImageFamilies: { pattern: RegExp; tokens: number; basis: string }[] =
  [
    {
      pattern: /^(anthropic\.)?claude-/,
      tokens: 4784,
      basis: "documented by Anthropic",
    },
    {
      pattern: /^amazon\.nova-2-/,
      tokens: 230,
      basis: "documented by AWS",
    },
    {
      pattern: /^amazon\.nova-(lite|pro|premier)-v1/,
      tokens: 2621,
      basis: "measured on Nova Lite v1; AWS publishes no formula",
    },
    {
      pattern: /^gemini-([3-9]|[1-9][0-9])(\.|-|$)/,
      tokens: 1120,
      basis: "documented by Google",
    },
  ];
const quotaOpenAIImageMaxima: Record<string, number> = {
  "gpt-6-astra": 36000,
  "gpt-5.6-sol": 36000,
  "gpt-5.6-terra": 36000,
  "gpt-5.6-luna": 36000,
  "gpt-5.5": 36000,
  "gpt-5.4": 36000,
  "gpt-5.4-mini": 36000,
  "gpt-5.4-nano": 36000,
  "gpt-5.2": 36000,
  "gpt-5-mini": 36000,
  "gpt-5-nano": 45000,
  "gpt-4.1-mini": 48600,
  "gpt-4.1-nano": 73800,
  "o4-mini": 51600,
  "gpt-5.1": 1190,
  "gpt-5": 1190,
  "gpt-4o": 1445,
  "gpt-4.1": 1445,
  "gpt-4o-mini": 48169,
  o1: 1275,
  "o1-pro": 1275,
  o3: 1275,
};
// quotaImageCeilingWarning says when a rate's image ceiling is below the
// most an image can bill on its model family. It is advice, not a block:
// where the gateway knows the provider's formula it reserves at least that
// for each image, but on a connection without one (Nova v1, third-party
// hosts) the ceiling alone bounds the image, and a larger image overruns.
export function quotaImageCeilingWarning(rate: QuotaRate): string | undefined {
  if (rate.image_input_tokens === undefined) return undefined;
  const model = rate.model.replace(/^[a-z]{2,6}\.(?=[a-z]+\.)/, "");
  const snapshot = model.replace(/-\d{4}-\d{2}-\d{2}$/, "");
  let family: { tokens: number; basis: string } | undefined =
    quotaImageFamilies.find((f) => f.pattern.test(model));
  if (!family && snapshot in quotaOpenAIImageMaxima)
    family = {
      tokens: quotaOpenAIImageMaxima[snapshot],
      basis: "documented by OpenAI",
    };
  if (!family || rate.image_input_tokens >= family.tokens) return undefined;
  return `An image on this model can bill up to ${family.tokens} input tokens (${family.basis}); a ceiling of ${rate.image_input_tokens} may be overrun.`;
}

// The most output tokens one reservation may hold, and a rate may declare
// (QuotaMaxOutputTokensBound in internal/config/quota_settings.go).
export const quotaMaxOutputTokensBound = 10_000_000;

// The bounds of each quota setting (internal/config/quota_settings.go); 0
// takes the default.
const quotaSettingBounds = {
  ...Object.fromEntries(
    [
      "max_input_tokens",
      "max_items",
      "max_tools",
      "max_content_parts",
      "overrun_alert_tolerance_percent",
      "overrun_alert_dedupe_seconds",
    ].map((key) => [key, Number(quotaConstraint(key).maximum)]),
  ),
  max_output_tokens: quotaMaxOutputTokensBound,
} as Record<keyof QuotaSettings, number>;

// quotaSettingMaximum is the upper bound of one quota setting.
export function quotaSettingMaximum(key: keyof QuotaSettings): number {
  return quotaSettingBounds[key];
}
// quotaSettingsError names the first setting outside its bounds, or "".
export function quotaSettingsError(settings: QuotaSettings): string {
  for (const [key, maximum] of Object.entries(quotaSettingBounds)) {
    const value = settings[key as keyof QuotaSettings] ?? 0;
    if (!Number.isSafeInteger(value) || value < 0 || value > maximum)
      return `${key} must be a whole number from 0 to ${maximum}`;
  }
  return "";
}
