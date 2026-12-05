import { compareDecimal } from "./modelRankings.ts";
export type BenchmarkProfile = "coding" | "value";
export type BenchmarkQuery = {
  profile: BenchmarkProfile;
  cohort: "terminal_bench_4";
  model_id?: string;
  q: string;
  offset: number;
};
export type BenchmarkRoute =
  | { valid: true; query: BenchmarkQuery; chosen: boolean }
  | { valid: false };
export const benchmarkQuery = (): BenchmarkQuery => ({
  profile: "coding",
  cohort: "terminal_bench_4",
  q: "",
  offset: 0,
});
const boundedText = (v: string, max: number) =>
  v === v.trim() &&
  new TextEncoder().encode(v).length <= max &&
  !/[\p{Cc}]/u.test(v);
export function registryBenchmarksURL(query: BenchmarkQuery): string {
  if (
    !["coding", "value"].includes(query.profile) ||
    query.cohort !== "terminal_bench_4" ||
    !boundedText(query.q, 256) ||
    (query.model_id !== undefined &&
      (!query.model_id || !boundedText(query.model_id, 4096))) ||
    !Number.isSafeInteger(query.offset) ||
    query.offset < 0 ||
    query.offset > 10000
  )
    throw new Error(
      "Use an explicit benchmark profile/cohort and bounded exact source filters.",
    );
  const p = new URLSearchParams({
    profile: query.profile,
    cohort: query.cohort,
  });
  if (query.model_id !== undefined) p.set("model_id", query.model_id);
  if (query.q) p.set("q", query.q);
  if (query.offset) p.set("offset", String(query.offset));
  return "/registry/benchmarks?" + p;
}
export function registryBenchmarksRoute(
  path: string,
  search: string,
): BenchmarkRoute {
  if (path !== "/registry/benchmarks" && path !== "/registry/benchmarks/")
    return { valid: false };
  const p = new URLSearchParams(search);
  if (
    [...p.keys()].some(
      (key) =>
        !["profile", "cohort", "model_id", "q", "offset"].includes(key) ||
        p.getAll(key).length > 1,
    )
  )
    return { valid: false };
  const profile = p.get("profile"),
    cohort = p.get("cohort"),
    offset = p.get("offset") ?? "0",
    model = p.get("model_id");
  if (
    !/^(0|[1-9]\d{0,4})$/.test(offset) ||
    (profile !== null && !["coding", "value"].includes(profile)) ||
    (cohort !== null && cohort !== "terminal_bench_4") ||
    (profile !== null && cohort === null) ||
    (cohort !== null && profile === null)
  )
    return { valid: false };
  const query: BenchmarkQuery = {
    profile: (profile ?? "coding") as BenchmarkProfile,
    cohort: "terminal_bench_4",
    q: p.get("q") ?? "",
    offset: Number(offset),
    ...(model !== null ? { model_id: model } : {}),
  };
  try {
    registryBenchmarksURL(query);
  } catch {
    return { valid: false };
  }
  return { valid: true, query, chosen: profile !== null && cohort !== null };
}
export const benchmarkDatasetRef =
  "sha256:39d9f44b40420cde8fdcc087579c0d72a7e14fa3656d603c3f0d22fb35e27732";
export type BenchmarkSource = {
  source: "terminal_bench_4";
  source_url: string;
  data_url: string;
  revision: string;
  license: "Apache-2.0";
  license_url: string;
  license_notice: string;
  attribution: string;
  data_sha256: string;
  fetched_at: string;
  stale: boolean;
  warnings: string[];
};
export type BenchmarkCohort = {
  id: "terminal_bench_4";
  dataset: "terminal-bench/terminal-bench";
  dataset_ref: string;
  dataset_version: "4.0";
  harness: "Harbor";
  settings: string;
  method: string;
  source_url: string;
};
export type BenchmarkRatio = {
  numerator: string;
  denominator: string;
  decimal: string;
  rounding: "half_up_6_decimal_places";
};
export type BenchmarkRow = {
  id: string;
  source_id: string;
  source_url: string;
  model_id: string;
  model_name: string;
  model_organization?: string;
  agent: string;
  agent_version: string;
  agent_name: string;
  reasoning_effort: string | null;
  reasoning_label: string;
  source_date: string;
  trials: number;
  successes: number;
  reported_accuracy_percent: string;
  reported_accuracy_ci95_half_width_percent?: string;
  coding?: BenchmarkRatio;
  reported_total_cost_usd?: string;
  cost_coverage: "unknown";
  cost_rounding: "source_reported_aggregate_precision";
  reported_avg_duration_seconds?: string;
  time_coverage: "unknown";
  value: {
    status: "available" | "unknown";
    numerator?: string;
    denominator?: string;
    decimal?: string;
    rounding?: "half_up_6_decimal_places";
    unit: "successful_trials_per_100_usd";
  };
  warnings: string[];
};
export type BenchmarkSnapshot = {
  source: BenchmarkSource;
  cohorts: BenchmarkCohort[];
  profile: BenchmarkProfile;
  cohort: "terminal_bench_4";
  method: string;
  warnings: string[];
  coding_enabled: boolean;
  value_enabled: boolean;
  total: number;
  limit: number;
  offset: number;
  rows: BenchmarkRow[];
};
const record = (v: unknown): v is Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v);
const safeText = (v: unknown): v is string =>
  typeof v === "string" && !!v && !/[\p{Cc}]/u.test(v);
const strings = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every((x) => typeof x === "string");
const count = (v: unknown): v is number =>
  Number.isSafeInteger(v) && Number(v) >= 0;
const decimal = (v: unknown): v is string =>
  typeof v === "string" && /^(0|[1-9]\d*)(?:\.\d+)?$/.test(v);
const canonicalCount = (v: unknown): v is string =>
  typeof v === "string" && /^(0|[1-9]\d*)$/.test(v);
const date = (v: unknown): v is string =>
  typeof v === "string" &&
  /^\d{4}-\d{2}-\d{2}$/.test(v) &&
  Number.isFinite(Date.parse(v)) &&
  new Date(v).toISOString().slice(0, 10) === v;
const repo = "https://github.com/harbor-framework/terminal-bench/tree/";
const raw =
  "https://raw.githubusercontent.com/harbor-framework/terminal-bench/";
export function readRegistryBenchmarks(
  value: unknown,
  query: BenchmarkQuery,
): BenchmarkSnapshot {
  if (
    !record(value) ||
    !record(value.source) ||
    !Array.isArray(value.cohorts) ||
    value.cohorts.length !== 1 ||
    value.profile !== query.profile ||
    value.cohort !== query.cohort ||
    !safeText(value.method) ||
    !strings(value.warnings) ||
    typeof value.coding_enabled !== "boolean" ||
    typeof value.value_enabled !== "boolean" ||
    (query.profile === "coding"
      ? !value.coding_enabled
      : !value.value_enabled) ||
    !count(value.total) ||
    value.limit !== 50 ||
    value.offset !== query.offset ||
    !Array.isArray(value.rows) ||
    value.rows.length > 50 ||
    value.rows.length > Math.max(value.total - query.offset, 0)
  )
    throw new Error("Invalid public benchmark profile.");
  const source = value.source;
  if (
    source.source !== "terminal_bench_4" ||
    source.source_url !== "https://www.tbench.ai/?version=4" ||
    typeof source.revision !== "string" ||
    !/^([a-f0-9]{40})$/.test(source.revision) ||
    source.data_url !== repo + source.revision + "/leaderboard/submissions" ||
    source.license !== "Apache-2.0" ||
    source.license_url !== raw + source.revision + "/LICENSE" ||
    typeof source.license_notice !== "string" ||
    !source.license_notice.trim() ||
    /[\p{Cc}]/u.test(source.license_notice.replace(/[\r\n\t]/g, "")) ||
    !safeText(source.attribution) ||
    typeof source.data_sha256 !== "string" ||
    !/^[a-f0-9]{64}$/.test(source.data_sha256) ||
    typeof source.fetched_at !== "string" ||
    !Number.isFinite(Date.parse(source.fetched_at)) ||
    typeof source.stale !== "boolean" ||
    !strings(source.warnings)
  )
    throw new Error("Invalid original benchmark source provenance.");
  const cohort = value.cohorts[0];
  if (
    !record(cohort) ||
    cohort.id !== "terminal_bench_4" ||
    cohort.dataset !== "terminal-bench/terminal-bench" ||
    cohort.dataset_ref !== benchmarkDatasetRef ||
    cohort.dataset_version !== "4.0" ||
    cohort.harness !== "Harbor" ||
    !safeText(cohort.settings) ||
    !safeText(cohort.method) ||
    cohort.source_url !== raw + source.revision + "/leaderboard/SUBMIT.md"
  )
    throw new Error("Incomparable benchmark cohort.");
  const seen = new Set<string>();
  const rows = value.rows.map((row): BenchmarkRow => {
    if (
      !record(row) ||
      typeof row.id !== "string" ||
      !/^r_[a-f0-9]{64}$/.test(row.id) ||
      seen.has(row.id) ||
      typeof row.source_id !== "string" ||
      !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,199}\.json$/.test(row.source_id) ||
      row.source_url !==
        raw + source.revision + "/leaderboard/submissions/" + row.source_id ||
      !["model_id", "model_name", "agent", "agent_version", "agent_name"].every(
        (key) => safeText(row[key]),
      ) ||
      typeof row.reasoning_label !== "string" ||
      /[\p{Cc}]/u.test(row.reasoning_label) ||
      (Object.hasOwn(row, "model_organization") &&
        !safeText(row.model_organization)) ||
      (row.reasoning_effort !== null && !safeText(row.reasoning_effort)) ||
      !date(row.source_date) ||
      !count(row.trials) ||
      row.trials < 1 ||
      !count(row.successes) ||
      row.successes > row.trials ||
      !decimal(row.reported_accuracy_percent) ||
      compareDecimal(row.reported_accuracy_percent, "100") > 0 ||
      (Object.hasOwn(row, "reported_accuracy_ci95_half_width_percent") &&
        !decimal(row.reported_accuracy_ci95_half_width_percent)) ||
      (Object.hasOwn(row, "reported_total_cost_usd") &&
        !decimal(row.reported_total_cost_usd)) ||
      row.cost_coverage !== "unknown" ||
      row.cost_rounding !== "source_reported_aggregate_precision" ||
      (Object.hasOwn(row, "reported_avg_duration_seconds") &&
        !decimal(row.reported_avg_duration_seconds)) ||
      row.time_coverage !== "unknown" ||
      !record(row.value) ||
      !["available", "unknown"].includes(String(row.value.status)) ||
      row.value.unit !== "successful_trials_per_100_usd" ||
      !strings(row.warnings) ||
      (query.model_id !== undefined && row.model_id !== query.model_id)
    )
      throw new Error("Invalid original benchmark run identity or coverage.");
    if (query.profile === "coding") {
      if (
        !record(row.coding) ||
        !canonicalCount(row.coding.numerator) ||
        row.coding.numerator !== (BigInt(row.successes) * 100n).toString() ||
        row.coding.denominator !== String(row.trials) ||
        !decimal(row.coding.decimal) ||
        !/^\d+\.\d{6}$/.test(row.coding.decimal) ||
        compareDecimal(row.coding.decimal, "100") > 0 ||
        row.coding.rounding !== "half_up_6_decimal_places" ||
        row.value.status !== "unknown"
      )
        throw new Error("Invalid or unrequested derived benchmark profile.");
    } else if (Object.hasOwn(row, "coding"))
      throw new Error("Unrequested derived coding profile.");
    if (row.value.status === "available") {
      if (
        !decimal(row.reported_total_cost_usd) ||
        !/[1-9]/.test(row.reported_total_cost_usd) ||
        row.value.numerator !== (BigInt(row.successes) * 100n).toString() ||
        row.value.denominator !== row.reported_total_cost_usd ||
        !decimal(row.value.decimal) ||
        !/^\d+\.\d{6}$/.test(row.value.decimal) ||
        row.value.rounding !== "half_up_6_decimal_places"
      )
        throw new Error(
          "Value is not backed by the same reported positive-cost run.",
        );
    } else if (
      ["numerator", "denominator", "decimal", "rounding"].some((key) =>
        Object.hasOwn(row.value as Record<string, unknown>, key),
      )
    )
      throw new Error("Unknown value cannot carry a fabricated ratio.");
    seen.add(row.id);
    return {
      id: row.id,
      source_id: row.source_id,
      source_url: row.source_url as string,
      model_id: row.model_id as string,
      model_name: row.model_name as string,
      ...(row.model_organization !== undefined
        ? { model_organization: row.model_organization as string }
        : {}),
      agent: row.agent as string,
      agent_version: row.agent_version as string,
      agent_name: row.agent_name as string,
      reasoning_effort: row.reasoning_effort as string | null,
      reasoning_label: row.reasoning_label as string,
      source_date: row.source_date,
      trials: row.trials,
      successes: row.successes,
      reported_accuracy_percent: row.reported_accuracy_percent,
      ...(row.reported_accuracy_ci95_half_width_percent !== undefined
        ? {
            reported_accuracy_ci95_half_width_percent:
              row.reported_accuracy_ci95_half_width_percent as string,
          }
        : {}),
      ...(query.profile === "coding"
        ? {
            coding: {
              numerator: (row.coding as Record<string, unknown>)
                .numerator as string,
              denominator: (row.coding as Record<string, unknown>)
                .denominator as string,
              decimal: (row.coding as Record<string, unknown>)
                .decimal as string,
              rounding: "half_up_6_decimal_places" as const,
            },
          }
        : {}),
      ...(row.reported_total_cost_usd !== undefined
        ? { reported_total_cost_usd: row.reported_total_cost_usd as string }
        : {}),
      cost_coverage: "unknown",
      cost_rounding: "source_reported_aggregate_precision",
      ...(row.reported_avg_duration_seconds !== undefined
        ? {
            reported_avg_duration_seconds:
              row.reported_avg_duration_seconds as string,
          }
        : {}),
      time_coverage: "unknown",
      value:
        row.value.status === "available"
          ? {
              status: "available",
              numerator: row.value.numerator as string,
              denominator: row.value.denominator as string,
              decimal: row.value.decimal as string,
              rounding: "half_up_6_decimal_places",
              unit: "successful_trials_per_100_usd",
            }
          : { status: "unknown", unit: "successful_trials_per_100_usd" },
      warnings: [...row.warnings],
    };
  });
  return {
    source: {
      source: "terminal_bench_4",
      source_url: source.source_url as string,
      data_url: source.data_url as string,
      revision: source.revision,
      license: "Apache-2.0",
      license_url: source.license_url as string,
      license_notice: source.license_notice,
      attribution: source.attribution,
      data_sha256: source.data_sha256,
      fetched_at: source.fetched_at,
      stale: source.stale,
      warnings: [...source.warnings],
    },
    cohorts: [
      {
        id: "terminal_bench_4",
        dataset: "terminal-bench/terminal-bench",
        dataset_ref: benchmarkDatasetRef,
        dataset_version: "4.0",
        harness: "Harbor",
        settings: cohort.settings,
        method: cohort.method,
        source_url: cohort.source_url as string,
      },
    ],
    profile: query.profile,
    cohort: query.cohort,
    method: value.method,
    warnings: [...value.warnings],
    coding_enabled: value.coding_enabled,
    value_enabled: value.value_enabled,
    total: value.total,
    limit: 50,
    offset: query.offset,
    rows,
  };
}
