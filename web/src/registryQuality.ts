import { docsSiteRoot } from "./docsSite.ts";
import {
  readRankingRow,
  readRankingsSnapshot,
  compareDecimal,
  type RankingRow,
  type RankingsSnapshot,
} from "./modelRankings.ts";
export type QualityQuery = { q: string; organization: string; offset: number };
export const defaultQuality = (): QualityQuery => ({
  q: "",
  organization: "",
  offset: 0,
});
const text = (v: unknown): v is string =>
  typeof v === "string" && !!v && !/[\p{Cc}]/u.test(v);
const bounded = (v: string, max: number) =>
  v === v.trim() &&
  !/[\p{Cc}]/u.test(v) &&
  new TextEncoder().encode(v).length <= max;
export function registryQualityURL(q: QualityQuery): string {
  if (
    !bounded(q.q, 256) ||
    !bounded(q.organization, 4096) ||
    !Number.isSafeInteger(q.offset) ||
    q.offset < 0 ||
    q.offset > 10000
  )
    throw new Error(
      "Use bounded original-source text filters and canonical pagination.",
    );
  const p = new URLSearchParams();
  if (q.q) p.set("q", q.q);
  if (q.organization) p.set("organization", q.organization);
  if (q.offset) p.set("offset", String(q.offset));
  return "/registry/quality" + (p.size ? "?" + p : "");
}
export function registryQualityRoute(
  path: string,
  search: string,
): { valid: true; query: QualityQuery } | { valid: false } {
  if (path !== "/registry/quality" && path !== "/registry/quality/")
    return { valid: false };
  const p = new URLSearchParams(search);
  if (
    [...p.keys()].some(
      (key) =>
        !["q", "organization", "offset"].includes(key) ||
        p.getAll(key).length > 1,
    ) ||
    (p.has("organization") && !p.get("organization"))
  )
    return { valid: false };
  const offset = p.get("offset") ?? "0";
  if (!/^(0|[1-9]\d{0,4})$/.test(offset)) return { valid: false };
  const query = {
    q: p.get("q") ?? "",
    organization: p.get("organization") ?? "",
    offset: Number(offset),
  };
  try {
    registryQualityURL(query);
  } catch {
    return { valid: false };
  }
  return { valid: true, query };
}
export const qualityFlags = [
  "general_benchmarks_enabled",
  "hub_enabled",
  "docs_enabled",
  "providers_enabled",
  "compare_enabled",
  "cost_comparison_enabled",
  "coding_benchmarks_enabled",
  "value_benchmarks_enabled",
  "lifecycle_enabled",
  "history_enabled",
  "rss_enabled",
] as const;
export type QualitySnapshot = {
  source: Omit<RankingsSnapshot, "models">;
  method: string;
  warnings: string[];
  facets: { organizations: string[] };
  total: number;
  limit: number;
  offset: number;
  rows: RankingRow[];
} & Record<(typeof qualityFlags)[number], boolean> & {
    docs_site_url?: string;
  };
const record = (v: unknown): v is Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v);
const count = (v: unknown): v is number =>
  Number.isSafeInteger(v) && Number(v) >= 0;
export function readRegistryQuality(
  value: unknown,
  query: QualityQuery,
): QualitySnapshot {
  if (
    !record(value) ||
    !record(value.source) ||
    !text(value.method) ||
    !Array.isArray(value.warnings) ||
    !value.warnings.every((v) => typeof v === "string") ||
    !qualityFlags.every((key) => typeof value[key] === "boolean") ||
    value.general_benchmarks_enabled !== true ||
    !record(value.facets) ||
    !Array.isArray(value.facets.organizations) ||
    value.facets.organizations.length > 5000 ||
    !value.facets.organizations.every((v) => text(v) && bounded(v, 4096)) ||
    new Set(value.facets.organizations).size !==
      value.facets.organizations.length ||
    !count(value.total) ||
    value.limit !== 50 ||
    value.offset !== query.offset ||
    !Array.isArray(value.rows) ||
    value.rows.length > 50 ||
    value.rows.length > Math.max(value.total - query.offset, 0)
  )
    throw new Error("Invalid public general-capability source page.");
  const { models: ignored, ...source } = readRankingsSnapshot({
    ...value.source,
    models: [],
  });
  void ignored;
  const seen = new Set<string>(),
    ranks = new Set<number>();
  let previous: RankingRow | undefined;
  const rows = value.rows.map((raw) => {
    const row = readRankingRow(raw);
    if (
      seen.has(row.model) ||
      ranks.has(row.rank) ||
      (query.organization && row.organization !== query.organization) ||
      (row.organization &&
        !(
          (value.facets as Record<string, unknown>).organizations as string[]
        ).includes(row.organization)) ||
      (previous &&
        (row.rank <= previous.rank ||
          compareDecimal(previous.score, row.score) < 0))
    )
      throw new Error("Original global rank, model or organization changed.");
    seen.add(row.model);
    ranks.add(row.rank);
    previous = row;
    return row;
  });
  return {
    source,
    method: value.method,
    warnings: [...value.warnings] as string[],
    facets: { organizations: [...value.facets.organizations] as string[] },
    total: value.total,
    limit: 50,
    offset: query.offset,
    rows,
    ...(Object.fromEntries(
      qualityFlags.map((key) => [key, value[key]]),
    ) as Record<(typeof qualityFlags)[number], boolean>),
    ...(docsSiteRoot(value.docs_site_url) !== undefined
      ? { docs_site_url: value.docs_site_url as string }
      : {}),
  };
}
