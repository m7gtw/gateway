import {
  registryID,
  readRegistryModel,
  readRegistrySnapshot,
  type RegistryModel,
  type RegistrySnapshot,
} from "./publicRegistry.ts";
import { readRegistryResearch } from "./registryFilters.ts";
import {
  readRankingsSnapshot,
  compareDecimal,
  type RankingRow,
  type RankingsSnapshot,
} from "./modelRankings.ts";
export type CompareRoute =
  | { valid: true; ids: string[]; includeECI: boolean }
  | { valid: false };
export function registryCompareRoute(
  path: string,
  search: string,
): CompareRoute {
  if (path !== "/registry/compare" && path !== "/registry/compare/")
    return { valid: false };
  const p = new URLSearchParams(search);
  if (
    [...p.keys()].some(
      (key) =>
        !["models", "include_general_eci"].includes(key) ||
        p.getAll(key).length > 1,
    )
  )
    return { valid: false };
  const raw = p.get("models"),
    eci = p.get("include_general_eci");
  if (eci !== null && eci !== "true" && eci !== "false")
    return { valid: false };
  if (raw === null)
    return eci === null || eci === "false"
      ? { valid: true, ids: [], includeECI: false }
      : { valid: false };
  const ids = raw.split(",");
  if (
    ids.length < 1 ||
    ids.length > 6 ||
    new Set(ids).size !== ids.length ||
    ids.some((id) => !registryID(id))
  )
    return { valid: false };
  return { valid: true, ids, includeECI: eci === "true" };
}
export function registryCompareURL(ids: string[], includeECI = false): string {
  const p = new URLSearchParams();
  if (ids.length) p.set("models", ids.join(","));
  if (ids.length && includeECI) p.set("include_general_eci", "true");
  return "/registry/compare" + (p.size ? "?" + p.toString() : "");
}
export function moveComparisonID(
  ids: string[],
  index: number,
  delta: -1 | 1,
): string[] {
  const next = [...ids],
    target = index + delta;
  if (index < 0 || index >= ids.length || target < 0 || target >= ids.length)
    return next;
  [next[index], next[target]] = [next[target], next[index]];
  return next;
}
export type ComparisonECI = {
  status:
    | "not_requested"
    | "not_applicable"
    | "unavailable"
    | "unmatched"
    | "matched";
  result?: RankingRow;
};
export type ComparisonModel = {
  model: RegistryModel;
  general_eci: ComparisonECI;
};
export type ComparisonSnapshot = RegistrySnapshot & {
  compare_enabled: true;
  general_eci_requested: boolean;
  general_eci_source?: Omit<RankingsSnapshot, "models">;
  models: ComparisonModel[];
};
const object = (v: unknown): v is Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v);
const text = (v: unknown): v is string =>
  typeof v === "string" && !!v && !/[\p{Cc}]/u.test(v);
const decimal = (v: unknown): v is string =>
  typeof v === "string" && /^-?(0|[1-9]\d*)(?:\.\d+)?$/.test(v);
const validDate = (v: unknown): v is string =>
  typeof v === "string" &&
  /^\d{4}-\d{2}-\d{2}$/.test(v) &&
  Number.isFinite(Date.parse(v + "T00:00:00Z")) &&
  new Date(v + "T00:00:00Z").toISOString().slice(0, 10) === v;
function readECI(
  value: unknown,
  model: RegistryModel,
  requested: boolean,
  source: boolean,
): ComparisonECI {
  if (
    !object(value) ||
    ![
      "not_requested",
      "not_applicable",
      "unavailable",
      "unmatched",
      "matched",
    ].includes(String(value.status))
  )
    throw new Error("Invalid comparison ECI status.");
  const status = value.status as ComparisonECI["status"],
    textMode = model.mode === "chat" || model.mode === "completion";
  if (
    (!requested && status !== "not_requested") ||
    (requested && !textMode && status !== "not_applicable") ||
    (requested &&
      textMode &&
      !["unavailable", "unmatched", "matched"].includes(status))
  )
    throw new Error("Invalid ECI applicability.");
  if (status !== "matched") {
    if (Object.hasOwn(value, "result"))
      throw new Error("Unexpected unproven ECI score.");
    if (
      (status === "unmatched" && !source) ||
      (status === "unavailable" && source)
    )
      throw new Error("Missing ECI source.");
    return { status };
  }
  const row = value.result;
  if (
    !source ||
    !object(row) ||
    !Number.isSafeInteger(row.rank) ||
    Number(row.rank) < 1 ||
    row.model !== model.model_id ||
    !text(row.name) ||
    !decimal(row.score) ||
    !validDate(row.source_date) ||
    Object.hasOwn(row, "ci_low") !== Object.hasOwn(row, "ci_high") ||
    (Object.hasOwn(row, "ci_low") &&
      (!decimal(row.ci_low) ||
        !decimal(row.ci_high) ||
        compareDecimal(row.ci_low, row.score) > 0 ||
        compareDecimal(row.score, row.ci_high) > 0)) ||
    (Object.hasOwn(row, "organization") && !text(row.organization))
  )
    throw new Error("Unproven exact ECI source identity.");
  return {
    status,
    result: {
      rank: row.rank as number,
      model: model.model_id,
      name: row.name,
      score: row.score,
      source_date: row.source_date,
      ...(row.organization ? { organization: row.organization as string } : {}),
      ...(row.ci_low !== undefined
        ? { ci_low: row.ci_low as string, ci_high: row.ci_high as string }
        : {}),
    },
  };
}
export function readRegistryComparison(
  value: unknown,
  expected: { ids: string[]; includeECI: boolean },
): ComparisonSnapshot {
  const snapshot = readRegistrySnapshot(value);
  if (
    !object(value) ||
    value.compare_enabled !== true ||
    value.general_eci_requested !== expected.includeECI ||
    !Array.isArray(value.models) ||
    value.models.length !== expected.ids.length ||
    value.models.length < 1 ||
    value.models.length > 6
  )
    throw new Error("Invalid selected-model comparison.");
  let source: ComparisonSnapshot["general_eci_source"];
  if (Object.hasOwn(value, "general_eci_source")) {
    if (!expected.includeECI || !object(value.general_eci_source))
      throw new Error("Unexpected ECI source.");
    const { models: _, ...meta } = readRankingsSnapshot({
      ...value.general_eci_source,
      models: [],
    });
    source = meta;
  }
  const models = value.models.map((row, index): ComparisonModel => {
    if (!object(row)) throw new Error("Invalid comparison model.");
    const model = readRegistryModel(row.model);
    if (model.id !== expected.ids[index])
      throw new Error("Comparison selection order changed.");
    const facts = readRegistryResearch(row.model, model);
    if (
      facts.matching_offer_ids.length !== model.offers.length ||
      model.offers.some((offer) => !facts.matching_offer_ids.includes(offer.id))
    )
      throw new Error("Comparison hid original offers.");
    return {
      model: { ...model, ...facts },
      general_eci: readECI(
        row.general_eci,
        model,
        expected.includeECI,
        !!source,
      ),
    };
  });
  if (
    source &&
    models.every((row) => row.general_eci.status === "not_applicable")
  )
    throw new Error("Unexpected nontext ECI fetch metadata.");
  return {
    ...snapshot,
    compare_enabled: true,
    general_eci_requested: expected.includeECI,
    models,
    ...(source ? { general_eci_source: source } : {}),
  };
}
export function featureCoverage(model: RegistryModel, key: string) {
  let yes = 0,
    no = 0,
    unknown = 0;
  for (const offer of model.offers) {
    if (offer.features[key] === true) yes++;
    else if (offer.features[key] === false) no++;
    else unknown++;
  }
  return { yes, no, unknown };
}
export function modalityProfiles(
  model: RegistryModel,
  key: "input_modalities" | "output_modalities",
) {
  const profiles = new Map<string, number>();
  for (const offer of model.offers) {
    const value = JSON.stringify(offer[key]);
    profiles.set(value, (profiles.get(value) || 0) + 1);
  }
  return [...profiles].map(([key, count]) => {
    const items = JSON.parse(key) as string[];
    return {
      value: items.length
        ? items
            .map((item) => (item.includes(",") ? JSON.stringify(item) : item))
            .join(", ")
        : "Not published",
      count,
    };
  });
}
