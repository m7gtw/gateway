import {
  registryID,
  readRegistrySnapshot,
  type RegistrySnapshot,
} from "./publicRegistry.ts";
import {
  tokenQuantity,
  mediaQuantity,
  normalizedQuantity,
  readCalculatorQuote,
  type CalculatorQuote,
  type CalculatorRequest,
  calculatorUnits,
  type CalculatorUnit,
} from "./costCalculator.ts";
export type WorkloadDraft = {
  allModels: boolean;
  ids: string[];
  profile: "text" | "media";
  input: string;
  output: string;
  quantity: string;
  unit: CalculatorUnit;
  requests: string;
};
export const defaultWorkload = (): WorkloadDraft => ({
  allModels: true,
  ids: [],
  profile: "text",
  input: "1000",
  output: "500",
  quantity: "1",
  unit: "per_image",
  requests: "1",
});
export type WorkloadRequest = {
  all_models?: boolean;
  models?: string[];
  input_tokens?: string;
  output_tokens?: string;
  quantity?: string;
  unit?: CalculatorUnit;
  requests_per_day: string;
  expected_basis_id?: string;
  limit: number;
  offset: number;
};
export function workloadRequest(
  draft: WorkloadDraft,
  offset = 0,
  basis?: string,
): WorkloadRequest {
  if (
    !tokenQuantity(draft.requests) ||
    !Number.isSafeInteger(offset) ||
    offset < 0 ||
    offset > 10000 ||
    (basis !== undefined && !/^[a-f0-9]{64}$/.test(basis)) ||
    (!draft.allModels &&
      (!draft.ids.length ||
        draft.ids.length > 6 ||
        new Set(draft.ids).size !== draft.ids.length ||
        draft.ids.some((id) => !registryID(id))))
  )
    throw new Error(
      "Choose all source candidates or one to six unique models, with canonical quantities.",
    );
  const body: WorkloadRequest = {
    ...(draft.allModels ? { all_models: true } : { models: [...draft.ids] }),
    requests_per_day: draft.requests,
    limit: 50,
    offset,
    ...(basis ? { expected_basis_id: basis } : {}),
  };
  if (draft.profile === "text") {
    if (!tokenQuantity(draft.input) || !tokenQuantity(draft.output))
      throw new Error(
        "Token quantities must be canonical nonnegative integer strings up to 18 digits.",
      );
    body.input_tokens = draft.input;
    body.output_tokens = draft.output;
  } else {
    if (
      !mediaQuantity(draft.quantity) ||
      !Object.hasOwn(calculatorUnits, draft.unit)
    )
      throw new Error(
        "Choose an explicit supported scalar media unit and canonical quantity.",
      );
    body.quantity = draft.quantity;
    body.unit = draft.unit;
  }
  return body;
}
export const workloadContext = (draft: WorkloadDraft) =>
  JSON.stringify([
    draft.allModels,
    draft.allModels ? [] : draft.ids,
    draft.profile,
    draft.profile === "media" ? draft.unit : "",
  ]);
export function registryWorkloadURL(
  draft: WorkloadDraft,
  offset = 0,
  basis?: string,
): string {
  const body = workloadRequest(draft, offset, basis),
    p = new URLSearchParams();
  if (body.all_models) p.set("all_models", "true");
  else p.set("models", body.models!.join(","));
  if (body.quantity !== undefined) {
    p.set("quantity", body.quantity);
    p.set("unit", body.unit!);
  } else {
    p.set("input_tokens", body.input_tokens!);
    p.set("output_tokens", body.output_tokens!);
  }
  p.set("requests_per_day", body.requests_per_day);
  if (offset) p.set("offset", String(offset));
  if (basis) p.set("basis_id", basis);
  return "/registry/calculator?" + p;
}
export type WorkloadRoute =
  | {
      valid: true;
      run: boolean;
      draft: WorkloadDraft;
      offset: number;
      basis?: string;
    }
  | { valid: false };
export function registryWorkloadRoute(
  path: string,
  search: string,
): WorkloadRoute {
  if (path !== "/registry/calculator" && path !== "/registry/calculator/")
    return { valid: false };
  if (!search)
    return { valid: true, run: false, draft: defaultWorkload(), offset: 0 };
  const p = new URLSearchParams(search),
    allowed = [
      "all_models",
      "models",
      "input_tokens",
      "output_tokens",
      "quantity",
      "unit",
      "requests_per_day",
      "offset",
      "basis_id",
    ];
  if (
    [...p.keys()].some(
      (key) => !allowed.includes(key) || p.getAll(key).length > 1,
    )
  )
    return { valid: false };
  const draft = defaultWorkload(),
    models = p.get("models"),
    all = p.get("all_models"),
    media = p.has("quantity") || p.has("unit"),
    text = p.has("input_tokens") || p.has("output_tokens"),
    offset = p.get("offset") ?? "0",
    basis = p.get("basis_id");
  if (
    (all !== null && all !== "true" && all !== "false") ||
    (all === "true" && models !== null) ||
    (models === null && all !== "true") ||
    media === text ||
    !/^(0|[1-9]\d{0,4})$/.test(offset)
  )
    return { valid: false };
  draft.allModels = all === "true";
  draft.ids = models?.split(",") || [];
  draft.requests = p.get("requests_per_day") ?? "1";
  draft.profile = media ? "media" : "text";
  draft.input = p.get("input_tokens") ?? "0";
  draft.output = p.get("output_tokens") ?? "0";
  draft.quantity = p.get("quantity") ?? "1";
  draft.unit = (p.get("unit") ?? "per_image") as CalculatorUnit;
  try {
    workloadRequest(draft, Number(offset), basis ?? undefined);
  } catch {
    return { valid: false };
  }
  return {
    valid: true,
    run: true,
    draft,
    offset: Number(offset),
    ...(basis !== null ? { basis } : {}),
  };
}
export type WorkloadRow = {
  model_group_id: string;
  model_id: string;
  mode?: string;
  offer_id: string;
  provider: string;
  compatibility: "compatible" | "unknown" | "incompatible" | "not_applicable";
  compatibility_reasons: string[];
  quote: CalculatorQuote;
  rank?: number;
};
export type WorkloadSnapshot = RegistrySnapshot & {
  cost_comparison_enabled: true;
  basis_id: string;
  scope: { all_models: boolean; models: string[] };
  coverage: {
    source_models: number;
    source_offers: number;
    profile_models: number;
    profile_offers: number;
    excluded_models: number;
    excluded_offers: number;
  };
  workload: {
    unit: string;
    input_tokens?: string;
    output_tokens?: string;
    quantity?: string;
    requests_per_day: string;
  };
  total: number;
  limit: number;
  offset: number;
  rows: WorkloadRow[];
};
const object = (v: unknown): v is Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v);
const integer = (v: unknown): v is number =>
  Number.isSafeInteger(v) && Number(v) >= 0;
const text = (v: unknown): v is string =>
  typeof v === "string" && !!v && !/[\p{Cc}]/u.test(v);
const stringList = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every((item) => typeof item === "string");
export function readWorkloadComparison(
  value: unknown,
  request: WorkloadRequest,
): WorkloadSnapshot {
  const snapshot = readRegistrySnapshot(value);
  if (
    !object(value) ||
    value.cost_comparison_enabled !== true ||
    typeof value.basis_id !== "string" ||
    !/^[a-f0-9]{64}$/.test(value.basis_id) ||
    (request.expected_basis_id !== undefined &&
      request.expected_basis_id !== value.basis_id) ||
    !object(value.scope) ||
    value.scope.all_models !== (request.all_models === true) ||
    !Array.isArray(value.scope.models) ||
    JSON.stringify(value.scope.models) !==
      JSON.stringify(request.models || []) ||
    !object(value.coverage) ||
    ![
      "source_models",
      "source_offers",
      "profile_models",
      "profile_offers",
      "excluded_models",
      "excluded_offers",
    ].every((key) =>
      integer((value.coverage as Record<string, unknown>)[key]),
    ) ||
    !object(value.workload) ||
    !integer(value.total) ||
    !integer(value.limit) ||
    value.limit !== request.limit ||
    !integer(value.offset) ||
    value.offset !== request.offset ||
    !Array.isArray(value.rows) ||
    value.rows.length > value.limit ||
    value.rows.length > Math.max(value.total - value.offset, 0)
  )
    throw new Error("Invalid public workload comparison.");
  const counts = value.coverage as Record<string, number>;
  if (
    counts.source_models - counts.profile_models !== counts.excluded_models ||
    counts.source_offers - counts.profile_offers !== counts.excluded_offers ||
    counts.source_models > counts.source_offers ||
    counts.profile_models > counts.profile_offers ||
    counts.excluded_models > counts.excluded_offers
  )
    throw new Error("Inconsistent public source coverage.");
  const wantedUnit =
    request.quantity !== undefined ? request.unit : "per_million_text_tokens";
  if (
    value.workload.unit !== wantedUnit ||
    value.workload.requests_per_day !== request.requests_per_day ||
    (request.quantity !== undefined
      ? value.workload.quantity !== normalizedQuantity(request.quantity)
      : value.workload.input_tokens !== (request.input_tokens || "0") ||
        value.workload.output_tokens !== (request.output_tokens || "0"))
  )
    throw new Error("Workload profile changed.");
  const rateSource = snapshot.sources.find(
    (source) => source.source === "cost_map",
  )!;
  const seen = new Set<string>(),
    ranks = new Set<number>();
  const rows = value.rows.map((raw, index): WorkloadRow => {
    if (
      !object(raw) ||
      !registryID(raw.model_group_id) ||
      !text(raw.model_id) ||
      !text(raw.offer_id) ||
      seen.has(raw.offer_id) ||
      !text(raw.provider) ||
      !["compatible", "unknown", "incompatible", "not_applicable"].includes(
        String(raw.compatibility),
      ) ||
      !stringList(raw.compatibility_reasons) ||
      (Object.hasOwn(raw, "mode") && !text(raw.mode)) ||
      (request.models && !request.models.includes(raw.model_group_id))
    )
      throw new Error("Invalid original workload offer identity.");
    const expected: CalculatorRequest = {
      source: "cost_map",
      model_id: raw.offer_id,
      ...(request.quantity !== undefined
        ? { quantity: request.quantity, unit: request.unit }
        : {
            input_tokens: request.input_tokens || "0",
            output_tokens: request.output_tokens || "0",
          }),
      requests_per_day: request.requests_per_day,
    };
    const quote = readCalculatorQuote(raw.quote, expected);
    if (
      quote.provider_id !== raw.provider ||
      quote.source !== "cost_map" ||
      quote.rate_source !== "cost_map" ||
      quote.unit !== wantedUnit ||
      quote.source_url !== rateSource.source_url ||
      quote.fetched_at !== rateSource.fetched_at ||
      quote.stale !== rateSource.stale ||
      ((raw.compatibility === "incompatible" ||
        raw.compatibility === "not_applicable") &&
        quote.total_usd !== undefined)
    )
      throw new Error("Unproven original quote or compatibility.");
    if (
      raw.compatibility === "compatible" &&
      quote.status === "available" &&
      !Object.hasOwn(raw, "rank")
    )
      throw new Error("Missing full-table base-cost rank.");
    if (Object.hasOwn(raw, "rank")) {
      if (
        !integer(raw.rank) ||
        raw.rank !== request.offset + index + 1 ||
        ranks.has(raw.rank) ||
        raw.compatibility !== "compatible" ||
        quote.status !== "available"
      )
        throw new Error("Unrankable workload subtotal.");
      ranks.add(raw.rank);
    }
    seen.add(raw.offer_id);
    return {
      model_group_id: raw.model_group_id,
      model_id: raw.model_id,
      offer_id: raw.offer_id,
      provider: raw.provider,
      compatibility: raw.compatibility as WorkloadRow["compatibility"],
      compatibility_reasons: [...raw.compatibility_reasons],
      quote,
      ...(raw.mode ? { mode: raw.mode as string } : {}),
      ...(raw.rank !== undefined ? { rank: raw.rank as number } : {}),
    };
  });
  return {
    ...snapshot,
    cost_comparison_enabled: true,
    basis_id: value.basis_id,
    scope: {
      all_models: request.all_models === true,
      models: [...(request.models || [])],
    },
    coverage: {
      source_models: value.coverage.source_models as number,
      source_offers: value.coverage.source_offers as number,
      profile_models: value.coverage.profile_models as number,
      profile_offers: value.coverage.profile_offers as number,
      excluded_models: value.coverage.excluded_models as number,
      excluded_offers: value.coverage.excluded_offers as number,
    },
    workload: {
      unit: wantedUnit!,
      requests_per_day: request.requests_per_day,
      ...(request.quantity !== undefined
        ? { quantity: normalizedQuantity(request.quantity) }
        : {
            input_tokens: request.input_tokens || "0",
            output_tokens: request.output_tokens || "0",
          }),
    },
    total: value.total,
    limit: value.limit,
    offset: value.offset,
    rows,
  };
}
