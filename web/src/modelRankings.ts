export type RankingRow = {
  rank: number;
  model: string;
  name: string;
  organization?: string;
  score: string;
  ci_low?: string;
  ci_high?: string;
  source_date: string;
};
export type RankingsSnapshot = {
  source: "epoch_eci";
  source_url: string;
  data_url: string;
  license: string;
  license_url: string;
  attribution: string;
  method: string;
  window: string;
  unit: "eci_points";
  data_sha256: string;
  fetched_at: string;
  stale: boolean;
  warnings: string[];
  models: RankingRow[];
};
const object = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value);
const text = (value: unknown): value is string =>
  typeof value === "string" && value.trim().length > 0;
const decimal = (value: unknown): value is string =>
  typeof value === "string" && /^-?(0|[1-9]\d*)(?:\.\d+)?$/.test(value);
export function compareDecimal(a: string, b: string): number {
  const digits = (value: string, scale: number) => {
    const negative = value.startsWith("-");
    const [whole, fraction = ""] = (negative ? value.slice(1) : value).split(
      ".",
    );
    return BigInt(whole + fraction.padEnd(scale, "0")) * (negative ? -1n : 1n);
  };
  const scale = Math.max(
    a.split(".")[1]?.length || 0,
    b.split(".")[1]?.length || 0,
  );
  const left = digits(a, scale),
    right = digits(b, scale);
  return left < right ? -1 : left > right ? 1 : 0;
}
function compareIDs(a: string, b: string): number {
  const left = new TextEncoder().encode(a),
    right = new TextEncoder().encode(b);
  for (let index = 0; index < Math.min(left.length, right.length); index++) {
    if (left[index] !== right[index])
      return left[index] < right[index] ? -1 : 1;
  }
  return left.length - right.length;
}
export const rankingLinks = {
  source_url: "https://epoch.ai/eci",
  data_url: "https://epoch.ai/data/benchmark_data.zip",
  license_url: "https://creativecommons.org/licenses/by/4.0/",
} as const;
// A public page preserves original ranks after server filtering; the full snapshot
// additionally enforces continuous rank/order below.
export function readRankingRow(row: unknown): RankingRow {
  if (
    !object(row) ||
    !Number.isSafeInteger(row.rank) ||
    Number(row.rank) < 1 ||
    !text(row.model) ||
    !text(row.name) ||
    !decimal(row.score) ||
    typeof row.source_date !== "string" ||
    !/^\d{4}-\d{2}-\d{2}$/.test(row.source_date) ||
    !Number.isFinite(Date.parse(row.source_date + "T00:00:00Z")) ||
    new Date(row.source_date + "T00:00:00Z").toISOString().slice(0, 10) !==
      row.source_date ||
    (Object.hasOwn(row, "organization") && !text(row.organization)) ||
    Object.hasOwn(row, "ci_low") !== Object.hasOwn(row, "ci_high") ||
    (Object.hasOwn(row, "ci_low") &&
      (!decimal(row.ci_low) || !decimal(row.ci_high)))
  )
    throw new Error("Invalid attributed ranking row.");
  if (
    row.ci_low !== undefined &&
    (compareDecimal(row.ci_low as string, row.score) > 0 ||
      compareDecimal(row.score, row.ci_high as string) > 0)
  )
    throw new Error("Inconsistent source rank or interval.");
  return {
    rank: row.rank as number,
    model: row.model,
    name: row.name,
    score: row.score,
    source_date: row.source_date,
    ...(row.organization ? { organization: row.organization as string } : {}),
    ...(row.ci_low !== undefined
      ? { ci_low: row.ci_low as string, ci_high: row.ci_high as string }
      : {}),
  };
}
// Own only attributed public fields. A malformed snapshot never becomes a
// plausible ranking, a percent score, a routable alias or local usage data.
export function readRankingsSnapshot(value: unknown): RankingsSnapshot {
  if (
    !object(value) ||
    value.source !== "epoch_eci" ||
    value.unit !== "eci_points" ||
    !Object.entries(rankingLinks).every(([key, url]) => value[key] === url) ||
    !["license", "attribution", "method", "window"].every((key) =>
      text(value[key]),
    ) ||
    typeof value.data_sha256 !== "string" ||
    !/^[a-f0-9]{64}$/.test(value.data_sha256) ||
    typeof value.fetched_at !== "string" ||
    !Number.isFinite(Date.parse(value.fetched_at)) ||
    typeof value.stale !== "boolean" ||
    !Array.isArray(value.warnings) ||
    !value.warnings.every((item) => typeof item === "string") ||
    !Array.isArray(value.models) ||
    value.models.length > 5000
  )
    throw new Error("Invalid attributed rankings snapshot.");
  const ids = new Set<string>(),
    ranks = new Set<number>();
  const models = value.models.map((raw, index): RankingRow => {
    const row = readRankingRow(raw);
    if (row.rank !== index + 1 || ids.has(row.model) || ranks.has(row.rank))
      throw new Error("Invalid attributed ranking row.");
    if (index > 0) {
      const previous = (value.models as Record<string, unknown>[])[index - 1];
      const order = compareDecimal(previous.score as string, row.score);
      if (
        order < 0 ||
        (order === 0 && compareIDs(previous.model as string, row.model) > 0)
      )
        throw new Error("Inconsistent source rank or interval.");
    }
    ids.add(row.model);
    ranks.add(row.rank);
    return row;
  });
  return {
    source: "epoch_eci",
    ...rankingLinks,
    license: value.license as string,
    attribution: value.attribution as string,
    method: value.method as string,
    window: value.window as string,
    unit: "eci_points",
    data_sha256: value.data_sha256,
    fetched_at: value.fetched_at,
    stale: value.stale,
    warnings: [...value.warnings] as string[],
    models,
  };
}
export function filterRankings(
  rows: RankingRow[],
  search: string,
  organization: string,
): RankingRow[] {
  const query = search.trim().toLowerCase();
  return rows.filter(
    (row) =>
      (!organization ||
        "org:" + row.organization === organization ||
        (organization === "unknown" && !row.organization)) &&
      (!query ||
        [row.model, row.name, row.organization || ""].some((value) =>
          value.toLowerCase().includes(query),
        )),
  );
}

export type RankingsSettings = {
  version: number;
  override: null | { fetch_timeout: string; cache_ttl: string };
  effective: { fetch_timeout: string; cache_ttl: string };
  sources: {
    fetch_timeout: "default" | "yaml" | "console";
    cache_ttl: "default" | "yaml" | "console";
  };
  restart_required: false;
  applies_to: "new_fetches_and_cache_lookups";
};
export function readRankingsSettings(value: unknown): RankingsSettings {
  const durations = (v: unknown): v is RankingsSettings["effective"] =>
    object(v) && text(v.fetch_timeout) && text(v.cache_ttl);
  if (
    !object(value) ||
    !Number.isSafeInteger(value.version) ||
    Number(value.version) < 0 ||
    !durations(value.effective) ||
    !(value.override === null || durations(value.override)) ||
    !object(value.sources) ||
    !["default", "yaml", "console"].includes(
      String(value.sources.fetch_timeout),
    ) ||
    !["default", "yaml", "console"].includes(String(value.sources.cache_ttl)) ||
    value.restart_required !== false ||
    value.applies_to !== "new_fetches_and_cache_lookups"
  )
    throw new Error("Invalid ranking settings.");
  return {
    version: value.version as number,
    override:
      value.override === null
        ? null
        : {
            fetch_timeout: value.override.fetch_timeout,
            cache_ttl: value.override.cache_ttl,
          },
    effective: {
      fetch_timeout: value.effective.fetch_timeout,
      cache_ttl: value.effective.cache_ttl,
    },
    sources: {
      fetch_timeout: value.sources
        .fetch_timeout as RankingsSettings["sources"]["fetch_timeout"],
      cache_ttl: value.sources
        .cache_ttl as RankingsSettings["sources"]["cache_ttl"],
    },
    restart_required: false,
    applies_to: "new_fetches_and_cache_lookups",
  };
}
